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
	"errors"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type Ledger struct{ repo store.UsageRepository }

func NewLedger(repo store.UsageRepository) *Ledger { return &Ledger{repo: repo} }

func (l *Ledger) Record(ctx context.Context, fact store.UsageFact) error {
	return l.record(ctx, fact, false)
}

func (l *Ledger) record(ctx context.Context, fact store.UsageFact, reprice bool) error {
	current, err := l.repo.UsageFactByKey(ctx, fact.Tenant, fact.Source, fact.ExternalFactID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if current != nil {
		if !reprice && fact.SourceEventID != "" && current.SourceEventID == fact.SourceEventID {
			return nil
		}
		fact.Revision = current.Revision + 1
	} else if fact.Revision < 1 {
		fact.Revision = 1
	}
	if fact.Granularity == "" {
		fact.Granularity = store.UsageGranularityModelCall
	}

	price, match, resolveErr := l.repo.ResolvePriceVersion(ctx, fact.Tenant, fact.ModelConfigRef, fact.Provider, fact.Model, fact.StartedAt)
	if resolveErr != nil && !errors.Is(resolveErr, store.ErrNotFound) {
		return resolveErr
	}
	if resolveErr != nil {
		price = &store.PriceVersion{InputRate: "0", OutputRate: "0"}
	}
	result, calcErr := Calculate(fact, *price)
	if calcErr != nil && !errors.Is(calcErr, ErrInvalidUsage) {
		return calcErr
	}
	fact.UsageStatus = result.Status
	fact.InvalidReason = result.InvalidReason
	fact.PriceVersionID, fact.PriceMatchMethod = 0, ""
	fact.EstimatedCost, fact.Currency = "", ""
	if resolveErr != nil && result.Status == PricingPriced {
		fact.PricingStatus = PricingUnpriced
	} else {
		fact.PricingStatus = result.Status
		if result.Status == PricingPriced {
			fact.PriceVersionID = price.ID
			fact.PriceMatchMethod = match
			fact.EstimatedCost = result.EstimatedCost
			fact.Currency = result.Currency
		}
	}
	return l.repo.RecordUsageFact(ctx, &fact)
}

func (l *Ledger) AddPriceVersion(ctx context.Context, price store.PriceVersion) error {
	if len(price.Currency) != 3 {
		return errors.New("currency must be a three-letter code")
	}
	for _, char := range price.Currency {
		if char < 'A' || char > 'Z' {
			return errors.New("currency must be an uppercase three-letter code")
		}
	}
	if price.CreatedBy == "" {
		price.CreatedBy = "system"
	}
	for _, rate := range []string{price.InputRate, price.OutputRate, price.CachedInputRate, price.CacheCreationRate} {
		if rate == "" {
			continue
		}
		if _, err := nonnegativeRate(rate); err != nil {
			return err
		}
	}
	return l.repo.AddPriceVersion(ctx, &price)
}

func (l *Ledger) RepriceUnpriced(ctx context.Context, tenant string) error {
	filter := store.UsageFactFilter{Tenant: tenant, PricingStatus: PricingUnpriced, Limit: 1000}
	for {
		facts, err := l.repo.ListUsageFacts(ctx, filter)
		if err != nil {
			return err
		}
		if len(facts) == 0 {
			return nil
		}
		for _, fact := range facts {
			if err := l.record(ctx, *fact, true); err != nil {
				return err
			}
			filter.AfterID = fact.ID
		}
	}
}
