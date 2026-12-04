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
	"math"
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

func TestCalculateRejectsKnownInvalidSubsetsBeforePartial(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*store.UsageFact)
	}{
		{
			name: "cached exceeds input when output is missing",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.OutputTokens = nil
				fact.CachedTokens = token(11)
				fact.ReportedFields = []string{"inputTokens", "cachedTokens", "cacheCreationTokens"}
			},
		},
		{
			name: "cached exceeds input when cache creation is unreported",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.CachedTokens = token(11)
				fact.ReportedFields = []string{"inputTokens", "outputTokens", "cachedTokens"}
			},
		},
		{
			name: "cached exceeds input when cache creation is missing",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.CachedTokens = token(11)
				fact.CacheCreationTokens = nil
				fact.ReportedFields = []string{"inputTokens", "outputTokens", "cachedTokens"}
			},
		},
		{
			name: "cache creation exceeds input when output is missing",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.OutputTokens = nil
				fact.CacheCreationTokens = token(11)
				fact.ReportedFields = []string{"inputTokens", "cachedTokens", "cacheCreationTokens"}
			},
		},
		{
			name: "cache creation exceeds input when unreported",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.CacheCreationTokens = token(11)
				fact.ReportedFields = []string{"inputTokens", "outputTokens", "cachedTokens"}
			},
		},
		{
			name: "combined cache tokens exceed input when output is missing",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.OutputTokens = nil
				fact.CachedTokens = token(6)
				fact.CacheCreationTokens = token(5)
				fact.ReportedFields = []string{"inputTokens", "cachedTokens", "cacheCreationTokens"}
			},
		},
		{
			name: "reasoning exceeds output when cache creation is missing",
			mutate: func(fact *store.UsageFact) {
				fact.OutputTokens = token(10)
				fact.ReasoningTokens = token(11)
				fact.CacheCreationTokens = nil
				fact.ReportedFields = []string{"inputTokens", "outputTokens", "cachedTokens"}
			},
		},
		{
			name: "tool use exceeds input when cache creation is missing",
			mutate: func(fact *store.UsageFact) {
				fact.InputTokens = token(10)
				fact.ToolUsePromptTokens = token(11)
				fact.CacheCreationTokens = nil
				fact.ReportedFields = []string{"inputTokens", "outputTokens", "cachedTokens"}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fact := completeFact()
			test.mutate(&fact)
			result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
			if err == nil || result.Status != PricingUsageInvalid {
				t.Fatalf("unexpected result: %+v, err=%v", result, err)
			}
		})
	}
}

func TestCalculateDoesNotTreatUnknownInputAsZero(t *testing.T) {
	fact := completeFact()
	fact.InputTokens = nil
	fact.CachedTokens = token(1)
	fact.ReportedFields = []string{"outputTokens", "cachedTokens", "cacheCreationTokens"}
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != PricingPartial {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestCalculateRejectsOverflowingCacheTokenSubsets(t *testing.T) {
	fact := completeFact()
	fact.InputTokens = token(math.MaxInt64)
	fact.CachedTokens = token(math.MaxInt64)
	fact.CacheCreationTokens = token(1)
	result, err := Calculate(fact, store.PriceVersion{InputRate: "0", OutputRate: "0", Currency: "USD"})
	if err == nil || result.Status != PricingUsageInvalid || result.EstimatedCost != "" || result.Currency != "" || result.InvalidReason != "cached token subsets exceed input tokens" {
		t.Fatalf("unexpected result: %+v, err=%v", result, err)
	}
}

func TestCalculateAllowsCacheTokenSubsetsEqualToInput(t *testing.T) {
	fact := completeFact()
	fact.InputTokens = token(math.MaxInt64)
	fact.OutputTokens = token(0)
	fact.CachedTokens = token(math.MaxInt64 - 1)
	fact.CacheCreationTokens = token(1)
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != PricingPriced || result.EstimatedCost != "9223372036854.775807" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestValidateTokenValuesUsesStableFieldOrder(t *testing.T) {
	fact := completeFact()
	fact.InputTokens = token(-1)
	fact.OutputTokens = token(-2)
	fact.CachedTokens = token(-3)
	fact.CacheCreationTokens = token(-4)
	fact.ReasoningTokens = token(-5)
	fact.ToolUsePromptTokens = token(-6)
	for i := 0; i < 100; i++ {
		if reason := validateTokenValues(fact); reason != "inputTokens is negative" {
			t.Fatalf("iteration %d returned unstable diagnosis %q", i, reason)
		}
	}
}

func TestCalculateRejectsNegativeTokens(t *testing.T) {
	fact := completeFact()
	fact.InputTokens = token(-1)
	result, err := Calculate(fact, store.PriceVersion{InputRate: "1", OutputRate: "2", Currency: "USD"})
	if err == nil || result.Status != PricingUsageInvalid || result.InvalidReason != "inputTokens is negative" {
		t.Fatalf("unexpected result: %+v, err=%v", result, err)
	}
}
