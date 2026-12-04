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
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
)

type managedPricingFixtureEvent struct {
	ID        string         `json:"id"`
	Scenario  string         `json:"scenario"`
	Type      string         `json:"type"`
	CreatedAt int64          `json:"createdAt"`
	Payload   map[string]any `json:"payload"`
}

func TestManagedProductionFixtureProjectsProviderFallbackCost(t *testing.T) {
	raw, err := os.ReadFile("testdata/managed_model_pricing_events.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture []managedPricingFixtureEvent
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture) != 4 {
		t.Fatalf("expected start/end events for both production chains, got %d", len(fixture))
	}

	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	scenarios := []struct {
		name     string
		provider string
	}{
		{name: "default_bean", provider: "dashscope"},
		{name: "managed_spi", provider: "fixture-spi"},
	}
	sessions := make(map[string]*store.Session, len(scenarios))
	for _, scenario := range scenarios {
		session, err := opened.Sessions().Upsert(ctx, &store.Session{
			Tenant: "a", Namespace: "default", SessionID: scenario.name,
			AgentID: uuid.New(), AgentName: "managed-root",
		})
		if err != nil {
			t.Fatal(err)
		}
		sessions[scenario.name] = session
		if err := opened.Usage().AddPriceVersion(ctx, &store.PriceVersion{
			Scope: "platform", Provider: scenario.provider, Model: "qwen-max", Currency: "USD",
			InputRate: "1", OutputRate: "2", EffectiveFrom: time.UnixMilli(0).UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	sequences := make(map[string]int, len(scenarios))
	for _, fixtureEvent := range fixture {
		session := sessions[fixtureEvent.Scenario]
		if session == nil {
			t.Fatalf("fixture contains unknown scenario %q", fixtureEvent.Scenario)
		}
		sequences[fixtureEvent.Scenario]++
		metadata := make(map[string]any, len(fixtureEvent.Payload)+1)
		for key, value := range fixtureEvent.Payload {
			metadata[key] = value
		}
		metadata["managedEventId"] = fixtureEvent.ID
		frameworkMeta, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		if err := opened.Events().Append(ctx, &store.SessionEvent{
			SessionFK: session.ID, Seq: sequences[fixtureEvent.Scenario], EventType: fixtureEvent.Type,
			OccurredAt: time.UnixMilli(fixtureEvent.CreatedAt).UTC(), FrameworkMeta: frameworkMeta,
		}); err != nil {
			t.Fatal(err)
		}
	}

	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range scenarios {
		fact, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", scenario.name+"-call")
		if err != nil {
			t.Fatal(err)
		}
		if fact.Source != "managed" || fact.Provider != scenario.provider || fact.Model != "qwen-max" ||
			fact.ModelConfigRef != "" || fact.InputTokens == nil || *fact.InputTokens != 1_000_000 ||
			fact.OutputTokens == nil || *fact.OutputTokens != 500_000 || fact.CachedTokens == nil ||
			*fact.CachedTokens != 0 || fact.CacheCreationTokens == nil || *fact.CacheCreationTokens != 0 ||
			fact.PricingStatus != PricingPriced || fact.PriceMatchMethod != "provider_model" ||
			fact.PriceVersionID == 0 || fact.EstimatedCost != "2" || fact.Currency != "USD" ||
			fact.CallStatus != "completed" || fact.EndedAt == nil || fact.Revision != 2 {
			t.Fatalf("production fixture did not project the expected priced fact for %s: %+v", scenario.name, fact)
		}
	}
}
