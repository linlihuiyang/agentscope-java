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

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/usage"
)

func usageRequest(t *testing.T, server *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("X-Test-User", "admin")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, req)
	return w
}

func recordUsageFacts(t *testing.T, server *Server, facts ...*store.UsageFact) {
	t.Helper()
	for _, fact := range facts {
		if err := server.store.Usage().RecordUsageFact(context.Background(), fact); err != nil {
			t.Fatalf("record %s: %v", fact.ExternalFactID, err)
		}
	}
}

func usageGroupFact(id, agent, session, invocation, node, parent, provider, model string, input int64) *store.UsageFact {
	at := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	zero := int64(0)
	return &store.UsageFact{
		Tenant: "default", Namespace: "default", Source: "external", ExternalFactID: id,
		Granularity: store.UsageGranularityModelCall, RootAgentID: agent, RootAgentName: agent,
		RootSessionID: "root", SessionID: session, InvocationID: invocation,
		ExecutionNodeID: node, ParentExecutionNodeID: parent,
		Provider: provider, Model: model, StartedAt: at, EndedAt: &at, CallStatus: "completed",
		InputTokens: &input, OutputTokens: &zero, PricingStatus: "unpriced", Revision: 1,
	}
}

type usageNodeResponse struct {
	ExecutionNodeID string             `json:"executionNodeId"`
	Summary         store.UsageSummary `json:"summary"`
}

type usageItemsResponse struct {
	Items []struct {
		ID             int64              `json:"id"`
		Key            string             `json:"key"`
		AgentID        string             `json:"agentId"`
		Provider       string             `json:"provider"`
		Model          string             `json:"model"`
		ModelConfigRef string             `json:"modelConfigRef"`
		SessionID      string             `json:"sessionId"`
		InvocationID   string             `json:"invocationId"`
		Summary        store.UsageSummary `json:"summary"`
	} `json:"items"`
	HasMore          bool                `json:"hasMore"`
	NextAfterID      int64               `json:"nextAfterId"`
	AsOf             string              `json:"asOf"`
	DirectSummary    store.UsageSummary  `json:"directSummary"`
	InclusiveSummary store.UsageSummary  `json:"inclusiveSummary"`
	Nodes            []usageNodeResponse `json:"nodes"`
}

func decodeUsageItems(t *testing.T, w *httptest.ResponseRecorder) usageItemsResponse {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out usageItemsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	return out
}

func TestUsageModelSessionInvocationEndpoints(t *testing.T) {
	server := usageTestServer(t)
	recordUsageFacts(t, server,
		usageGroupFact("f0", "agent-a", "session-1", "invocation-1", "root", "", "openai", "gpt", 1),
		usageGroupFact("f1", "agent-a", "session-1", "invocation-2", "root", "", "openai", "gpt", 2),
		usageGroupFact("f2", "agent-b", "session-2", "invocation-1", "root", "", "anthropic", "claude", 4),
		usageGroupFact("f3", "agent-b", "session-2", "invocation-2", "root", "", "anthropic", "claude", 8),
	)

	models := decodeUsageItems(t, usageRequest(t, server, http.MethodGet, "/api/v1/usage/models", ""))
	if len(models.Items) != 2 || models.Items[0].Provider == "" || models.Items[0].Summary.TotalTokens == 0 {
		t.Fatalf("models = %+v", models.Items)
	}
	sessions := decodeUsageItems(t, usageRequest(t, server, http.MethodGet, "/api/v1/usage/sessions", ""))
	if len(sessions.Items) != 2 || sessions.Items[0].SessionID == "" {
		t.Fatalf("sessions = %+v", sessions.Items)
	}
	invocations := decodeUsageItems(t, usageRequest(t, server, http.MethodGet, "/api/v1/usage/invocations", ""))
	if len(invocations.Items) != 2 || invocations.Items[0].InvocationID == "" {
		t.Fatalf("invocations = %+v", invocations.Items)
	}
	facts := decodeUsageItems(t, usageRequest(t, server, http.MethodGet, "/api/v1/usage/facts?limit=2", ""))
	if len(facts.Items) != 2 || !facts.HasMore || facts.NextAfterID != facts.Items[1].ID || facts.AsOf == "" {
		t.Fatalf("facts = %+v", facts)
	}
}

// usageFilterSpy records the exact filter a handler passes to the application service.
type usageFilterSpy struct {
	store.UsageRepository
	filter store.UsageFactFilter
	group  store.UsageGroup
	calls  int
}

func (s *usageFilterSpy) SummarizeUsage(_ context.Context, filter store.UsageFactFilter) (store.UsageSummary, error) {
	s.filter, s.calls = filter, s.calls+1
	return store.UsageSummary{Costs: map[string]string{}}, nil
}

func (s *usageFilterSpy) AggregateUsage(_ context.Context, filter store.UsageFactFilter, group store.UsageGroup) ([]store.UsageAggregate, error) {
	s.filter, s.group, s.calls = filter, group, s.calls+1
	return nil, nil
}

func (s *usageFilterSpy) UsageProjectorAsOf(context.Context) (time.Time, error) {
	return time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), nil
}

func TestUsageWhitelistFiltersReachApplicationService(t *testing.T) {
	server := usageTestServer(t)
	spy := &usageFilterSpy{}
	server.usageSvc = usage.NewService(spy)
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	end := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	path := "/api/v1/usage/summary?tenant=t1&namespace=ns&agentId=a&rootSessionId=rs&sessionId=s" +
		"&invocationId=i&executionNodeId=n&nodeId=nd&scope=inclusive&modelConfigRef=cfg&provider=p&model=m" +
		"&granularity=model_call&pricingStatus=priced&limit=7&afterId=3&start=" + start + "&end=" + end
	if w := usageRequest(t, server, http.MethodGet, path, ""); w.Code != http.StatusOK {
		t.Fatalf("summary status=%d body=%s", w.Code, w.Body.String())
	}
	if spy.calls != 1 {
		t.Fatalf("summary calls = %d", spy.calls)
	}
	f := spy.filter
	if f.Tenant != "t1" || f.Namespace != "ns" || f.RootAgentID != "a" || f.RootSessionID != "rs" ||
		f.SessionID != "s" || f.InvocationID != "i" || f.ExecutionNodeID != "n" || f.NodeID != "nd" ||
		f.Scope != store.UsageScopeInclusive || f.ModelConfigRef != "cfg" || f.Provider != "p" || f.Model != "m" ||
		f.Granularity != "model_call" || f.PricingStatus != "priced" || f.Limit != 7 || f.AfterID != 3 ||
		f.Start == nil || !f.Start.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) ||
		f.End == nil || !f.End.Equal(time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("filter = %+v", f)
	}

	w := usageRequest(t, server, http.MethodGet, "/api/v1/usage/models?agentId=a&nodeId=nd&scope=inclusive", "")
	if w.Code != http.StatusOK {
		t.Fatalf("models status=%d body=%s", w.Code, w.Body.String())
	}
	if spy.group != store.UsageGroupModel || spy.filter.RootAgentID != "a" || spy.filter.NodeID != "nd" ||
		spy.filter.Scope != store.UsageScopeInclusive {
		t.Fatalf("model aggregation filter = %+v group=%s", spy.filter, spy.group)
	}
}

func TestUsageRejectsInvalidCursorLimitAndScope(t *testing.T) {
	server := usageTestServer(t)
	for _, path := range []string{
		"/api/v1/usage/summary?afterId=abc",
		"/api/v1/usage/summary?afterId=-1",
		"/api/v1/usage/summary?limit=0",
		"/api/v1/usage/summary?limit=1001",
		"/api/v1/usage/summary?limit=abc",
		"/api/v1/usage/summary?scope=unknown",
		"/api/v1/usage/summary?start=not-a-date",
		"/api/v1/usage/summary?end=not-a-date",
		"/api/v1/usage/facts?afterId=-5",
		"/api/v1/usage/facts?limit=1001",
	} {
		w := usageRequest(t, server, http.MethodGet, path, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d body = %s", path, w.Code, w.Body.String())
		}
	}
	if w := usageRequest(t, server, http.MethodGet, "/api/v1/usage/summary?limit=1000&afterId=0&scope=direct", ""); w.Code != http.StatusOK {
		t.Fatalf("boundary status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestUsageFactCursorPaginatesWithoutDuplicates(t *testing.T) {
	server := usageTestServer(t)
	facts := make([]*store.UsageFact, 0, 9)
	for i := 0; i < 9; i++ {
		fact := usageGroupFact(fmt.Sprintf("page-%d", i), "agent", "session", "invocation", "root", "", "openai", "gpt", int64(i+1))
		if i >= 6 {
			fact.StartedAt = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		} else {
			fact.StartedAt = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration((8-i)%3) * time.Hour)
		}
		facts = append(facts, fact)
	}
	recordUsageFacts(t, server, facts...)
	seen := map[int64]bool{}
	after := int64(0)
	pages := 0
	for {
		page := decodeUsageItems(t, usageRequest(t, server, http.MethodGet,
			fmt.Sprintf("/api/v1/usage/facts?limit=2&afterId=%d", after), ""))
		pages++
		if len(page.Items) == 0 || len(page.Items) > 2 {
			t.Fatalf("page %d size = %d", pages, len(page.Items))
		}
		var previous int64
		for _, item := range page.Items {
			if item.ID <= previous || item.ID <= after || seen[item.ID] {
				t.Fatalf("page %d unordered/duplicate fact %d (previous=%d after=%d)", pages, item.ID, previous, after)
			}
			seen[item.ID] = true
			previous = item.ID
		}
		if !page.HasMore {
			if page.NextAfterID != 0 {
				t.Fatalf("terminal cursor = %d", page.NextAfterID)
			}
			break
		}
		if page.NextAfterID != previous {
			t.Fatalf("page %d cursor %d != last id %d", pages, page.NextAfterID, previous)
		}
		after = page.NextAfterID
	}
	if pages < 3 || len(seen) != len(facts) {
		t.Fatalf("pages = %d, seen = %d, want %d", pages, len(seen), len(facts))
	}
}

func TestUsageAgentTreeReturnsDirectInclusiveAndPagedFacts(t *testing.T) {
	server := usageTestServer(t)
	recordUsageFacts(t, server,
		usageGroupFact("root-fact", "agent", "root", "inv-root", "root", "", "openai", "gpt", 1),
		usageGroupFact("child-fact", "agent", "child", "inv-child", "child", "root", "openai", "gpt", 2),
		usageGroupFact("leaf-fact", "agent", "leaf", "inv-leaf", "leaf", "child", "openai", "gpt", 4),
		usageGroupFact("sibling-fact", "agent", "sibling", "inv-sib", "sibling", "root", "openai", "gpt", 8),
	)
	tree := decodeUsageItems(t, usageRequest(t, server, http.MethodGet, "/api/v1/usage/agents/agent/tree?limit=2", ""))
	if tree.DirectSummary.TotalTokens != 1 || tree.InclusiveSummary.TotalTokens != 15 {
		t.Fatalf("direct=%d inclusive=%d", tree.DirectSummary.TotalTokens, tree.InclusiveSummary.TotalTokens)
	}
	if len(tree.Nodes) != 4 || len(tree.Items) != 2 || !tree.HasMore || tree.NextAfterID == 0 || tree.AsOf == "" {
		t.Fatalf("nodes=%d items=%d hasMore=%v cursor=%d asOf=%q", len(tree.Nodes), len(tree.Items), tree.HasMore, tree.NextAfterID, tree.AsOf)
	}

	// A node with scope=inclusive covers the whole subtree (child + leaf = 6),
	// while direct is the selected node alone (2); each fact is counted once.
	subtree := decodeUsageItems(t, usageRequest(t, server, http.MethodGet,
		"/api/v1/usage/agents/agent/tree?nodeId=child&scope=inclusive", ""))
	if subtree.InclusiveSummary.TotalTokens != 6 || subtree.DirectSummary.TotalTokens != 2 || len(subtree.Nodes) != 2 {
		t.Fatalf("subtree inclusive=%d direct=%d nodes=%d", subtree.InclusiveSummary.TotalTokens, subtree.DirectSummary.TotalTokens, len(subtree.Nodes))
	}
}

// priceRepoSpy proves the application service orchestrates price creation and
// unpriced repricing, and that a failed reprice keeps the created price retryable.
type priceRepoSpy struct {
	store.UsageRepository
	prices     []store.PriceVersion
	listCalls  int
	failNext   bool
	lastFilter store.UsageFactFilter
}

func (r *priceRepoSpy) AddPriceVersion(_ context.Context, price *store.PriceVersion) error {
	price.ID = int64(len(r.prices) + 1)
	r.prices = append(r.prices, *price)
	return nil
}

func (r *priceRepoSpy) ListUsageFacts(_ context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	r.listCalls++
	r.lastFilter = filter
	if r.failNext {
		r.failNext = false
		return nil, errors.New("reprice unavailable")
	}
	return nil, nil
}

func TestUsagePriceServiceOrchestratesRepriceAndKeepsPriceOnFailure(t *testing.T) {
	server := usageTestServer(t)
	spy := &priceRepoSpy{failNext: true}
	server.usageSvc = usage.NewService(spy)
	body := `{"scope":"tenant","provider":"openai","model":"gpt","currency":"USD","inputRate":"1","outputRate":"2","effectiveFrom":"2026-01-01T00:00:00Z"}`
	w := usageRequest(t, server, http.MethodPost, "/api/v1/model-prices?tenant=t1", body)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "reprice") {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	if len(spy.prices) != 1 || spy.listCalls != 1 || spy.lastFilter.PricingStatus != "unpriced" {
		t.Fatalf("price not kept or reprice not attempted: prices=%d calls=%d filter=%+v", len(spy.prices), spy.listCalls, spy.lastFilter)
	}
	retry := usageRequest(t, server, http.MethodPost, "/api/v1/model-prices/reprice?tenant=t1", "")
	if retry.Code != http.StatusOK || spy.listCalls != 2 || len(spy.prices) != 1 {
		t.Fatalf("retry status=%d calls=%d prices=%d body=%s", retry.Code, spy.listCalls, len(spy.prices), retry.Body.String())
	}
}

func TestUsageRepriceRetryDefaultsToAllTenants(t *testing.T) {
	server := usageTestServer(t)
	spy := &priceRepoSpy{}
	server.usageSvc = usage.NewService(spy)

	// (a) Creating a platform-scoped price without ?tenant reprices all tenants.
	platformBody := `{"scope":"platform","provider":"openai","model":"gpt","currency":"USD","inputRate":"1","outputRate":"2","effectiveFrom":"2026-01-01T00:00:00Z"}`
	create := usageRequest(t, server, http.MethodPost, "/api/v1/model-prices", platformBody)
	if create.Code != http.StatusCreated {
		t.Fatalf("platform create status=%d body=%s", create.Code, create.Body.String())
	}
	if spy.lastFilter.Tenant != "" {
		t.Fatalf("platform create reprice tenant = %q, want empty (all tenants)", spy.lastFilter.Tenant)
	}

	// (b) A bare retry also defaults to all tenants, matching platform creation.
	bare := usageRequest(t, server, http.MethodPost, "/api/v1/model-prices/reprice", "")
	if bare.Code != http.StatusOK {
		t.Fatalf("bare retry status=%d body=%s", bare.Code, bare.Body.String())
	}
	if spy.lastFilter.Tenant != "" {
		t.Fatalf("bare retry tenant = %q, want empty (all tenants)", spy.lastFilter.Tenant)
	}

	// (c) ?tenant=<id> restricts the retry to one tenant.
	scoped := usageRequest(t, server, http.MethodPost, "/api/v1/model-prices/reprice?tenant=t1", "")
	if scoped.Code != http.StatusOK {
		t.Fatalf("scoped retry status=%d body=%s", scoped.Code, scoped.Body.String())
	}
	if spy.lastFilter.Tenant != "t1" {
		t.Fatalf("scoped retry tenant = %q, want %q", spy.lastFilter.Tenant, "t1")
	}
}
