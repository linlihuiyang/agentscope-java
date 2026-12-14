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

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type usageRepo struct{ pool *pgxpool.Pool }

func (s *Store) Usage() store.UsageRepository { return &usageRepo{pool: s.pool} }

func canonicalUsage(fact *store.UsageFact) []byte {
	copy := *fact
	copy.ID = 0
	copy.ReceivedAt = time.Time{}
	copy.UpdatedAt = time.Time{}
	raw, _ := json.Marshal(&copy)
	return raw
}

func usageColumns(fact *store.UsageFact) []any {
	return []any{fact.Tenant, fact.Namespace, fact.Source, fact.ExternalFactID, fact.Granularity,
		nullStr(fact.RootAgentID), nullStr(fact.RootSessionID), nullStr(fact.ExecutionNodeID), nullStr(fact.ModelConfigRef),
		nullStr(fact.Provider), nullStr(fact.Model), fact.StartedAt, fact.PricingStatus, fact.Revision}
}

func (r *usageRepo) RecordUsageFact(ctx context.Context, fact *store.UsageFact) error {
	if fact == nil || fact.Tenant == "" || fact.Source == "" || fact.ExternalFactID == "" || fact.Revision < 1 {
		return fmt.Errorf("usage fact requires tenant, source, external ID, and positive revision")
	}
	if fact.ReceivedAt.IsZero() {
		fact.ReceivedAt = time.Now().UTC()
	}
	fact.UpdatedAt = fact.ReceivedAt
	snapshot, err := json.Marshal(fact)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	args := usageColumns(fact)
	args = append(args, snapshot, fact.UpdatedAt)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO usage_facts (
		tenant, namespace, source, external_fact_id, granularity, root_agent_id, root_session_id,
		execution_node_id, model_config_ref, provider, model, started_at, pricing_status, revision, snapshot, updated_at
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
	ON CONFLICT (tenant, source, external_fact_id) DO NOTHING RETURNING id`, args...).Scan(&id)
	if err == pgx.ErrNoRows {
		var revision int64
		var currentRaw []byte
		err = tx.QueryRow(ctx, `SELECT id, revision, snapshot FROM usage_facts
			WHERE tenant=$1 AND source=$2 AND external_fact_id=$3 FOR UPDATE`,
			fact.Tenant, fact.Source, fact.ExternalFactID).Scan(&id, &revision, &currentRaw)
		if err != nil {
			return err
		}
		if fact.Revision < revision {
			return nil
		}
		if fact.Revision == revision {
			var current store.UsageFact
			if json.Unmarshal(currentRaw, &current) != nil {
				return fmt.Errorf("invalid stored usage fact")
			}
			if string(canonicalUsage(&current)) != string(canonicalUsage(fact)) {
				return store.ErrConflict
			}
			return nil
		}
		updateArgs := usageColumns(fact)
		updateArgs = append(updateArgs, snapshot, fact.UpdatedAt, id)
		if _, err = tx.Exec(ctx, `UPDATE usage_facts SET tenant=$1, namespace=$2, source=$3,
			external_fact_id=$4, granularity=$5, root_agent_id=$6, root_session_id=$7,
			execution_node_id=$8, model_config_ref=$9, provider=$10, model=$11, started_at=$12,
			pricing_status=$13, revision=$14, snapshot=$15, updated_at=$16 WHERE id=$17`, updateArgs...); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	fact.ID = id
	if _, err = tx.Exec(ctx, `INSERT INTO usage_fact_revisions
		(fact_fk, revision, snapshot, source_event_id, change_type, received_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, id, fact.Revision, snapshot, nullStr(fact.SourceEventID), "upsert", fact.ReceivedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *usageRepo) UsageFactByKey(ctx context.Context, tenant, source, externalFactID string) (*store.UsageFact, error) {
	var id int64
	var raw []byte
	err := r.pool.QueryRow(ctx, `SELECT id, snapshot FROM usage_facts
		WHERE tenant=$1 AND source=$2 AND external_fact_id=$3`, tenant, source, externalFactID).Scan(&id, &raw)
	if err == pgx.ErrNoRows {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var fact store.UsageFact
	if err := json.Unmarshal(raw, &fact); err != nil {
		return nil, err
	}
	fact.ID = id
	return &fact, nil
}

func usageFilterSQL(f store.UsageFactFilter) ([]string, []any) {
	return usageFilterSQLWithArgs(f, nil)
}

func usageFilterSQLWithArgs(f store.UsageFactFilter, args []any) ([]string, []any) {
	conds := []string{"TRUE"}
	add := func(condition string, value any) {
		args = append(args, value)
		conds = append(conds, fmt.Sprintf(condition, len(args)))
	}
	if f.Tenant != "" {
		add("tenant=$%d", f.Tenant)
	}
	if f.Namespace != "" {
		add("namespace=$%d", f.Namespace)
	}
	if f.RootAgentID != "" {
		add("root_agent_id=$%d", f.RootAgentID)
	}
	if f.RootSessionID != "" {
		add("root_session_id=$%d", f.RootSessionID)
	}
	if f.SessionID != "" {
		add("snapshot->>'sessionId'=$%d", f.SessionID)
	}
	if f.InvocationID != "" {
		add("snapshot->>'invocationId'=$%d", f.InvocationID)
	}
	if f.ExecutionNodeID != "" {
		add("execution_node_id=$%d", f.ExecutionNodeID)
	}
	if f.NodeID != "" {
		if f.Scope == store.UsageScopeDirect {
			add("execution_node_id=$%d", f.NodeID)
		} else {
			conds = append(conds, "execution_node_id IN (SELECT execution_node_id FROM usage_descendants)")
		}
	} else if f.Scope == store.UsageScopeDirect && f.ExecutionNodeID == "" {
		conds = append(conds, "execution_node_id IS NOT NULL", "root_session_id IS NOT NULL", "execution_node_id=root_session_id")
	}
	if f.ModelConfigRef != "" {
		add("model_config_ref=$%d", f.ModelConfigRef)
	}
	if f.Provider != "" {
		add("provider=$%d", f.Provider)
	}
	if f.Model != "" {
		add("model=$%d", f.Model)
	}
	if f.Granularity != "" {
		add("granularity=$%d", f.Granularity)
	}
	if f.PricingStatus != "" {
		add("pricing_status=$%d", f.PricingStatus)
	}
	if f.Start != nil {
		add("started_at>=$%d", *f.Start)
	}
	if f.End != nil {
		add("started_at<$%d", *f.End)
	}
	if f.AfterID > 0 {
		add("id>$%d", f.AfterID)
	}
	return conds, args
}

func (r *usageRepo) ListUsageFacts(ctx context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	page, err := r.ListUsageFactPage(ctx, filter)
	return page.Items, err
}

func (r *usageRepo) ListUsageFactRevisions(ctx context.Context, factID int64) ([]*store.UsageFactRevision, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, fact_fk, revision, snapshot, source_event_id, change_type, received_at
		FROM usage_fact_revisions WHERE fact_fk=$1 ORDER BY revision`, factID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*store.UsageFactRevision, 0)
	for rows.Next() {
		var item store.UsageFactRevision
		var sourceEventID, changeType *string
		if err := rows.Scan(&item.ID, &item.FactID, &item.Revision, &item.Snapshot, &sourceEventID, &changeType, &item.ReceivedAt); err != nil {
			return nil, err
		}
		item.SourceEventID = deref(sourceEventID)
		item.ChangeType = deref(changeType)
		out = append(out, &item)
	}
	return out, rows.Err()
}

func (r *usageRepo) AddPriceVersion(ctx context.Context, price *store.PriceVersion) error {
	if err := store.ValidatePriceVersion(price); err != nil {
		return err
	}
	if price.CreatedBy == "" {
		price.CreatedBy = "system"
	}
	if price.CreatedAt.IsZero() {
		price.CreatedAt = time.Now().UTC()
	}
	return r.pool.QueryRow(ctx, `INSERT INTO model_price_versions (
		scope, tenant, model_config_ref, provider, model, currency, input_rate, output_rate,
		cached_input_rate, cache_creation_rate, effective_from, created_by, created_at
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
		price.Scope, nullStr(price.Tenant), nullStr(price.ModelConfigRef), nullStr(price.Provider), nullStr(price.Model),
		price.Currency, price.InputRate, price.OutputRate, nullStr(price.CachedInputRate), nullStr(price.CacheCreationRate),
		price.EffectiveFrom, price.CreatedBy, price.CreatedAt).Scan(&price.ID)
}

func (r *usageRepo) ResolvePriceVersion(ctx context.Context, tenant, modelConfigRef, provider, model string, at time.Time) (*store.PriceVersion, string, error) {
	key := store.PriceMatchKey{Tenant: tenant, ModelConfigRef: modelConfigRef, Provider: provider, Model: model, At: at}
	for _, candidate := range store.PriceMatchCandidates(key) {
		query := `SELECT id, scope, tenant, model_config_ref, provider, model, currency, input_rate, output_rate,
			cached_input_rate, cache_creation_rate, effective_from, created_by, created_at FROM model_price_versions
			WHERE scope=$1 AND effective_from<=$2`
		args := []any{candidate.Scope, at}
		if candidate.Scope == "tenant" {
			args = append(args, tenant)
			query += " AND tenant=$3"
		} else {
			query += " AND tenant IS NULL"
		}
		if candidate.ModelConfigRef != "" {
			args = append(args, candidate.ModelConfigRef)
			query += fmt.Sprintf(" AND model_config_ref=$%d", len(args))
		} else {
			args = append(args, candidate.Provider, candidate.Model)
			query += fmt.Sprintf(" AND model_config_ref IS NULL AND provider=$%d AND model=$%d", len(args)-1, len(args))
		}
		query += " ORDER BY effective_from DESC, id DESC LIMIT 1"
		price, err := scanPriceVersion(r.pool.QueryRow(ctx, query, args...))
		if err == pgx.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return price, candidate.Method, nil
	}
	return nil, "", store.ErrNotFound
}

func (r *usageRepo) PriceVersionByID(ctx context.Context, id int64) (*store.PriceVersion, error) {
	price, err := scanPriceVersion(r.pool.QueryRow(ctx, `SELECT id, scope, tenant, model_config_ref, provider, model, currency,
		input_rate, output_rate, cached_input_rate, cache_creation_rate, effective_from, created_by, created_at
		FROM model_price_versions WHERE id=$1`, id))
	if err == pgx.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return price, err
}

func scanPriceVersion(row pgx.Row) (*store.PriceVersion, error) {
	var p store.PriceVersion
	var tenant, config, provider, model, cachedRate, creationRate *string
	err := row.Scan(&p.ID, &p.Scope, &tenant, &config, &provider, &model, &p.Currency,
		&p.InputRate, &p.OutputRate, &cachedRate, &creationRate, &p.EffectiveFrom, &p.CreatedBy, &p.CreatedAt)
	p.Tenant, p.ModelConfigRef, p.Provider, p.Model = deref(tenant), deref(config), deref(provider), deref(model)
	p.CachedInputRate, p.CacheCreationRate = deref(cachedRate), deref(creationRate)
	return &p, err
}

func (r *usageRepo) ListPriceVersions(ctx context.Context, tenant string) ([]*store.PriceVersion, error) {
	rows, err := r.pool.Query(ctx, `SELECT id, scope, tenant, model_config_ref, provider, model, currency,
		input_rate, output_rate, cached_input_rate, cache_creation_rate, effective_from, created_by, created_at
		FROM model_price_versions WHERE scope='platform' OR tenant=$1 ORDER BY id DESC`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*store.PriceVersion, 0)
	for rows.Next() {
		price, err := scanPriceVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, price)
	}
	return out, rows.Err()
}

func (r *usageRepo) UsageProjectorState(ctx context.Context) (store.UsageProjectorState, error) {
	var state store.UsageProjectorState
	err := r.pool.QueryRow(ctx, `SELECT last_event_id, initialized FROM usage_projector_state WHERE singleton=TRUE`).Scan(&state.LastEventID, &state.Initialized)
	return state, err
}

func (r *usageRepo) InitializeUsageProjectorCursor(ctx context.Context, eventID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE usage_projector_state SET last_event_id=$1, initialized=TRUE, updated_at=now()
		WHERE singleton=TRUE AND NOT initialized`, eventID)
	return err
}

func (r *usageRepo) UsageProjectorAsOf(ctx context.Context) (time.Time, error) {
	var value time.Time
	err := r.pool.QueryRow(ctx, `SELECT updated_at FROM usage_projector_state WHERE singleton=TRUE`).Scan(&value)
	return value, err
}

func (r *usageRepo) AdvanceUsageProjectorCursor(ctx context.Context, eventID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE usage_projector_state SET last_event_id=GREATEST(last_event_id,$1), initialized=TRUE, updated_at=now()
		WHERE singleton=TRUE AND (NOT initialized OR last_event_id<$1)`, eventID)
	return err
}
