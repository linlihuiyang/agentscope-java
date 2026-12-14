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

package storetest

import (
	"context"
	"fmt"
	"math/big"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

func testUsageAggregation(t *testing.T, ctx context.Context, s store.Store) {
	tenant := "usage-aggregate-" + uuid.NewString()
	base := time.Date(2026, 2, 1, 0, 15, 0, 0, time.UTC)
	facts := make([]*store.UsageFact, 1005)
	for i := range facts {
		rootSession := fmt.Sprintf("root-%d", i%3)
		status := "priced"
		switch i % 10 {
		case 1:
			status = "partial"
		case 2:
			status = "unpriced"
		case 3:
			status = "usage_unavailable"
		case 4:
			status = "usage_invalid"
		}
		input := int64(i % 20)
		output := int64(i%10 + 1)
		fact := &store.UsageFact{
			Tenant: tenant, Namespace: "default", Source: "external", ExternalFactID: fmt.Sprintf("fact-%04d", i),
			Granularity: store.UsageGranularityModelCall, RootAgentID: fmt.Sprintf("agent-%d", i%2),
			RootAgentName: fmt.Sprintf("Agent %d", i%2), RootSessionID: rootSession,
			SessionID: fmt.Sprintf("session-%d", i%9), InvocationID: fmt.Sprintf("invocation-%d", i%7),
			ExecutionNodeID: fmt.Sprintf("node-%d", i%11), ParentExecutionNodeID: rootSession,
			Provider: fmt.Sprintf("provider-%d", i%2), Model: fmt.Sprintf("model-%d", i%4),
			StartedAt:   base.Add(time.Duration(i%4)*time.Hour + time.Duration(i%2)*30*time.Minute),
			InputTokens: &input, OutputTokens: &output, UsageProvided: i%2 == 0,
			PricingStatus: status, Revision: 1,
		}
		if i%5 == 0 {
			fact.ExecutionNodeID = rootSession
		}
		if i%6 == 0 {
			fact.ModelConfigRef = "config-0"
		}
		if i == 0 || i == 6 {
			input, output = 10, 5
			fact.InputTokens, fact.OutputTokens = &input, &output
		}
		if i%10 == 0 {
			fact.EndedAt = nil
		} else {
			ended := fact.StartedAt.Add(time.Minute)
			fact.EndedAt = &ended
		}
		if status == "partial" {
			fact.OutputTokens = nil
		}
		if status == "usage_unavailable" || status == "usage_invalid" {
			fact.InputTokens = nil
			fact.OutputTokens = nil
		}
		if status == "priced" {
			fact.Currency = "USD"
			fact.EstimatedCost = "0.01"
			if i%2 == 1 {
				fact.Currency = "EUR"
				fact.EstimatedCost = "0.02"
			}
		}
		if err := s.Usage().RecordUsageFact(ctx, fact); err != nil {
			t.Fatalf("record fact %d: %v", i, err)
		}
		facts[i] = fact
	}

	t.Run("SummaryOverOneThousandFacts", func(t *testing.T) {
		actual, err := s.Usage().SummarizeUsage(ctx, store.UsageFactFilter{Tenant: tenant})
		if err != nil {
			t.Fatal(err)
		}
		assertUsageSummary(t, actual, expectedUsageSummary(facts))
		if len(facts) <= 1000 {
			t.Fatal("contract must exceed one legacy page")
		}
	})

	t.Run("AgentDirectAndInclusive", func(t *testing.T) {
		for _, scope := range []string{store.UsageScopeInclusive, store.UsageScopeDirect} {
			actual, err := s.Usage().AggregateUsage(ctx, store.UsageFactFilter{Tenant: tenant, Scope: scope}, store.UsageGroupAgent)
			if err != nil {
				t.Fatal(err)
			}
			selected := selectUsageFacts(facts, func(fact *store.UsageFact) bool {
				return scope != store.UsageScopeDirect || fact.ExecutionNodeID == fact.RootSessionID
			})
			expected := expectedUsageGroups(selected, store.UsageGroupAgent)
			assertUsageGroups(t, actual, expected)
		}
	})

	t.Run("ModelSessionAndInvocationGroups", func(t *testing.T) {
		for _, group := range []store.UsageGroup{store.UsageGroupModel, store.UsageGroupSession, store.UsageGroupInvocation} {
			actual, err := s.Usage().AggregateUsage(ctx, store.UsageFactFilter{Tenant: tenant}, group)
			if err != nil {
				t.Fatalf("%s: %v", group, err)
			}
			assertUsageGroups(t, actual, expectedUsageGroups(facts, group))
		}
	})

	t.Run("HourlyTimeseries", func(t *testing.T) {
		actual, err := s.Usage().AggregateUsageTimeseries(ctx, store.UsageFactFilter{Tenant: tenant}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		expected := map[time.Time][]*store.UsageFact{}
		for _, fact := range facts {
			key := fact.StartedAt.UTC().Truncate(time.Hour)
			expected[key] = append(expected[key], fact)
		}
		if len(actual) != len(expected) {
			t.Fatalf("bucket count = %d, want %d", len(actual), len(expected))
		}
		for i, bucket := range actual {
			if i > 0 && bucket.BucketStart.Before(actual[i-1].BucketStart) {
				t.Fatalf("buckets are not chronological: %+v", actual)
			}
			assertUsageSummary(t, bucket.Summary, expectedUsageSummary(expected[bucket.BucketStart]))
		}
	})

	t.Run("SessionInvocationAndExactNodeFilters", func(t *testing.T) {
		filter := store.UsageFactFilter{Tenant: tenant, SessionID: "session-2", InvocationID: "invocation-3", ExecutionNodeID: "node-4"}
		actual, err := s.Usage().SummarizeUsage(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		selected := selectUsageFacts(facts, func(fact *store.UsageFact) bool {
			return fact.SessionID == filter.SessionID && fact.InvocationID == filter.InvocationID && fact.ExecutionNodeID == filter.ExecutionNodeID
		})
		if len(selected) == 0 {
			t.Fatal("combined filter contract has no fixture facts")
		}
		assertUsageSummary(t, actual, expectedUsageSummary(selected))
	})

	t.Run("TerminalStatusWithoutEndedAt", func(t *testing.T) {
		terminalTenant := tenant + "-terminal"
		fixtures := []struct {
			id, callStatus, pricingStatus string
			input                         int64
		}{
			{id: "completed", callStatus: "completed", pricingStatus: "priced", input: 1},
			{id: "failed", callStatus: "failed", pricingStatus: "unpriced", input: 2},
			{id: "cancelled", callStatus: "cancelled", pricingStatus: "partial", input: 4},
			{id: "running", callStatus: "in_progress", pricingStatus: "priced", input: 8},
		}
		for _, item := range fixtures {
			input := item.input
			fact := &store.UsageFact{
				Tenant: terminalTenant, Namespace: "default", Source: "external", ExternalFactID: item.id,
				Granularity: store.UsageGranularityModelCall, RootAgentID: "agent", RootSessionID: "root",
				SessionID: "session", InvocationID: item.id, ExecutionNodeID: "root", StartedAt: base,
				CallStatus: item.callStatus, InputTokens: &input, PricingStatus: item.pricingStatus, Revision: 1,
			}
			if item.id == "completed" {
				fact.EstimatedCost, fact.Currency = "1", "USD"
			}
			if err := s.Usage().RecordUsageFact(ctx, fact); err != nil {
				t.Fatal(err)
			}
		}
		expected := store.UsageSummary{
			InputTokens: 15, TotalTokens: 15, Costs: map[string]string{"USD": "1"}, ModelCalls: 4,
			FinishedCalls: 3, RunningCalls: 1, PricedCalls: 1, PartialCalls: 1, UnpricedCalls: 1,
			CostCoverage: float64(1) / 3, CoverageAvailable: true,
		}
		filter := store.UsageFactFilter{Tenant: terminalTenant}
		actual, err := s.Usage().SummarizeUsage(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		assertUsageSummary(t, actual, expected)
		groups, err := s.Usage().AggregateUsage(ctx, filter, store.UsageGroupExecutionNode)
		if err != nil || len(groups) != 1 {
			t.Fatalf("terminal execution node groups = %+v, %v", groups, err)
		}
		assertUsageSummary(t, groups[0].Summary, expected)
		buckets, err := s.Usage().AggregateUsageTimeseries(ctx, filter, time.Hour)
		if err != nil || len(buckets) != 1 {
			t.Fatalf("terminal buckets = %+v, %v", buckets, err)
		}
		assertUsageSummary(t, buckets[0].Summary, expected)
	})

	t.Run("DirectScopeExcludesEmptyAttribution", func(t *testing.T) {
		directTenant := tenant + "-empty-attribution"
		fixtures := []struct {
			id, root, node string
			input          int64
		}{
			{id: "root", root: "root", node: "root", input: 1},
			{id: "both-empty", input: 2},
			{id: "node-empty", root: "root", input: 4},
			{id: "root-empty", node: "node", input: 8},
		}
		for _, item := range fixtures {
			input := item.input
			fact := &store.UsageFact{
				Tenant: directTenant, Namespace: "default", Source: "external", ExternalFactID: item.id,
				Granularity: store.UsageGranularityModelCall, RootAgentID: "agent", RootSessionID: item.root,
				SessionID: "session", InvocationID: item.id, ExecutionNodeID: item.node, StartedAt: base,
				EndedAt: &base, CallStatus: "completed", InputTokens: &input, PricingStatus: "unpriced", Revision: 1,
			}
			if err := s.Usage().RecordUsageFact(ctx, fact); err != nil {
				t.Fatal(err)
			}
		}
		filter := store.UsageFactFilter{Tenant: directTenant, Scope: store.UsageScopeDirect}
		actual, err := s.Usage().SummarizeUsage(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		expected := store.UsageSummary{
			InputTokens: 1, TotalTokens: 1, Costs: map[string]string{}, ModelCalls: 1,
			FinishedCalls: 1, UnpricedCalls: 1, CoverageAvailable: true,
		}
		assertUsageSummary(t, actual, expected)
		groups, err := s.Usage().AggregateUsage(ctx, filter, store.UsageGroupExecutionNode)
		if err != nil {
			t.Fatal(err)
		}
		assertUsageGroups(t, groups, []store.UsageAggregate{{Group: store.UsageGroupExecutionNode, Key: "root", Summary: expected}})
	})
}

func testUsageExecutionTreeScope(t *testing.T, ctx context.Context, s store.Store) {
	tenant := "usage-tree-" + uuid.NewString()
	at := time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC)
	type fixture struct {
		externalID, id, parent, root, tenant string
		input                                int64
		placeholder                          bool
	}
	fixtures := []fixture{
		{id: "root-a", root: "root-a", input: 1},
		{id: "child", parent: "root-a", root: "root-a", input: 2},
		{id: "middle", parent: "child", root: "root-a", placeholder: true},
		{id: "leaf", parent: "middle", root: "root-a", input: 4},
		{id: "sibling", parent: "root-a", root: "root-a", input: 8},
		{id: "root-b", root: "root-b", input: 16},
		{id: "cycle-a", parent: "child", root: "root-a", placeholder: true},
		{id: "cycle-b", parent: "cycle-a", root: "root-a", placeholder: true},
		{externalID: "cycle-back-edge", id: "cycle-a", parent: "cycle-b", root: "root-a", placeholder: true},
		{tenant: tenant + "-other", id: "child", parent: "root-a", root: "root-a", input: 32},
		{tenant: tenant + "-other", id: "leaf", parent: "child", root: "root-a", input: 64},
	}
	facts := make([]*store.UsageFact, 0, len(fixtures))
	for _, item := range fixtures {
		input := item.input
		externalID := item.externalID
		if externalID == "" {
			externalID = item.id
		}
		factTenant := item.tenant
		if factTenant == "" {
			factTenant = tenant
		}
		fact := &store.UsageFact{
			Tenant: factTenant, Namespace: "default", Source: "external", ExternalFactID: externalID,
			Granularity: store.UsageGranularityModelCall, RootAgentID: "agent", RootAgentName: "Root",
			RootSessionID: item.root, SessionID: externalID + "-session", InvocationID: externalID + "-invocation",
			ExecutionNodeID: item.id, ParentExecutionNodeID: item.parent, StartedAt: at, EndedAt: &at,
			PricingStatus: "unpriced", Revision: 1,
		}
		if !item.placeholder {
			fact.InputTokens = &input
		} else {
			fact.Granularity = "execution_node"
		}
		if err := s.Usage().RecordUsageFact(ctx, fact); err != nil {
			t.Fatal(err)
		}
		facts = append(facts, fact)
	}

	for _, test := range []struct {
		name, node, scope string
		nodeIDs           []string
		input             int64
	}{
		{name: "NodeDirect", node: "child", scope: store.UsageScopeDirect, nodeIDs: []string{"child"}, input: 2},
		{name: "NodeInclusiveThroughFactlessUsageMiddleAndCycle", node: "child", scope: store.UsageScopeInclusive, nodeIDs: []string{"child", "middle", "leaf", "cycle-a", "cycle-b"}, input: 6},
		{name: "NodeLeaf", node: "leaf", scope: store.UsageScopeInclusive, nodeIDs: []string{"leaf"}, input: 4},
		{name: "EmptyNodeSeed", node: "missing", scope: store.UsageScopeInclusive, input: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			filter := store.UsageFactFilter{Tenant: tenant, RootAgentID: "agent", NodeID: test.node, Scope: test.scope}
			actual, err := s.Usage().SummarizeUsage(ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			if actual.InputTokens != test.input {
				t.Fatalf("input = %d, want %d: %+v", actual.InputTokens, test.input, actual)
			}
			selected := selectUsageFacts(facts, func(fact *store.UsageFact) bool {
				if fact.Tenant != tenant {
					return false
				}
				for _, id := range test.nodeIDs {
					if fact.ExecutionNodeID == id {
						return true
					}
				}
				return false
			})
			groups, err := s.Usage().AggregateUsage(ctx, filter, store.UsageGroupExecutionNode)
			if err != nil {
				t.Fatal(err)
			}
			assertUsageGroups(t, groups, expectedUsageGroups(selected, store.UsageGroupExecutionNode))
		})
	}

	t.Run("OtherTenantSameNodeNames", func(t *testing.T) {
		filter := store.UsageFactFilter{Tenant: tenant + "-other", RootAgentID: "agent", NodeID: "child", Scope: store.UsageScopeInclusive}
		actual, err := s.Usage().SummarizeUsage(ctx, filter)
		if err != nil || actual.InputTokens != 96 {
			t.Fatalf("other tenant inclusive input = %d, want 96: %+v, %v", actual.InputTokens, actual, err)
		}
	})

	for _, test := range []struct {
		scope string
		input int64
	}{
		{scope: store.UsageScopeDirect, input: 17},
		{scope: store.UsageScopeInclusive, input: 31},
	} {
		actual, err := s.Usage().SummarizeUsage(ctx, store.UsageFactFilter{Tenant: tenant, RootAgentID: "agent", Scope: test.scope})
		if err != nil {
			t.Fatal(err)
		}
		if actual.InputTokens != test.input {
			t.Fatalf("agent %s input = %d, want %d", test.scope, actual.InputTokens, test.input)
		}
	}
	for _, scope := range []string{store.UsageScopeDirect, store.UsageScopeInclusive} {
		exact, err := s.Usage().SummarizeUsage(ctx, store.UsageFactFilter{Tenant: tenant, ExecutionNodeID: "child", Scope: scope})
		if err != nil || exact.InputTokens != 2 {
			t.Fatalf("executionNodeId must remain exact for %s: %+v, %v", scope, exact, err)
		}
	}
}

func testUsageFactCursorPagination(t *testing.T, ctx context.Context, s store.Store) {
	tenant := "usage-page-" + uuid.NewString()
	base := time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC)
	want := make(map[int64]bool)
	for i := 0; i < 9; i++ {
		fact := &store.UsageFact{
			Tenant: tenant, Namespace: "default", Source: "external", ExternalFactID: fmt.Sprintf("fact-%d", i),
			Granularity: store.UsageGranularityModelCall, RootAgentID: "agent", RootSessionID: "root",
			SessionID: []string{"root", "child-a", "child-b"}[i%3], InvocationID: fmt.Sprintf("invocation-%d", i%4),
			ExecutionNodeID: fmt.Sprintf("node-%d", i%3), StartedAt: base.Add(time.Duration((8-i)%3) * time.Hour),
			Revision: 1,
		}
		if i >= 6 {
			fact.StartedAt = base
		}
		if err := s.Usage().RecordUsageFact(ctx, fact); err != nil {
			t.Fatal(err)
		}
		want[fact.ID] = true
	}
	filter := store.UsageFactFilter{Tenant: tenant, RootSessionID: "root", Limit: 2}
	pages := 0
	for {
		page, err := s.Usage().ListUsageFactPage(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if len(page.Items) > filter.Limit || len(page.Items) == 0 {
			t.Fatalf("invalid page size: %+v", page)
		}
		var previous int64
		for _, fact := range page.Items {
			if fact.ID <= previous || !want[fact.ID] {
				t.Fatalf("unordered, duplicate, or unfiltered fact: %+v", page.Items)
			}
			delete(want, fact.ID)
			previous = fact.ID
		}
		if !page.HasMore {
			if page.NextAfterID != 0 {
				t.Fatalf("terminal cursor = %d", page.NextAfterID)
			}
			break
		}
		if page.NextAfterID != page.Items[len(page.Items)-1].ID {
			t.Fatalf("next cursor is not the last ID: %+v", page)
		}
		filter.AfterID = page.NextAfterID
	}
	if pages < 3 || len(want) != 0 {
		t.Fatalf("pages = %d, missing IDs = %+v", pages, want)
	}

	for _, filter := range []store.UsageFactFilter{
		{Tenant: tenant, SessionID: "child-a"},
		{Tenant: tenant, InvocationID: "invocation-2"},
		{Tenant: tenant, ExecutionNodeID: "node-1"},
		{Tenant: tenant, SessionID: "child-a", InvocationID: "invocation-2", ExecutionNodeID: "node-1"},
	} {
		page, err := s.Usage().ListUsageFactPage(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, fact := range page.Items {
			if filter.SessionID != "" && fact.SessionID != filter.SessionID ||
				filter.InvocationID != "" && fact.InvocationID != filter.InvocationID ||
				filter.ExecutionNodeID != "" && fact.ExecutionNodeID != filter.ExecutionNodeID {
				t.Fatalf("filter leaked fact %+v for %+v", fact, filter)
			}
		}
	}
}

func testUsagePricePriorityAndValidation(t *testing.T, ctx context.Context, s store.Store) {
	tenant := "usage-price-" + uuid.NewString()
	at := time.Date(2026, 2, 4, 0, 0, 0, 0, time.UTC)
	prices := []store.PriceVersion{
		{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "4", OutputRate: "4", EffectiveFrom: at.Add(-time.Hour)},
		{Scope: "tenant", Tenant: tenant, Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "3", OutputRate: "3", EffectiveFrom: at.Add(-time.Hour)},
		{Scope: "platform", ModelConfigRef: "config", Currency: "USD", InputRate: "2", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)},
		{Scope: "tenant", Tenant: tenant, ModelConfigRef: "config", Currency: "USD", InputRate: "1", OutputRate: "1", EffectiveFrom: at.Add(-time.Hour)},
	}
	for i := range prices {
		if err := s.Usage().AddPriceVersion(ctx, &prices[i]); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		tenant, config, want string
	}{
		{tenant: tenant, config: "config", want: "1"},
		{tenant: tenant, want: "3"},
		{tenant: "other", config: "config", want: "2"},
		{tenant: "other", want: "4"},
	} {
		price, _, err := s.Usage().ResolvePriceVersion(ctx, test.tenant, test.config, "openai", "gpt", at)
		if err != nil || price.InputRate != test.want {
			t.Fatalf("price for %+v = %+v, %v; want %s", test, price, err, test.want)
		}
	}
	invalid := store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "-1", OutputRate: "2", EffectiveFrom: at}
	if err := s.Usage().AddPriceVersion(ctx, &invalid); err == nil {
		t.Fatal("negative rate was accepted")
	}
}

// testUsageAgentDisplayName pins the Agent group display-name contract across
// adapters. PostgreSQL resolves it with
// COALESCE(MAX(NULLIF(snapshot->>'rootAgentName',”)),”); Memory and the
// shared oracle must agree on the lexicographically greatest non-empty name,
// and an all-empty group must resolve to the empty string.
func testUsageAgentDisplayName(t *testing.T, ctx context.Context, s store.Store) {
	tenant := "usage-agent-name-" + uuid.NewString()
	at := time.Date(2026, 2, 5, 0, 0, 0, 0, time.UTC)
	fixtures := []struct {
		externalID, agentID, name string
	}{
		{"f-zebra", "agent-x", "Zebra"},
		{"f-empty", "agent-x", ""},
		{"f-alpha", "agent-x", "Alpha"},
		{"f-mike", "agent-x", "Mike"},
		{"f-all-empty-a", "agent-empty", ""},
		{"f-all-empty-b", "agent-empty", ""},
		{"f-unattributed-empty", "", ""},
		{"f-unattributed-named", "", "Unattributed Name"},
	}
	facts := make([]*store.UsageFact, 0, len(fixtures))
	for _, item := range fixtures {
		input := int64(1)
		fact := &store.UsageFact{
			Tenant: tenant, Namespace: "default", Source: "external", ExternalFactID: item.externalID,
			Granularity: store.UsageGranularityModelCall, RootAgentID: item.agentID, RootAgentName: item.name,
			RootSessionID: "root", SessionID: item.externalID, InvocationID: item.externalID,
			ExecutionNodeID: "root", StartedAt: at, EndedAt: &at,
			InputTokens: &input, PricingStatus: "unpriced", Revision: 1,
		}
		if err := s.Usage().RecordUsageFact(ctx, fact); err != nil {
			t.Fatal(err)
		}
		facts = append(facts, fact)
	}
	groups, err := s.Usage().AggregateUsage(ctx, store.UsageFactFilter{Tenant: tenant}, store.UsageGroupAgent)
	if err != nil {
		t.Fatal(err)
	}
	assertUsageGroups(t, groups, expectedUsageGroups(facts, store.UsageGroupAgent))

	if len(groups) != 3 {
		t.Fatalf("agent group count = %d, want 3: %+v", len(groups), groups)
	}
	byKey := map[string]string{}
	for _, group := range groups {
		byKey[group.Key] = group.Name
	}
	for key, want := range map[string]string{
		"agent-x":      "Zebra",
		"agent-empty":  "",
		"unattributed": "Unattributed Name",
	} {
		if got := byKey[key]; got != want {
			t.Fatalf("agent group %q name = %q, want %q", key, got, want)
		}
	}
}

func selectUsageFacts(facts []*store.UsageFact, match func(*store.UsageFact) bool) []*store.UsageFact {
	out := make([]*store.UsageFact, 0)
	for _, fact := range facts {
		if match(fact) {
			out = append(out, fact)
		}
	}
	return out
}

func expectedUsageGroups(facts []*store.UsageFact, group store.UsageGroup) []store.UsageAggregate {
	grouped := map[string][]*store.UsageFact{}
	fields := map[string]store.UsageAggregate{}
	for _, fact := range facts {
		aggregate := store.UsageAggregate{Group: group}
		switch group {
		case store.UsageGroupAgent:
			aggregate.Key = fact.RootAgentID
			if aggregate.Key == "" {
				aggregate.Key = "unattributed"
			}
			aggregate.Name = fact.RootAgentName
		case store.UsageGroupModel:
			aggregate.ModelConfigRef, aggregate.Provider, aggregate.Model = fact.ModelConfigRef, fact.Provider, fact.Model
			aggregate.Key = fact.ModelConfigRef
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
		identity := aggregate.Key + "\x00" + aggregate.ModelConfigRef + "\x00" + aggregate.Provider + "\x00" + aggregate.Model
		grouped[identity] = append(grouped[identity], fact)
		current := fields[identity]
		current.Group, current.Key = group, aggregate.Key
		current.ModelConfigRef, current.Provider, current.Model = aggregate.ModelConfigRef, aggregate.Provider, aggregate.Model
		// Match the PostgreSQL group name rule for Agent aggregates:
		// COALESCE(MAX(NULLIF(snapshot->>'rootAgentName','')),'').
		if group == store.UsageGroupAgent && aggregate.Name != "" && aggregate.Name > current.Name {
			current.Name = aggregate.Name
		}
		fields[identity] = current
	}
	out := make([]store.UsageAggregate, 0, len(grouped))
	for identity, items := range grouped {
		aggregate := fields[identity]
		aggregate.Summary = expectedUsageSummary(items)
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
	return out
}

func expectedUsageSummary(facts []*store.UsageFact) store.UsageSummary {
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
			finished := fact.EndedAt != nil || fact.CallStatus == "completed" || fact.CallStatus == "failed" || fact.CallStatus == "cancelled"
			if !finished {
				result.RunningCalls++
			} else {
				result.FinishedCalls++
				if fact.PricingStatus == "priced" {
					result.PricedCalls++
				}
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
		case "priced":
			if fact.EstimatedCost != "" && fact.Currency != "" {
				amount, ok := new(big.Rat).SetString(fact.EstimatedCost)
				if !ok {
					continue
				}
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
		text := amount.FloatString(12)
		if strings.Contains(text, ".") {
			text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
		}
		result.Costs[currency] = text
	}
	return result
}

func assertUsageGroups(t *testing.T, actual, expected []store.UsageAggregate) {
	t.Helper()
	if len(actual) != len(expected) {
		t.Fatalf("group count = %d, want %d\nactual: %+v", len(actual), len(expected), actual)
	}
	for i := range expected {
		if actual[i].Key != expected[i].Key || actual[i].Name != expected[i].Name ||
			actual[i].ModelConfigRef != expected[i].ModelConfigRef || actual[i].Provider != expected[i].Provider || actual[i].Model != expected[i].Model {
			t.Fatalf("group %d = %+v, want %+v", i, actual[i], expected[i])
		}
		assertUsageSummary(t, actual[i].Summary, expected[i].Summary)
	}
}

func assertUsageSummary(t *testing.T, actual, expected store.UsageSummary) {
	t.Helper()
	actual.AsOf, expected.AsOf = time.Time{}, time.Time{}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("summary mismatch\nactual: %+v\nwant:   %+v", actual, expected)
	}
}
