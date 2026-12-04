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
	"testing"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type queryRepositorySpy struct {
	store.UsageRepository
	summary    store.UsageSummary
	aggregates []store.UsageAggregate
	buckets    []store.UsageBucket
}

func (r *queryRepositorySpy) ListUsageFacts(context.Context, store.UsageFactFilter) ([]*store.UsageFact, error) {
	return nil, errors.New("legacy full fact read is forbidden")
}

func (r *queryRepositorySpy) SummarizeUsage(context.Context, store.UsageFactFilter) (store.UsageSummary, error) {
	return r.summary, nil
}

func (r *queryRepositorySpy) AggregateUsage(_ context.Context, _ store.UsageFactFilter, group store.UsageGroup) ([]store.UsageAggregate, error) {
	out := make([]store.UsageAggregate, 0, len(r.aggregates))
	for _, aggregate := range r.aggregates {
		if aggregate.Group == group {
			out = append(out, aggregate)
		}
	}
	return out, nil
}

func (r *queryRepositorySpy) AggregateUsageTimeseries(context.Context, store.UsageFactFilter, time.Duration) ([]store.UsageBucket, error) {
	return r.buckets, nil
}

func (r *queryRepositorySpy) ListUsageFactPage(context.Context, store.UsageFactFilter) (store.UsageFactPage, error) {
	return store.UsageFactPage{Items: []*store.UsageFact{{ID: 7}}, HasMore: true, NextAfterID: 7}, nil
}

func (r *queryRepositorySpy) UsageProjectorAsOf(context.Context) (time.Time, error) {
	return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), nil
}

func TestQueryUsesRepositoryAggregatesInsteadOfFactReads(t *testing.T) {
	asOf := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	repo := &queryRepositorySpy{
		summary: store.UsageSummary{InputTokens: 11, Costs: map[string]string{"USD": "1.25"}},
		aggregates: []store.UsageAggregate{
			{Group: store.UsageGroupAgent, Key: "agent", Name: "Root", Summary: store.UsageSummary{TotalTokens: 3}},
			{Group: store.UsageGroupModel, Key: "openai:gpt", Provider: "openai", Model: "gpt", Summary: store.UsageSummary{TotalTokens: 4}},
			{Group: store.UsageGroupSession, Key: "session", Summary: store.UsageSummary{TotalTokens: 5}},
			{Group: store.UsageGroupInvocation, Key: "invocation", Summary: store.UsageSummary{TotalTokens: 6}},
			{Group: store.UsageGroupExecutionNode, Key: "node", Summary: store.UsageSummary{TotalTokens: 7}},
		},
		buckets: []store.UsageBucket{{BucketStart: asOf.Add(-time.Hour), Summary: store.UsageSummary{TotalTokens: 8}}},
	}
	query := NewQuery(repo)
	ctx := context.Background()

	summary, err := query.Summary(ctx, store.UsageFactFilter{})
	if err != nil || summary.InputTokens != 11 || summary.Costs["USD"] != "1.25" || !summary.AsOf.Equal(asOf) {
		t.Fatalf("summary = %+v, %v", summary, err)
	}
	agents, err := query.Agents(ctx, store.UsageFactFilter{})
	if err != nil || len(agents) != 1 || agents[0].AgentID != "agent" || agents[0].AgentName != "Root" || !agents[0].Summary.AsOf.Equal(asOf) {
		t.Fatalf("agents = %+v, %v", agents, err)
	}
	buckets, err := query.Timeseries(ctx, store.UsageFactFilter{}, time.Hour)
	if err != nil || len(buckets) != 1 || buckets[0].Summary.TotalTokens != 8 || !buckets[0].Summary.AsOf.Equal(asOf) {
		t.Fatalf("buckets = %+v, %v", buckets, err)
	}
	models, err := query.Models(ctx, store.UsageFactFilter{})
	if err != nil || len(models) != 1 || models[0].Provider != "openai" || models[0].Model != "gpt" || !models[0].Summary.AsOf.Equal(asOf) {
		t.Fatalf("models = %+v, %v", models, err)
	}
	sessions, err := query.Sessions(ctx, store.UsageFactFilter{})
	if err != nil || len(sessions) != 1 || sessions[0].SessionID != "session" || !sessions[0].Summary.AsOf.Equal(asOf) {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	invocations, err := query.Invocations(ctx, store.UsageFactFilter{})
	if err != nil || len(invocations) != 1 || invocations[0].InvocationID != "invocation" || !invocations[0].Summary.AsOf.Equal(asOf) {
		t.Fatalf("invocations = %+v, %v", invocations, err)
	}
	nodes, err := query.ExecutionNodes(ctx, store.UsageFactFilter{})
	if err != nil || len(nodes) != 1 || nodes[0].ExecutionNodeID != "node" || !nodes[0].Summary.AsOf.Equal(asOf) {
		t.Fatalf("nodes = %+v, %v", nodes, err)
	}
	page, err := query.FactPage(ctx, store.UsageFactFilter{})
	if err != nil || !page.HasMore || page.NextAfterID != 7 || len(page.Items) != 1 || page.Items[0].ID != 7 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	facts, err := query.Facts(ctx, store.UsageFactFilter{})
	if err != nil || len(facts) != 1 || facts[0].ID != 7 {
		t.Fatalf("facts = %+v, %v", facts, err)
	}
}
