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

package store

import (
	"fmt"
	"math/big"
	"strings"
	"time"
)

type PriceMatchKey struct {
	Tenant         string
	ModelConfigRef string
	Provider       string
	Model          string
	At             time.Time
}

type PriceMatchCandidate struct {
	Scope          string
	ModelConfigRef string
	Provider       string
	Model          string
	Method         string
}

func PriceMatchCandidates(key PriceMatchKey) []PriceMatchCandidate {
	candidates := make([]PriceMatchCandidate, 0, 4)
	if key.ModelConfigRef != "" {
		candidates = append(candidates,
			PriceMatchCandidate{Scope: "tenant", ModelConfigRef: key.ModelConfigRef, Method: "model_config"},
			PriceMatchCandidate{Scope: "platform", ModelConfigRef: key.ModelConfigRef, Method: "model_config"},
		)
	}
	return append(candidates,
		PriceMatchCandidate{Scope: "tenant", Provider: key.Provider, Model: key.Model, Method: "provider_model"},
		PriceMatchCandidate{Scope: "platform", Provider: key.Provider, Model: key.Model, Method: "provider_model"},
	)
}

func ValidatePriceVersion(price *PriceVersion) error {
	if price == nil {
		return fmt.Errorf("invalid model price: missing value")
	}
	if price.Scope != "platform" && price.Scope != "tenant" || price.Scope == "tenant" && price.Tenant == "" {
		return fmt.Errorf("invalid model price scope or tenant")
	}
	if price.Currency == "" || price.ModelConfigRef == "" && (price.Provider == "" || price.Model == "") {
		return fmt.Errorf("invalid model price identity")
	}
	for _, rate := range []struct {
		name  string
		value string
	}{
		{name: "inputRate", value: price.InputRate},
		{name: "outputRate", value: price.OutputRate},
		{name: "cachedInputRate", value: price.CachedInputRate},
		{name: "cacheCreationRate", value: price.CacheCreationRate},
	} {
		if rate.value == "" && rate.name != "inputRate" && rate.name != "outputRate" {
			continue
		}
		parsed, ok := new(big.Rat).SetString(rate.value)
		if !ok || parsed.Sign() < 0 || strings.Contains(rate.value, "/") {
			return fmt.Errorf("%s must be a non-negative decimal", rate.name)
		}
	}
	return nil
}

func SelectPriceVersion(key PriceMatchKey, prices []*PriceVersion) (*PriceVersion, string, error) {
	for _, candidate := range PriceMatchCandidates(key) {
		var matched *PriceVersion
		for _, price := range prices {
			if price.Scope != candidate.Scope || candidate.Scope == "tenant" && price.Tenant != key.Tenant ||
				candidate.Scope == "platform" && price.Tenant != "" || price.EffectiveFrom.After(key.At) {
				continue
			}
			if candidate.ModelConfigRef != "" {
				if price.ModelConfigRef != candidate.ModelConfigRef {
					continue
				}
			} else if price.ModelConfigRef != "" || price.Provider != candidate.Provider || price.Model != candidate.Model {
				continue
			}
			if matched == nil || price.EffectiveFrom.After(matched.EffectiveFrom) ||
				price.EffectiveFrom.Equal(matched.EffectiveFrom) && price.ID > matched.ID {
				matched = price
			}
		}
		if matched != nil {
			copy := *matched
			return &copy, candidate.Method, nil
		}
	}
	return nil, "", ErrNotFound
}
