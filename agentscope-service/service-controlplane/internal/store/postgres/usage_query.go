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
	"strings"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

func usageTreePrefix(filter store.UsageFactFilter) (string, []any) {
	if filter.NodeID == "" || filter.Scope == store.UsageScopeDirect {
		return "", nil
	}
	args := []any{filter.NodeID}
	conds := []string{"uf.snapshot->>'executionNodeId' IS NOT NULL"}
	add := func(condition string, value any) {
		args = append(args, value)
		conds = append(conds, fmt.Sprintf(condition, len(args)))
	}
	if filter.Tenant != "" {
		add("uf.tenant=$%d", filter.Tenant)
	}
	if filter.Namespace != "" {
		add("uf.namespace=$%d", filter.Namespace)
	}
	if filter.RootAgentID != "" {
		add("uf.root_agent_id=$%d", filter.RootAgentID)
	}
	if filter.RootSessionID != "" {
		add("uf.root_session_id=$%d", filter.RootSessionID)
	}
	return `WITH RECURSIVE usage_descendants(execution_node_id) AS (
		SELECT $1::text
		UNION
		SELECT uf.snapshot->>'executionNodeId'
		FROM usage_facts uf
		JOIN usage_descendants parent ON uf.snapshot->>'parentExecutionNodeId'=parent.execution_node_id
		WHERE ` + strings.Join(conds, " AND ") + ")", args
}

func usageQueryParts(filter store.UsageFactFilter, cursor bool) (string, string, []any, error) {
	if err := store.ValidateUsageScope(filter.Scope); err != nil {
		return "", "", nil, err
	}
	prefix, args := usageTreePrefix(filter)
	if !cursor {
		filter.AfterID = 0
		filter.Limit = 0
	}
	conds, args := usageFilterSQLWithArgs(filter, args)
	return prefix, strings.Join(conds, " AND "), args, nil
}

func withUsageFiltered(prefix string) string {
	if prefix != "" {
		return prefix + ","
	}
	return "WITH"
}

func (r *usageRepo) ListUsageFactPage(ctx context.Context, filter store.UsageFactFilter) (store.UsageFactPage, error) {
	prefix, where, args, err := usageQueryParts(filter, true)
	if err != nil {
		return store.UsageFactPage{}, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	args = append(args, limit+1)
	query := prefix + ` SELECT id, snapshot FROM usage_facts`
	query += ` WHERE ` + where + fmt.Sprintf(" ORDER BY id LIMIT $%d", len(args))
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return store.UsageFactPage{}, err
	}
	defer rows.Close()
	out := make([]*store.UsageFact, 0, limit)
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return store.UsageFactPage{}, err
		}
		var fact store.UsageFact
		if err := json.Unmarshal(raw, &fact); err != nil {
			return store.UsageFactPage{}, err
		}
		fact.ID = id
		out = append(out, &fact)
	}
	if err := rows.Err(); err != nil {
		return store.UsageFactPage{}, err
	}
	page := store.UsageFactPage{HasMore: len(out) > limit}
	if page.HasMore {
		out = out[:limit]
		page.NextAfterID = out[len(out)-1].ID
	}
	page.Items = out
	return page, nil
}

type usageSQLGroup struct {
	key, name, config, provider, model, bucket string
	groupBy                                    []string
}

func usageAggregateGroup(group store.UsageGroup, bucket time.Duration, timeseries bool, args []any) (usageSQLGroup, []any, error) {
	if timeseries {
		if bucket <= 0 {
			bucket = time.Hour
		}
		args = append(args, bucket.Microseconds())
		expression := fmt.Sprintf("date_bin($%d * INTERVAL '1 microsecond', started_at, TIMESTAMPTZ '2000-01-01')", len(args))
		return usageSQLGroup{
			key: expression + "::text", name: "''::text", config: "''::text", provider: "''::text", model: "''::text",
			bucket: expression, groupBy: []string{expression},
		}, args, nil
	}
	definition := usageSQLGroup{name: "''::text", config: "''::text", provider: "''::text", model: "''::text", bucket: "NULL::timestamptz"}
	switch group {
	case "":
		definition.key = "''::text"
	case store.UsageGroupAgent:
		definition.key = "COALESCE(root_agent_id,'unattributed')"
		definition.name = "COALESCE(MAX(NULLIF(snapshot->>'rootAgentName','')),'')"
	case store.UsageGroupModel:
		definition.key = "CASE WHEN COALESCE(model_config_ref,'')<>'' THEN model_config_ref ELSE COALESCE(provider,'')||':'||COALESCE(model,'') END"
		definition.config = "COALESCE(model_config_ref,'')"
		definition.provider = "COALESCE(provider,'')"
		definition.model = "COALESCE(model,'')"
	case store.UsageGroupSession:
		definition.key = "COALESCE(snapshot->>'sessionId','')"
	case store.UsageGroupInvocation:
		definition.key = "COALESCE(snapshot->>'invocationId','')"
	case store.UsageGroupExecutionNode:
		definition.key = "COALESCE(execution_node_id,'')"
	default:
		return usageSQLGroup{}, nil, fmt.Errorf("unsupported usage group %q", group)
	}
	if group != "" {
		definition.groupBy = []string{definition.key, definition.config, definition.provider, definition.model}
	}
	return definition, args, nil
}

const usageFinishedModelCall = `(snapshot->>'endedAt' IS NOT NULL OR snapshot->>'callStatus' IN ('completed','failed','cancelled'))`
const usageRunningModelCall = `(snapshot->>'endedAt' IS NULL AND COALESCE(snapshot->>'callStatus','') NOT IN ('completed','failed','cancelled'))`

const usageAggregateMeasures = `
	COALESCE(SUM(CASE WHEN jsonb_typeof(snapshot->'inputTokens')='number' THEN (snapshot->>'inputTokens')::bigint ELSE 0 END),0)::bigint AS input_tokens,
	COALESCE(SUM(CASE WHEN jsonb_typeof(snapshot->'outputTokens')='number' THEN (snapshot->>'outputTokens')::bigint ELSE 0 END),0)::bigint AS output_tokens,
	COUNT(*) FILTER (WHERE granularity='model_call') AS model_calls,
	COUNT(*) FILTER (WHERE granularity='model_call' AND ` + usageFinishedModelCall + `) AS finished_calls,
	COUNT(*) FILTER (WHERE granularity='model_call' AND ` + usageRunningModelCall + `) AS running_calls,
	COUNT(*) FILTER (WHERE granularity='model_call' AND ` + usageFinishedModelCall + ` AND pricing_status='priced') AS priced_calls,
	COUNT(*) FILTER (WHERE pricing_status='partial') AS partial_calls,
	COUNT(*) FILTER (WHERE pricing_status='unpriced') AS unpriced_calls,
	COUNT(*) FILTER (WHERE pricing_status='usage_unavailable') AS usage_unavailable_calls,
	COUNT(*) FILTER (WHERE pricing_status='usage_invalid') AS usage_invalid_calls`

func buildUsageAggregateQueries(filter store.UsageFactFilter, group store.UsageGroup, bucket time.Duration, timeseries bool) (string, string, []any, error) {
	prefix, where, args, err := usageQueryParts(filter, false)
	if err != nil {
		return "", "", nil, err
	}
	definition, args, err := usageAggregateGroup(group, bucket, timeseries, args)
	if err != nil {
		return "", "", nil, err
	}
	with := withUsageFiltered(prefix)
	filtered := ` filtered AS (SELECT * FROM usage_facts WHERE ` + where + `)`
	groupBy := ""
	if len(definition.groupBy) > 0 {
		groupBy = " GROUP BY " + strings.Join(definition.groupBy, ",")
	}
	aggregated := `, aggregated AS (SELECT ` + definition.key + ` AS group_key,` + definition.name + ` AS group_name,` +
		definition.config + ` AS model_config_ref,` + definition.provider + ` AS provider,` + definition.model + ` AS model,` +
		definition.bucket + ` AS bucket_start,` + usageAggregateMeasures + ` FROM filtered` + groupBy + `)`
	query := with + filtered + aggregated + `
	SELECT group_key,group_name,model_config_ref,provider,model,bucket_start,input_tokens,output_tokens,
		input_tokens+output_tokens AS total_tokens,model_calls,finished_calls,running_calls,priced_calls,
		partial_calls,unpriced_calls,usage_unavailable_calls,usage_invalid_calls,
		CASE WHEN finished_calls>0 THEN priced_calls::double precision/finished_calls ELSE 0 END AS cost_coverage,
		finished_calls>0 AS coverage_available FROM aggregated`
	if timeseries {
		query += " ORDER BY bucket_start"
	} else if group != "" {
		query += " ORDER BY total_tokens DESC,group_key,model_config_ref,provider,model"
	}
	costSelect := definition.key + ` AS group_key,` + definition.config + ` AS model_config_ref,` + definition.provider + ` AS provider,` +
		definition.model + ` AS model,` + definition.bucket + ` AS bucket_start,snapshot->>'currency' AS currency,` +
		`SUM((snapshot->>'estimatedCost')::numeric)::text AS amount`
	costGroupBy := []string{definition.key, definition.config, definition.provider, definition.model, definition.bucket, "snapshot->>'currency'"}
	costQuery := with + filtered + ` SELECT ` + costSelect + ` FROM filtered
		WHERE pricing_status='priced' AND COALESCE(snapshot->>'estimatedCost','')<>'' AND COALESCE(snapshot->>'currency','')<>''
		GROUP BY ` + strings.Join(costGroupBy, ",")
	return query, costQuery, args, nil
}

func buildUsageAggregateSQL(filter store.UsageFactFilter, group store.UsageGroup) (string, []any, error) {
	query, _, args, err := buildUsageAggregateQueries(filter, group, 0, false)
	return query, args, err
}

type usageAggregateRow struct {
	aggregate store.UsageAggregate
	bucket    *time.Time
}

func (r *usageRepo) queryUsageAggregates(ctx context.Context, filter store.UsageFactFilter, group store.UsageGroup, bucket time.Duration, timeseries bool) ([]usageAggregateRow, error) {
	query, costQuery, args, err := buildUsageAggregateQueries(filter, group, bucket, timeseries)
	if err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]usageAggregateRow, 0)
	identities := map[string]int{}
	for rows.Next() {
		var item usageAggregateRow
		summary := &item.aggregate.Summary
		if err := rows.Scan(&item.aggregate.Key, &item.aggregate.Name, &item.aggregate.ModelConfigRef,
			&item.aggregate.Provider, &item.aggregate.Model, &item.bucket, &summary.InputTokens, &summary.OutputTokens,
			&summary.TotalTokens, &summary.ModelCalls, &summary.FinishedCalls, &summary.RunningCalls, &summary.PricedCalls,
			&summary.PartialCalls, &summary.UnpricedCalls, &summary.UsageUnavailableCalls, &summary.UsageInvalidCalls,
			&summary.CostCoverage, &summary.CoverageAvailable); err != nil {
			return nil, err
		}
		item.aggregate.Group = group
		item.aggregate.Summary.Costs = map[string]string{}
		identities[usageAggregateIdentity(item.aggregate, item.bucket)] = len(out)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	costRows, err := r.pool.Query(ctx, costQuery, args...)
	if err != nil {
		return nil, err
	}
	defer costRows.Close()
	for costRows.Next() {
		var aggregate store.UsageAggregate
		var bucket *time.Time
		var currency, amount string
		if err := costRows.Scan(&aggregate.Key, &aggregate.ModelConfigRef, &aggregate.Provider, &aggregate.Model, &bucket, &currency, &amount); err != nil {
			return nil, err
		}
		index, ok := identities[usageAggregateIdentity(aggregate, bucket)]
		if ok {
			out[index].aggregate.Summary.Costs[currency] = canonicalUsageCost(amount)
		}
	}
	return out, costRows.Err()
}

func usageAggregateIdentity(aggregate store.UsageAggregate, bucket *time.Time) string {
	bucketKey := ""
	if bucket != nil {
		bucketKey = bucket.UTC().Format(time.RFC3339Nano)
	}
	return strings.Join([]string{aggregate.Key, aggregate.ModelConfigRef, aggregate.Provider, aggregate.Model, bucketKey}, "\x00")
}

func canonicalUsageCost(amount string) string {
	if strings.Contains(amount, ".") {
		amount = strings.TrimRight(strings.TrimRight(amount, "0"), ".")
	}
	if amount == "" || amount == "-0" {
		return "0"
	}
	return amount
}

func (r *usageRepo) SummarizeUsage(ctx context.Context, filter store.UsageFactFilter) (store.UsageSummary, error) {
	rows, err := r.queryUsageAggregates(ctx, filter, "", 0, false)
	if err != nil {
		return store.UsageSummary{}, err
	}
	if len(rows) != 1 {
		return store.UsageSummary{}, fmt.Errorf("usage summary returned %d rows", len(rows))
	}
	return rows[0].aggregate.Summary, nil
}

func (r *usageRepo) AggregateUsage(ctx context.Context, filter store.UsageFactFilter, group store.UsageGroup) ([]store.UsageAggregate, error) {
	rows, err := r.queryUsageAggregates(ctx, filter, group, 0, false)
	if err != nil {
		return nil, err
	}
	out := make([]store.UsageAggregate, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.aggregate)
	}
	return out, nil
}

func (r *usageRepo) AggregateUsageTimeseries(ctx context.Context, filter store.UsageFactFilter, bucket time.Duration) ([]store.UsageBucket, error) {
	rows, err := r.queryUsageAggregates(ctx, filter, "", bucket, true)
	if err != nil {
		return nil, err
	}
	out := make([]store.UsageBucket, 0, len(rows))
	for _, row := range rows {
		if row.bucket != nil {
			out = append(out, store.UsageBucket{BucketStart: *row.bucket, Summary: row.aggregate.Summary})
		}
	}
	return out, nil
}
