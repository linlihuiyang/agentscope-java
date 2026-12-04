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
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type Query struct{ repo store.UsageRepository }

func NewQuery(repo store.UsageRepository) *Query { return &Query{repo: repo} }

type Summary = store.UsageSummary

func (q *Query) Summary(ctx context.Context, filter store.UsageFactFilter) (Summary, error) {
	result, err := q.repo.SummarizeUsage(ctx, filter)
	if err != nil {
		return Summary{}, err
	}
	result.AsOf = q.asOf(ctx)
	return result, nil
}

func (q *Query) asOf(ctx context.Context) time.Time {
	value, err := q.repo.UsageProjectorAsOf(ctx)
	if err != nil || value.IsZero() {
		return time.Now().UTC()
	}
	return value
}

type AgentUsage struct {
	AgentID   string  `json:"agentId"`
	AgentName string  `json:"agentName"`
	Summary   Summary `json:"summary"`
}

func (q *Query) Agents(ctx context.Context, filter store.UsageFactFilter) ([]AgentUsage, error) {
	aggregates, err := q.aggregates(ctx, filter, store.UsageGroupAgent)
	if err != nil {
		return nil, err
	}
	out := make([]AgentUsage, 0, len(aggregates))
	for _, aggregate := range aggregates {
		out = append(out, AgentUsage{AgentID: aggregate.Key, AgentName: aggregate.Name, Summary: aggregate.Summary})
	}
	return out, nil
}

type Bucket = store.UsageBucket

func (q *Query) Timeseries(ctx context.Context, filter store.UsageFactFilter, bucket time.Duration) ([]Bucket, error) {
	out, err := q.repo.AggregateUsageTimeseries(ctx, filter, bucket)
	if err != nil {
		return nil, err
	}
	asOf := q.asOf(ctx)
	for i := range out {
		out[i].Summary.AsOf = asOf
	}
	return out, nil
}

type ModelUsage struct {
	ModelConfigRef string  `json:"modelConfigRef,omitempty"`
	Provider       string  `json:"provider,omitempty"`
	Model          string  `json:"model,omitempty"`
	Summary        Summary `json:"summary"`
}

func (q *Query) Models(ctx context.Context, filter store.UsageFactFilter) ([]ModelUsage, error) {
	aggregates, err := q.aggregates(ctx, filter, store.UsageGroupModel)
	if err != nil {
		return nil, err
	}
	out := make([]ModelUsage, 0, len(aggregates))
	for _, aggregate := range aggregates {
		out = append(out, ModelUsage{ModelConfigRef: aggregate.ModelConfigRef, Provider: aggregate.Provider, Model: aggregate.Model, Summary: aggregate.Summary})
	}
	return out, nil
}

type SessionUsage struct {
	SessionID string  `json:"sessionId"`
	Summary   Summary `json:"summary"`
}

func (q *Query) Sessions(ctx context.Context, filter store.UsageFactFilter) ([]SessionUsage, error) {
	aggregates, err := q.aggregates(ctx, filter, store.UsageGroupSession)
	if err != nil {
		return nil, err
	}
	out := make([]SessionUsage, 0, len(aggregates))
	for _, aggregate := range aggregates {
		out = append(out, SessionUsage{SessionID: aggregate.Key, Summary: aggregate.Summary})
	}
	return out, nil
}

type InvocationUsage struct {
	InvocationID string  `json:"invocationId"`
	Summary      Summary `json:"summary"`
}

func (q *Query) Invocations(ctx context.Context, filter store.UsageFactFilter) ([]InvocationUsage, error) {
	aggregates, err := q.aggregates(ctx, filter, store.UsageGroupInvocation)
	if err != nil {
		return nil, err
	}
	out := make([]InvocationUsage, 0, len(aggregates))
	for _, aggregate := range aggregates {
		out = append(out, InvocationUsage{InvocationID: aggregate.Key, Summary: aggregate.Summary})
	}
	return out, nil
}

type ExecutionNodeUsage struct {
	ExecutionNodeID string  `json:"executionNodeId"`
	Summary         Summary `json:"summary"`
}

func (q *Query) ExecutionNodes(ctx context.Context, filter store.UsageFactFilter) ([]ExecutionNodeUsage, error) {
	aggregates, err := q.aggregates(ctx, filter, store.UsageGroupExecutionNode)
	if err != nil {
		return nil, err
	}
	out := make([]ExecutionNodeUsage, 0, len(aggregates))
	for _, aggregate := range aggregates {
		out = append(out, ExecutionNodeUsage{ExecutionNodeID: aggregate.Key, Summary: aggregate.Summary})
	}
	return out, nil
}

func (q *Query) aggregates(ctx context.Context, filter store.UsageFactFilter, group store.UsageGroup) ([]store.UsageAggregate, error) {
	out, err := q.repo.AggregateUsage(ctx, filter, group)
	if err != nil {
		return nil, err
	}
	asOf := q.asOf(ctx)
	for i := range out {
		out[i].Summary.AsOf = asOf
	}
	return out, nil
}

func (q *Query) Facts(ctx context.Context, filter store.UsageFactFilter) ([]*store.UsageFact, error) {
	page, err := q.FactPage(ctx, filter)
	return page.Items, err
}

func (q *Query) FactPage(ctx context.Context, filter store.UsageFactFilter) (store.UsageFactPage, error) {
	return q.repo.ListUsageFactPage(ctx, filter)
}

func (q *Query) AsOf(ctx context.Context) time.Time {
	return q.asOf(ctx)
}
