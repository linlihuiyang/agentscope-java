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
	"math/big"
	"sort"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type Query struct{ repo store.UsageRepository }

func NewQuery(repo store.UsageRepository) *Query { return &Query{repo: repo} }

type Summary struct {
	AsOf                  time.Time         `json:"asOf"`
	InputTokens           int64             `json:"inputTokens"`
	OutputTokens          int64             `json:"outputTokens"`
	TotalTokens           int64             `json:"totalTokens"`
	Costs                 map[string]string `json:"costs"`
	ModelCalls            int64             `json:"modelCalls"`
	FinishedCalls         int64             `json:"finishedCalls"`
	RunningCalls          int64             `json:"runningCalls"`
	PricedCalls           int64             `json:"pricedCalls"`
	PartialCalls          int64             `json:"partialCalls"`
	UnpricedCalls         int64             `json:"unpricedCalls"`
	UsageUnavailableCalls int64             `json:"usageUnavailableCalls"`
	UsageInvalidCalls     int64             `json:"usageInvalidCalls"`
	CostCoverage          float64           `json:"costCoverage"`
	CoverageAvailable     bool              `json:"coverageAvailable"`
}

func (q *Query) Summary(ctx context.Context, filter store.UsageFactFilter) (Summary, error) {
	facts, err := q.listAll(ctx, filter)
	if err != nil {
		return Summary{}, err
	}
	return summarize(facts, q.asOf(ctx)), nil
}

func (q *Query) asOf(ctx context.Context) time.Time {
	value, err := q.repo.UsageProjectorAsOf(ctx)
	if err != nil || value.IsZero() {
		return time.Now().UTC()
	}
	return value
}

func summarize(facts []*store.UsageFact, asOf time.Time) Summary {
	result := Summary{AsOf: asOf, Costs: map[string]string{}}
	costs := map[string]*big.Rat{}
	for _, fact := range facts {
		result.InputTokens += tokenValue(fact.InputTokens)
		result.OutputTokens += tokenValue(fact.OutputTokens)
		if fact.Granularity == store.UsageGranularityModelCall {
			result.ModelCalls++
			if fact.EndedAt == nil {
				result.RunningCalls++
			} else {
				result.FinishedCalls++
				if fact.PricingStatus == PricingPriced {
					result.PricedCalls++
				}
			}
		}
		switch fact.PricingStatus {
		case PricingPartial:
			result.PartialCalls++
		case PricingUnpriced:
			result.UnpricedCalls++
		case PricingUsageUnavailable:
			result.UsageUnavailableCalls++
		case PricingUsageInvalid:
			result.UsageInvalidCalls++
		}
		if fact.PricingStatus == PricingPriced && fact.EstimatedCost != "" && fact.Currency != "" {
			amount, ok := new(big.Rat).SetString(fact.EstimatedCost)
			if ok {
				if costs[fact.Currency] == nil {
					costs[fact.Currency] = new(big.Rat)
				}
				costs[fact.Currency].Add(costs[fact.Currency], amount)
			}
		}
	}
	result.TotalTokens = result.InputTokens + result.OutputTokens
	if result.FinishedCalls > 0 {
		result.CoverageAvailable = true
		result.CostCoverage = float64(result.PricedCalls) / float64(result.FinishedCalls)
	}
	for currency, amount := range costs {
		result.Costs[currency] = decimal(amount)
	}
	return result
}

type AgentUsage struct {
	AgentID   string  `json:"agentId"`
	AgentName string  `json:"agentName"`
	Summary   Summary `json:"summary"`
}

func (q *Query) Agents(ctx context.Context, filter store.UsageFactFilter) ([]AgentUsage, error) {
	facts, err := q.listAll(ctx, filter)
	if err != nil {
		return nil, err
	}
	groups := map[string][]*store.UsageFact{}
	names := map[string]string{}
	for _, fact := range facts {
		id := fact.RootAgentID
		if id == "" {
			id = "unattributed"
		}
		groups[id] = append(groups[id], fact)
		if names[id] == "" {
			names[id] = fact.RootAgentName
		}
	}
	out := make([]AgentUsage, 0, len(groups))
	for id, group := range groups {
		out = append(out, AgentUsage{AgentID: id, AgentName: names[id], Summary: summarize(group, q.asOf(ctx))})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Summary.TotalTokens != out[j].Summary.TotalTokens {
			return out[i].Summary.TotalTokens > out[j].Summary.TotalTokens
		}
		return out[i].AgentID < out[j].AgentID
	})
	return out, nil
}

type Bucket struct {
	BucketStart time.Time `json:"bucketStart"`
	Summary     Summary   `json:"summary"`
}

func (q *Query) Timeseries(ctx context.Context, filter store.UsageFactFilter, bucket time.Duration) ([]Bucket, error) {
	facts, err := q.listAll(ctx, filter)
	if err != nil {
		return nil, err
	}
	if bucket <= 0 {
		bucket = time.Hour
	}
	groups := map[time.Time][]*store.UsageFact{}
	for _, fact := range facts {
		key := fact.StartedAt.UTC().Truncate(bucket)
		groups[key] = append(groups[key], fact)
	}
	out := make([]Bucket, 0, len(groups))
	for start, group := range groups {
		out = append(out, Bucket{BucketStart: start, Summary: summarize(group, q.asOf(ctx))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BucketStart.Before(out[j].BucketStart) })
	return out, nil
}

func (q *Query) Facts(ctx context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	return q.repo.ListUsageFacts(ctx, filter)
}

func (q *Query) AsOf(ctx context.Context) time.Time {
	return q.asOf(ctx)
}

func (q *Query) listAll(ctx context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	var out []*store.UsageFact
	for {
		filter.Limit = 1000
		page, err := q.repo.ListUsageFacts(ctx, filter)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < filter.Limit {
			return out, nil
		}
		filter.AfterID = page[len(page)-1].ID
	}
}

func tokenValue(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}
