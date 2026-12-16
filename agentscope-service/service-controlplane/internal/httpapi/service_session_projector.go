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
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/product"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/sessionapi"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/google/uuid"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// sessionProjector serializes public-session projection per session and keeps
// projection off the SSE read path. Triggers only mark a session dirty; a single
// runner per session performs projectPublicSession under a time gate, and SSE
// readers merely wait for a notification and read the journal. Correctness of
// what is projected still comes from the existing advisory lock and per-Turn
// KV receipt; the projector only decides *when* to project.
type sessionProjector struct {
	s          *Server
	base       context.Context
	mu         sync.Mutex
	entries    map[uuid.UUID]*projectorEntry
	closedFlag bool
	closed     chan struct{}
	wg         sync.WaitGroup // runners + janitor + watchClose; timer callbacks are not tracked
	cfg        projectorConfig
}

// projectorConfig holds the timing knobs and the projection hook. Production
// callers use projectorDefaults; tests inject short intervals and a fake
// projection function to exercise scheduling/lifecycle deterministically.
type projectorConfig struct {
	runTimeout    time.Duration
	minInterval   time.Duration
	maxBackoff    time.Duration
	terminalGrace time.Duration
	idleTTL       time.Duration
	janitorEvery  time.Duration
	// projectFn, when set, replaces the real projectPublicSession call. It
	// returns whether the session is still live (has a non-terminal Turn).
	projectFn func(ctx context.Context, tenant string, id uuid.UUID) (live bool, err error)
}

func projectorDefaults() projectorConfig {
	return projectorConfig{
		runTimeout:    projectorRunTimeout,
		minInterval:   projectorMinInterval,
		maxBackoff:    projectorMaxBackoff,
		terminalGrace: projectorTerminalGrace,
		idleTTL:       projectorIdleTTL,
		janitorEvery:  projectorJanitorEvery,
	}
}

type projectorEntry struct {
	tenant string
	id     uuid.UUID

	// scheduling
	dirty      bool
	dirtySince time.Time
	running    bool
	nextRunAt  time.Time
	timer      *time.Timer
	timerGen   uint64
	failures   int
	trigger    string
	coalesced  int // triggers merged into the pending run before it starts

	// Sync
	started uint64
	waiters map[*projectorWaiter]struct{}

	// subscribers
	notify      chan struct{}
	subscribers int
	liveUntil   time.Time

	lastSuccess time.Time
	lastErr     error
	idleSince   time.Time
}

type projectorWaiter struct {
	target uint64
	ch     chan error // buffered 1; runner delivery never blocks
}

const (
	projectorRunTimeout    = 120 * time.Second
	projectorMinInterval   = time.Second
	projectorMaxBackoff    = 30 * time.Second
	projectorTerminalGrace = 5 * time.Second
	projectorIdleTTL       = 5 * time.Minute
	projectorJanitorEvery  = time.Minute
)

var (
	errProjectorClosed = errors.New("session projector closed")
	errSessionGone     = errors.New("session no longer exists")
)

func newSessionProjector(s *Server, base context.Context) *sessionProjector {
	return newSessionProjectorWithConfig(s, base, projectorDefaults())
}

func newSessionProjectorWithConfig(s *Server, base context.Context, cfg projectorConfig) *sessionProjector {
	p := &sessionProjector{
		s:       s,
		base:    base,
		entries: make(map[uuid.UUID]*projectorEntry),
		closed:  make(chan struct{}),
		cfg:     cfg,
	}
	p.wg.Add(1)
	go p.watchClose()
	p.wg.Add(1)
	go p.janitor()
	return p
}

func (p *sessionProjector) watchClose() {
	defer p.wg.Done()
	<-p.base.Done()
	p.close()
}

// close is idempotent. It must not be called while holding p.mu.
func (p *sessionProjector) close() {
	p.mu.Lock()
	if p.closedFlag {
		p.mu.Unlock()
		return
	}
	p.closedFlag = true
	for _, e := range p.entries {
		p.stopTimerLocked(e)
		for w := range e.waiters {
			select {
			case w.ch <- errProjectorClosed:
			default:
			}
			delete(e.waiters, w)
		}
	}
	p.mu.Unlock()
	close(p.closed)
}

// Kick marks the session dirty and schedules a run if needed. It never blocks
// on projection work.
func (p *sessionProjector) Kick(tenant string, id uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closedFlag {
		return
	}
	e := p.entryLocked(tenant, id)
	p.markDirtyLocked(e, "kick")
	p.scheduleLocked(e)
}

// Sync marks the session dirty and waits for one run that starts after this
// call. ctx expiry returns ctx.Err() without cancelling the background run.
func (p *sessionProjector) Sync(ctx context.Context, tenant string, id uuid.UUID) error {
	p.mu.Lock()
	if p.closedFlag {
		p.mu.Unlock()
		return errProjectorClosed
	}
	e := p.entryLocked(tenant, id)
	w := &projectorWaiter{target: e.started + 1, ch: make(chan error, 1)}
	e.waiters[w] = struct{}{}
	p.markDirtyLocked(e, "sync")
	p.scheduleLocked(e)
	closed := p.closed
	p.mu.Unlock()

	select {
	case err := <-w.ch:
		return err
	case <-ctx.Done():
		p.mu.Lock()
		delete(e.waiters, w)
		p.mu.Unlock()
		return ctx.Err()
	case <-closed:
		p.mu.Lock()
		delete(e.waiters, w)
		p.mu.Unlock()
		return errProjectorClosed
	}
}

// Subscribe registers a reader. wake returns the current notification channel,
// done fires when the projector closes, and release is idempotent.
func (p *sessionProjector) Subscribe(tenant string, id uuid.UUID) (wake func() <-chan struct{}, done <-chan struct{}, release func()) {
	p.mu.Lock()
	e := p.entryLocked(tenant, id)
	e.subscribers++
	p.markDirtyLocked(e, "subscribe")
	p.scheduleLocked(e)
	closed := p.closed
	p.mu.Unlock()

	var once sync.Once
	return func() <-chan struct{} {
			p.mu.Lock()
			defer p.mu.Unlock()
			return e.notify
		}, closed, func() {
			once.Do(func() {
				p.mu.Lock()
				e.subscribers--
				p.mu.Unlock()
			})
		}
}

func (p *sessionProjector) entryLocked(tenant string, id uuid.UUID) *projectorEntry {
	if e, ok := p.entries[id]; ok {
		return e
	}
	e := &projectorEntry{
		tenant:    tenant,
		id:        id,
		waiters:   make(map[*projectorWaiter]struct{}),
		notify:    make(chan struct{}),
		idleSince: time.Now(),
	}
	p.entries[id] = e
	return e
}

func (p *sessionProjector) markDirtyLocked(e *projectorEntry, trigger string) {
	if !e.dirty {
		e.dirty = true
		e.dirtySince = time.Now()
	} else {
		// This trigger arrived while a run was already pending, so it is
		// coalesced into that run (§7 "被合并的触发次数").
		e.coalesced++
	}
	e.trigger = mergeTrigger(e.trigger, trigger)
}

// mergeTrigger keeps all distinct sources of a pending run so the observation
// log can show them combined (§7 "可取多个合并值").
func mergeTrigger(existing, next string) string {
	if next == "" || existing == next {
		return existing
	}
	if existing == "" {
		return next
	}
	if strings.Contains(existing, next) {
		return existing
	}
	return existing + "+" + next
}

func (p *sessionProjector) scheduleLocked(e *projectorEntry) {
	if p.closedFlag || !e.dirty || e.running {
		return
	}
	now := time.Now()
	if !now.Before(e.nextRunAt) {
		p.stopTimerLocked(e)
		e.running = true
		p.wg.Add(1)
		go p.runner(e)
		return
	}
	p.armTimerLocked(e, e.nextRunAt)
}

func (p *sessionProjector) stopTimerLocked(e *projectorEntry) {
	e.timerGen++
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
}

func (p *sessionProjector) armTimerLocked(e *projectorEntry, at time.Time) {
	if e.timer != nil {
		e.timer.Stop()
	}
	e.timerGen++
	gen := e.timerGen
	delay := time.Until(at)
	if delay < 0 {
		delay = 0
	}
	e.timer = time.AfterFunc(delay, func() { p.timerFired(e, gen) })
}

func (p *sessionProjector) timerFired(e *projectorEntry, gen uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen != e.timerGen || p.closedFlag {
		return
	}
	e.timer = nil
	p.scheduleLocked(e)
}

func (p *sessionProjector) backoffLocked(failures int) time.Duration {
	d := p.cfg.minInterval
	for i := 1; i < failures && d < p.cfg.maxBackoff; i++ {
		d *= 2
	}
	if d > p.cfg.maxBackoff {
		d = p.cfg.maxBackoff
	}
	jitter := 0.8 + rand.Float64()*0.4 // ±20%
	return time.Duration(float64(d) * jitter)
}

// historyConflictBackoffCap bounds the retry delay for a benign data-plane
// session_history_conflict (export cursor catching up). Such a conflict resolves
// on the next pass and must not pay the real-fault exponential backoff that
// previously delayed body delivery by tens of seconds.
const historyConflictBackoffCap = time.Second

func isHistoryConflict(err error) bool {
	var apiErr *product.ManagedServiceError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		return false
	}
	// The data plane puts its machine code in the 409 body, not in the status text.
	var body struct {
		Code string `json:"error"`
	}
	if json.Unmarshal([]byte(apiErr.Message), &body) != nil {
		return false
	}
	return body.Code == "session_history_conflict"
}

// backoffForErrorLocked keeps real faults on the existing maxBackoff (30s) curve,
// but caps a history conflict at one second regardless of the failure count.
func (p *sessionProjector) backoffForErrorLocked(failures int, err error) time.Duration {
	d := p.backoffLocked(failures)
	if isHistoryConflict(err) && d > historyConflictBackoffCap {
		return historyConflictBackoffCap
	}
	return d
}

// hasNonTerminalTurn reports whether the session still has a live Turn.
func (p *sessionProjector) hasNonTerminalTurn(ctx context.Context, id uuid.UUID) bool {
	invs, err := p.s.store.Endpoints().ListInvocations(ctx, store.EndpointInvocationFilter{
		EndpointID: id, ActiveOnly: true, Limit: 1,
	})
	return err == nil && len(invs) > 0
}

// project performs one projection. Tests inject cfg.projectFn; production uses
// the real projectPublicSession and derives liveness from active Turns.
func (p *sessionProjector) project(ctx context.Context, tenant string, id uuid.UUID) (bool, error) {
	if p.cfg.projectFn != nil {
		return p.cfg.projectFn(ctx, tenant, id)
	}
	session, err := sessionapi.Get(ctx, p.s.store, tenant, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, errSessionGone
		}
		return false, err
	}
	if err := p.s.projectPublicSession(ctx, session); err != nil {
		return false, err
	}
	return p.hasNonTerminalTurn(ctx, id), nil
}

func (p *sessionProjector) runner(e *projectorEntry) {
	defer p.wg.Done()
	for {
		p.mu.Lock()
		if p.closedFlag || !e.dirty {
			e.running = false
			e.idleSince = time.Now()
			p.mu.Unlock()
			return
		}
		if now := time.Now(); now.Before(e.nextRunAt) {
			e.running = false
			p.scheduleLocked(e)
			p.mu.Unlock()
			return
		}
		started := time.Now()
		oldestDirtyAge := time.Duration(0)
		if !e.dirtySince.IsZero() {
			oldestDirtyAge = started.Sub(e.dirtySince)
		}
		sinceLastSuccess := time.Duration(0)
		if !e.lastSuccess.IsZero() {
			sinceLastSuccess = started.Sub(e.lastSuccess)
		}
		e.dirty = false
		e.dirtySince = time.Time{}
		runID := e.started + 1
		e.started = runID
		trigger := e.trigger
		coalesced := e.coalesced
		e.trigger = ""
		e.coalesced = 0
		p.mu.Unlock()

		var err error
		var live bool
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("projection panic: %v", r)
				}
			}()
			ctx, cancel := context.WithTimeout(p.base, p.cfg.runTimeout)
			defer cancel()
			live, err = p.project(ctx, e.tenant, e.id)
		}()

		now := time.Now()
		p.mu.Lock()
		for w := range e.waiters {
			if w.target <= runID {
				select {
				case w.ch <- err:
				default:
				}
				delete(e.waiters, w)
			}
		}
		closed := p.closedFlag
		if err == nil {
			close(e.notify)
			e.notify = make(chan struct{})
			e.lastSuccess = now
			e.failures = 0
			e.nextRunAt = now.Add(p.cfg.minInterval)
			if live {
				e.liveUntil = now.Add(p.cfg.terminalGrace)
			}
			if (live || now.Before(e.liveUntil)) && e.subscribers > 0 {
				p.markDirtyLocked(e, "live")
			}
		} else if errors.Is(err, errSessionGone) {
			// Session deleted: wake every waiter, even ones waiting for a later
			// run, or they would hang until their ctx deadline.
			for w := range e.waiters {
				select {
				case w.ch <- errSessionGone:
				default:
				}
				delete(e.waiters, w)
			}
			delete(p.entries, e.id)
			p.mu.Unlock()
			return
		} else {
			e.failures++
			e.lastErr = err
			e.nextRunAt = now.Add(p.backoffForErrorLocked(e.failures, err))
			p.markDirtyLocked(e, "retry")
		}
		failures := e.failures
		p.mu.Unlock()

		if !closed {
			logProjectionRun(e.id, runID, trigger, err, now.Sub(started), failures, oldestDirtyAge, sinceLastSuccess, coalesced)
		}
	}
}

func logProjectionRun(id uuid.UUID, runID uint64, trigger string, err error, duration time.Duration, failures int, oldestDirtyAge time.Duration, sinceLastSuccess time.Duration, coalesced int) {
	ok := err == nil
	fields := []any{
		"session_id", maskSessionID(id.String()),
		"run_id", runID,
		"trigger", trigger,
		"duration_ms", duration.Milliseconds(),
		"ok", ok,
		"consecutive_failures", failures,
		"oldest_dirty_age_ms", oldestDirtyAge.Milliseconds(),
		"since_last_success_ms", sinceLastSuccess.Milliseconds(),
		"coalesced", coalesced,
	}
	logger := log.Log.WithName("session-projection")
	if !ok || duration > 5*time.Second || oldestDirtyAge > 30*time.Second || sinceLastSuccess > 30*time.Second {
		if !ok {
			fields = append(fields, "error", err.Error())
		}
		logger.Info("public session projection run", fields...)
		return
	}
	logger.V(1).Info("public session projection run", fields...)
}

func (p *sessionProjector) janitor() {
	defer p.wg.Done()
	ticker := time.NewTicker(p.cfg.janitorEvery)
	defer ticker.Stop()
	for {
		select {
		case <-p.base.Done():
			return
		case <-ticker.C:
			p.mu.Lock()
			now := time.Now()
			for id, e := range p.entries {
				if !e.running && e.timer == nil && len(e.waiters) == 0 && e.subscribers == 0 && !e.dirty && now.Sub(e.idleSince) > p.cfg.idleTTL {
					delete(p.entries, id)
				}
			}
			p.mu.Unlock()
		}
	}
}

// Wait blocks until all projector goroutines have exited. Tests use it to
// assert no goroutine/timer leaks after shutdown.
func (p *sessionProjector) Wait() { p.wg.Wait() }
