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

package invocation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	_ "github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
	"github.com/google/uuid"
)

func TestJournalSnapshotRetainsPrefixesAndToolFragments(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Driver: store.DriverMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	j := Journal{Store: st, Tenant: "t", InvocationID: uuid.New()}
	appendEvent := func(key, kind string, data map[string]any) {
		t.Helper()
		if _, err := j.Append(ctx, key, kind, data); err != nil {
			t.Fatal(err)
		}
	}
	d := func(content ...any) map[string]any {
		return map[string]any{"execution_id": "a", "item_id": "m", "content": content}
	}
	appendEvent("1", "item.delta", d(map[string]any{"type": "text", "text": "before "}))
	appendEvent("2", "item.delta", d(map[string]any{"type": "text", "text": "refresh"}, map[string]any{"type": "tool_use", "id": "tool-1", "name": "search", "content": "{\"q\":"}))
	appendEvent("3", "item.delta", d(map[string]any{"type": "tool_use", "content": "\"x\"}"}))
	appendEvent("3", "item.delta", d(map[string]any{"type": "tool_use", "content": "\"x\"}"}))
	snapshot, err := j.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := field(object(blocks(object(snapshot.Items["m"]["item"])["content"])[0]), "text"); got != "before refresh" {
		t.Fatalf("lost prefix %q", got)
	}
	if got := field(snapshot.Tools["a:tool-1"], "arguments"); got != "{\"q\":\"x\"}" {
		t.Fatalf("bad arguments %q", got)
	}
	appendEvent("4", "tool.completed", map[string]any{"execution_id": "a", "tool_call_id": "tool-1", "output": []any{"ok"}})
	events, _, more, err := j.Events(ctx, snapshot.AsOf, 10)
	if err != nil || more || len(events) != 1 || events[0].Type != "tool.completed" {
		t.Fatalf("replay %v %v %v", events, more, err)
	}
	if _, err = Position(uuid.New(), snapshot.AsOf); err == nil {
		t.Fatal("accepted cross-invocation cursor")
	}
}
func TestUncommittedSourceIndexCannotAliasAnotherEvent(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(ctx, store.Config{Driver: store.DriverMemory})
	defer st.Close()
	j := Journal{Store: st, Tenant: "t", InvocationID: uuid.New()}
	id := uuid.NewSHA1(j.InvocationID, []byte("orphan")).String()
	raw, _ := json.Marshal(sourceReceipt{Sequence: 1})
	_, _ = st.KV().Put(ctx, "t", j.path(), "source/"+id, raw)
	if _, err := j.Append(ctx, "other", "step.updated", map[string]any{"step_id": "b"}); err != nil {
		t.Fatal(err)
	}
	event, err := j.Append(ctx, "orphan", "step.updated", map[string]any{"step_id": "a"})
	if err != nil {
		t.Fatal(err)
	}
	if event.Sequence != 2 {
		t.Fatalf("orphan aliased committed event: %+v", event)
	}
}
func TestSchemasSupportNestedConstraintsAndBlockRemoteReferences(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","minimum":2}},"required":["n"],"additionalProperties":false}`)
	if err := Validate(schema, map[string]any{"n": float64(1)}); err == nil {
		t.Fatal("minimum not enforced")
	}
	if err := Validate(schema, map[string]any{"n": float64(2)}); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(json.RawMessage(`{"$ref":"https://example.invalid/schema"}`)); err == nil {
		t.Fatal("remote schema allowed")
	}
}
func TestAppendBatchMatchesSingleAppendSemantics(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Driver: store.DriverMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	j := Journal{Store: st, Tenant: "t", InvocationID: uuid.New()}
	batch := make([]BatchEvent, 0, checkpointInterval+6)
	for n := 0; n < checkpointInterval+6; n++ {
		batch = append(batch, BatchEvent{Source: fmt.Sprint(n), Type: "item.delta", Data: map[string]any{"execution_id": "a", "item_id": "m", "content": []any{map[string]any{"type": "text", "text": "x"}}}})
	}
	events, err := j.AppendBatch(ctx, batch)
	if err != nil {
		t.Fatal(err)
	}
	for i, event := range events {
		if event.Sequence != int64(i+1) {
			t.Fatalf("event %d sequence %d", i, event.Sequence)
		}
	}
	// Replaying the same sources mixed with new ones dedups and only appends the tail.
	again, err := j.AppendBatch(ctx, append(append([]BatchEvent{}, batch...), BatchEvent{Source: "tail", Type: "step.updated", Data: map[string]any{"step_id": "s"}}))
	if err != nil {
		t.Fatal(err)
	}
	if again[len(again)-1].Sequence != checkpointInterval+7 || again[0].Sequence != 1 {
		t.Fatalf("dedup replay got %+v ... %+v", again[0], again[len(again)-1])
	}
	// The checkpoint crossed inside the batch keeps Snapshot replay bounded and correct.
	row, err := st.KV().Get(ctx, "t", j.path(), "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint snapshotCheckpoint
	if err = json.Unmarshal(row.Value, &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.Sequence != checkpointInterval {
		t.Fatalf("checkpoint at %d", checkpoint.Sequence)
	}
	snapshot, err := j.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := field(object(blocks(object(snapshot.Items["m"]["item"])["content"])[0]), "text"); got != strings.Repeat("x", checkpointInterval+6) {
		t.Fatalf("snapshot text length %d", len(got))
	}
	if _, _, more, err := j.Events(ctx, snapshot.AsOf, 10); err != nil || more {
		t.Fatalf("caught-up replay more=%v err=%v", more, err)
	}
}

type countingKV struct {
	store.KVRepository
	gets         int
	searchAfters int
}

func (c *countingKV) Get(ctx context.Context, tenant, nsPath, key string) (*store.KVItem, error) {
	c.gets++
	return c.KVRepository.Get(ctx, tenant, nsPath, key)
}

func (c *countingKV) SearchAfter(ctx context.Context, tenant, nsPath, afterKey string, limit int) ([]*store.KVItem, error) {
	c.searchAfters++
	return c.KVRepository.SearchAfter(ctx, tenant, nsPath, afterKey, limit)
}

type countingStore struct {
	store.Store
	kv *countingKV
}

func (s countingStore) KV() store.KVRepository { return s.kv }

// txTrackingKV records that AppendBatch routes the whole batch through one
// WithinTx and performs every write against the tx-bound repository, not the
// outer one. It mirrors the postgres behavior that one commit serves the batch.
type txTrackingKV struct {
	store.KVRepository
	withinTxCalls int
	txPuts        int
}

func (c *txTrackingKV) WithinTx(ctx context.Context, fn func(store.KVRepository) error) error {
	c.withinTxCalls++
	tx := &txCountingKV{KVRepository: c.KVRepository, owner: c}
	return fn(tx)
}

type txCountingKV struct {
	store.KVRepository
	owner *txTrackingKV
}

func (c *txCountingKV) Put(ctx context.Context, tenant, nsPath, key string, value json.RawMessage) (int64, error) {
	c.owner.txPuts++
	return c.KVRepository.Put(ctx, tenant, nsPath, key, value)
}

type txTrackingStore struct {
	store.Store
	kv *txTrackingKV
}

func (s txTrackingStore) KV() store.KVRepository { return s.kv }

func TestAppendBatchRunsWholeBatchInOneTransaction(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Driver: store.DriverMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tracking := &txTrackingKV{KVRepository: st.KV()}
	j := Journal{Store: txTrackingStore{Store: st, kv: tracking}, Tenant: "t", InvocationID: uuid.New()}

	batch := make([]BatchEvent, 0, checkpointInterval+2)
	for n := 0; n < checkpointInterval+2; n++ {
		batch = append(batch, BatchEvent{Source: fmt.Sprint(n), Type: "item.delta", Data: map[string]any{"n": n}})
	}
	events, err := j.AppendBatch(ctx, batch)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != len(batch) {
		t.Fatalf("appended %d events, want %d", len(events), len(batch))
	}
	if tracking.withinTxCalls != 1 {
		t.Fatalf("WithinTx called %d times, want 1 (whole batch in one tx)", tracking.withinTxCalls)
	}
	// Two Puts per new event (body + receipt) + head + snapshot checkpoint.
	wantPuts := len(batch)*2 + 2
	if tracking.txPuts != wantPuts {
		t.Fatalf("tx Puts = %d, want %d (all writes inside the tx)", tracking.txPuts, wantPuts)
	}
}

func TestJournalEventsReadsPageWithOneRangeQuery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Driver: store.DriverMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	j := Journal{Store: st, Tenant: "t", InvocationID: uuid.New()}
	const total = 120
	for i := 0; i < total; i++ {
		if _, err = j.Append(ctx, fmt.Sprintf("event-%03d", i), "item.delta", map[string]any{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	counting := &countingKV{KVRepository: st.KV()}
	reader := Journal{Store: countingStore{Store: st, kv: counting}, Tenant: "t", InvocationID: j.InvocationID}

	events, next, more, err := reader.Events(ctx, "", 100)
	if err != nil || len(events) != 100 || !more {
		t.Fatalf("first page: events=%d more=%v err=%v", len(events), more, err)
	}
	if counting.searchAfters != 1 || counting.gets != 1 {
		t.Fatalf("first page used %d range reads and %d gets, want 1 and 1", counting.searchAfters, counting.gets)
	}

	counting.gets, counting.searchAfters = 0, 0
	events, _, more, err = reader.Events(ctx, next, 100)
	if err != nil || len(events) != total-100 || more {
		t.Fatalf("second page: events=%d more=%v err=%v", len(events), more, err)
	}
	if counting.searchAfters != 1 || counting.gets != 1 {
		t.Fatalf("second page used %d range reads and %d gets, want 1 and 1", counting.searchAfters, counting.gets)
	}
	for i, event := range events {
		if event.Sequence != int64(101+i) {
			t.Fatalf("event %d sequence = %d, want %d", i, event.Sequence, 101+i)
		}
	}
}

func TestJournalEventsReportsMissingSequence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{Driver: store.DriverMemory})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	j := Journal{Store: st, Tenant: "t", InvocationID: uuid.New()}
	for n := 1; n <= 3; n++ {
		if _, err = j.Append(ctx, fmt.Sprintf("event-%d", n), "item.delta", map[string]any{"n": n}); err != nil {
			t.Fatal(err)
		}
	}
	if err = st.KV().Delete(ctx, "t", j.path()+"/events", fmt.Sprintf("%020d", 2)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = j.Events(ctx, "", 10); err == nil {
		t.Fatal("missing journal event was silently skipped")
	}
}
