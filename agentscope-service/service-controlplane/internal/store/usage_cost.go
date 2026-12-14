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

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

const (
	UsageProjectorSessionLockKey = "usage-projector"
	UsageGranularityModelCall    = "model_call"
	UsageGranularityAttempt      = "attempt"
	UsageGranularitySession      = "session"
)

// UsageFact is the current revision of one reported model-call or aggregate usage.
// Nil token values mean unreported; a pointer to zero means explicitly reported zero.
type UsageFact struct {
	ID                     int64           `json:"id"`
	Tenant                 string          `json:"tenant"`
	Namespace              string          `json:"namespace"`
	Source                 string          `json:"source"`
	ExternalFactID         string          `json:"externalFactId"`
	Granularity            string          `json:"granularity"`
	RootAgentID            string          `json:"rootAgentId,omitempty"`
	RootAgentName          string          `json:"rootAgentName,omitempty"`
	AgentDefinitionRef     string          `json:"agentDefinitionRef,omitempty"`
	AgentDefinitionVersion string          `json:"agentDefinitionVersion,omitempty"`
	RootSessionID          string          `json:"rootSessionId,omitempty"`
	SessionID              string          `json:"sessionId,omitempty"`
	InvocationID           string          `json:"invocationId,omitempty"`
	TurnID                 string          `json:"turnId,omitempty"`
	RunID                  string          `json:"runId,omitempty"`
	ExecutionNodeID        string          `json:"executionNodeId,omitempty"`
	ParentExecutionNodeID  string          `json:"parentExecutionNodeId,omitempty"`
	ModelConfigRef         string          `json:"modelConfigRef,omitempty"`
	Provider               string          `json:"provider,omitempty"`
	Model                  string          `json:"model,omitempty"`
	StartedAt              time.Time       `json:"startedAt"`
	EndedAt                *time.Time      `json:"endedAt,omitempty"`
	ReceivedAt             time.Time       `json:"receivedAt"`
	InputTokens            *int64          `json:"inputTokens,omitempty"`
	OutputTokens           *int64          `json:"outputTokens,omitempty"`
	CachedTokens           *int64          `json:"cachedTokens,omitempty"`
	CacheCreationTokens    *int64          `json:"cacheCreationTokens,omitempty"`
	ReasoningTokens        *int64          `json:"reasoningTokens,omitempty"`
	ToolUsePromptTokens    *int64          `json:"toolUsePromptTokens,omitempty"`
	UsageProvided          bool            `json:"-"`
	ReportedFields         []string        `json:"reportedFields"`
	CallStatus             string          `json:"callStatus,omitempty"`
	UsageStatus            string          `json:"usageStatus"`
	PricingStatus          string          `json:"pricingStatus"`
	PriceVersionID         int64           `json:"priceVersionId,omitempty"`
	PriceMatchMethod       string          `json:"priceMatchMethod,omitempty"`
	EstimatedCost          string          `json:"estimatedCost,omitempty"`
	Currency               string          `json:"currency,omitempty"`
	ReportedCost           json.RawMessage `json:"reportedCost,omitempty"`
	Revision               int64           `json:"revision"`
	SourceEventID          string          `json:"sourceEventId,omitempty"`
	InvalidReason          string          `json:"invalidReason,omitempty"`
	UpdatedAt              time.Time       `json:"updatedAt"`
}

type UsageProjectorState struct {
	LastEventID int64
	Initialized bool
}

type UsageFactRevision struct {
	ID            int64           `json:"id"`
	FactID        int64           `json:"factId"`
	Revision      int64           `json:"revision"`
	Snapshot      json.RawMessage `json:"snapshot"`
	SourceEventID string          `json:"sourceEventId,omitempty"`
	ChangeType    string          `json:"changeType"`
	ReceivedAt    time.Time       `json:"receivedAt"`
}

type PriceVersion struct {
	ID                int64     `json:"id"`
	Scope             string    `json:"scope"` // platform or tenant
	Tenant            string    `json:"tenant,omitempty"`
	ModelConfigRef    string    `json:"modelConfigRef,omitempty"`
	Provider          string    `json:"provider,omitempty"`
	Model             string    `json:"model,omitempty"`
	Currency          string    `json:"currency"`
	InputRate         string    `json:"inputRate"`
	OutputRate        string    `json:"outputRate"`
	CachedInputRate   string    `json:"cachedInputRate,omitempty"`
	CacheCreationRate string    `json:"cacheCreationRate,omitempty"`
	EffectiveFrom     time.Time `json:"effectiveFrom"`
	CreatedBy         string    `json:"createdBy"`
	CreatedAt         time.Time `json:"createdAt"`
}

const (
	UsageScopeDirect    = "direct"
	UsageScopeInclusive = "inclusive"
)

// ValidateUsageScope checks an optional usage scope filter value.
func ValidateUsageScope(scope string) error {
	if scope != "" && scope != UsageScopeDirect && scope != UsageScopeInclusive {
		return fmt.Errorf("invalid usage scope %q", scope)
	}
	return nil
}

type UsageGroup string

const (
	UsageGroupAgent         UsageGroup = "agent"
	UsageGroupModel         UsageGroup = "model"
	UsageGroupSession       UsageGroup = "session"
	UsageGroupInvocation    UsageGroup = "invocation"
	UsageGroupExecutionNode UsageGroup = "executionNode"
)

type UsageFactFilter struct {
	Tenant          string
	Namespace       string
	RootAgentID     string
	RootSessionID   string
	SessionID       string
	InvocationID    string
	ExecutionNodeID string
	NodeID          string
	Scope           string
	ModelConfigRef  string
	Provider        string
	Model           string
	Granularity     string
	PricingStatus   string
	Start           *time.Time
	End             *time.Time
	AfterID         int64
	Limit           int
}

type UsageSummary struct {
	AsOf                  time.Time         `json:"asOf"`
	InputTokens           int64             `json:"inputTokens"`
	OutputTokens          int64             `json:"outputTokens"`
	TotalTokens           int64             `json:"totalTokens"`
	Costs                 map[string]string `json:"costs"`
	ModelCalls            int64             `json:"modelCalls"`
	FinishedCalls         int64             `json:"finishedCalls"`
	RunningCalls          int64             `json:"runningCalls"`
	PricedCalls           int64             `json:"pricedCalls"`
	PartialCalls          int64             `json:"partialCalls"`
	UnpricedCalls         int64             `json:"unpricedCalls"`
	UsageUnavailableCalls int64             `json:"usageUnavailableCalls"`
	UsageInvalidCalls     int64             `json:"usageInvalidCalls"`
	CostCoverage          float64           `json:"costCoverage"`
	CoverageAvailable     bool              `json:"coverageAvailable"`
}

type UsageAggregate struct {
	Group          UsageGroup   `json:"-"`
	Key            string       `json:"key"`
	Name           string       `json:"name,omitempty"`
	ModelConfigRef string       `json:"modelConfigRef,omitempty"`
	Provider       string       `json:"provider,omitempty"`
	Model          string       `json:"model,omitempty"`
	Summary        UsageSummary `json:"summary"`
}

type UsageBucket struct {
	BucketStart time.Time    `json:"bucketStart"`
	Summary     UsageSummary `json:"summary"`
}

type UsageFactPage struct {
	Items       []*UsageFact `json:"items"`
	HasMore     bool         `json:"hasMore"`
	NextAfterID int64        `json:"nextAfterId"`
}

type UsageRepository interface {
	RecordUsageFact(ctx context.Context, fact *UsageFact) error
	UsageFactByKey(ctx context.Context, tenant, source, externalFactID string) (*UsageFact, error)
	ListUsageFacts(ctx context.Context, filter UsageFactFilter) ([]*UsageFact, error)
	ListUsageFactPage(ctx context.Context, filter UsageFactFilter) (UsageFactPage, error)
	SummarizeUsage(ctx context.Context, filter UsageFactFilter) (UsageSummary, error)
	AggregateUsage(ctx context.Context, filter UsageFactFilter, group UsageGroup) ([]UsageAggregate, error)
	AggregateUsageTimeseries(ctx context.Context, filter UsageFactFilter, bucket time.Duration) ([]UsageBucket, error)
	ListUsageFactRevisions(ctx context.Context, factID int64) ([]*UsageFactRevision, error)
	AddPriceVersion(ctx context.Context, price *PriceVersion) error
	ResolvePriceVersion(ctx context.Context, tenant, modelConfigRef, provider, model string, at time.Time) (*PriceVersion, string, error)
	PriceVersionByID(ctx context.Context, id int64) (*PriceVersion, error)
	ListPriceVersions(ctx context.Context, tenant string) ([]*PriceVersion, error)
	UsageProjectorState(ctx context.Context) (UsageProjectorState, error)
	InitializeUsageProjectorCursor(ctx context.Context, eventID int64) error
	UsageProjectorAsOf(ctx context.Context) (time.Time, error)
	AdvanceUsageProjectorCursor(ctx context.Context, eventID int64) error
}
