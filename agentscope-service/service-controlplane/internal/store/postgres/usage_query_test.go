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
	"strings"
	"testing"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

func TestUsageAggregateSQLPushesFiltersDownAndUsesGroupWhitelist(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	query, args, err := buildUsageAggregateSQL(store.UsageFactFilter{
		Tenant: "tenant", Namespace: "ns", RootSessionID: "root", SessionID: "session",
		InvocationID: "invocation", NodeID: "child", Scope: store.UsageScopeInclusive, Start: &start,
	}, store.UsageGroupSession)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"WITH RECURSIVE usage_descendants", "filtered AS", "aggregated AS", "GROUP BY", "SUM(",
		"snapshot->>'sessionId'", "snapshot->>'invocationId'", "parentExecutionNodeId", "started_at>=",
	} {
		if !strings.Contains(query, fragment) {
			t.Fatalf("aggregate SQL does not contain %q:\n%s", fragment, query)
		}
	}
	if strings.Contains(query, "SELECT id, snapshot FROM usage_facts") {
		t.Fatalf("aggregate SQL reads raw fact snapshots:\n%s", query)
	}
	for _, want := range []any{"tenant", "ns", "root", "session", "invocation", "child"} {
		found := false
		for _, arg := range args {
			if arg == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("parameter %q was not pushed down: %+v", want, args)
		}
	}
	if _, _, err := buildUsageAggregateSQL(store.UsageFactFilter{}, store.UsageGroup("snapshot")); err == nil {
		t.Fatal("dynamic group field was accepted")
	}
}

func TestUsageFilterSQLUsesExactJSONBFiltersAndIDCursor(t *testing.T) {
	conds, args := usageFilterSQL(store.UsageFactFilter{SessionID: "s", InvocationID: "i", ExecutionNodeID: "n", AfterID: 41})
	where := strings.Join(conds, " AND ")
	for _, fragment := range []string{"snapshot->>'sessionId'", "snapshot->>'invocationId'", "execution_node_id=", "id>"} {
		if !strings.Contains(where, fragment) {
			t.Fatalf("filter does not contain %q: %s", fragment, where)
		}
	}
	if len(args) != 4 || args[0] != "s" || args[1] != "i" || args[2] != "n" || args[3] != int64(41) {
		t.Fatalf("unexpected filter args: %+v", args)
	}
}

func TestUsageAggregateSQLUsesTerminalStatusWithoutEndedAt(t *testing.T) {
	query, _, err := buildUsageAggregateSQL(store.UsageFactFilter{}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"snapshot->>'endedAt' IS NOT NULL OR snapshot->>'callStatus' IN ('completed','failed','cancelled')",
		"snapshot->>'endedAt' IS NULL AND COALESCE(snapshot->>'callStatus','') NOT IN ('completed','failed','cancelled')",
	} {
		if !strings.Contains(query, fragment) {
			t.Fatalf("aggregate SQL does not contain %q:\n%s", fragment, query)
		}
	}
}

func TestUsageDirectSQLRequiresNonEmptyAttribution(t *testing.T) {
	conds, _ := usageFilterSQL(store.UsageFactFilter{Scope: store.UsageScopeDirect})
	where := strings.Join(conds, " AND ")
	for _, fragment := range []string{"execution_node_id IS NOT NULL", "root_session_id IS NOT NULL", "execution_node_id=root_session_id"} {
		if !strings.Contains(where, fragment) {
			t.Fatalf("direct filter does not contain %q: %s", fragment, where)
		}
	}
}

func TestUsageTreeSQLScopesTenantAndDeduplicatesCycles(t *testing.T) {
	prefix, args := usageTreePrefix(store.UsageFactFilter{Tenant: "tenant", NodeID: "root", Scope: store.UsageScopeInclusive})
	if !strings.Contains(prefix, "UNION\n") || strings.Contains(prefix, "UNION ALL") || !strings.Contains(prefix, "uf.tenant=$2") {
		t.Fatalf("recursive tree must deduplicate cycles and filter the tenant: %s", prefix)
	}
	if len(args) != 2 || args[0] != "root" || args[1] != "tenant" {
		t.Fatalf("unexpected tree args: %+v", args)
	}
}
