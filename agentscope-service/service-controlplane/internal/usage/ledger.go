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
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
)

type Ledger struct{ repo store.UsageRepository }

func NewLedger(repo store.UsageRepository) *Ledger { return &Ledger{repo: repo} }

func mergeFactPatch(current *store.UsageFact, fact *store.UsageFact) {
	terminal := current.CallStatus == "completed" || current.CallStatus == "failed" || current.CallStatus == "cancelled"
	if (current.EndedAt != nil || terminal) && fact.EndedAt == nil && fact.CallStatus == "in_progress" {
		fact.CallStatus = current.CallStatus
	}
	if fact.Namespace == "" {
		fact.Namespace = current.Namespace
	}
	if fact.Granularity == "" {
		fact.Granularity = current.Granularity
	}
	if fact.RootAgentID == "" {
		fact.RootAgentID = current.RootAgentID
	}
	if fact.RootAgentName == "" {
		fact.RootAgentName = current.RootAgentName
	}
	if fact.AgentDefinitionRef == "" {
		fact.AgentDefinitionRef = current.AgentDefinitionRef
	}
	if fact.AgentDefinitionVersion == "" {
		fact.AgentDefinitionVersion = current.AgentDefinitionVersion
	}
	if fact.RootSessionID == "" {
		fact.RootSessionID = current.RootSessionID
	}
	if fact.SessionID == "" {
		fact.SessionID = current.SessionID
	}
	if fact.InvocationID == "" {
		fact.InvocationID = current.InvocationID
	}
	if fact.TurnID == "" {
		fact.TurnID = current.TurnID
	}
	if fact.RunID == "" {
		fact.RunID = current.RunID
	}
	if fact.ExecutionNodeID == "" {
		fact.ExecutionNodeID = current.ExecutionNodeID
	}
	if fact.ParentExecutionNodeID == "" {
		fact.ParentExecutionNodeID = current.ParentExecutionNodeID
	}
	if fact.ModelConfigRef == "" {
		fact.ModelConfigRef = current.ModelConfigRef
	}
	if fact.Provider == "" {
		fact.Provider = current.Provider
	}
	if fact.Model == "" {
		fact.Model = current.Model
	}
	if fact.StartedAt.IsZero() {
		fact.StartedAt = current.StartedAt
	}
	if fact.EndedAt == nil {
		fact.EndedAt = current.EndedAt
	}
	if fact.InputTokens == nil {
		fact.InputTokens = current.InputTokens
	}
	if fact.OutputTokens == nil {
		fact.OutputTokens = current.OutputTokens
	}
	if fact.CachedTokens == nil {
		fact.CachedTokens = current.CachedTokens
	}
	if fact.CacheCreationTokens == nil {
		fact.CacheCreationTokens = current.CacheCreationTokens
	}
	if fact.ReasoningTokens == nil {
		fact.ReasoningTokens = current.ReasoningTokens
	}
	if fact.ToolUsePromptTokens == nil {
		fact.ToolUsePromptTokens = current.ToolUsePromptTokens
	}
	if fact.ReportedFields == nil {
		fact.ReportedFields = current.ReportedFields
	}
	if fact.CallStatus == "" {
		fact.CallStatus = current.CallStatus
	}
	if len(fact.ReportedCost) == 0 {
		fact.ReportedCost = current.ReportedCost
	}
}

func cumulativeRegressionReason(current, candidate *store.UsageFact) string {
	for _, field := range []struct {
		name     string
		previous *int64
		next     *int64
	}{
		{"inputTokens", current.InputTokens, candidate.InputTokens},
		{"outputTokens", current.OutputTokens, candidate.OutputTokens},
		{"cachedTokens", current.CachedTokens, candidate.CachedTokens},
		{"cacheCreationTokens", current.CacheCreationTokens, candidate.CacheCreationTokens},
		{"reasoningTokens", current.ReasoningTokens, candidate.ReasoningTokens},
		{"toolUsePromptTokens", current.ToolUsePromptTokens, candidate.ToolUsePromptTokens},
	} {
		if field.previous != nil && field.next != nil && *field.next < *field.previous {
			return fmt.Sprintf("%s decreased from %d to %d", field.name, *field.previous, *field.next)
		}
	}
	return ""
}

func (l *Ledger) lastValidUsageRevision(ctx context.Context, current *store.UsageFact) (*store.UsageFact, error) {
	revisions, err := l.repo.ListUsageFactRevisions(ctx, current.ID)
	if err != nil {
		return nil, err
	}
	for i := len(revisions) - 1; i >= 0; i-- {
		var snapshot store.UsageFact
		if err := json.Unmarshal(revisions[i].Snapshot, &snapshot); err != nil {
			return nil, fmt.Errorf("decode usage fact revision %d: %w", revisions[i].Revision, err)
		}
		if snapshot.UsageStatus != PricingUsageInvalid {
			return &snapshot, nil
		}
	}
	return nil, nil
}

func hasExplicitUsage(fact store.UsageFact) bool {
	return fact.UsageProvided || fact.InputTokens != nil || fact.OutputTokens != nil ||
		fact.CachedTokens != nil || fact.CacheCreationTokens != nil || fact.ReasoningTokens != nil ||
		fact.ToolUsePromptTokens != nil || fact.ReportedFields != nil
}

func sameFactState(current, candidate *store.UsageFact) bool {
	expected, actual := *current, *candidate
	actual.ID = expected.ID
	actual.Revision = expected.Revision
	actual.SourceEventID = expected.SourceEventID
	actual.ReceivedAt = expected.ReceivedAt
	actual.UpdatedAt = expected.UpdatedAt
	actual.UsageProvided = expected.UsageProvided
	return reflect.DeepEqual(expected, actual)
}

func (l *Ledger) Record(ctx context.Context, fact store.UsageFact) error {
	return l.record(ctx, fact, false)
}

func (l *Ledger) record(ctx context.Context, fact store.UsageFact, reprice bool) error {
	current, err := l.repo.UsageFactByKey(ctx, fact.Tenant, fact.Source, fact.ExternalFactID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return l.recordObserved(ctx, fact, reprice, current)
}

func (l *Ledger) recordObserved(ctx context.Context, fact store.UsageFact, reprice bool, current *store.UsageFact) error {
	explicitUsage := hasExplicitUsage(fact)
	reusePrice := false
	currentInvalid := current != nil && (current.UsageStatus == PricingUsageInvalid || current.PricingStatus == PricingUsageInvalid)
	if current != nil {
		if !reprice && fact.SourceEventID != "" && current.SourceEventID == fact.SourceEventID {
			return nil
		}
		if !reprice {
			regressionBaseline := current
			if currentInvalid && explicitUsage {
				var err error
				regressionBaseline, err = l.lastValidUsageRevision(ctx, current)
				if err != nil {
					return err
				}
			}
			pricingKeysChanged := fact.ModelConfigRef != "" && fact.ModelConfigRef != current.ModelConfigRef ||
				fact.Provider != "" && fact.Provider != current.Provider ||
				fact.Model != "" && fact.Model != current.Model ||
				!fact.StartedAt.IsZero() && !fact.StartedAt.Equal(current.StartedAt)
			reusePrice = current.PricingStatus == PricingPriced && current.PriceVersionID != 0 && !pricingKeysChanged
			mergeFactPatch(current, &fact)
			if fact.InvalidReason == "" && regressionBaseline != nil {
				fact.InvalidReason = cumulativeRegressionReason(regressionBaseline, &fact)
			}
			if fact.SourceEventID != "" && current.SourceEventID == fact.SourceEventID {
				return nil
			}
		}
		fact.Revision = current.Revision + 1
	} else if fact.Revision < 1 {
		fact.Revision = 1
	}
	if fact.Granularity == "" {
		fact.Granularity = store.UsageGranularityModelCall
	}
	if currentInvalid && (reprice || !explicitUsage) {
		fact.UsageStatus = PricingUsageInvalid
		fact.PricingStatus = PricingUsageInvalid
		fact.InvalidReason = current.InvalidReason
		fact.PriceVersionID = current.PriceVersionID
		fact.PriceMatchMethod = current.PriceMatchMethod
		fact.EstimatedCost, fact.Currency = "", ""
		if sameFactState(current, &fact) {
			return nil
		}
		return l.repo.RecordUsageFact(ctx, &fact)
	}

	var price *store.PriceVersion
	var match string
	var resolveErr error
	if reusePrice {
		var err error
		price, err = l.repo.PriceVersionByID(ctx, current.PriceVersionID)
		if err != nil {
			return err
		}
		match = current.PriceMatchMethod
	} else {
		price, match, resolveErr = l.repo.ResolvePriceVersion(ctx, fact.Tenant, fact.ModelConfigRef, fact.Provider, fact.Model, fact.StartedAt)
	}
	if resolveErr != nil && !errors.Is(resolveErr, store.ErrNotFound) {
		return resolveErr
	}
	if resolveErr != nil {
		price = &store.PriceVersion{InputRate: "0", OutputRate: "0"}
	}
	result, calcErr := Calculate(fact, *price)
	if calcErr != nil && !errors.Is(calcErr, ErrInvalidUsage) {
		return calcErr
	}
	fact.UsageStatus = result.Status
	fact.InvalidReason = result.InvalidReason
	fact.PriceVersionID, fact.PriceMatchMethod = 0, ""
	fact.EstimatedCost, fact.Currency = "", ""
	if resolveErr != nil && result.Status == PricingPriced {
		fact.PricingStatus = PricingUnpriced
	} else {
		fact.PricingStatus = result.Status
		if result.Status == PricingPriced {
			fact.PriceVersionID = price.ID
			fact.PriceMatchMethod = match
			fact.EstimatedCost = result.EstimatedCost
			fact.Currency = result.Currency
		}
	}
	if current != nil && sameFactState(current, &fact) {
		return nil
	}
	return l.repo.RecordUsageFact(ctx, &fact)
}

func (l *Ledger) AddPriceVersion(ctx context.Context, price store.PriceVersion) error {
	if len(price.Currency) != 3 {
		return errors.New("currency must be a three-letter code")
	}
	for _, char := range price.Currency {
		if char < 'A' || char > 'Z' {
			return errors.New("currency must be an uppercase three-letter code")
		}
	}
	if price.CreatedBy == "" {
		price.CreatedBy = "system"
	}
	for _, rate := range []string{price.InputRate, price.OutputRate, price.CachedInputRate, price.CacheCreationRate} {
		if rate == "" {
			continue
		}
		if _, err := nonnegativeRate(rate); err != nil {
			return err
		}
	}
	return l.repo.AddPriceVersion(ctx, &price)
}

func (l *Ledger) RepriceUnpriced(ctx context.Context, tenant string) error {
	filter := store.UsageFactFilter{Tenant: tenant, PricingStatus: PricingUnpriced, Limit: 1000}
	for {
		facts, err := l.repo.ListUsageFacts(ctx, filter)
		if err != nil {
			return err
		}
		if len(facts) == 0 {
			return nil
		}
		for _, fact := range facts {
			if err := l.record(ctx, *fact, true); err != nil {
				return err
			}
			filter.AfterID = fact.ID
		}
	}
}
