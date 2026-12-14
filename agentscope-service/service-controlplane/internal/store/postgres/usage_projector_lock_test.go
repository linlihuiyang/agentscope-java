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

package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/usage"
)

type recordingAdvisoryExec struct {
	args []any
}

func (e *recordingAdvisoryExec) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	e.args = args
	return pgconn.CommandTag{}, nil
}

func TestUsageProjectorAdvisoryLockProtocolUsesSharedKey(t *testing.T) {
	exec := &recordingAdvisoryExec{}
	if err := lockUsageProjector(context.Background(), exec); err != nil {
		t.Fatal(err)
	}
	want := advisorySessionKey(store.UsageProjectorSessionLockKey)
	if len(exec.args) != 1 || exec.args[0] != want {
		t.Fatalf("writer lock key = %v, want shared projector key %d", exec.args, want)
	}
}

func TestPostgresUsageProjectorSerializesConcurrentCommits(t *testing.T) {
	testPostgresUsageProjectorInterleaving(t, false)
}

func TestPostgresUsageProjectorInitializationSerializesConcurrentCommits(t *testing.T) {
	testPostgresUsageProjectorInterleaving(t, true)
}

type appendEventResult struct {
	event *store.SessionEvent
	err   error
}

type projectorStateGateStore struct {
	store.Store
	usage store.UsageRepository
}

func (s *projectorStateGateStore) Usage() store.UsageRepository { return s.usage }

type projectorStateGateUsage struct {
	store.UsageRepository
	entered chan struct{}
	release chan struct{}
}

func (r *projectorStateGateUsage) UsageProjectorState(ctx context.Context) (store.UsageProjectorState, error) {
	close(r.entered)
	select {
	case <-r.release:
		return r.UsageRepository.UsageProjectorState(ctx)
	case <-ctx.Done():
		return store.UsageProjectorState{}, ctx.Err()
	}
}

func TestPostgresEventAppendDoesNotDeadlockWithProjectorOnSingleConnectionPool(t *testing.T) {
	cfg := serviceMigrationConfig(t)
	cfg.MaxOpenConns = 1
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	opened, err := store.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: uuid.NewString(), AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.Connect(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())

	gate := &projectorStateGateUsage{UsageRepository: opened.Usage(), entered: make(chan struct{}), release: make(chan struct{})}
	gated := &projectorStateGateStore{Store: opened, usage: gate}
	projectorResult := make(chan error, 1)
	go func() { projectorResult <- usage.NewProjector(gated).ProcessOnce(ctx) }()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("projector did not acquire its lock")
	}

	appendResult := make(chan error, 1)
	go func() {
		appendResult <- opened.Events().Append(ctx, &store.SessionEvent{
			SessionFK: session.ID, Seq: 1, EventType: "usage.recorded", OccurredAt: time.Now().UTC(),
			FrameworkMeta: []byte(`{"model_call_id":"single-pool","status":"completed","usage":{"inputTokens":1,"outputTokens":1}}`),
		})
	}()
	usageKey := advisorySessionKey(store.UsageProjectorSessionLockKey)
	waitForAdvisoryWaiters(t, ctx, observer, int64(uint32(uint64(usageKey)>>32)), int64(uint32(usageKey)), 1)
	close(gate.release)

	select {
	case err := <-projectorResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("projector deadlocked waiting for the pool connection held by Append")
	}
	select {
	case err := <-appendResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("append did not finish after the projector released its lock")
	}
}

func testPostgresUsageProjectorInterleaving(t *testing.T, initialize bool) {
	cfg := serviceMigrationConfig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	opened, err := store.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: uuid.NewString(), AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if !initialize {
		if err := usage.NewProjector(opened).ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}

	gate, err := pgx.Connect(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close(context.Background())
	gateClass := int32(uint32(time.Now().UnixNano()) & 0x7fffffff)
	gateObject := int32(1)
	if _, err := gate.Exec(ctx, `SELECT pg_advisory_lock($1,$2)`, gateClass, gateObject); err != nil {
		t.Fatal(err)
	}
	gateHeld := true
	defer func() {
		if gateHeld {
			_, _ = gate.Exec(context.Background(), `SELECT pg_advisory_unlock($1,$2)`, gateClass, gateObject)
		}
	}()
	function := fmt.Sprintf(`CREATE FUNCTION block_first_usage_event() RETURNS trigger AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock(%d,%d);
			RETURN NEW;
		END
	$$ LANGUAGE plpgsql`, gateClass, gateObject)
	if _, err := gate.Exec(ctx, function); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(ctx, `CREATE TRIGGER block_first_usage_event AFTER INSERT ON session_events
		FOR EACH ROW WHEN (NEW.seq=1) EXECUTE FUNCTION block_first_usage_event()`); err != nil {
		t.Fatal(err)
	}

	newEvent := func(seq int, callID string) *store.SessionEvent {
		return &store.SessionEvent{
			SessionFK: session.ID, Seq: seq, EventType: "usage.recorded", OccurredAt: time.Date(2026, 1, 1, 10, seq, 0, 0, time.UTC),
			FrameworkMeta: []byte(`{"model_call_id":"` + callID + `","status":"completed","usage":{"inputTokens":1,"outputTokens":1}}`),
		}
	}
	lowResult := make(chan appendEventResult, 1)
	lowEvent := newEvent(1, "low-id")
	go func() {
		err := opened.Events().Append(ctx, lowEvent)
		lowResult <- appendEventResult{event: lowEvent, err: err}
	}()
	waitForAdvisoryWaiters(t, ctx, gate, int64(gateClass), int64(gateObject), 1)

	highResult := make(chan appendEventResult, 1)
	highEvent := newEvent(2, "high-id")
	go func() {
		err := opened.Events().Append(ctx, highEvent)
		highResult <- appendEventResult{event: highEvent, err: err}
	}()
	usageKey := advisorySessionKey(store.UsageProjectorSessionLockKey)
	usageClass := int64(uint32(uint64(usageKey) >> 32))
	usageObject := int64(uint32(usageKey))
	var earlyHigh *appendEventResult
	highCommittedEarly := waitForAppendOrAdvisoryWaiter(t, ctx, gate, highResult, usageClass, usageObject, &earlyHigh)

	projectorResult := make(chan error, 1)
	go func() { projectorResult <- usage.NewProjector(opened).ProcessOnce(ctx) }()
	projectorFinishedEarly := false
	if highCommittedEarly {
		select {
		case err := <-projectorResult:
			if err != nil {
				t.Fatal(err)
			}
			projectorFinishedEarly = true
		case <-time.After(5 * time.Second):
			t.Fatal("projector did not finish after the high ID committed")
		}
	} else {
		waitForAdvisoryWaiters(t, ctx, gate, usageClass, usageObject, 2)
	}

	if _, err := gate.Exec(ctx, `SELECT pg_advisory_unlock($1,$2)`, gateClass, gateObject); err != nil {
		t.Fatal(err)
	}
	gateHeld = false
	low := receiveAppendResult(t, lowResult)
	if low.err != nil {
		t.Fatal(low.err)
	}
	high := earlyHigh
	if high == nil {
		result := receiveAppendResult(t, highResult)
		high = &result
	}
	if high.err != nil {
		t.Fatal(high.err)
	}
	if !projectorFinishedEarly {
		select {
		case err := <-projectorResult:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("projector did not finish after the low ID committed")
		}
	}
	if low.event.ID >= high.event.ID {
		t.Fatalf("test did not allocate a lower uncommitted ID: low=%d high=%d", low.event.ID, high.event.ID)
	}
	if err := usage.NewProjector(opened).ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}

	lowFact, lowErr := opened.Usage().UsageFactByKey(ctx, "a", "external", "low-id")
	highFact, highErr := opened.Usage().UsageFactByKey(ctx, "a", "external", "high-id")
	state, err := opened.Usage().UsageProjectorState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if initialize && lowErr != nil && highErr != nil {
		if highCommittedEarly || !state.Initialized || state.LastEventID != high.event.ID {
			t.Fatalf("initialization skipped a late low ID commit: low=%d high=%d state=%+v highEarly=%v", low.event.ID, high.event.ID, state, highCommittedEarly)
		}
		return
	}
	if lowErr != nil || highErr != nil || lowFact == nil || highFact == nil {
		t.Fatalf("interleaved commit lost an event: low=%+v (%v) high=%+v (%v) state=%+v", lowFact, lowErr, highFact, highErr, state)
	}
	if state.LastEventID != high.event.ID {
		t.Fatalf("cursor did not include both commits: %+v, high=%d", state, high.event.ID)
	}
}

func waitForAppendOrAdvisoryWaiter(t *testing.T, ctx context.Context, conn *pgx.Conn, result <-chan appendEventResult, classID, objectID int64, early **appendEventResult) bool {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case value := <-result:
			*early = &value
			return true
		default:
		}
		if advisoryWaiterCount(ctx, conn, classID, objectID) >= 1 {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("high ID append neither committed nor waited for the projector lock")
	return false
}

func waitForAdvisoryWaiters(t *testing.T, ctx context.Context, conn *pgx.Conn, classID, objectID int64, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if advisoryWaiterCount(ctx, conn, classID, objectID) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d advisory waiters on (%d,%d)", want, classID, objectID)
}

func advisoryWaiterCount(ctx context.Context, conn *pgx.Conn, classID, objectID int64) int {
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_locks
		WHERE locktype='advisory' AND NOT granted AND classid::bigint=$1 AND objid::bigint=$2`, classID, objectID).Scan(&count); err != nil {
		return 0
	}
	return count
}

func receiveAppendResult(t *testing.T, result <-chan appendEventResult) appendEventResult {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-time.After(10 * time.Second):
		t.Fatal("event append did not finish")
		return appendEventResult{}
	}
}

func TestPostgresEventAppendConflictReleasesLockAndNotifyStillWorks(t *testing.T) {
	cfg := serviceMigrationConfig(t)
	cfg.MaxOpenConns = 1
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	opened, err := store.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	session, err := opened.Sessions().Upsert(ctx, &store.Session{Tenant: "a", Namespace: "default", SessionID: uuid.NewString(), AgentID: uuid.New(), AgentName: "root"})
	if err != nil {
		t.Fatal(err)
	}
	event := &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "message.completed", OccurredAt: time.Now().UTC()}
	if err := opened.Events().Append(ctx, event); err != nil {
		t.Fatal(err)
	}
	duplicate := &store.SessionEvent{SessionFK: session.ID, Seq: 1, EventType: "message.completed", OccurredAt: time.Now().UTC()}
	if err := opened.Events().Append(ctx, duplicate); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate append returned %v, want ErrConflict", err)
	}
	listener, err := pgx.Connect(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(context.Background())
	if _, err := listener.Exec(ctx, "LISTEN "+sessionEventNotifyChannel); err != nil {
		t.Fatal(err)
	}
	notification := make(chan *pgconn.Notification, 1)
	notificationErr := make(chan error, 1)
	go func() {
		value, err := listener.WaitForNotification(ctx)
		if err != nil {
			notificationErr <- err
			return
		}
		notification <- value
	}()
	if err := opened.Events().Append(ctx, &store.SessionEvent{SessionFK: session.ID, Seq: 2, EventType: "message.completed", OccurredAt: time.Now().UTC()}); err != nil {
		t.Fatalf("append after conflict rollback did not release its lock: %v", err)
	}
	select {
	case value := <-notification:
		if value.Payload != session.ID.String() {
			t.Fatalf("unexpected notification payload: %s", value.Payload)
		}
	case err := <-notificationErr:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("pg_notify no longer emitted the session event notification")
	}
}
