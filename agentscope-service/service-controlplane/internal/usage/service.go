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
	"fmt"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

// ErrPriceReprice marks a price that was persisted but whose follow-up
// repricing of unpriced facts failed. The price is intentionally kept so an
// administrator can retry with RepriceUnpriced without creating a second price.
var ErrPriceReprice = errors.New("reprice unpriced usage facts failed")

// Service is the usage application service. HTTP handlers only parse, call, and
// map; query aggregation and price/reprice orchestration live here.
type Service struct {
	*Query
	repo   store.UsageRepository
	ledger *Ledger
}

func NewService(repo store.UsageRepository) *Service {
	return &Service{
		Query:  NewQuery(repo),
		repo:   repo,
		ledger: NewLedger(repo),
	}
}

func (s *Service) ListPriceVersions(ctx context.Context, tenant string) ([]*store.PriceVersion, error) {
	return s.repo.ListPriceVersions(ctx, tenant)
}

// CreatePrice validates and stores a price version, then reprices previously
// unpriced facts so the new price takes effect. A repricing failure keeps the
// stored price and returns an error wrapping ErrPriceReprice for a retryable 5xx
// response.
func (s *Service) CreatePrice(ctx context.Context, price store.PriceVersion, repriceTenant string) (store.PriceVersion, error) {
	if err := s.ledger.AddPriceVersion(ctx, price); err != nil {
		return store.PriceVersion{}, err
	}
	if err := s.ledger.RepriceUnpriced(ctx, repriceTenant); err != nil {
		return price, fmt.Errorf("%w: %v", ErrPriceReprice, err)
	}
	return price, nil
}

// RepriceUnpriced retries repricing without creating a new price version.
func (s *Service) RepriceUnpriced(ctx context.Context, tenant string) error {
	return s.ledger.RepriceUnpriced(ctx, tenant)
}
