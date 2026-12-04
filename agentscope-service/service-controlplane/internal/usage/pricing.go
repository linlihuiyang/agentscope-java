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
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

const (
	PricingPriced           = "priced"
	PricingPartial          = "partial"
	PricingUnpriced         = "unpriced"
	PricingUsageUnavailable = "usage_unavailable"
	PricingUsageInvalid     = "usage_invalid"
)

var ErrInvalidUsage = errors.New("invalid token usage")

type CostResult struct {
	Status        string
	EstimatedCost string
	Currency      string
	InvalidReason string
}

func Calculate(fact store.UsageFact, price store.PriceVersion) (CostResult, error) {
	inputRate, err := nonnegativeRate(price.InputRate)
	if err != nil {
		return CostResult{}, fmt.Errorf("input rate: %w", err)
	}
	outputRate, err := nonnegativeRate(price.OutputRate)
	if err != nil {
		return CostResult{}, fmt.Errorf("output rate: %w", err)
	}
	cachedRate := inputRate
	if price.CachedInputRate != "" {
		cachedRate, err = nonnegativeRate(price.CachedInputRate)
		if err != nil {
			return CostResult{}, fmt.Errorf("cached input rate: %w", err)
		}
	}
	cacheCreationRate := inputRate
	if price.CacheCreationRate != "" {
		cacheCreationRate, err = nonnegativeRate(price.CacheCreationRate)
		if err != nil {
			return CostResult{}, fmt.Errorf("cache creation rate: %w", err)
		}
	}

	if fact.InvalidReason != "" {
		return CostResult{Status: PricingUsageInvalid, InvalidReason: fact.InvalidReason}, ErrInvalidUsage
	}
	if reason := validateTokenValues(fact); reason != "" {
		return CostResult{Status: PricingUsageInvalid, InvalidReason: reason}, ErrInvalidUsage
	}
	if fact.InputTokens == nil && fact.OutputTokens == nil {
		return CostResult{Status: PricingUsageUnavailable, InvalidReason: "input and output tokens were not reported"}, nil
	}
	if fact.InputTokens == nil || fact.OutputTokens == nil {
		return CostResult{Status: PricingPartial, InvalidReason: "input or output tokens were not reported"}, nil
	}
	for _, field := range []string{"cachedTokens", "cacheCreationTokens"} {
		value, reported, err := optionalToken(fact, field)
		if err != nil {
			return CostResult{Status: PricingUsageInvalid, InvalidReason: err.Error()}, ErrInvalidUsage
		}
		if !reported {
			return CostResult{Status: PricingPartial, InvalidReason: field + " was not reported"}, nil
		}
		if field == "cachedTokens" {
			fact.CachedTokens = value
		} else {
			fact.CacheCreationTokens = value
		}
	}
	uncached := *fact.InputTokens - *fact.CachedTokens - *fact.CacheCreationTokens
	total := new(big.Rat)
	for _, part := range []struct {
		tokens int64
		rate   *big.Rat
	}{
		{uncached, inputRate},
		{*fact.CachedTokens, cachedRate},
		{*fact.CacheCreationTokens, cacheCreationRate},
		{*fact.OutputTokens, outputRate},
	} {
		term := new(big.Rat).Mul(big.NewRat(part.tokens, 1_000_000), part.rate)
		total.Add(total, term)
	}
	return CostResult{Status: PricingPriced, EstimatedCost: decimal(total), Currency: price.Currency}, nil
}

func validateTokenValues(fact store.UsageFact) string {
	for _, field := range []struct {
		name  string
		value *int64
	}{
		{"inputTokens", fact.InputTokens},
		{"outputTokens", fact.OutputTokens},
		{"cachedTokens", fact.CachedTokens},
		{"cacheCreationTokens", fact.CacheCreationTokens},
		{"reasoningTokens", fact.ReasoningTokens},
		{"toolUsePromptTokens", fact.ToolUsePromptTokens},
	} {
		if field.value != nil && *field.value < 0 {
			return field.name + " is negative"
		}
	}
	if fact.CachedTokens != nil && fact.InputTokens != nil && *fact.CachedTokens > *fact.InputTokens {
		return "cached tokens exceed input tokens"
	}
	if fact.CacheCreationTokens != nil && fact.InputTokens != nil && *fact.CacheCreationTokens > *fact.InputTokens {
		return "cache creation tokens exceed input tokens"
	}
	if fact.CachedTokens != nil && fact.CacheCreationTokens != nil && fact.InputTokens != nil && *fact.CachedTokens > *fact.InputTokens-*fact.CacheCreationTokens {
		return "cached token subsets exceed input tokens"
	}
	if fact.ReasoningTokens != nil && fact.OutputTokens != nil && *fact.ReasoningTokens > *fact.OutputTokens {
		return "reasoning tokens exceed output tokens"
	}
	if fact.ToolUsePromptTokens != nil && fact.InputTokens != nil && *fact.ToolUsePromptTokens > *fact.InputTokens {
		return "tool-use prompt tokens exceed input tokens"
	}
	return ""
}

func optionalToken(fact store.UsageFact, field string) (*int64, bool, error) {
	var value *int64
	switch field {
	case "cachedTokens":
		value = fact.CachedTokens
	case "cacheCreationTokens":
		value = fact.CacheCreationTokens
	default:
		return nil, false, fmt.Errorf("unsupported token field %q", field)
	}
	if fact.ReportedFields == nil {
		if value == nil {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("legacy %s reporting metadata is unavailable", field)
	}
	for _, name := range fact.ReportedFields {
		if name == field {
			if value == nil {
				return nil, false, fmt.Errorf("%s is marked reported but has no value", field)
			}
			return value, true, nil
		}
	}
	return nil, false, nil
}

func nonnegativeRate(raw string) (*big.Rat, error) {
	rate, ok := new(big.Rat).SetString(raw)
	if !ok || rate.Sign() < 0 {
		return nil, fmt.Errorf("must be a non-negative decimal, got %q", raw)
	}
	return rate, nil
}

func decimal(value *big.Rat) string {
	text := value.FloatString(12)
	text = strings.TrimRight(text, "0")
	text = strings.TrimRight(text, ".")
	if text == "" || text == "-0" {
		return "0"
	}
	return text
}
