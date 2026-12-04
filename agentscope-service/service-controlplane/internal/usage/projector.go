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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	return p.store.WithSessionLock(ctx, store.UsageProjectorSessionLockKey, p.processOnce)
}

func (p *Projector) processOnce(ctx context.Context) error {
	state, err := p.store.Usage().UsageProjectorState(ctx)
	if err != nil {
		return err
	}
	if !state.Initialized && !p.Backfill {
		latest, err := p.store.Events().LatestEventID(ctx)
		if err != nil {
			return err
		}
		return p.store.Usage().InitializeUsageProjectorCursor(ctx, latest)
	}
	cursor := state.LastEventID
	for {
		events, err := p.store.Events().ListAfterID(ctx, cursor, p.BatchSize)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}
		for _, event := range events {
			usageEvent := event.EventType == "model.started" || event.EventType == "usage.recorded" || event.EventType == "model.completed"
			if usageEvent {
				fact, current, ok, err := p.factFromEventWithCurrent(ctx, event)
				if err != nil {
					return err
				}
				if ok {
					if err := p.ledger.recordObserved(ctx, fact, false, current); err != nil {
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
	fact, _, ok, err := p.factFromEventWithCurrent(ctx, event)
	return fact, ok, err
}

func (p *Projector) factFromEventWithCurrent(ctx context.Context, event *store.SessionEvent) (store.UsageFact, *store.UsageFact, bool, error) {
	var fact store.UsageFact
	var meta map[string]any
	if len(event.FrameworkMeta) == 0 {
		return fact, nil, false, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(event.FrameworkMeta))
	decoder.UseNumber()
	if decoder.Decode(&meta) != nil {
		return fact, nil, false, nil
	}
	externalID := stringValue(meta["model_call_id"])
	granularity := store.UsageGranularityModelCall
	if externalID == "" {
		externalID = stringValue(meta["execution_id"])
		if externalID == "" {
			externalID = stringValue(meta["attemptId"])
		}
		if externalID == "" {
			if stringValue(meta["managedEventId"]) != "" {
				return fact, nil, false, nil
			}
			granularity = store.UsageGranularitySession
		} else {
			externalID = "attempt:" + externalID
			granularity = store.UsageGranularityAttempt
		}
	}
	session, err := p.store.Sessions().GetByID(ctx, event.SessionFK)
	if err != nil {
		return fact, nil, false, err
	}
	if granularity == store.UsageGranularitySession {
		externalID = "session:" + session.SessionID
	}
	source := "external"
	if stringValue(meta["managedEventId"]) != "" {
		source = "managed"
	}
	current, err := p.store.Usage().UsageFactByKey(ctx, session.Tenant, source, externalID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return fact, nil, false, err
	}
	rootAgentID, rootAgentName := session.AgentID.String(), session.AgentName
	if source == "managed" {
		rootAgentID, rootAgentName = "", ""
	}
	fact = store.UsageFact{
		Tenant: session.Tenant, Namespace: session.Namespace, Source: source, ExternalFactID: externalID,
		Granularity: granularity, RootAgentID: rootAgentID, RootAgentName: rootAgentName,
		SessionID: session.SessionID, InvocationID: stringValue(meta["endpointInvocationId"]), TurnID: stringValue(meta["turnId"]),
		RunID: stringValue(meta["run_id"]), ExecutionNodeID: stringValue(meta["execution_node_id"]),
		ParentExecutionNodeID: stringValue(meta["parent_execution_node_id"]),
		AgentDefinitionRef:    stringValue(meta["agent_definition_ref"]), AgentDefinitionVersion: stringValue(meta["agent_definition_version"]),
		ModelConfigRef: stringValue(meta["model_config_ref"]), Provider: stringValue(meta["provider"]), Model: stringValue(meta["model"]),
		CallStatus: stringValue(meta["status"]), Revision: 1, SourceEventID: fmt.Sprintf("%s:%d", source, event.ID),
		ReceivedAt: time.Now().UTC(),
	}
	if current == nil && fact.ExecutionNodeID == "" {
		fact.ExecutionNodeID = session.SessionID
	}
	fact.RootSessionID = stringValue(meta["root_session_id"])
	if current == nil && fact.RootSessionID == "" && fact.ParentExecutionNodeID == "" {
		fact.RootSessionID = session.SessionID
	}
	if fact.RunID == "" {
		fact.RunID = stringValue(meta["execution_run_id"])
	}
	if source == "managed" && fact.RunID == "" {
		if eventSource, ok := meta["source"].(map[string]any); ok {
			fact.RunID = stringValue(eventSource["execution_run_id"])
		}
	}
	if source == "managed" && (current == nil || fact.RootSessionID != "") {
		if fact.RootSessionID == "" {
			fact.RootAgentID = "unattributed"
			fact.RootAgentName = "unattributed"
		} else if fact.RootSessionID == session.SessionID {
			fact.RootAgentID = session.AgentID.String()
			fact.RootAgentName = session.AgentName
		} else {
			roots, listErr := p.store.Sessions().List(ctx, store.SessionFilter{Tenant: session.Tenant, SessionID: fact.RootSessionID, Limit: 2})
			if listErr != nil {
				return fact, nil, false, listErr
			}
			if len(roots) == 1 {
				fact.RootAgentID = roots[0].AgentID.String()
				fact.RootAgentName = roots[0].AgentName
			} else {
				fact.RootAgentID = "unattributed"
				fact.RootAgentName = "unattributed"
			}
		}
	}
	if startedAt, ok := meta["started_at"]; ok && startedAt != nil {
		fact.StartedAt = timeValue(startedAt, event.OccurredAt)
	} else if current == nil {
		fact.StartedAt = event.OccurredAt
	}
	if event.EventType != "model.started" {
		if endedAt, ok := meta["ended_at"]; ok && endedAt != nil {
			ended := timeValue(endedAt, event.OccurredAt)
			fact.EndedAt = &ended
		} else if current == nil {
			ended := event.OccurredAt
			fact.EndedAt = &ended
		}
	} else if fact.CallStatus == "" {
		fact.CallStatus = "in_progress"
	}
	if raw, ok := meta["reported_cost"]; ok {
		fact.ReportedCost, _ = json.Marshal(raw)
	}
	if raw, ok := meta["usage"].(map[string]any); ok {
		fact.UsageProvided = true
		for _, field := range []struct {
			name   string
			target **int64
		}{
			{"inputTokens", &fact.InputTokens},
			{"outputTokens", &fact.OutputTokens},
			{"cachedTokens", &fact.CachedTokens},
			{"cacheCreationTokens", &fact.CacheCreationTokens},
			{"reasoningTokens", &fact.ReasoningTokens},
			{"toolUsePromptTokens", &fact.ToolUsePromptTokens},
		} {
			value, parseErr := tokenPointer(raw, field.name)
			*field.target = value
			if parseErr != nil && fact.InvalidReason == "" {
				fact.InvalidReason = parseErr.Error()
			}
		}
		if fields, ok := raw["reportedFields"].([]any); ok {
			fact.ReportedFields = make([]string, 0, len(fields))
			for _, field := range fields {
				fact.ReportedFields = append(fact.ReportedFields, fmt.Sprint(field))
			}
		}
	}
	return fact, current, true, nil
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	text, _ := value.(string)
	return text
}

func tokenPointer(values map[string]any, key string) (*int64, error) {
	value, ok := values[key]
	if !ok || value == nil {
		return nil, nil
	}
	number, err := integerValue(value)
	if err != nil {
		return nil, fmt.Errorf("%s %w", key, err)
	}
	return &number, nil
}

func integerValue(value any) (int64, error) {
	switch v := value.(type) {
	case int64:
		return v, nil
	case json.Number:
		number, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("must be an integer in the int64 range: %w", err)
		}
		return number, nil
	case string:
		number, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("must be an integer in the int64 range: %w", err)
		}
		return number, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v || v < math.MinInt64 || v >= -float64(math.MinInt64) {
			return 0, fmt.Errorf("must be an integer in the int64 range, got %v", v)
		}
		return int64(v), nil
	default:
		return 0, fmt.Errorf("must be an integer in the int64 range, got %T", value)
	}
}

func timeValue(value any, fallback time.Time) time.Time {
	millis, err := integerValue(value)
	if err == nil && millis > 0 {
		return time.UnixMilli(millis).UTC()
	}
	return fallback
}
