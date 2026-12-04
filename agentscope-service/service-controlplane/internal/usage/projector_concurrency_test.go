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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
)

type projectorTestStore struct {
	store.Store
	events     *projectorTestEvents
	usage      *projectorTestUsage
	beforeLock func(string)
	onLocked   func()
	active     atomic.Int32
	maxActive  atomic.Int32
}

func newProjectorTestStore(base store.Store) *projectorTestStore {
	return &projectorTestStore{
		Store:  base,
		events: &projectorTestEvents{EventRepository: base.Events()},
		usage:  &projectorTestUsage{UsageRepository: base.Usage()},
	}
}

func (s *projectorTestStore) Events() store.EventRepository { return s.events }

func (s *projectorTestStore) Usage() store.UsageRepository { return s.usage }

func (s *projectorTestStore) WithSessionLock(ctx context.Context, key string, fn func(context.Context) error) error {
	if s.beforeLock != nil {
		s.beforeLock(key)
	}
	return s.Store.WithSessionLock(ctx, key, func(ctx context.Context) error {
		active := s.active.Add(1)
		for {
			maximum := s.maxActive.Load()
			if active <= maximum || s.maxActive.CompareAndSwap(maximum, active) {
				break
			}
		}
		defer s.active.Add(-1)
		if s.onLocked != nil {
			s.onLocked()
		}
		return fn(ctx)
	})
}

type projectorTestEvents struct {
	store.EventRepository
	onListAfterID func()
}

func (r *projectorTestEvents) ListAfterID(ctx context.Context, afterID int64, limit int) ([]*store.SessionEvent, error) {
	if r.onListAfterID != nil {
		r.onListAfterID()
	}
	return r.EventRepository.ListAfterID(ctx, afterID, limit)
}

type projectorTestUsage struct {
	store.UsageRepository
	failRecord atomic.Bool
}

func (r *projectorTestUsage) RecordUsageFact(ctx context.Context, fact *store.UsageFact) error {
	if r.failRecord.CompareAndSwap(true, false) {
		return errors.New("injected usage failure")
	}
	return r.UsageRepository.RecordUsageFact(ctx, fact)
}

func TestProjectorConcurrentInitializationProcessesOnlyLaterEvents(t *testing.T) {
	ctx := context.Background()
	base, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session := createProjectorTestSession(t, ctx, base, "session-concurrent-init")
	oldEvent := appendProjectorTestEvent(t, ctx, base, session, 1, "old-call")
	opened := newProjectorTestStore(base)
	beforeLock := make(chan string, 2)
	opened.beforeLock = func(key string) { beforeLock <- key }
	locked := make(chan struct{})
	release := make(chan struct{})
	var first sync.Once
	opened.onLocked = func() {
		first.Do(func() {
			close(locked)
			<-release
		})
	}
	firstResult := make(chan error, 1)
	go func() { firstResult <- NewProjector(opened).ProcessOnce(ctx) }()
	waitProjectorTestSignal(t, locked)
	secondResult := make(chan error, 1)
	go func() { secondResult <- NewProjector(opened).ProcessOnce(ctx) }()
	for range 2 {
		if key := <-beforeLock; key != store.UsageProjectorSessionLockKey {
			t.Fatalf("unexpected projector lock key: %s", key)
		}
	}
	assertProjectorTestPending(t, secondResult)
	if active := opened.active.Load(); active != 1 {
		t.Fatalf("concurrent initialization entered the critical section %d times", active)
	}
	close(release)
	waitProjectorTestResult(t, firstResult)
	waitProjectorTestResult(t, secondResult)
	if maximum := opened.maxActive.Load(); maximum != 1 {
		t.Fatalf("projector critical section overlap: %d", maximum)
	}
	state, err := base.Usage().UsageProjectorState(ctx)
	if err != nil || !state.Initialized || state.LastEventID != oldEvent.ID {
		t.Fatalf("unexpected initialized state: %+v, %v", state, err)
	}
	if _, err := base.Usage().UsageFactByKey(ctx, "a", "external", "old-call"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("event existing before initialization was backfilled: %v", err)
	}

	newEvent := appendProjectorTestEvent(t, ctx, base, session, 2, "new-call")
	opened.beforeLock = nil
	opened.onLocked = nil
	if err := NewProjector(opened).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fact, err := base.Usage().UsageFactByKey(ctx, "a", "external", "new-call")
	if err != nil || fact.Revision != 1 {
		t.Fatalf("first event after concurrent initialization was lost or duplicated: %+v, %v", fact, err)
	}
	state, err = base.Usage().UsageProjectorState(ctx)
	if err != nil || state.LastEventID != newEvent.ID {
		t.Fatalf("cursor did not advance to the new event: %+v, %v", state, err)
	}
}

func TestProjectorConcurrentEventProcessingDoesNotLoseOrDuplicateEvents(t *testing.T) {
	ctx := context.Background()
	base, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session := createProjectorTestSession(t, ctx, base, "session-concurrent-events")
	opened := newProjectorTestStore(base)
	if err := NewProjector(opened).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	appendProjectorTestEvent(t, ctx, base, session, 1, "call-1")
	listing := make(chan struct{})
	release := make(chan struct{})
	var firstList sync.Once
	opened.events.onListAfterID = func() {
		firstList.Do(func() {
			close(listing)
			<-release
		})
	}
	beforeLock := make(chan struct{}, 2)
	opened.beforeLock = func(string) { beforeLock <- struct{}{} }
	firstResult := make(chan error, 1)
	go func() { firstResult <- NewProjector(opened).ProcessOnce(ctx) }()
	waitProjectorTestSignal(t, listing)
	secondResult := make(chan error, 1)
	go func() { secondResult <- NewProjector(opened).ProcessOnce(ctx) }()
	for range 2 {
		<-beforeLock
	}
	assertProjectorTestPending(t, secondResult)
	secondEvent := appendProjectorTestEvent(t, ctx, base, session, 2, "call-2")
	close(release)
	waitProjectorTestResult(t, firstResult)
	waitProjectorTestResult(t, secondResult)
	if maximum := opened.maxActive.Load(); maximum != 1 {
		t.Fatalf("projector event processing overlap: %d", maximum)
	}
	for _, id := range []string{"call-1", "call-2"} {
		fact, err := base.Usage().UsageFactByKey(ctx, "a", "external", id)
		if err != nil || fact.Revision != 1 {
			t.Fatalf("event %s was lost or projected more than once: %+v, %v", id, fact, err)
		}
	}
	facts, err := base.Usage().ListUsageFacts(ctx, store.UsageFactFilter{Tenant: "a"})
	if err != nil || len(facts) != 2 {
		t.Fatalf("unexpected projected facts: %+v, %v", facts, err)
	}
	state, err := base.Usage().UsageProjectorState(ctx)
	if err != nil || state.LastEventID != secondEvent.ID {
		t.Fatalf("cursor does not include the interleaved event: %+v, %v", state, err)
	}
}

func TestProjectorFailureReleasesLockAndResumesFromCommittedCursor(t *testing.T) {
	ctx := context.Background()
	base, err := memory.Open(ctx, store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	session := createProjectorTestSession(t, ctx, base, "session-projector-retry")
	opened := newProjectorTestStore(base)
	if err := NewProjector(opened).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	event := appendProjectorTestEvent(t, ctx, base, session, 1, "retry-call")
	opened.usage.failRecord.Store(true)
	if err := NewProjector(opened).ProcessOnce(ctx); err == nil || err.Error() != "injected usage failure" {
		t.Fatalf("expected injected usage failure, got %v", err)
	}
	state, err := base.Usage().UsageProjectorState(ctx)
	if err != nil || state.LastEventID != 0 {
		t.Fatalf("failed event advanced the committed cursor: %+v, %v", state, err)
	}
	rawEvents, err := base.Events().ListAfterID(ctx, 0, 10)
	if err != nil || len(rawEvents) != 1 {
		t.Fatalf("raw event was not retained: %+v, %v", rawEvents, err)
	}
	result := make(chan error, 1)
	go func() { result <- NewProjector(opened).ProcessOnce(ctx) }()
	waitProjectorTestResult(t, result)
	fact, err := base.Usage().UsageFactByKey(ctx, "a", "external", "retry-call")
	if err != nil || fact.Revision != 1 {
		t.Fatalf("retry did not project the retained event exactly once: %+v, %v", fact, err)
	}
	state, err = base.Usage().UsageProjectorState(ctx)
	if err != nil || state.LastEventID != event.ID {
		t.Fatalf("retry did not advance from the committed cursor: %+v, %v", state, err)
	}
	if maximum := opened.maxActive.Load(); maximum != 1 {
		t.Fatalf("projector retry overlapped another critical section: %d", maximum)
	}
}

func createProjectorTestSession(t *testing.T, ctx context.Context, opened store.Store, sessionID string) *store.Session {
	t.Helper()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: sessionID, AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func appendProjectorTestEvent(t *testing.T, ctx context.Context, opened store.Store, session *store.Session, seq int, callID string) *store.SessionEvent {
	t.Helper()
	event := &store.SessionEvent{
		SessionFK: session.ID, Seq: seq, EventType: "usage.recorded", OccurredAt: time.Date(2026, 1, 1, 10, seq, 0, 0, time.UTC),
		FrameworkMeta: []byte(`{"model_call_id":"` + callID + `","status":"completed","usage":{"inputTokens":1,"outputTokens":1,"reportedFields":["inputTokens","outputTokens"]}}`),
	}
	if err := opened.Events().Append(ctx, event); err != nil {
		t.Fatal(err)
	}
	return event
}

func waitProjectorTestSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for projector interleaving")
	}
}

func waitProjectorTestResult(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("projector lock was not released")
	}
}

func assertProjectorTestPending(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		t.Fatalf("second projector entered before the first released the lock: %v", err)
	default:
	}
}
