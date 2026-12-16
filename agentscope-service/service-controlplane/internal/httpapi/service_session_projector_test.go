/*
 * Copyright 2024-2026 the original author or authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *      http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/product"
	"github.com/google/uuid"
)

// projHarness drives a projector with short intervals and an injected
// projection function. s is nil: with projectFn set, the real Server is never
// dereferenced.
type projHarness struct {
	p      *sessionProjector
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	calls  int
	callCh chan struct{}

	cfg    projectorConfig
	result func(ctx context.Context, n int) (bool, error)
}

type projHarnessOpt func(*projHarness)

// withProjResult injects a projection result. The fake receives the run ctx
// (derived from the projector base) so a gate-blocked fake can unblock when the
// harness cleanup cancels the projector — otherwise a t.Fatal before close(gate)
// would wedge Wait() in cleanup.
func withProjResult(fn func(ctx context.Context, n int) (bool, error)) projHarnessOpt {
	return func(h *projHarness) { h.result = fn }
}

func withProjIntervals(minInterval, maxBackoff, terminalGrace, idleTTL, janitorEvery time.Duration) projHarnessOpt {
	return func(h *projHarness) {
		h.cfg.minInterval = minInterval
		h.cfg.maxBackoff = maxBackoff
		h.cfg.terminalGrace = terminalGrace
		h.cfg.idleTTL = idleTTL
		h.cfg.janitorEvery = janitorEvery
	}
}

func newProjHarness(t *testing.T, opts ...projHarnessOpt) *projHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &projHarness{ctx: ctx, cancel: cancel, callCh: make(chan struct{}, 256)}
	h.cfg = projectorConfig{
		runTimeout:    2 * time.Second,
		minInterval:   30 * time.Millisecond,
		maxBackoff:    120 * time.Millisecond,
		terminalGrace: 90 * time.Millisecond,
		idleTTL:       120 * time.Millisecond,
		janitorEvery:  20 * time.Millisecond,
	}
	// Apply all options before any goroutine starts so cfg reads by janitor and
	// runner never race with setup writes.
	for _, opt := range opts {
		opt(h)
	}
	var n atomic.Int64
	h.cfg.projectFn = func(ctx context.Context, tenant string, id uuid.UUID) (bool, error) {
		h.mu.Lock()
		h.calls++
		h.mu.Unlock()
		select {
		case h.callCh <- struct{}{}:
		default:
		}
		i := int(n.Add(1))
		if h.result != nil {
			return h.result(ctx, i)
		}
		return false, nil
	}
	h.p = newSessionProjectorWithConfig(nil, ctx, h.cfg)
	t.Cleanup(func() {
		cancel()
		h.p.Wait()
	})
	return h
}

func TestHistoryConflictBackoffCappedAtOneSecond(t *testing.T) {
	p := &sessionProjector{cfg: projectorConfig{
		minInterval: 100 * time.Millisecond,
		maxBackoff:  30 * time.Second,
	}}
	// Many consecutive failures: a real fault still backs off toward the 30s cap.
	real := p.backoffForErrorLocked(12, errors.New("database unavailable"))
	if real < 10*time.Second {
		t.Fatalf("real fault backoff too small: %v", real)
	}
	// A data-plane session_history_conflict (export cursor catching up) must resolve quickly.
	// Classification reads the 409 body code, so a reworded message still counts.
	conflict := &product.ManagedServiceError{
		StatusCode: http.StatusConflict,
		Message:    `{"error":"session_history_conflict","message":"cursor catching up, new wording"}`,
	}
	if !isHistoryConflict(conflict) {
		t.Fatal("history conflict not classified")
	}
	if !isHistoryConflict(fmt.Errorf("project failed: %w", conflict)) {
		t.Fatal("wrapped history conflict not classified")
	}
	capped := p.backoffForErrorLocked(12, conflict)
	if capped > historyConflictBackoffCap {
		t.Fatalf("history conflict backoff %v exceeds cap %v", capped, historyConflictBackoffCap)
	}
	if isHistoryConflict(nil) ||
		isHistoryConflict(errors.New("database unavailable")) ||
		isHistoryConflict(&product.ManagedServiceError{
			StatusCode: http.StatusInternalServerError,
			Message:    `{"error":"session_history_conflict"}`,
		}) ||
		isHistoryConflict(&product.ManagedServiceError{
			StatusCode: http.StatusConflict,
			Message:    `{"error":"other_conflict"}`,
		}) {
		t.Fatal("non-history-conflict error classified as history conflict")
	}
}

func (h *projHarness) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

// waitCalls blocks until at least n project calls have started.
func (h *projHarness) waitCalls(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.callCount() >= n {
			return
		}
		select {
		case <-h.callCh:
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("timed out waiting for %d project calls, got %d", n, h.callCount())
}

// waitWaiters blocks until entry id has at least n registered waiters.
func (h *projHarness) waitWaiters(t *testing.T, id uuid.UUID, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.p.mu.Lock()
		e := h.p.entries[id]
		cnt := 0
		if e != nil {
			cnt = len(e.waiters)
		}
		h.p.mu.Unlock()
		if cnt >= n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d waiters on %s", n, id)
}

func waitEntryGone(t *testing.T, p *sessionProjector, id uuid.UUID) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		_, ok := p.entries[id]
		p.mu.Unlock()
		if !ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for entry %s to be reclaimed", id)
}

// --- Scheduling -----------------------------------------------------------

// S5: many Kicks during a single run produce exactly one follow-up run.
func TestProjectorKicksDuringRunCoalesce(t *testing.T) {
	gate := make(chan struct{})
	h := newProjHarness(t, withProjResult(func(ctx context.Context, n int) (bool, error) {
		if n == 1 {
			select {
			case <-gate:
			case <-ctx.Done():
			}
		}
		return false, nil
	}))
	id := uuid.New()
	h.p.Kick("t", id)
	h.waitCalls(t, 1) // first run in progress
	for i := 0; i < 8; i++ {
		h.p.Kick("t", id)
	}
	close(gate)
	h.waitCalls(t, 2) // exactly one follow-up run
	time.Sleep(6 * h.p.cfg.minInterval)
	if got := h.callCount(); got != 2 {
		t.Fatalf("expected coalesced runs=2, got %d", got)
	}
}

// S2/S4: sustained failures plus frequent Kicks respect backoff (no tight loop).
func TestProjectorBackoffUnderRepeatedKicks(t *testing.T) {
	h := newProjHarness(t,
		withProjIntervals(20*time.Millisecond, 80*time.Millisecond, 40*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond),
		withProjResult(func(_ context.Context, n int) (bool, error) {
			return false, errors.New("boom")
		}),
	)
	id := uuid.New()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				h.p.Kick("t", id)
			}
		}
	}()
	h.p.Kick("t", id)
	time.Sleep(400 * time.Millisecond)
	close(stop)
	wg.Wait()
	// With backoff 20/40/80ms and jitter, roughly <=8 runs in 400ms; a tight
	// retry loop would produce dozens.
	if got := h.callCount(); got > 16 {
		t.Fatalf("backoff not honored: %d runs in 400ms", got)
	}
	if got := h.callCount(); got < 2 {
		t.Fatalf("no retries observed: %d runs", got)
	}
}

// S3: live renewal and an external Kick still respect minInterval (one run).
func TestProjectorMinIntervalWithLiveAndKick(t *testing.T) {
	h := newProjHarness(t,
		withProjIntervals(80*time.Millisecond, 160*time.Millisecond, 120*time.Millisecond, 200*time.Millisecond, 20*time.Millisecond),
		withProjResult(func(_ context.Context, n int) (bool, error) {
			return true, nil // live => live renewal while subscribers exist
		}),
	)
	id := uuid.New()
	_, done, _ := h.p.Subscribe("t", id)
	h.waitCalls(t, 1)
	h.p.Kick("t", id) // external kick right after success
	// Only the minInterval-scheduled follow-up should run.
	h.waitCalls(t, 2)
	time.Sleep(2 * h.p.cfg.minInterval)
	if got := h.callCount(); got > 3 {
		t.Fatalf("too many runs with live renewal + kick: %d", got)
	}
	select {
	case <-done:
		t.Fatal("projector unexpectedly closed")
	default:
	}
}

// --- Sync and lifecycle ---------------------------------------------------

// L1: Sync called during a run observes the NEXT run's result.
func TestProjectorSyncReturnsNextRunResult(t *testing.T) {
	gate := make(chan struct{})
	h := newProjHarness(t, withProjResult(func(ctx context.Context, n int) (bool, error) {
		if n == 1 {
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return false, errors.New("first")
		}
		return false, errors.New("second")
	}))
	id := uuid.New()
	h.p.Kick("t", id)
	h.waitCalls(t, 1)
	syncCtx, syncCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer syncCancel()
	syncDone := make(chan error, 1)
	go func() { syncDone <- h.p.Sync(syncCtx, "t", id) }()
	h.waitWaiters(t, id, 1)
	close(gate) // finish first run with "first"
	select {
	case err := <-syncDone:
		// Must be the run that started AFTER Sync registered (target=started+1),
		// never the in-flight "first" run.
		if err == nil || err.Error() != "second" {
			t.Fatalf("Sync returned wrong result (want the next run \"second\"): %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Sync did not observe the next run")
	}
}

// L2/L6: Sync ctx expiry returns ctx.Err(), removes the waiter, and a late
// completing run does not block (buffered delivery + default).
func TestProjectorSyncTimeoutRemovesWaiter(t *testing.T) {
	gate := make(chan struct{})
	h := newProjHarness(t, withProjResult(func(ctx context.Context, n int) (bool, error) {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return false, nil
	}))
	id := uuid.New()
	h.p.Kick("t", id)
	h.waitCalls(t, 1)
	syncCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := h.p.Sync(syncCtx, "t", id)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Sync error = %v, want DeadlineExceeded", err)
	}
	h.waitWaitersCount(t, id, 0)
	close(gate) // the in-flight run completes after the waiter is gone
	// A subsequent Kick still works (runner not wedged).
	h.p.Kick("t", id)
	h.waitCalls(t, 2)
}

func (h *projHarness) waitWaitersCount(t *testing.T, id uuid.UUID, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.p.mu.Lock()
		e := h.p.entries[id]
		cnt := 0
		if e != nil {
			cnt = len(e.waiters)
		}
		h.p.mu.Unlock()
		if cnt == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("waiters count never reached %d for %s", want, id)
}

// L3: canceling base closes all waiters and SSE subscribers; wg drains.
func TestProjectorCloseNotifiesWaitersAndSubscribers(t *testing.T) {
	gate := make(chan struct{})
	h := newProjHarness(t, withProjResult(func(ctx context.Context, n int) (bool, error) {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return false, nil
	}))
	id := uuid.New()
	h.p.Kick("t", id)
	h.waitCalls(t, 1)
	_, done, _ := h.p.Subscribe("t", id)
	syncCtx, syncCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer syncCancel()
	syncErr := make(chan error, 1)
	go func() { syncErr <- h.p.Sync(syncCtx, "t", id) }()
	h.waitWaiters(t, id, 1)

	h.cancel()
	select {
	case err := <-syncErr:
		if !errors.Is(err, errProjectorClosed) {
			t.Fatalf("waiter got %v, want errProjectorClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter not notified on close")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSE done not closed on projector close")
	}
	close(gate)
	drained := make(chan struct{})
	go func() { h.p.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("wg.Wait did not return after close")
	}
}

// Regression: cancel must unblock a gated fake even when its gate is never
// closed (the t.Fatal-before-close path that used to wedge cleanup Wait()).
func TestProjectorCancelUnblocksGatedFake(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	gate := make(chan struct{}) // deliberately never closed
	h := newProjHarness(t, withProjResult(func(ctx context.Context, n int) (bool, error) {
		once.Do(func() { close(entered) })
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return false, nil
	}))
	h.p.Kick("t", uuid.New())
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("fake never entered")
	}
	// Cancel without closing gate; the run ctx (derived from projector base)
	// is cancelled, so Wait() must still drain.
	h.cancel()
	drained := make(chan struct{})
	go func() { h.p.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait hung on gated fake after cancel")
	}
}

// L4: a deleted session (errSessionGone) wakes all waiters and drops the entry.
func TestProjectorSessionGoneWakesWaitersAndDropsEntry(t *testing.T) {
	h := newProjHarness(t, withProjResult(func(_ context.Context, n int) (bool, error) {
		return false, errSessionGone
	}))
	id := uuid.New()
	syncCtx, syncCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer syncCancel()
	err := h.p.Sync(syncCtx, "t", id)
	if !errors.Is(err, errSessionGone) {
		t.Fatalf("waiter got %v, want errSessionGone", err)
	}
	waitEntryGone(t, h.p, id)
}

// L5: an idle entry is reclaimed by the janitor after subscribers leave.
func TestProjectorJanitorReclaimsIdleEntry(t *testing.T) {
	h := newProjHarness(t, withProjIntervals(
		20*time.Millisecond, 60*time.Millisecond, 40*time.Millisecond,
		100*time.Millisecond, 10*time.Millisecond,
	))
	id := uuid.New()
	_, _, release := h.p.Subscribe("t", id)
	h.waitCalls(t, 1)
	release()
	waitEntryGone(t, h.p, id)
}

// §7 observability: triggers are merged and every trigger that arrives while a
// run is pending counts as coalesced (not Sync waiters with a later target).
func TestProjectorMergesTriggersAndCountsCoalesced(t *testing.T) {
	if got := mergeTrigger("kick", "sync"); got != "kick+sync" {
		t.Fatalf("mergeTrigger(kick,sync) = %q", got)
	}
	if got := mergeTrigger("kick+sync", "kick"); got != "kick+sync" {
		t.Fatalf("mergeTrigger must dedupe: got %q", got)
	}

	gate := make(chan struct{})
	h := newProjHarness(t, withProjResult(func(ctx context.Context, n int) (bool, error) {
		if n == 1 {
			select {
			case <-gate: // keep the first run in flight so triggers coalesce
			case <-ctx.Done():
			}
		}
		return false, nil
	}))
	id := uuid.New()
	h.p.Kick("t", id)
	h.waitCalls(t, 1) // first run in flight
	h.p.Kick("t", id) // schedules the next run (dirty was cleared at run start)
	h.p.Kick("t", id) // coalesced into that pending run

	h.p.mu.Lock()
	e := h.p.entries[id]
	trigger, coalesced := e.trigger, e.coalesced
	h.p.mu.Unlock()
	if trigger != "kick" {
		t.Fatalf("trigger = %q, want kick", trigger)
	}
	if coalesced != 1 {
		t.Fatalf("coalesced = %d, want 1", coalesced)
	}
	close(gate)
}
