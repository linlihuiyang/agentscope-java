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
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
)

func TestProjectorBuildsPricedFactOnce(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	agentID := uuid.New()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-1", AgentID: agentID, AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	meta := `{"managedEventId":"native-1","model_call_id":"call-1","provider":"openai","model":"gpt","session_id":"session-1","execution_node_id":"session-1","agent_definition_ref":"agent-1","started_at":1767261600000,"ended_at":1767261601000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: at, FrameworkMeta: []byte(meta)}); err != nil {
		t.Fatal(err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "message.completed", OccurredAt: at}); err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-1")
	if err != nil {
		t.Fatal(err)
	}
	if fact.RootAgentID != agentID.String() || fact.ExecutionNodeID != "session-1" || fact.PricingStatus != PricingPriced || fact.EstimatedCost != "2" {
		t.Fatalf("unexpected fact: %+v", fact)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	current, _ := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-1")
	if current.Revision != 1 {
		t.Fatalf("duplicate projection changed revision: %+v", current)
	}
}

func TestFactFromEventKeepsAttemptGranularity(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "external-1", AgentID: uuid.New(), AgentName: "external"})
	if err != nil {
		t.Fatal(err)
	}
	event := &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(`{"execution_id":"attempt-1","usage":{"inputTokens":10,"outputTokens":5}}`)}
	fact, ok, err := NewProjector(opened).factFromEvent(ctx, event)
	if err != nil || !ok {
		t.Fatalf("attempt was not projected: %v", err)
	}
	if fact.Granularity != store.UsageGranularityAttempt || fact.ExternalFactID != "attempt:attempt-1" {
		t.Fatalf("unexpected attempt fact: %+v", fact)
	}
}

func TestProjectorDoesNotBackfillExistingEvents(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "old", AgentID: uuid.New(), AgentName: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(`{"model_call_id":"old-call","usage":{}}`)}); err != nil {
		t.Fatal(err)
	}
	if err := NewProjector(opened).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "old-call"); err != store.ErrNotFound {
		t.Fatalf("existing event was backfilled: %v", err)
	}
}
