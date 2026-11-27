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
	"sort"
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

func (r *usageRepo) ListUsageFacts(_ context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	out := make([]*store.UsageFact, 0)
	for _, fact := range r.s.usageFacts {
		if !usageMatches(fact, filter) || fact.ID <= filter.AfterID {
			continue
		}
		out = append(out, cloneUsageFact(fact))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func usageMatches(fact *store.UsageFact, f store.UsageFactFilter) bool {
	if f.Tenant != "" && fact.Tenant != f.Tenant || f.Namespace != "" && fact.Namespace != f.Namespace ||
		f.RootAgentID != "" && fact.RootAgentID != f.RootAgentID || f.RootSessionID != "" && fact.RootSessionID != f.RootSessionID ||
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

func (r *usageRepo) ListUsageFactRevisions(_ context.Context, factID int64) ([]*store.UsageFactRevision, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	items := r.s.usageRevisions[factID]
	out := make([]*store.UsageFactRevision, len(items))
	copy(out, items)
	return out, nil
}

func (r *usageRepo) AddPriceVersion(_ context.Context, price *store.PriceVersion) error {
	if price == nil || price.Currency == "" || price.InputRate == "" || price.OutputRate == "" ||
		price.Scope != "platform" && price.Scope != "tenant" || price.Scope == "tenant" && price.Tenant == "" ||
		price.ModelConfigRef == "" && (price.Provider == "" || price.Model == "") {
		return fmt.Errorf("invalid model price")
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
	for _, candidate := range []struct {
		scope, config, method string
	}{
		{"tenant", modelConfigRef, "model_config"},
		{"platform", modelConfigRef, "model_config"},
		{"tenant", "", "provider_model"},
		{"platform", "", "provider_model"},
	} {
		if candidate.method == "model_config" && candidate.config == "" {
			continue
		}
		var matched *store.PriceVersion
		for _, price := range r.s.priceVersions {
			if price.Scope != candidate.scope || candidate.scope == "tenant" && price.Tenant != tenant || price.EffectiveFrom.After(at) {
				continue
			}
			if candidate.config != "" {
				if price.ModelConfigRef != candidate.config {
					continue
				}
			} else if price.ModelConfigRef != "" || price.Provider != provider || price.Model != model {
				continue
			}
			if matched == nil || price.EffectiveFrom.After(matched.EffectiveFrom) ||
				price.EffectiveFrom.Equal(matched.EffectiveFrom) && price.ID > matched.ID {
				matched = price
			}
		}
		if matched != nil {
			copy := *matched
			return &copy, candidate.method, nil
		}
	}
	return nil, "", store.ErrNotFound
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

func (r *usageRepo) UsageProjectorCursor(_ context.Context) (int64, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	return r.s.usageCursor, nil
}

func (r *usageRepo) UsageProjectorAsOf(_ context.Context) (time.Time, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	return r.s.usageAsOf, nil
}

func (r *usageRepo) AdvanceUsageProjectorCursor(_ context.Context, eventID int64) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if eventID > r.s.usageCursor {
		r.s.usageCursor = eventID
		r.s.usageAsOf = time.Now().UTC()
	}
	return nil
}
