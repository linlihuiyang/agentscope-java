// Copyright 2024-2026 the original author or authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/go-logr/logr"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type Projector struct {
	store     store.Store
	ledger    *Ledger
	BatchSize int
	Interval  time.Duration
	Backfill  bool
}

func NewProjector(store store.Store) *Projector {
	return &Projector{store: store, ledger: NewLedger(store.Usage()), BatchSize: 200, Interval: time.Second}
}

func (p *Projector) ProcessOnce(ctx context.Context) error {
	cursor, err := p.store.Usage().UsageProjectorCursor(ctx)
	if err != nil {
		return err
	}
	if cursor == 0 && !p.Backfill {
		latest, err := p.store.Events().LatestEventID(ctx)
		if err != nil {
			return err
		}
		return p.store.Usage().AdvanceUsageProjectorCursor(ctx, latest)
	}
	for {
		events, err := p.store.Events().ListAfterID(ctx, cursor, p.BatchSize)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}
		for _, event := range events {
			usageEvent := event.EventType == "usage.recorded" || event.EventType == "model.completed"
			if usageEvent {
				fact, ok, err := p.factFromEvent(ctx, event)
				if err != nil {
					return err
				}
				if ok {
					if err := p.ledger.Record(ctx, fact); err != nil {
						return err
					}
				}
			}
			cursor = event.ID
			if err := p.store.Usage().AdvanceUsageProjectorCursor(ctx, cursor); err != nil {
				return err
			}
		}
		if len(events) < p.BatchSize {
			return nil
		}
	}
}

func (p *Projector) Run(ctx context.Context, logger logr.Logger) {
	interval := p.Interval
	if interval <= 0 {
		interval = time.Second
	}
	for {
		if err := p.ProcessOnce(ctx); err != nil && ctx.Err() == nil {
			logger.Error(err, "usage projector iteration failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (p *Projector) factFromEvent(ctx context.Context, event *store.SessionEvent) (store.UsageFact, bool, error) {
	var fact store.UsageFact
	var meta map[string]any
	if len(event.FrameworkMeta) == 0 || json.Unmarshal(event.FrameworkMeta, &meta) != nil {
		return fact, false, nil
	}
	externalID := stringValue(meta["model_call_id"])
	granularity := store.UsageGranularityModelCall
	if externalID == "" {
		externalID = stringValue(meta["execution_id"])
		if externalID == "" {
			externalID = stringValue(meta["attemptId"])
		}
		if externalID == "" {
			return fact, false, nil
		}
		externalID = "attempt:" + externalID
		granularity = store.UsageGranularityAttempt
	}
	session, err := p.store.Sessions().GetByID(ctx, event.SessionFK)
	if err != nil {
		return fact, false, err
	}
	source := "external"
	if stringValue(meta["managedEventId"]) != "" {
		source = "managed"
	}
	fact = store.UsageFact{
		Tenant: session.Tenant, Namespace: session.Namespace, Source: source, ExternalFactID: externalID,
		Granularity: granularity, RootAgentID: session.AgentID.String(), RootAgentName: session.AgentName,
		SessionID: session.SessionID, InvocationID: stringValue(meta["endpointInvocationId"]), TurnID: stringValue(meta["turnId"]),
		RunID: stringValue(meta["execution_run_id"]), ExecutionNodeID: stringValue(meta["execution_node_id"]),
		ParentExecutionNodeID: stringValue(meta["parent_execution_node_id"]),
		AgentDefinitionRef:    stringValue(meta["agent_definition_ref"]), AgentDefinitionVersion: stringValue(meta["agent_definition_version"]),
		ModelConfigRef: stringValue(meta["model_config_ref"]), Provider: stringValue(meta["provider"]), Model: stringValue(meta["model"]),
		CallStatus: stringValue(meta["status"]), Revision: 1, SourceEventID: fmt.Sprintf("%s:%d", source, event.ID),
		ReceivedAt: time.Now().UTC(),
	}
	if fact.ExecutionNodeID == "" {
		fact.ExecutionNodeID = session.SessionID
	}
	fact.RootSessionID = stringValue(meta["root_session_id"])
	if fact.RootSessionID == "" && fact.ParentExecutionNodeID == "" {
		fact.RootSessionID = session.SessionID
	}
	fact.StartedAt = timeValue(meta["started_at"], event.OccurredAt)
	ended := timeValue(meta["ended_at"], event.OccurredAt)
	fact.EndedAt = &ended
	if raw, ok := meta["reported_cost"]; ok {
		fact.ReportedCost, _ = json.Marshal(raw)
	}
	if raw, ok := meta["usage"].(map[string]any); ok {
		fact.InputTokens = tokenPointer(raw, "inputTokens")
		fact.OutputTokens = tokenPointer(raw, "outputTokens")
		fact.CachedTokens = tokenPointer(raw, "cachedTokens")
		fact.CacheCreationTokens = tokenPointer(raw, "cacheCreationTokens")
		fact.ReasoningTokens = tokenPointer(raw, "reasoningTokens")
		fact.ToolUsePromptTokens = tokenPointer(raw, "toolUsePromptTokens")
		if fields, ok := raw["reportedFields"].([]any); ok {
			for _, field := range fields {
				fact.ReportedFields = append(fact.ReportedFields, fmt.Sprint(field))
			}
		}
	}
	return fact, true, nil
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	text, _ := value.(string)
	return text
}

func tokenPointer(values map[string]any, key string) *int64 {
	value, ok := values[key]
	if !ok || value == nil {
		return nil
	}
	var number int64
	switch v := value.(type) {
	case float64:
		number = int64(v)
	case int64:
		number = v
	case json.Number:
		number, _ = v.Int64()
	case string:
		number, _ = strconv.ParseInt(v, 10, 64)
	default:
		return nil
	}
	return &number
}

func timeValue(value any, fallback time.Time) time.Time {
	var millis int64
	switch v := value.(type) {
	case float64:
		millis = int64(v)
	case int64:
		millis = v
	case json.Number:
		millis, _ = v.Int64()
	case string:
		millis, _ = strconv.ParseInt(v, 10, 64)
	}
	if millis > 0 {
		return time.UnixMilli(millis).UTC()
	}
	return fallback
}
