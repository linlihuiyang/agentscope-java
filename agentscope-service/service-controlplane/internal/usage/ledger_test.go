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
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
)

func TestLedgerRejectsCumulativeTokenRegression(t *testing.T) {
	for _, test := range []struct {
		name     string
		field    string
		decrease func(*store.UsageFact)
	}{
		{name: "input", field: "inputTokens", decrease: func(fact *store.UsageFact) { fact.InputTokens = token(999_999) }},
		{name: "output", field: "outputTokens", decrease: func(fact *store.UsageFact) { fact.OutputTokens = token(499_999) }},
		{name: "cached", field: "cachedTokens", decrease: func(fact *store.UsageFact) { fact.CachedTokens = token(9) }},
		{name: "cache creation", field: "cacheCreationTokens", decrease: func(fact *store.UsageFact) { fact.CacheCreationTokens = token(9) }},
		{name: "reasoning", field: "reasoningTokens", decrease: func(fact *store.UsageFact) { fact.ReasoningTokens = token(9) }},
		{name: "tool use prompt", field: "toolUsePromptTokens", decrease: func(fact *store.UsageFact) { fact.ToolUsePromptTokens = token(9) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			opened, err := memory.Open(ctx, store.Config{})
			if err != nil {
				t.Fatal(err)
			}
			ledger := NewLedger(opened.Usage())
			at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
			if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "0", OutputRate: "0", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			initial := completeFact()
			initial.Tenant, initial.Source, initial.ExternalFactID = "a", "external", "regression"
			initial.Provider, initial.Model = "openai", "gpt"
			initial.StartedAt, initial.SourceEventID = at, "event-1"
			initial.CachedTokens, initial.CacheCreationTokens = token(10), token(10)
			initial.ReasoningTokens, initial.ToolUsePromptTokens = token(10), token(10)
			if err := ledger.Record(ctx, initial); err != nil {
				t.Fatal(err)
			}
			regressed := initial
			regressed.SourceEventID = "event-2"
			test.decrease(&regressed)
			if err := ledger.Record(ctx, regressed); err != nil {
				t.Fatalf("usage regression must be recorded, not block the ledger: %v", err)
			}
			current, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "regression")
			if err != nil {
				t.Fatal(err)
			}
			if current.Revision != 2 || current.UsageStatus != PricingUsageInvalid || current.PricingStatus != PricingUsageInvalid ||
				!strings.Contains(current.InvalidReason, test.field) || !strings.Contains(current.InvalidReason, "decreased") ||
				current.EstimatedCost != "" || current.Currency != "" || current.PriceVersionID != 0 {
				t.Fatalf("cumulative regression was accepted: %+v", current)
			}
			revisions, err := opened.Usage().ListUsageFactRevisions(ctx, current.ID)
			if err != nil || len(revisions) != 2 {
				t.Fatalf("regression did not retain a new revision: %+v, %v", revisions, err)
			}
			repeated := regressed
			repeated.SourceEventID = "event-3"
			if err := ledger.Record(ctx, repeated); err != nil {
				t.Fatal(err)
			}
			repeatedCurrent, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "regression")
			if err != nil || repeatedCurrent.Revision != current.Revision || repeatedCurrent.UsageStatus != PricingUsageInvalid ||
				repeatedCurrent.PricingStatus != PricingUsageInvalid || repeatedCurrent.InvalidReason != current.InvalidReason ||
				repeatedCurrent.EstimatedCost != "" || repeatedCurrent.Currency != "" || repeatedCurrent.PriceVersionID != 0 {
				t.Fatalf("repeated regression recovered pricing instead of using the last valid baseline: %+v, %v", repeatedCurrent, err)
			}
			unrelated := store.UsageFact{
				Tenant: "a", Source: "external", ExternalFactID: "regression",
				RootAgentName: "metadata-correction", SourceEventID: "event-4",
			}
			if err := ledger.Record(ctx, unrelated); err != nil {
				t.Fatal(err)
			}
			afterUnrelated, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "regression")
			if err != nil || afterUnrelated.Revision != current.Revision+1 || afterUnrelated.UsageStatus != PricingUsageInvalid ||
				afterUnrelated.PricingStatus != PricingUsageInvalid || afterUnrelated.InvalidReason != current.InvalidReason ||
				afterUnrelated.EstimatedCost != "" || afterUnrelated.Currency != "" || afterUnrelated.PriceVersionID != 0 {
				t.Fatalf("unrelated patch changed invalid usage: %+v, %v", afterUnrelated, err)
			}
			corrected := initial
			corrected.SourceEventID = "event-5"
			if err := ledger.Record(ctx, corrected); err != nil {
				t.Fatal(err)
			}
			recovered, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "regression")
			if err != nil || recovered.Revision != afterUnrelated.Revision+1 || recovered.UsageStatus != PricingPriced || recovered.PricingStatus != PricingPriced ||
				recovered.InvalidReason != "" || recovered.EstimatedCost == "" || recovered.PriceVersionID == 0 {
				t.Fatalf("direct complete usage correction did not recover pricing: %+v, %v", recovered, err)
			}
		})
	}
}

func TestLedgerRegressionBaselineRejectsPartialUsagePatch(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	ledger := NewLedger(opened.Usage())
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "1", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	initial := completeFact()
	initial.Tenant, initial.Source, initial.ExternalFactID = "a", "external", "partial-regression"
	initial.Provider, initial.Model = "openai", "gpt"
	initial.StartedAt, initial.SourceEventID = at, "event-1"
	initial.InputTokens, initial.OutputTokens = token(100), token(50)
	if err := ledger.Record(ctx, initial); err != nil {
		t.Fatal(err)
	}
	regressed := initial
	regressed.InputTokens, regressed.SourceEventID = token(90), "event-2"
	if err := ledger.Record(ctx, regressed); err != nil {
		t.Fatal(err)
	}
	patch := store.UsageFact{
		Tenant: "a", Source: "external", ExternalFactID: "partial-regression",
		OutputTokens: token(60), SourceEventID: "event-3",
	}
	if err := ledger.Record(ctx, patch); err != nil {
		t.Fatal(err)
	}
	current, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "partial-regression")
	if err != nil || current.UsageStatus != PricingUsageInvalid || current.PricingStatus != PricingUsageInvalid ||
		current.InvalidReason != "inputTokens decreased from 100 to 90" || current.EstimatedCost != "" || current.PriceVersionID != 0 {
		t.Fatalf("output-only patch recovered the invalid input regression: %+v, %v", current, err)
	}
}

type ledgerRevisionRepo struct {
	store.UsageRepository
	revisions []*store.UsageFactRevision
}

func (r *ledgerRevisionRepo) ListUsageFactRevisions(context.Context, int64) ([]*store.UsageFactRevision, error) {
	return r.revisions, nil
}

func TestLedgerRegressionBaselineRejectsMalformedRevision(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	ledger := NewLedger(opened.Usage())
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "1", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	initial := completeFact()
	initial.Tenant, initial.Source, initial.ExternalFactID = "a", "external", "malformed-revision"
	initial.Provider, initial.Model = "openai", "gpt"
	initial.StartedAt, initial.SourceEventID = at, "event-1"
	initial.InputTokens = token(100)
	if err := ledger.Record(ctx, initial); err != nil {
		t.Fatal(err)
	}
	regressed := initial
	regressed.InputTokens, regressed.SourceEventID = token(90), "event-2"
	if err := ledger.Record(ctx, regressed); err != nil {
		t.Fatal(err)
	}
	repeated := regressed
	repeated.SourceEventID = "event-3"
	repo := &ledgerRevisionRepo{UsageRepository: opened.Usage(), revisions: []*store.UsageFactRevision{{Revision: 2, Snapshot: []byte("{")}}}
	if err := NewLedger(repo).Record(ctx, repeated); err == nil {
		t.Fatal("malformed revision snapshot must return an error")
	}
}

func TestLedgerExplicitUsageWithoutValidBaselineDoesNotCompareHistory(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	ledger := NewLedger(opened.Usage())
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "1", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	invalid := completeFact()
	invalid.Tenant, invalid.Source, invalid.ExternalFactID = "a", "external", "no-valid-baseline"
	invalid.Provider, invalid.Model = "openai", "gpt"
	invalid.StartedAt, invalid.SourceEventID = at, "event-1"
	invalid.UsageStatus, invalid.PricingStatus = PricingUsageInvalid, PricingUsageInvalid
	invalid.InputTokens = token(100)
	invalid.InvalidReason, invalid.Revision = "inputTokens decreased from 110 to 100", 1
	if err := opened.Usage().RecordUsageFact(ctx, &invalid); err != nil {
		t.Fatal(err)
	}
	correction := completeFact()
	correction.Tenant, correction.Source, correction.ExternalFactID = invalid.Tenant, invalid.Source, invalid.ExternalFactID
	correction.InputTokens = token(90)
	correction.SourceEventID = "event-2"
	if err := ledger.Record(ctx, correction); err != nil {
		t.Fatal(err)
	}
	current, err := opened.Usage().UsageFactByKey(ctx, invalid.Tenant, invalid.Source, invalid.ExternalFactID)
	if err != nil || current.UsageStatus != PricingPriced || current.PricingStatus != PricingPriced {
		t.Fatalf("explicit usage without a valid baseline was compared with invalid history: %+v, %v", current, err)
	}
}

func TestLedgerStartedAtCorrectionsControlPricing(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ledger := NewLedger(opened.Usage())
	originalStart := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	correctedStart := originalStart.Add(time.Hour)
	low := &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: originalStart.Add(-time.Hour)}
	high := &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "100", OutputRate: "200", EffectiveFrom: originalStart.Add(30 * time.Minute)}
	if err := opened.Usage().AddPriceVersion(ctx, low); err != nil {
		t.Fatal(err)
	}
	if err := opened.Usage().AddPriceVersion(ctx, high); err != nil {
		t.Fatal(err)
	}
	running := store.UsageFact{
		Tenant: "a", Source: "managed", ExternalFactID: "started-at-correction",
		Provider: "openai", Model: "gpt", StartedAt: originalStart,
		CallStatus: "in_progress", SourceEventID: "event-1",
	}
	if err := ledger.Record(ctx, running); err != nil {
		t.Fatal(err)
	}
	endedAt := correctedStart.Add(time.Second)
	completion := completeFact()
	completion.Tenant, completion.Source, completion.ExternalFactID = running.Tenant, running.Source, running.ExternalFactID
	completion.StartedAt, completion.EndedAt = correctedStart, &endedAt
	completion.CallStatus, completion.SourceEventID = "completed", "event-2"
	if err := ledger.Record(ctx, completion); err != nil {
		t.Fatal(err)
	}
	completed, err := opened.Usage().UsageFactByKey(ctx, running.Tenant, running.Source, running.ExternalFactID)
	if err != nil {
		t.Fatal(err)
	}
	if !completed.StartedAt.Equal(correctedStart) || completed.PriceVersionID != high.ID || completed.EstimatedCost != "200" {
		t.Fatalf("explicit completion started_at was not corrected and repriced: %+v", completed)
	}

	lateSame := store.UsageFact{
		Tenant: running.Tenant, Source: running.Source, ExternalFactID: running.ExternalFactID,
		StartedAt: correctedStart, CallStatus: "in_progress", SourceEventID: "event-3",
	}
	if err := ledger.Record(ctx, lateSame); err != nil {
		t.Fatal(err)
	}
	unchanged, err := opened.Usage().UsageFactByKey(ctx, running.Tenant, running.Source, running.ExternalFactID)
	if err != nil || unchanged.Revision != completed.Revision || unchanged.PriceVersionID != high.ID || unchanged.EstimatedCost != "200" {
		t.Fatalf("late start with the same started_at changed pricing: %+v, %v", unchanged, err)
	}
	lateDifferent := lateSame
	lateDifferent.StartedAt, lateDifferent.SourceEventID = originalStart, "event-4"
	if err := ledger.Record(ctx, lateDifferent); err != nil {
		t.Fatal(err)
	}
	corrected, err := opened.Usage().UsageFactByKey(ctx, running.Tenant, running.Source, running.ExternalFactID)
	if err != nil || !corrected.StartedAt.Equal(originalStart) || corrected.PriceVersionID != low.ID || corrected.EstimatedCost != "2" {
		t.Fatalf("late start with a different started_at was not treated as a correction: %+v, %v", corrected, err)
	}
}

func TestLedgerExplicitEmptyReportedFieldsRevalidatesPartial(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ledger := NewLedger(opened.Usage())
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	initial := completeFact()
	initial.Tenant, initial.Source, initial.ExternalFactID = "a", "external", "empty-fields"
	initial.Provider, initial.Model = "openai", "gpt"
	initial.StartedAt, initial.CallStatus, initial.SourceEventID = at, "completed", "event-1"
	if err := ledger.Record(ctx, initial); err != nil {
		t.Fatal(err)
	}
	correction := store.UsageFact{
		Tenant: "a", Source: "external", ExternalFactID: "empty-fields",
		ReportedFields: []string{}, SourceEventID: "event-2",
	}
	if err := ledger.Record(ctx, correction); err != nil {
		t.Fatal(err)
	}
	fact, err := opened.Usage().UsageFactByKey(ctx, "a", "external", "empty-fields")
	if err != nil || fact.ReportedFields == nil || len(fact.ReportedFields) != 0 ||
		fact.UsageStatus != PricingPartial || fact.PricingStatus != PricingPartial ||
		fact.EstimatedCost != "" || fact.Currency != "" || fact.PriceVersionID != 0 {
		t.Fatalf("explicit empty reportedFields did not clear cached pricing metadata: %+v, %v", fact, err)
	}
}

type ledgerRepositorySpy struct {
	store.UsageRepository
	factReads       int
	priceListReads  int
	rejectPriceList bool
}

func (r *ledgerRepositorySpy) UsageFactByKey(ctx context.Context, tenant, source, externalFactID string) (*store.UsageFact, error) {
	r.factReads++
	return r.UsageRepository.UsageFactByKey(ctx, tenant, source, externalFactID)
}

func (r *ledgerRepositorySpy) ListPriceVersions(ctx context.Context, tenant string) ([]*store.PriceVersion, error) {
	r.priceListReads++
	if r.rejectPriceList {
		return nil, errors.New("unexpected full price version scan")
	}
	return r.UsageRepository.ListPriceVersions(ctx, tenant)
}

type ledgerStore struct {
	store.Store
	usage store.UsageRepository
}

func (s *ledgerStore) Usage() store.UsageRepository { return s.usage }

func TestProjectorReusesFactObservation(t *testing.T) {
	ctx := context.Background()
	base, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := &ledgerRepositorySpy{UsageRepository: base.Usage()}
	opened := &ledgerStore{Store: base, usage: repo}
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "observed-current", AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := base.Usage().AddPriceVersion(ctx, &store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	completion := `{"model_call_id":"observed-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"completed","usage":{"inputTokens":1000000,"outputTokens":500000,"cachedTokens":0,"cacheCreationTokens":0,"reportedFields":["inputTokens","outputTokens","cachedTokens","cacheCreationTokens"]}}`
	lateStart := `{"model_call_id":"observed-call","provider":"openai","model":"gpt","started_at":1767261600000,"status":"in_progress"}`
	for seq, meta := range []string{completion, lateStart} {
		eventType := "usage.recorded"
		if seq == 1 {
			eventType = "model.started"
		}
		if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: seq + 1, EventType: eventType, OccurredAt: at.Add(time.Duration(seq) * time.Second), FrameworkMeta: []byte(meta)}); err != nil {
			t.Fatal(err)
		}
	}
	projector := NewProjector(opened)
	projector.Backfill = true
	if err := projector.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if repo.factReads != 2 {
		t.Fatalf("projector and ledger repeated fact reads: got %d, want one per event", repo.factReads)
	}
}

func TestLedgerPricedPatchDoesNotListPriceVersions(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := &ledgerRepositorySpy{UsageRepository: opened.Usage()}
	ledger := NewLedger(repo)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	initial := completeFact()
	initial.Tenant, initial.Source, initial.ExternalFactID = "a", "external", "price-by-id"
	initial.Provider, initial.Model = "openai", "gpt"
	initial.StartedAt, initial.SourceEventID = at, "event-1"
	if err := ledger.Record(ctx, initial); err != nil {
		t.Fatal(err)
	}
	repo.rejectPriceList = true
	patch := initial
	patch.SourceEventID = "event-2"
	patch.OutputTokens = token(600000)
	if err := ledger.Record(ctx, patch); err != nil {
		t.Fatal(err)
	}
	if repo.priceListReads != 0 {
		t.Fatalf("priced patch listed all price versions %d times", repo.priceListReads)
	}
	current, err := repo.UsageFactByKey(ctx, initial.Tenant, initial.Source, initial.ExternalFactID)
	if err != nil || current.EstimatedCost != "2.2" || current.PriceVersionID == 0 {
		t.Fatalf("priced patch did not reuse its price version: %+v, %v", current, err)
	}
}

type ledgerRecordHookRepo struct {
	store.UsageRepository
	beforeRecord func()
}

func (r *ledgerRecordHookRepo) RecordUsageFact(ctx context.Context, fact *store.UsageFact) error {
	if r.beforeRecord != nil {
		r.beforeRecord()
	}
	return r.UsageRepository.RecordUsageFact(ctx, fact)
}

func TestProjectorObservedPatchConflictsWithConcurrentReprice(t *testing.T) {
	ctx := context.Background()
	base, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	initial := completeFact()
	initial.Tenant, initial.Source, initial.ExternalFactID = "a", "external", "concurrent-reprice"
	initial.Provider, initial.Model = "openai", "other"
	initial.StartedAt, initial.SourceEventID = at, "event-1"
	if err := NewLedger(base.Usage()).Record(ctx, initial); err != nil {
		t.Fatal(err)
	}
	before, err := base.Usage().UsageFactByKey(ctx, initial.Tenant, initial.Source, initial.ExternalFactID)
	if err != nil || before.PricingStatus != PricingUnpriced {
		t.Fatalf("test setup did not create an unpriced fact: %+v, %v", before, err)
	}
	if err := NewLedger(base.Usage()).AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "other", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	session, err := base.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: "concurrent-reprice", AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	meta := `{"model_call_id":"concurrent-reprice","provider":"openai","model":"other","started_at":1767261600000,"status":"in_progress"}`
	if err := base.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "model.started", OccurredAt: at, FrameworkMeta: []byte(meta)}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	repo := &ledgerRecordHookRepo{UsageRepository: base.Usage(), beforeRecord: func() {
		close(entered)
		<-release
	}}
	projector := NewProjector(&ledgerStore{Store: base, usage: repo})
	projector.Backfill = true
	result := make(chan error, 1)
	go func() { result <- projector.ProcessOnce(ctx) }()
	<-entered
	if err := NewLedger(base.Usage()).RepriceUnpriced(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; !errors.Is(err, store.ErrConflict) {
		t.Fatalf("observed patch did not preserve the revision conflict: %v", err)
	}
	after, err := base.Usage().UsageFactByKey(ctx, initial.Tenant, initial.Source, initial.ExternalFactID)
	if err != nil || after.Revision != before.Revision+1 || after.PricingStatus != PricingPriced || after.SourceEventID != before.SourceEventID {
		t.Fatalf("observed patch overwrote the explicit reprice: before=%+v after=%+v, %v", before, after, err)
	}
}

func TestLedgerAndQuery(t *testing.T) {
	ctx := context.Background()
	opened, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ledger := NewLedger(opened.Usage())
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "platform", Provider: "openai", Model: "gpt", Currency: "USD", InputRate: "1", OutputRate: "2", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	fact := completeFact()
	fact.Tenant, fact.Namespace, fact.Source, fact.ExternalFactID = "a", "default", "managed", "call-1"
	fact.Granularity = store.UsageGranularityModelCall
	fact.Provider, fact.Model = "openai", "gpt"
	fact.RootAgentID, fact.RootAgentName = "agent-1", "Root"
	fact.ExecutionNodeID = "node-1"
	fact.StartedAt, fact.EndedAt, fact.SourceEventID = at, &at, "event-1"
	if err := ledger.Record(ctx, fact); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record(ctx, fact); err != nil {
		t.Fatal(err)
	}
	current, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-1")
	if err != nil || current.Revision != 1 || current.PricingStatus != PricingPriced || current.EstimatedCost != "2" {
		t.Fatalf("unexpected priced fact: %+v, %v", current, err)
	}

	second := fact
	second.ExternalFactID, second.SourceEventID, second.Revision = "call-2", "event-2", 0
	second.Model = "other"
	if err := ledger.Record(ctx, second); err != nil {
		t.Fatal(err)
	}
	secondPtr, err := opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-2")
	if err != nil || secondPtr.PricingStatus != PricingUnpriced {
		t.Fatalf("unexpected unpriced fact: %+v, %v", secondPtr, err)
	}
	if err := ledger.AddPriceVersion(ctx, store.PriceVersion{Scope: "tenant", Tenant: "a", Provider: "openai", Model: "other", Currency: "USD", InputRate: "0", OutputRate: "0", EffectiveFrom: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.RepriceUnpriced(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	secondPtr, _ = opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-2")
	if secondPtr.PricingStatus != PricingPriced || secondPtr.Revision != 2 || secondPtr.EstimatedCost != "0" {
		t.Fatalf("unexpected repriced fact: %+v", secondPtr)
	}
	current, _ = opened.Usage().UsageFactByKey(ctx, "a", "managed", "call-1")
	if current.EstimatedCost != "2" || current.Revision != 1 {
		t.Fatalf("unrelated history changed: %+v", current)
	}

	summary, err := NewQuery(opened.Usage()).Summary(ctx, store.UsageFactFilter{Tenant: "a", Start: &at})
	if err != nil {
		t.Fatal(err)
	}
	if summary.PricedCalls != 2 || summary.CostCoverage != 1 || summary.Costs["USD"] != "2" || summary.TotalTokens != 3_000_000 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}
