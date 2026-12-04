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
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type usageQueryTrace struct {
	sql  string
	args []any
	rows int64
}

type usageQueryTracer struct {
	mu      sync.Mutex
	queries []usageQueryTrace
}

func (t *usageQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.queries = append(t.queries, usageQueryTrace{sql: data.SQL, args: data.Args})
	return ctx
}

func (t *usageQueryTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if data.Err == nil && len(t.queries) > 0 {
		t.queries[len(t.queries)-1].rows = data.CommandTag.RowsAffected()
	}
}

func TestUsageAggregationReturnsOnlyAggregateRows(t *testing.T) {
	dsn := os.Getenv("CONTROL_PLANE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("CONTROL_PLANE_TEST_POSTGRES_DSN not set; skipping postgres aggregation tracer")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	schema := fmt.Sprintf("usage_query_%x", time.Now().UnixNano())
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "DROP SCHEMA "+quoted+" CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	opened, err := store.Open(ctx, store.Config{Driver: store.DriverPostgres, PostgresDSN: u.String(), Retention: store.DefaultRetention()})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		input, output := int64(i+1), int64(2)
		fact := &store.UsageFact{
			Tenant: "tenant", Namespace: "ns", Source: "external", ExternalFactID: fmt.Sprintf("fact-%d", i),
			Granularity: store.UsageGranularityModelCall, RootAgentID: "agent", RootSessionID: "root",
			SessionID: fmt.Sprintf("session-%d", i%2), InvocationID: "invocation", ExecutionNodeID: "root",
			StartedAt: at.Add(time.Duration(i%2) * time.Hour), EndedAt: &at, InputTokens: &input, OutputTokens: &output,
			PricingStatus: "priced", EstimatedCost: "0.01", Currency: "USD", Revision: 1,
		}
		if err := opened.Usage().RecordUsageFact(ctx, fact); err != nil {
			t.Fatal(err)
		}
	}

	poolConfig, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		t.Fatal(err)
	}
	tracer := &usageQueryTracer{}
	poolConfig.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	repo := &usageRepo{pool: pool}
	filter := store.UsageFactFilter{Tenant: "tenant", Namespace: "ns", SessionID: "session-1", InvocationID: "invocation", ExecutionNodeID: "root"}
	if _, err := repo.SummarizeUsage(ctx, filter); err != nil {
		t.Fatal(err)
	}
	groups, err := repo.AggregateUsage(ctx, filter, store.UsageGroupSession)
	if err != nil || len(groups) != 1 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if _, err := repo.AggregateUsageTimeseries(ctx, filter, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, traced := range tracer.queries {
		if strings.Contains(traced.sql, "SELECT id, snapshot FROM usage_facts") || !strings.Contains(traced.sql, "SUM(") {
			t.Fatalf("non-aggregate query observed: %+v", traced)
		}
		if !strings.Contains(traced.sql, "sessionId") || !strings.Contains(traced.sql, "invocationId") {
			t.Fatalf("filters were not pushed down: %+v", traced)
		}
	}
}
