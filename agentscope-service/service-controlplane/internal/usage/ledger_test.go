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

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
)

func TestLedgerAndQuery(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ledger := NewLedger(opened.Usage())
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	fact := completeFact()
	fact.Tenant, fact.Namespace, fact.Source, fact.ExternalFactID = "a", "default", "managed", "call-1"
	fact.Granularity = store.UsageGranularityModelCall
	fact.Provider, fact.Model = "openai", "gpt"
	fact.RootAgentID, fact.RootAgentName = "agent-1", "Root"
	fact.ExecutionNodeID = "node-1"
	fact.StartedAt, fact.EndedAt, fact.SourceEventID = at, &at, "event-1"
	if err := ledger.Record(ctx, fact); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record(ctx, fact); err != nil {
		t.Fatal(err)
	}
	current, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-1")
	if err != nil || current.Revision != 1 || current.PricingStatus != PricingPriced || current.EstimatedCost != "2" {
		t.Fatalf("unexpected priced fact: %+v, %v", current, err)
	}

	second := fact
	second.ExternalFactID, second.SourceEventID, second.Revision = "call-2", "event-2", 0
	second.Model = "other"
	if err := ledger.Record(ctx, second); err != nil {
		t.Fatal(err)
	}
	secondPtr, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-2")
	if err != nil || secondPtr.PricingStatus != PricingUnpriced {
		t.Fatalf("unexpected unpriced fact: %+v, %v", secondPtr, err)
	}
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "tenant", Tenant: "a", Provider: "openai", Model: "other", Currency: "USD", InputRate: "0", OutputRate: "0", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.RepriceUnpriced(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	secondPtr, _ = opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-2")
	if secondPtr.PricingStatus != PricingPriced || secondPtr.Revision != 2 || secondPtr.EstimatedCost != "0" {
		t.Fatalf("unexpected repriced fact: %+v", secondPtr)
	}
	current, _ = opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-1")
	if current.EstimatedCost != "2" || current.Revision != 1 {
		t.Fatalf("unrelated history changed: %+v", current)
	}

	summary, err := NewQuery(opened.Usage()).Summary(ctx, store.UsageFactFilter{Tenant: "a", Start: &at})
	if err != nil {
		t.Fatal(err)
	}
	if summary.PricedCalls != 2 || summary.CostCoverage != 1 || summary.Costs["USD"] != "2" || summary.TotalTokens != 3_000_000 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}
