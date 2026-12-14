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

package memory

import (
	"context"
	"testing"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

func TestUsageRepositoryRevisionsAndPriceResolution(t *testing.T) {
	ctx := context.Background()
	opened, err := Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := opened.Usage()
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	fact := &store.UsageFact{Tenant: "a", Namespace: "default", Source: "managed", ExternalFactID: "call-1", Granularity: store.UsageGranularityModelCall, StartedAt: at, Revision: 1}
	if err := repo.RecordUsageFact(ctx, fact); err != nil {
		t.Fatal(err)
	}
	if fact.ID == 0 {
		t.Fatal("fact ID was not assigned")
	}
	if err := repo.RecordUsageFact(ctx, fact); err != nil {
		t.Fatal(err)
	}
	current, err := repo.UsageFactByKey(ctx, "a", "managed", "call-1")
	if err != nil || current.Revision != 1 {
		t.Fatalf("duplicate changed fact: %+v, %v", current, err)
	}
	updated := *current
	updated.Revision = 2
	updated.UsageStatus = "usage_unavailable"
	if err := repo.RecordUsageFact(ctx, &updated); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordUsageFact(ctx, current); err != nil {
		t.Fatal(err)
	}
	current, _ = repo.UsageFactByKey(ctx, "a", "managed", "call-1")
	if current.Revision != 2 {
		t.Fatalf("old revision overwrote current: %+v", current)
	}
	revisions, err := repo.ListUsageFactRevisions(ctx, current.ID)
	if err != nil || len(revisions) != 2 {
		t.Fatalf("unexpected revisions: %d, %v", len(revisions), err)
	}

	prices := []*store.PriceVersion{
		{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "3", OutputRate: "4", EffectiveFrom: at.Add(-time.Hour)},
		{Scope: "tenant", Tenant: "a", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "2", OutputRate: "4", EffectiveFrom: at.Add(-time.Hour)},
		{Scope: "tenant", Tenant: "a", ModelConfigRef: "default/exact", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "4", EffectiveFrom: at.Add(-time.Hour)},
	}
	for _, price := range prices {
		if err := repo.AddPriceVersion(ctx, price); err != nil {
			t.Fatal(err)
		}
	}
	matched, method, err := repo.ResolvePriceVersion(ctx, "a", "default/exact", "openai", "gpt", at)
	if err != nil || matched.InputRate != "1" || method != "model_config" {
		t.Fatalf("unexpected exact match: %+v, %s, %v", matched, method, err)
	}
	matched, method, err = repo.ResolvePriceVersion(ctx, "a", "", "openai", "gpt", at)
	if err != nil || matched.InputRate != "2" || method != "provider_model" {
		t.Fatalf("unexpected fallback match: %+v, %s, %v", matched, method, err)
	}
	if _, _, err = repo.ResolvePriceVersion(ctx, "a", "", "openai", "gpt", at.Add(-2*time.Hour)); err != store.ErrNotFound {
		t.Fatalf("future price was used: %v", err)
	}
}
