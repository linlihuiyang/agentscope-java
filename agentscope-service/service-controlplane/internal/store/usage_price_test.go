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
	"reflect"
	"testing"
	"time"
)

func TestPriceMatchCandidatesPreserveHistoricalPriority(t *testing.T) {
	key := PriceMatchKey{Tenant: "tenant", ModelConfigRef: "config", Provider: "openai", Model: "gpt", At: time.Now()}
	candidates := PriceMatchCandidates(key)
	got := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		got = append(got, candidate.Scope+":"+candidate.Method+":"+candidate.ModelConfigRef)
	}
	want := []string{
		"tenant:model_config:config",
		"platform:model_config:config",
		"tenant:provider_model:",
		"platform:provider_model:",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("priority = %v, want %v", got, want)
	}
	key.ModelConfigRef = ""
	got = got[:0]
	for _, candidate := range PriceMatchCandidates(key) {
		got = append(got, candidate.Scope+":"+candidate.Method)
	}
	if !reflect.DeepEqual(got, []string{"tenant:provider_model", "platform:provider_model"}) {
		t.Fatalf("fallback priority = %v", got)
	}
}

func TestValidatePriceVersion(t *testing.T) {
	valid := PriceVersion{Scope: "tenant", Tenant: "a", ModelConfigRef: "config", Currency: "USD", InputRate: "0", OutputRate: "2.5", EffectiveFrom: time.Now()}
	if err := ValidatePriceVersion(&valid); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*PriceVersion){
		func(price *PriceVersion) { price.Scope = "other" },
		func(price *PriceVersion) { price.Tenant = "" },
		func(price *PriceVersion) { price.Currency = "" },
		func(price *PriceVersion) { price.InputRate = "-1" },
		func(price *PriceVersion) { price.OutputRate = "invalid" },
		func(price *PriceVersion) { price.CachedInputRate = "-0.1" },
		func(price *PriceVersion) { price.CacheCreationRate = "invalid" },
		func(price *PriceVersion) { price.ModelConfigRef = "" },
	} {
		price := valid
		mutate(&price)
		if err := ValidatePriceVersion(&price); err == nil {
			t.Fatalf("invalid price was accepted: %+v", price)
		}
	}
}
