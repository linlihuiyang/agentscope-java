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
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type usageRepo struct{ s *Store }

func (s *Store) Usage() store.UsageRepository { return &usageRepo{s: s} }

func usageKey(tenant, source, id string) string { return tenant + "\x00" + source + "\x00" + id }

func canonicalUsage(fact *store.UsageFact) []byte {
	copy := *fact
	copy.ID = 0
	copy.ReceivedAt = time.Time{}
	copy.UpdatedAt = time.Time{}
	raw, _ := json.Marshal(&copy)
	return raw
}

func cloneUsageFact(in *store.UsageFact) *store.UsageFact {
	if in == nil {
		return nil
	}
	raw, _ := json.Marshal(in)
	var out store.UsageFact
	_ = json.Unmarshal(raw, &out)
	return &out
}

func (r *usageRepo) RecordUsageFact(_ context.Context, fact *store.UsageFact) error {
	if fact == nil || fact.Tenant == "" || fact.Source == "" || fact.ExternalFactID == "" || fact.Revision < 1 {
		return fmt.Errorf("usage fact requires tenant, source, external ID, and positive revision")
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	key := usageKey(fact.Tenant, fact.Source, fact.ExternalFactID)
	current := r.s.usageFacts[key]
	if current != nil {
		if fact.Revision < current.Revision {
			return nil
		}
		if fact.Revision == current.Revision {
			if string(canonicalUsage(current)) != string(canonicalUsage(fact)) {
				return store.ErrConflict
			}
			return nil
		}
		fact.ID = current.ID
	} else {
		r.s.nextUsageFactID++
		fact.ID = r.s.nextUsageFactID
	}
	now := fact.ReceivedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	fact.ReceivedAt = now
	fact.UpdatedAt = now
	stored := cloneUsageFact(fact)
	r.s.usageFacts[key] = stored
	r.s.nextUsageRevisionID++
	snapshot, _ := json.Marshal(stored)
	r.s.usageRevisions[stored.ID] = append(r.s.usageRevisions[stored.ID], &store.UsageFactRevision{
		ID: r.s.nextUsageRevisionID, FactID: stored.ID, Revision: stored.Revision,
		Snapshot: snapshot, SourceEventID: stored.SourceEventID, ChangeType: "upsert", ReceivedAt: now,
	})
	fact.ID = stored.ID
	return nil
}

func (r *usageRepo) UsageFactByKey(_ context.Context, tenant, source, externalFactID string) (*store.UsageFact, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	fact := r.s.usageFacts[usageKey(tenant, source, externalFactID)]
	if fact == nil {
		return nil, store.ErrNotFound
	}
	return cloneUsageFact(fact), nil
}

func (r *usageRepo) ListUsageFacts(ctx context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	page, err := r.ListUsageFactPage(ctx, filter)
	return page.Items, err
}

func (r *usageRepo) ListUsageFactPage(_ context.Context, filter store.UsageFactFilter) (store.UsageFactPage, error) {
	if err := store.ValidateUsageScope(filter.Scope); err != nil {
		return store.UsageFactPage{}, err
	}
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	matched := r.filteredUsageFacts(filter)
	out := make([]*store.UsageFact, 0)
	for _, fact := range matched {
		if fact.ID > filter.AfterID {
			out = append(out, cloneUsageFact(fact))
		}
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	page := store.UsageFactPage{HasMore: len(out) > limit}
	if page.HasMore {
		out = out[:limit]
		page.NextAfterID = out[len(out)-1].ID
	}
	page.Items = out
	return page, nil
}

func (r *usageRepo) filteredUsageFacts(filter store.UsageFactFilter) []*store.UsageFact {
	descendants := usageDescendants(r.s.usageFacts, filter)
	out := make([]*store.UsageFact, 0)
	for _, fact := range r.s.usageFacts {
		if !usageMatches(fact, filter) {
			continue
		}
		if filter.NodeID != "" {
			if filter.Scope == store.UsageScopeDirect {
				if fact.ExecutionNodeID != filter.NodeID {
					continue
				}
			} else if !descendants[fact.ExecutionNodeID] {
				continue
			}
		} else if filter.Scope == store.UsageScopeDirect && filter.ExecutionNodeID == "" &&
			(fact.ExecutionNodeID == "" || fact.RootSessionID == "" || fact.ExecutionNodeID != fact.RootSessionID) {
			continue
		}
		out = append(out, fact)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func usageDescendants(facts map[string]*store.UsageFact, filter store.UsageFactFilter) map[string]bool {
	descendants := map[string]bool{filter.NodeID: true}
	if filter.NodeID == "" || filter.Scope == store.UsageScopeDirect {
		return descendants
	}
	changed := true
	for changed {
		changed = false
		for _, fact := range facts {
			if filter.Tenant != "" && fact.Tenant != filter.Tenant || filter.Namespace != "" && fact.Namespace != filter.Namespace ||
				filter.RootAgentID != "" && fact.RootAgentID != filter.RootAgentID || filter.RootSessionID != "" && fact.RootSessionID != filter.RootSessionID {
				continue
			}
			if descendants[fact.ParentExecutionNodeID] && fact.ExecutionNodeID != "" && !descendants[fact.ExecutionNodeID] {
				descendants[fact.ExecutionNodeID] = true
				changed = true
			}
		}
	}
	return descendants
}

func usageMatches(fact *store.UsageFact, f store.UsageFactFilter) bool {
	if f.Tenant != "" && fact.Tenant != f.Tenant || f.Namespace != "" && fact.Namespace != f.Namespace ||
		f.RootAgentID != "" && fact.RootAgentID != f.RootAgentID || f.RootSessionID != "" && fact.RootSessionID != f.RootSessionID ||
		f.SessionID != "" && fact.SessionID != f.SessionID || f.InvocationID != "" && fact.InvocationID != f.InvocationID ||
		f.ExecutionNodeID != "" && fact.ExecutionNodeID != f.ExecutionNodeID || f.ModelConfigRef != "" && fact.ModelConfigRef != f.ModelConfigRef ||
		f.Provider != "" && fact.Provider != f.Provider || f.Model != "" && fact.Model != f.Model ||
		f.Granularity != "" && fact.Granularity != f.Granularity || f.PricingStatus != "" && fact.PricingStatus != f.PricingStatus {
		return false
	}
	if f.Start != nil && fact.StartedAt.Before(*f.Start) || f.End != nil && !fact.StartedAt.Before(*f.End) {
		return false
	}
	return true
}

func (r *usageRepo) SummarizeUsage(_ context.Context, filter store.UsageFactFilter) (store.UsageSummary, error) {
	if err := store.ValidateUsageScope(filter.Scope); err != nil {
		return store.UsageSummary{}, err
	}
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	return summarizeUsageFacts(r.filteredUsageFacts(filter)), nil
}

func (r *usageRepo) AggregateUsage(_ context.Context, filter store.UsageFactFilter, group store.UsageGroup) ([]store.UsageAggregate, error) {
	if err := store.ValidateUsageScope(filter.Scope); err != nil {
		return nil, err
	}
	if group != store.UsageGroupAgent && group != store.UsageGroupModel && group != store.UsageGroupSession &&
		group != store.UsageGroupInvocation && group != store.UsageGroupExecutionNode {
		return nil, fmt.Errorf("unsupported usage group %q", group)
	}
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	groups := map[string][]*store.UsageFact{}
	fields := map[string]store.UsageAggregate{}
	for _, fact := range r.filteredUsageFacts(filter) {
		aggregate := memoryUsageGroup(fact, group)
		identity := aggregate.Key + "\x00" + aggregate.ModelConfigRef + "\x00" + aggregate.Provider + "\x00" + aggregate.Model
		groups[identity] = append(groups[identity], fact)
		current := fields[identity]
		// Match the PostgreSQL group name rule for Agent aggregates:
		// COALESCE(MAX(NULLIF(snapshot->>'rootAgentName','')),''). The display
		// name is the lexicographically greatest non-empty name in the group,
		// not the first one encountered.
		if group == store.UsageGroupAgent && aggregate.Name != "" && aggregate.Name > current.Name {
			current.Name = aggregate.Name
		}
		current.Group, current.Key = group, aggregate.Key
		current.ModelConfigRef, current.Provider, current.Model = aggregate.ModelConfigRef, aggregate.Provider, aggregate.Model
		fields[identity] = current
	}
	out := make([]store.UsageAggregate, 0, len(groups))
	for identity, facts := range groups {
		aggregate := fields[identity]
		aggregate.Summary = summarizeUsageFacts(facts)
		out = append(out, aggregate)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Summary.TotalTokens != out[j].Summary.TotalTokens {
			return out[i].Summary.TotalTokens > out[j].Summary.TotalTokens
		}
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		if out[i].ModelConfigRef != out[j].ModelConfigRef {
			return out[i].ModelConfigRef < out[j].ModelConfigRef
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Model < out[j].Model
	})
	return out, nil
}

func (r *usageRepo) AggregateUsageTimeseries(_ context.Context, filter store.UsageFactFilter, bucket time.Duration) ([]store.UsageBucket, error) {
	if err := store.ValidateUsageScope(filter.Scope); err != nil {
		return nil, err
	}
	if bucket <= 0 {
		bucket = time.Hour
	}
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	groups := map[time.Time][]*store.UsageFact{}
	for _, fact := range r.filteredUsageFacts(filter) {
		key := fact.StartedAt.UTC().Truncate(bucket)
		groups[key] = append(groups[key], fact)
	}
	out := make([]store.UsageBucket, 0, len(groups))
	for start, facts := range groups {
		out = append(out, store.UsageBucket{BucketStart: start, Summary: summarizeUsageFacts(facts)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BucketStart.Before(out[j].BucketStart) })
	return out, nil
}

func memoryUsageGroup(fact *store.UsageFact, group store.UsageGroup) store.UsageAggregate {
	aggregate := store.UsageAggregate{Group: group}
	switch group {
	case store.UsageGroupAgent:
		aggregate.Key, aggregate.Name = fact.RootAgentID, fact.RootAgentName
		if aggregate.Key == "" {
			aggregate.Key = "unattributed"
		}
	case store.UsageGroupModel:
		aggregate.Key, aggregate.ModelConfigRef = fact.ModelConfigRef, fact.ModelConfigRef
		aggregate.Provider, aggregate.Model = fact.Provider, fact.Model
		if aggregate.Key == "" {
			aggregate.Key = fact.Provider + ":" + fact.Model
		}
	case store.UsageGroupSession:
		aggregate.Key = fact.SessionID
	case store.UsageGroupInvocation:
		aggregate.Key = fact.InvocationID
	case store.UsageGroupExecutionNode:
		aggregate.Key = fact.ExecutionNodeID
	}
	return aggregate
}

func summarizeUsageFacts(facts []*store.UsageFact) store.UsageSummary {
	result := store.UsageSummary{Costs: map[string]string{}}
	costs := map[string]*big.Rat{}
	for _, fact := range facts {
		if fact.InputTokens != nil {
			result.InputTokens += *fact.InputTokens
		}
		if fact.OutputTokens != nil {
			result.OutputTokens += *fact.OutputTokens
		}
		if fact.Granularity == store.UsageGranularityModelCall {
			result.ModelCalls++
			if usageModelCallFinished(fact) {
				result.FinishedCalls++
				if fact.PricingStatus == "priced" {
					result.PricedCalls++
				}
			} else {
				result.RunningCalls++
			}
		}
		switch fact.PricingStatus {
		case "partial":
			result.PartialCalls++
		case "unpriced":
			result.UnpricedCalls++
		case "usage_unavailable":
			result.UsageUnavailableCalls++
		case "usage_invalid":
			result.UsageInvalidCalls++
		}
		if fact.PricingStatus == "priced" && fact.EstimatedCost != "" && fact.Currency != "" {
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
		result.Costs[currency] = usageDecimal(amount)
	}
	return result
}

func usageModelCallFinished(fact *store.UsageFact) bool {
	return fact.EndedAt != nil || fact.CallStatus == "completed" || fact.CallStatus == "failed" || fact.CallStatus == "cancelled"
}

func usageDecimal(value *big.Rat) string {
	text := value.FloatString(12)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	if text == "" || text == "-0" {
		return "0"
	}
	return text
}

func (r *usageRepo) ListUsageFactRevisions(_ context.Context, factID int64) ([]*store.UsageFactRevision, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	items := r.s.usageRevisions[factID]
	out := make([]*store.UsageFactRevision, len(items))
	copy(out, items)
	return out, nil
}

func (r *usageRepo) AddPriceVersion(_ context.Context, price *store.PriceVersion) error {
	if err := store.ValidatePriceVersion(price); err != nil {
		return err
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if price.CreatedBy == "" {
		price.CreatedBy = "system"
	}
	r.s.nextPriceVersionID++
	price.ID = r.s.nextPriceVersionID
	if price.CreatedAt.IsZero() {
		price.CreatedAt = time.Now().UTC()
	}
	copy := *price
	r.s.priceVersions = append(r.s.priceVersions, &copy)
	return nil
}

func (r *usageRepo) ResolvePriceVersion(_ context.Context, tenant, modelConfigRef, provider, model string, at time.Time) (*store.PriceVersion, string, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	key := store.PriceMatchKey{Tenant: tenant, ModelConfigRef: modelConfigRef, Provider: provider, Model: model, At: at}
	return store.SelectPriceVersion(key, r.s.priceVersions)
}

func (r *usageRepo) PriceVersionByID(_ context.Context, id int64) (*store.PriceVersion, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	for _, price := range r.s.priceVersions {
		if price.ID == id {
			copy := *price
			return &copy, nil
		}
	}
	return nil, store.ErrNotFound
}

func (r *usageRepo) ListPriceVersions(_ context.Context, tenant string) ([]*store.PriceVersion, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	out := make([]*store.PriceVersion, 0)
	for _, price := range r.s.priceVersions {
		if price.Scope == "platform" || price.Tenant == tenant {
			copy := *price
			out = append(out, &copy)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (r *usageRepo) UsageProjectorState(_ context.Context) (store.UsageProjectorState, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	return store.UsageProjectorState{LastEventID: r.s.usageCursor, Initialized: r.s.usageInit}, nil
}

func (r *usageRepo) InitializeUsageProjectorCursor(_ context.Context, eventID int64) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if !r.s.usageInit {
		r.s.usageCursor = eventID
		r.s.usageInit = true
		r.s.usageAsOf = time.Now().UTC()
	}
	return nil
}

func (r *usageRepo) UsageProjectorAsOf(_ context.Context) (time.Time, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	return r.s.usageAsOf, nil
}

func (r *usageRepo) AdvanceUsageProjectorCursor(_ context.Context, eventID int64) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if !r.s.usageInit || eventID > r.s.usageCursor {
		if eventID > r.s.usageCursor {
			r.s.usageCursor = eventID
		}
		r.s.usageInit = true
		r.s.usageAsOf = time.Now().UTC()
	}
	return nil
}
