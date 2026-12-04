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

func TestProjectorMergesRealStartCompletionAndLateStart(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rootAgentID := uuid.New()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-start", AgentID: rootAgentID, AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	price := &store.PriceVersion{Scope: "platform", Provider: "offline", Model: "priced", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}
	if err := opened.Usage().AddPriceVersion(ctx, price); err != nil {
		t.Fatal(err)
	}
	startMeta := `{"managedEventId":"native-start","model_call_id":"call-start","provider":"offline","model":"priced","run_id":"run-1","session_id":"session-start","root_session_id":"session-start","execution_node_id":"session-start","agent_definition_ref":"root-agent","agent_definition_version":"7","started_at":1767261600000,"status":"in_progress"}`
	completeMeta := `{"managedEventId":"native-end","model_call_id":"call-start","ended_at":1767261601000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(startMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	running, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-start")
	if err != nil || running.CallStatus != "in_progress" || running.EndedAt != nil || running.Revision != 1 {
		t.Fatalf("start did not create a running fact: %+v, %v", running, err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "usage.recorded", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(completeMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	completed, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-start")
	if err != nil || completed.ID != running.ID || completed.Revision != 2 || completed.EndedAt == nil {
		t.Fatalf("completion did not revise the same running fact: running=%+v completed=%+v, %v", running, completed, err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 3, EventType: "model.started", OccurredAt: at.Add(2 * time.Second), FrameworkMeta: []byte(startMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-start")
	if err != nil {
		t.Fatal(err)
	}
	expectedEndedAt := time.UnixMilli(1767261601000).UTC()
	if fact.ID != running.ID || fact.Revision != 2 || fact.Provider != "offline" || fact.Model != "priced" ||
		fact.RunID != "run-1" || fact.CallStatus != "completed" || fact.EndedAt == nil || !fact.EndedAt.Equal(expectedEndedAt) ||
		fact.StartedAt != completed.StartedAt || fact.PricingStatus != PricingPriced || fact.PriceVersionID != price.ID ||
		fact.PriceMatchMethod != "provider_model" || fact.EstimatedCost != "2" || fact.Currency != "USD" ||
		fact.InputTokens == nil || *fact.InputTokens != 1000000 || fact.OutputTokens == nil || *fact.OutputTokens != 500000 ||
		fact.CachedTokens == nil || *fact.CachedTokens != 0 || fact.CacheCreationTokens == nil || *fact.CacheCreationTokens != 0 ||
		fact.RootAgentID != rootAgentID.String() || fact.RootAgentName != "root" || fact.RootSessionID != "session-start" ||
		fact.AgentDefinitionRef != "root-agent" || fact.AgentDefinitionVersion != "7" {
		t.Fatalf("late start changed the completed fact: %+v", fact)
	}
}

func TestProjectorLateStartBackfillsCompletedFactWithoutReopeningIt(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rootAgentID := uuid.New()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-late-metadata", AgentID: rootAgentID, AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 1, 0, time.UTC)
	price := &store.PriceVersion{Scope: "platform", Provider: "offline", Model: "priced", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}
	if err := opened.Usage().AddPriceVersion(ctx, price); err != nil {
		t.Fatal(err)
	}
	completeMeta := `{"managedEventId":"native-end","model_call_id":"call-late-metadata","ended_at":1767261601000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: at, FrameworkMeta: []byte(completeMeta)}); err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	startMeta := `{"managedEventId":"native-start","model_call_id":"call-late-metadata","provider":"offline","model":"priced","run_id":"run-late","session_id":"session-late-metadata","root_session_id":"session-late-metadata","execution_node_id":"session-late-metadata","agent_definition_ref":"root-agent","agent_definition_version":"7","started_at":1767261600000,"status":"in_progress"}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "model.started", OccurredAt: at.Add(-time.Second), FrameworkMeta: []byte(startMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-late-metadata")
	if err != nil {
		t.Fatal(err)
	}
	expectedStart := time.UnixMilli(1767261600000).UTC()
	expectedEnd := time.UnixMilli(1767261601000).UTC()
	if fact.Revision != 2 || !fact.StartedAt.Equal(expectedStart) || fact.EndedAt == nil || !fact.EndedAt.Equal(expectedEnd) ||
		fact.CallStatus != "completed" || fact.Provider != "offline" || fact.Model != "priced" || fact.RunID != "run-late" ||
		fact.AgentDefinitionRef != "root-agent" || fact.AgentDefinitionVersion != "7" ||
		fact.RootAgentID != rootAgentID.String() || fact.RootSessionID != "session-late-metadata" ||
		fact.PricingStatus != PricingPriced || fact.PriceVersionID != price.ID || fact.EstimatedCost != "2" ||
		fact.InputTokens == nil || *fact.InputTokens != 1000000 || fact.OutputTokens == nil || *fact.OutputTokens != 500000 {
		t.Fatalf("late start did not backfill the completed fact: %+v", fact)
	}
}

func TestProjectorLateStartKeepsTerminalStatusWithoutEndedAt(t *testing.T) {
	for _, status := range []string{"completed", "failed", "cancelled"} {
		for _, endedAt := range []struct {
			name  string
			field string
		}{
			{name: "missing"},
			{name: "null", field: `,"ended_at":null`},
		} {
			t.Run(status+"/"+endedAt.name, func(t *testing.T) {
				ctx := context.Background()
				opened, err := memory.Open(ctx, store.Config{})
				if err != nil {
					t.Fatal(err)
				}
				session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-terminal", AgentID: uuid.New(), AgentName: "root"})
				if err != nil {
					t.Fatal(err)
				}
				at := time.UnixMilli(1767261600000).UTC()
				events := []*store.SessionEvent{
					{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(`{"managedEventId":"native-start","model_call_id":"call-terminal","started_at":1767261600000,"status":"in_progress"}`)},
					{SessionFK: session.ID, Seq: 2, EventType: "model.completed", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(`{"managedEventId":"native-end","model_call_id":"call-terminal","status":"` + status + `"` + endedAt.field + `}`)},
					{SessionFK: session.ID, Seq: 3, EventType: "model.started", OccurredAt: at.Add(2 * time.Second), FrameworkMeta: []byte(`{"managedEventId":"native-late-start","model_call_id":"call-terminal","started_at":1767261600000,"status":"in_progress"}`)},
				}
				for _, event := range events {
					if err := opened.Events().Append(ctx, event); err != nil {
						t.Fatal(err)
					}
				}
				projector := NewProjector(opened)
				projector.Backfill = true
				if err := projector.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}

				fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-terminal")
				if err != nil || fact.CallStatus != status || fact.EndedAt != nil || fact.Revision != 2 {
					t.Fatalf("late start reopened terminal fact without ended_at: %+v, %v", fact, err)
				}
			})
		}
	}
}

func TestProjectorReportedFieldsCorrectionDistinguishesMissingNullAndEmpty(t *testing.T) {
	for _, test := range []struct {
		name         string
		field        string
		wantEmpty    bool
		wantStatus   string
		wantRevision int64
	}{
		{name: "missing", wantStatus: PricingPriced, wantRevision: 1},
		{name: "null", field: `,"reportedFields":null`, wantStatus: PricingPriced, wantRevision: 1},
		{name: "empty", field: `,"reportedFields":[]`, wantEmpty: true, wantStatus: PricingPartial, wantRevision: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-fields", AgentID: uuid.New(), AgentName: "external"})
			if err != nil {
				t.Fatal(err)
			}
			at := time.UnixMilli(1767261600000).UTC()
			if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			initial := `{"model_call_id":"call-fields","provider":"openai","model":"gpt","started_at":1767261600000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
			correction := `{"model_call_id":"call-fields","status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000` + test.field + `}}`
			for seq, meta := range []string{initial, correction} {
				if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: seq + 1, EventType: "usage.recorded", OccurredAt: at.Add(time.Duration(seq) * time.Second), FrameworkMeta: []byte(meta)}); err != nil {
					t.Fatal(err)
				}
			}
			projector := NewProjector(opened)
			projector.Backfill = true
			if err := projector.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}

			fact, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "call-fields")
			if err != nil {
				t.Fatal(err)
			}
			if test.wantEmpty {
				if fact.ReportedFields == nil || len(fact.ReportedFields) != 0 {
					t.Fatalf("explicit empty reportedFields was not preserved: %+v", fact)
				}
			} else if len(fact.ReportedFields) != 4 {
				t.Fatalf("missing/null reportedFields did not inherit the existing fields: %+v", fact)
			}
			if fact.UsageStatus != test.wantStatus || fact.PricingStatus != test.wantStatus || fact.Revision != test.wantRevision {
				t.Fatalf("unexpected revalidation result: %+v", fact)
			}
			if test.wantEmpty && (fact.EstimatedCost != "" || fact.Currency != "" || fact.PriceVersionID != 0) {
				t.Fatalf("empty reportedFields retained cached pricing: %+v", fact)
			}
		})
	}
}

func TestProjectorManagedChildBarePatchesKeepRootAttribution(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rootAgentID := uuid.New()
	if _, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "root-session", AgentID: rootAgentID, AgentName: "root-agent"}); err != nil {
		t.Fatal(err)
	}
	child, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "child-session", AgentID: uuid.New(), AgentName: "child-agent"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(1767261600000).UTC()
	events := []*store.SessionEvent{
		{SessionFK: child.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(`{"managedEventId":"native-start","model_call_id":"child-root-call","root_session_id":"root-session","execution_node_id":"child-session","parent_execution_node_id":"root-session","started_at":1767261600000,"status":"in_progress"}`)},
		{SessionFK: child.ID, Seq: 2, EventType: "model.completed", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(`{"managedEventId":"native-end","model_call_id":"child-root-call","ended_at":1767261601000,"status":"completed","usage":{"inputTokens":10,"outputTokens":5}}`)},
		{SessionFK: child.ID, Seq: 3, EventType: "model.started", OccurredAt: at.Add(2 * time.Second), FrameworkMeta: []byte(`{"managedEventId":"native-late-start","model_call_id":"child-root-call","status":"in_progress"}`)},
	}
	for _, event := range events {
		if err := opened.Events().Append(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "child-root-call")
	if err != nil {
		t.Fatal(err)
	}
	if fact.RootAgentID != rootAgentID.String() || fact.RootAgentName != "root-agent" || fact.RootSessionID != "root-session" {
		t.Fatalf("bare patches replaced root attribution: %+v", fact)
	}
}

func TestProjectorExistingFactWithoutExecutionNodeKeepsCustomNode(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-node", AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(1767261600000).UTC()
	events := []*store.SessionEvent{
		{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(`{"managedEventId":"native-start","model_call_id":"call-custom-node","root_session_id":"session-node","execution_node_id":"custom-node","started_at":1767261600000,"status":"in_progress"}`)},
		{SessionFK: session.ID, Seq: 2, EventType: "model.completed", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(`{"managedEventId":"native-end","model_call_id":"call-custom-node","ended_at":1767261601000,"status":"completed"}`)},
	}
	for _, event := range events {
		if err := opened.Events().Append(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-custom-node")
	if err != nil || fact.ExecutionNodeID != "custom-node" {
		t.Fatalf("bare completion replaced the existing custom execution node: %+v, %v", fact, err)
	}
}

func TestProjectorExistingCompletedFactWithoutEndedAtKeepsExistingTime(t *testing.T) {
	for _, test := range []struct {
		name         string
		endedAtField string
	}{
		{name: "missing"},
		{name: "null", endedAtField: `,"ended_at":null`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-ended", AgentID: uuid.New(), AgentName: "root"})
			if err != nil {
				t.Fatal(err)
			}
			at := time.UnixMilli(1767261600000).UTC()
			events := []*store.SessionEvent{
				{SessionFK: session.ID, Seq: 1, EventType: "model.completed", OccurredAt: at, FrameworkMeta: []byte(`{"managedEventId":"native-end","model_call_id":"call-ended","root_session_id":"session-ended","execution_node_id":"custom-node","started_at":1767261600000,"ended_at":1767261601000,"status":"completed"}`)},
				{SessionFK: session.ID, Seq: 2, EventType: "usage.recorded", OccurredAt: at.Add(2 * time.Hour), FrameworkMeta: []byte(`{"managedEventId":"native-late","model_call_id":"call-ended","status":"completed"` + test.endedAtField + `}`)},
			}
			for _, event := range events {
				if err := opened.Events().Append(ctx, event); err != nil {
					t.Fatal(err)
				}
			}
			projector := NewProjector(opened)
			projector.Backfill = true
			if err := projector.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}

			fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-ended")
			expectedEnd := time.UnixMilli(1767261601000).UTC()
			if err != nil || fact.EndedAt == nil || !fact.EndedAt.Equal(expectedEnd) {
				t.Fatalf("patch without an explicit ended_at replaced the existing completion time: %+v, %v", fact, err)
			}
		})
	}
}

func TestProjectorCompletionWithoutStartedAtInheritsRunningStart(t *testing.T) {
	for _, test := range []struct {
		name           string
		startedAtField string
	}{
		{name: "missing"},
		{name: "null", startedAtField: `,"started_at":null`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-completion-time", AgentID: uuid.New(), AgentName: "root"})
			if err != nil {
				t.Fatal(err)
			}
			at := time.UnixMilli(1767261600000).UTC()
			events := []*store.SessionEvent{
				{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(`{"managedEventId":"native-start","model_call_id":"call-completion-time","root_session_id":"session-completion-time","started_at":1767261600000,"status":"in_progress"}`)},
				{SessionFK: session.ID, Seq: 2, EventType: "model.completed", OccurredAt: at.Add(2 * time.Hour), FrameworkMeta: []byte(`{"managedEventId":"native-end","model_call_id":"call-completion-time","ended_at":1767261601000,"status":"completed"` + test.startedAtField + `}`)},
			}
			for _, event := range events {
				if err := opened.Events().Append(ctx, event); err != nil {
					t.Fatal(err)
				}
			}
			projector := NewProjector(opened)
			projector.Backfill = true
			if err := projector.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}

			fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-completion-time")
			if err != nil || !fact.StartedAt.Equal(at) {
				t.Fatalf("completion without started_at replaced the running start: %+v, %v", fact, err)
			}
		})
	}
}

func TestProjectorLateStartedKeepsOriginalPriceVersion(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-price", AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(1767261600000).UTC()
	low := &store.PriceVersion{Scope: "platform", Provider: "offline", Model: "priced", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}
	if err := opened.Usage().AddPriceVersion(ctx, low); err != nil {
		t.Fatal(err)
	}
	startMeta := `{"managedEventId":"native-start","model_call_id":"call-price","provider":"offline","model":"priced","root_session_id":"session-price","started_at":1767261600000,"status":"in_progress"}`
	completeMeta := `{"managedEventId":"native-end","model_call_id":"call-price","ended_at":1767261601000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(startMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "usage.recorded", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(completeMeta)}); err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	completed, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-price")
	if err != nil || completed.PriceVersionID != low.ID || completed.EstimatedCost != "2" {
		t.Fatalf("unexpected initial priced fact: %+v, %v", completed, err)
	}
	high := &store.PriceVersion{Scope: "platform", Provider: "offline", Model: "priced", Currency: "USD", InputRate: "100", OutputRate: "200", EffectiveFrom: at.Add(-30 * time.Minute)}
	if err := opened.Usage().AddPriceVersion(ctx, high); err != nil {
		t.Fatal(err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 3, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(startMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-price")
	if err != nil {
		t.Fatal(err)
	}
	if fact.PriceVersionID != low.ID || fact.EstimatedCost != "2" {
		t.Fatalf("late start repriced immutable history with price %d: %+v", high.ID, fact)
	}
}

func TestProjectorLateStartedWithoutStartedAtKeepsExistingTime(t *testing.T) {
	for _, test := range []struct {
		name           string
		startedAtField string
	}{
		{name: "missing"},
		{name: "null", startedAtField: `,"started_at":null`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "session-time", AgentID: uuid.New(), AgentName: "root"})
			if err != nil {
				t.Fatal(err)
			}
			at := time.UnixMilli(1767261600000).UTC()
			events := []*store.SessionEvent{
				{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(`{"managedEventId":"native-start","model_call_id":"call-time","root_session_id":"session-time","started_at":1767261600000,"status":"in_progress"}`)},
				{SessionFK: session.ID, Seq: 2, EventType: "model.completed", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(`{"managedEventId":"native-end","model_call_id":"call-time","ended_at":1767261601000,"status":"completed"}`)},
				{SessionFK: session.ID, Seq: 3, EventType: "model.started", OccurredAt: at.Add(2 * time.Hour), FrameworkMeta: []byte(`{"managedEventId":"native-late-start","model_call_id":"call-time","status":"in_progress"` + test.startedAtField + `}`)},
			}
			for _, event := range events {
				if err := opened.Events().Append(ctx, event); err != nil {
					t.Fatal(err)
				}
			}
			projector := NewProjector(opened)
			projector.Backfill = true
			if err := projector.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}

			fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-time")
			if err != nil {
				t.Fatal(err)
			}
			if !fact.StartedAt.Equal(at) {
				t.Fatalf("late start without started_at replaced %s with %s", at, fact.StartedAt)
			}
		})
	}
}

func TestProjectorAttributesManagedChildToRootSession(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	rootAgentID := uuid.New()
	if _, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "root-session", AgentID: rootAgentID, AgentName: "root-agent"}); err != nil {
		t.Fatal(err)
	}
	child, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "child-session", AgentID: uuid.New(), AgentName: "same-name"})
	if err != nil {
		t.Fatal(err)
	}
	secondChild, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "child-session-2", AgentID: uuid.New(), AgentName: "same-name"})
	if err != nil {
		t.Fatal(err)
	}
	missingRootChild, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "orphan-session", AgentID: uuid.New(), AgentName: "same-name"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for seq, item := range []struct {
		session *store.Session
		meta    string
	}{
		{child, `{"managedEventId":"native-child","model_call_id":"child-call","root_session_id":"root-session","execution_node_id":"child-session","parent_execution_node_id":"root-session","model":"offline","started_at":1767261600000,"status":"completed"}`},
		{secondChild, `{"managedEventId":"native-child-2","model_call_id":"child-call-2","root_session_id":"root-session","execution_node_id":"child-session-2","parent_execution_node_id":"root-session","model":"offline","started_at":1767261600000,"status":"completed"}`},
		{missingRootChild, `{"managedEventId":"native-orphan","model_call_id":"orphan-call","root_session_id":"missing-root","execution_node_id":"orphan-session","parent_execution_node_id":"missing-root","model":"offline","started_at":1767261600000,"status":"completed"}`},
	} {
		if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: item.session.ID, Seq: seq + 1, EventType: "model.completed", OccurredAt: at, FrameworkMeta: []byte(item.meta)}); err != nil {
			t.Fatal(err)
		}
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "child-call")
	if err != nil {
		t.Fatal(err)
	}
	if fact.RootAgentID != rootAgentID.String() || fact.RootAgentName != "root-agent" || fact.RootSessionID != "root-session" {
		t.Fatalf("child was not attributed through root_session_id: %+v", fact)
	}
	secondFact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "child-call-2")
	if err != nil || secondFact.RootAgentID != rootAgentID.String() || secondFact.RootAgentName != "root-agent" ||
		secondFact.ExecutionNodeID != "child-session-2" || secondFact.ExecutionNodeID == fact.ExecutionNodeID {
		t.Fatalf("same-name child lost root attribution or execution identity: %+v, %v", secondFact, err)
	}
	agents, err := NewQuery(opened.Usage()).Agents(ctx, store.UsageFactFilter{Tenant: "a", RootAgentID: rootAgentID.String()})
	if err != nil || len(agents) != 1 || agents[0].AgentID != rootAgentID.String() || agents[0].Summary.ModelCalls != 2 {
		t.Fatalf("same-name children produced duplicate global agent entries: %+v, %v", agents, err)
	}
	for _, nodeID := range []string{"child-session", "child-session-2"} {
		nodeFacts, err := opened.Usage().ListUsageFacts(ctx, store.UsageFactFilter{Tenant: "a", ExecutionNodeID: nodeID})
		if err != nil || len(nodeFacts) != 1 {
			t.Fatalf("execution node %s is not independently visible: %+v, %v", nodeID, nodeFacts, err)
		}
	}
	orphan, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "orphan-call")
	if err != nil {
		t.Fatal(err)
	}
	if orphan.RootAgentID != "unattributed" || orphan.RootAgentName != "unattributed" {
		t.Fatalf("missing root must be explicitly unattributed: %+v", orphan)
	}
}

func TestProjectorProcessesFirstEventAfterEmptyInitialization(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "new-session", AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "model.completed", OccurredAt: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), FrameworkMeta: []byte(`{"model_call_id":"first-call","started_at":1767261600000,"status":"completed"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "first-call"); err != nil {
		t.Fatalf("first event after initialization was skipped: %v", err)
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
	event := &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(`{"execution_id":"attempt-1","execution_run_id":"legacy-run","usage":{"inputTokens":10,"outputTokens":5}}`)}
	fact, ok, err := NewProjector(opened).factFromEvent(ctx, event)
	if err != nil || !ok {
		t.Fatalf("attempt was not projected: %v", err)
	}
	if fact.Granularity != store.UsageGranularityAttempt || fact.ExternalFactID != "attempt:attempt-1" ||
		fact.RunID != "legacy-run" || fact.RootSessionID != "external-1" || fact.AgentDefinitionRef != "" {
		t.Fatalf("unexpected legacy attempt fact: %+v", fact)
	}
}

func TestProjectorReplaysLegacyManagedRunIDFromSource(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "legacy-managed-run", AgentID: uuid.New(), AgentName: "managed"})
	if err != nil {
		t.Fatal(err)
	}
	meta := `{"managedEventId":"native-legacy-run","model_call_id":"legacy-managed-call","source":{"execution_run_id":"legacy-managed-run-id"},"status":"completed","usage":{"inputTokens":1,"outputTokens":1}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(meta)}); err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "legacy-managed-call")
	if err != nil || fact.RunID != "legacy-managed-run-id" {
		t.Fatalf("legacy managed source run ID was not replayed: %+v, %v", fact, err)
	}
}

func TestFactFromEventExternalFallsBackToSessionWithoutAttemptID(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "external-session", AgentID: uuid.New(), AgentName: "external"})
	if err != nil {
		t.Fatal(err)
	}
	event := &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(`{"usage":{"inputTokens":10,"outputTokens":5}}`)}

	fact, ok, err := NewProjector(opened).factFromEvent(ctx, event)
	if err != nil || !ok {
		t.Fatalf("external session fallback was not projected: %v", err)
	}
	if fact.Granularity != store.UsageGranularitySession || fact.ExternalFactID != "session:external-session" {
		t.Fatalf("unexpected external session fact: %+v", fact)
	}
}

func TestFactFromEventManagedDoesNotFallBackToSession(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "managed-session", AgentID: uuid.New(), AgentName: "managed"})
	if err != nil {
		t.Fatal(err)
	}
	event := &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(`{"managedEventId":"native-1","usage":{"inputTokens":10,"outputTokens":5}}`)}

	fact, ok, err := NewProjector(opened).factFromEvent(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("managed aggregate must not masquerade as a model call: %+v", fact)
	}
}

func TestProjectorPreservesTokenIntegerPrecision(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want int64
	}{
		{name: "above float64 exact integer range", raw: "9007199254740993", want: 9007199254740993},
		{name: "max int64", raw: "9223372036854775807", want: 9223372036854775807},
		{name: "integer string", raw: `"12"`, want: 12},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "precise", AgentID: uuid.New(), AgentName: "external"})
			if err != nil {
				t.Fatal(err)
			}
			meta := `{"model_call_id":"precise-call","status":"completed","usage":{"inputTokens":` + test.raw + `,"outputTokens":0,"reportedFields":["inputTokens","outputTokens"]}}`
			if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(meta)}); err != nil {
				t.Fatal(err)
			}
			projector := NewProjector(opened)
			projector.Backfill = true
			if err := projector.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			fact, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "precise-call")
			if err != nil {
				t.Fatal(err)
			}
			if fact.InputTokens == nil || *fact.InputTokens != test.want || fact.UsageStatus == PricingUsageInvalid {
				t.Fatalf("token integer %s was not preserved: %+v", test.raw, fact)
			}
		})
	}
}

func TestProjectorMarksInvalidTokensAndContinues(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{name: "invalid string", raw: `"not-a-number"`},
		{name: "fractional number", raw: "1.5"},
		{name: "fractional string", raw: `"1.5"`},
		{name: "int64 overflow", raw: "9223372036854775808"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "invalid", AgentID: uuid.New(), AgentName: "external"})
			if err != nil {
				t.Fatal(err)
			}
			invalidMeta := `{"model_call_id":"invalid-call","status":"completed","usage":{"inputTokens":` + test.raw + `,"outputTokens":0,"reportedFields":["inputTokens","outputTokens"]}}`
			validMeta := `{"model_call_id":"valid-call","status":"completed","usage":{"inputTokens":7,"outputTokens":2,"reportedFields":["inputTokens","outputTokens"]}}`
			for seq, meta := range []string{invalidMeta, validMeta} {
				if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: seq + 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(), FrameworkMeta: []byte(meta)}); err != nil {
					t.Fatal(err)
				}
			}
			projector := NewProjector(opened)
			projector.Backfill = true
			if err := projector.ProcessOnce(ctx); err != nil {
				t.Fatalf("invalid usage blocked the batch: %v", err)
			}
			invalid, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "invalid-call")
			if err != nil {
				t.Fatal(err)
			}
			if invalid.InputTokens != nil || invalid.UsageStatus != PricingUsageInvalid || invalid.PricingStatus != PricingUsageInvalid ||
				invalid.InvalidReason == "" || invalid.EstimatedCost != "" || invalid.Currency != "" {
				t.Fatalf("invalid token was not preserved as a diagnostic fact: %+v", invalid)
			}
			valid, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "valid-call")
			if err != nil || valid.InputTokens == nil || *valid.InputTokens != 7 || valid.UsageStatus == PricingUsageInvalid {
				t.Fatalf("event after invalid usage was not processed: %+v, %v", valid, err)
			}
		})
	}
}

func TestProjectorInvalidTokenThenBareLateStartStaysInvalid(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "invalid-late", AgentID: uuid.New(), AgentName: "external"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	invalidMeta := `{"model_call_id":"invalid-late-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reasoningTokens":"not-a-number","reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: at, FrameworkMeta: []byte(invalidMeta)}); err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "invalid-late-call")
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "100", OutputRate: "200", EffectiveFrom: at.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	lateStart := `{"model_call_id":"invalid-late-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"in_progress"}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "model.started", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(lateStart)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := NewLedger(opened.Usage()).RepriceUnpriced(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	after, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "invalid-late-call")
	if err != nil {
		t.Fatal(err)
	}
	assertInvalidUsageUnchanged(t, before, after)
}

func TestProjectorCumulativeRegressionThenBareLateStartStaysInvalid(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "regression-late", AgentID: uuid.New(), AgentName: "external"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	validMeta := `{"model_call_id":"regression-late-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	regressedMeta := `{"model_call_id":"regression-late-call","status":"completed","usage":{"inputTokens":900000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	for seq, meta := range []string{validMeta, regressedMeta} {
		if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: seq + 1, EventType: "usage.recorded", OccurredAt: at.Add(time.Duration(seq) * time.Second), FrameworkMeta: []byte(meta)}); err != nil {
			t.Fatal(err)
		}
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "regression-late-call")
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "100", OutputRate: "200", EffectiveFrom: at.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	lateStart := `{"model_call_id":"regression-late-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"in_progress"}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 3, EventType: "model.started", OccurredAt: at.Add(2 * time.Second), FrameworkMeta: []byte(lateStart)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := NewLedger(opened.Usage()).RepriceUnpriced(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	after, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "regression-late-call")
	if err != nil {
		t.Fatal(err)
	}
	assertInvalidUsageUnchanged(t, before, after)
}

func TestProjectorValidUsageCorrectionRecoversPricingWithoutPseudoRevision(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "invalid-correction", AgentID: uuid.New(), AgentName: "external"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	price := &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}
	if err := opened.Usage().AddPriceVersion(ctx, price); err != nil {
		t.Fatal(err)
	}
	invalidMeta := `{"model_call_id":"invalid-correction-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reasoningTokens":"not-a-number","reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: at, FrameworkMeta: []byte(invalidMeta)}); err != nil {
		t.Fatal(err)
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	correctionMeta := `{"model_call_id":"invalid-correction-call","status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reasoningTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "usage.recorded", OccurredAt: at.Add(time.Second), FrameworkMeta: []byte(correctionMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	corrected, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "invalid-correction-call")
	if err != nil || corrected.Revision != 2 || corrected.UsageStatus != PricingPriced || corrected.PricingStatus != PricingPriced ||
		corrected.InvalidReason != "" || corrected.EstimatedCost != "2" || corrected.Currency != "USD" ||
		corrected.PriceVersionID != price.ID || corrected.PriceMatchMethod != "provider_model" {
		t.Fatalf("valid usage correction did not recover pricing: %+v, %v", corrected, err)
	}
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 3, EventType: "usage.recorded", OccurredAt: at.Add(2 * time.Second), FrameworkMeta: []byte(correctionMeta)}); err != nil {
		t.Fatal(err)
	}
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	unchanged, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "invalid-correction-call")
	if err != nil || unchanged.Revision != corrected.Revision {
		t.Fatalf("repeated usage correction produced a pseudo revision: %+v, %v", unchanged, err)
	}
}

func assertInvalidUsageUnchanged(t *testing.T, before, after *store.UsageFact) {
	t.Helper()
	if before.UsageStatus != PricingUsageInvalid || before.PricingStatus != PricingUsageInvalid || before.InvalidReason == "" {
		t.Fatalf("test setup did not produce invalid usage: %+v", before)
	}
	if after.UsageStatus != PricingUsageInvalid || after.PricingStatus != PricingUsageInvalid ||
		after.InvalidReason != before.InvalidReason || after.EstimatedCost != "" || after.Currency != "" ||
		after.PriceVersionID != before.PriceVersionID || after.PriceMatchMethod != before.PriceMatchMethod ||
		after.Revision != before.Revision {
		t.Fatalf("bare late start or reprice changed invalid usage: before=%+v after=%+v", before, after)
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
