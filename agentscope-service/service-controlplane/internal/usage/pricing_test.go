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
	"testing"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

func token(v int64) *int64 { return &v }

func completeFact() store.UsageFact {
	return store.UsageFact{
		InputTokens: token(1_000_000), OutputTokens: token(500_000),
		CachedTokens: token(0), CacheCreationTokens: token(0),
		ReportedFields: []string{"inputTokens", "outputTokens", "cachedTokens", "cacheCreationTokens"},
	}
}

func TestCalculateBaseCost(t *testing.T) {
	fact := completeFact()
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != PricingPriced || result.EstimatedCost != "2" || result.Currency != "USD" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestCalculateUsesInputRateForUnconfiguredCacheRates(t *testing.T) {
	fact := completeFact()
	fact.InputTokens = token(100)
	fact.OutputTokens = token(50)
	fact.CachedTokens = token(20)
	fact.CacheCreationTokens = token(10)
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != PricingPriced || result.EstimatedCost != "0.0002" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestCalculateZeroPriceIsPriced(t *testing.T) {
	result, err := Calculate(completeFact(), store.PriceVersion{InputRate: "0", OutputRate: "0", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != PricingPriced || result.EstimatedCost != "0" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestCalculateRejectsUnknownCacheFields(t *testing.T) {
	fact := completeFact()
	fact.ReportedFields = []string{"inputTokens", "outputTokens"}
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != PricingPartial || result.EstimatedCost != "" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestCalculateRejectsInvalidTokenBreakdown(t *testing.T) {
	fact := completeFact()
	fact.CachedTokens = token(2_000_000)
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err == nil || result.Status != PricingUsageInvalid {
		t.Fatalf("unexpected result: %+v, err=%v", result, err)
	}
}
