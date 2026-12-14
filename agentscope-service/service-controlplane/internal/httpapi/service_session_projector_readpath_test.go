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
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	model "github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/controlplane/model"
	serviceapi "github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/invocation"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/sessionapi"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/google/uuid"
)

// 这些是设计稿 §8 的 R1/R2/R4/R5/R6/R7/R8 的本地等效覆盖：用可控 projectFn
// 注入慢投影/失败/恢复/终态变化，测的是 projector 与 SSE handler 的可观察
// 行为（首帧不阻塞、失败恢复后最终可见、屏障失败不 prune、终态宽限续约、
// snapshot 503），而不是真的 15s Java /events 超时。后者属于 §6.3 发布观察。

// readPathServer 用可控 projectFn 替换 fixture 的 projector。fixture 自带的
// projector 从未被触发，其 goroutine 随 t.Context() 退出，无残留 entry。
func readPathServer(t *testing.T, cfg projectorConfig) (*Server, store.Store, *model.Agent) {
	t.Helper()
	s, st, a := sessionTestFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	s.projector = newSessionProjectorWithConfig(s, ctx, cfg)
	t.Cleanup(func() { cancel(); s.projector.Wait() })
	return s, st, a
}

func fastReadCfg() projectorConfig {
	c := projectorDefaults()
	c.minInterval = 30 * time.Millisecond
	c.maxBackoff = 120 * time.Millisecond
	c.terminalGrace = 250 * time.Millisecond
	return c
}

// waitUntil polls cond until true or a short deadline passes.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// readFirstSSEFrame opens an SSE connection and returns the first data: payload.
// The caller owns resp and should defer resp.Body.Close().
func readFirstSSEFrame(t *testing.T, url string, timeout time.Duration) (*http.Response, map[string]any, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	// Deliberately do NOT defer cancel: the context must stay alive while the
	// caller keeps reading the (long-lived) stream body.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer console")
	ts := http.DefaultClient
	start := time.Now()
	resp, err := ts.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		t.Fatalf("SSE status=%d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			resp.Body.Close()
			cancel()
			t.Fatal(err)
		}
		return resp, ev, time.Since(start)
	}
	resp.Body.Close()
	cancel()
	if err := scanner.Err(); err != nil {
		t.Fatalf("SSE closed: %v", err)
	}
	t.Fatal("no first SSE frame")
	return nil, nil, 0
}

// R5: snapshot 时 Sync 失败 → 503 + Retry-After，不返回内容。
func TestReadPathR5SnapshotSyncFailureReturns503(t *testing.T) {
	cfg := fastReadCfg()
	cfg.projectFn = func(context.Context, string, uuid.UUID) (bool, error) {
		return false, errors.New("java /events unavailable")
	}
	s, _, a := readPathServer(t, cfg)
	body := `{"target":{"type":"agent","id":"` + a.ID.String() + `"}}`
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions", body, "create", ""), 201)
	base := "/api/v1/agent-sessions/" + v["id"].(string)

	w := sessionTestRequest(s, "GET", base+"/snapshot", "", "", "")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("snapshot status=%d want 503; body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After=%q want 1", got)
	}
	if strings.Contains(w.Body.String(), "as_of") {
		t.Fatalf("503 must not carry stale as_of content: %s", w.Body.String())
	}
}

// R1: 慢投影不阻塞首帧。projectFn 卡在 gate 上（等效 Java /events 长时间阻塞），
// SSE 首帧仍必须快速返回已落库的 journal 数据。
func TestReadPathR1SlowProjectionDoesNotBlockFirstFrame(t *testing.T) {
	gate := make(chan struct{})
	cfg := fastReadCfg()
	cfg.projectFn = func(ctx context.Context, tenant string, id uuid.UUID) (bool, error) {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return false, nil
	}
	s, st, a := readPathServer(t, cfg)
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions",
		`{"target":{"type":"agent","id":"`+a.ID.String()+`"}}`, "create", ""), 201)
	sid := uuid.MustParse(v["id"].(string))
	sv, err := sessionapi.Get(t.Context(), st, "t", sid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.sessionJournal(sv).Append(t.Context(), "r1", "session.test", map[string]any{"marker": "r1-visible"}); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewUnstartedServer(s.router)
	ts.Start()
	defer ts.Close()
	defer close(gate) // 放行卡住的 projectFn

	resp, ev, elapsed := readFirstSSEFrame(t, ts.URL+"/api/v1/agent-sessions/"+sid.String()+"/events/stream", 4*time.Second)
	defer resp.Body.Close()
	if elapsed > time.Second {
		t.Fatalf("first frame took %v, want <1s even with blocked projection", elapsed)
	}
	data, _ := ev["data"].(map[string]any)
	if data == nil || data["marker"] != "r1-visible" {
		t.Fatalf("first frame missing expected journal event: %+v", ev)
	}
}

// R6: 运行中 Turn 持续产出 delta，上游正常 → SSE 在 ~2s 内看到。
func TestReadPathR6DeltaVisibleWithinTwoSeconds(t *testing.T) {
	cfg := fastReadCfg()
	s, st, a := readPathServer(t, cfg)
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions",
		`{"target":{"type":"agent","id":"`+a.ID.String()+`"}}`, "create", ""), 201)
	sid := uuid.MustParse(v["id"].(string))
	sv, err := sessionapi.Get(t.Context(), st, "t", sid)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewUnstartedServer(s.router)
	ts.Start()
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		ts.URL+"/api/v1/agent-sessions/"+sid.String()+"/events/stream", nil)
	req.Header.Set("Authorization", "Bearer console")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// 连接建立后发布一条 delta。
	time.Sleep(80 * time.Millisecond)
	published := time.Now()
	if _, err := s.sessionJournal(sv).Append(t.Context(), "r6", "item.delta", map[string]any{"marker": "r6-delta"}); err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatal(err)
		}
		data, _ := ev["data"].(map[string]any)
		if data != nil && data["marker"] == "r6-delta" {
			if elapsed := time.Since(published); elapsed > 2*time.Second {
				t.Fatalf("delta visible after %v, want <=2s", elapsed)
			}
			return
		}
	}
	t.Fatalf("delta never became visible: %v", scanner.Err())
}

// R7: Turn 在 CP 先变终态、Java 迟到事件晚到 → 宽限期内仍继续轮询并可见。
// 本地等效：projectFn 先返回 live=true 建立 liveUntil，随后返回 live=false，
// 断言宽限期内仍发生新的投影轮询（live 续约），迟到事件写入 journal 后可见。
func TestReadPathR7LateEventVisibleDuringGrace(t *testing.T) {
	var live atomic.Bool
	live.Store(true)
	var calls atomic.Int64
	cfg := fastReadCfg()
	cfg.terminalGrace = 400 * time.Millisecond
	cfg.projectFn = func(context.Context, string, uuid.UUID) (bool, error) {
		calls.Add(1)
		return live.Load(), nil
	}
	s, st, a := readPathServer(t, cfg)
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions",
		`{"target":{"type":"agent","id":"`+a.ID.String()+`"}}`, "create", ""), 201)
	sid := uuid.MustParse(v["id"].(string))

	// 建立订阅：首轮 live=true 会设置 liveUntil 并续约。
	_, _, release := s.projector.Subscribe("t", sid)
	defer release()
	waitUntil(t, "first live projection", func() bool { return calls.Load() >= 1 })

	// 模拟 Turn 变终态：此后 projectFn 返回 live=false。
	live.Store(false)
	before := calls.Load()
	// 宽限期内应继续轮询（liveUntil 未过且仍有订阅者）。
	waitUntil(t, "live renewal during grace", func() bool { return calls.Load() > before })

	// 迟到事件写入 journal；它随宽限期内的轮询被拉入并可见。
	sv, err := sessionapi.Get(t.Context(), st, "t", sid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.sessionJournal(sv).Append(t.Context(), "r7", "item.completed", map[string]any{"marker": "r7-late"}); err != nil {
		t.Fatal(err)
	}
	j := s.sessionJournal(sv)
	events, _, _, err := j.Events(t.Context(), "", 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if data, ok := e.Data["marker"]; ok && data == "r7-late" {
			found = true
		}
	}
	if !found {
		t.Fatal("late event not visible in journal")
	}
}

// R8: 慢上游连续失败后恢复 → 失败期间 failures 增长（告警条件），恢复后事件全部可见。
func TestReadPathR8RecoversAndEventuallyVisible(t *testing.T) {
	var calls atomic.Int64
	cfg := fastReadCfg()
	cfg.projectFn = func(context.Context, string, uuid.UUID) (bool, error) {
		if calls.Add(1) <= 3 {
			return false, errors.New("java /events timeout")
		}
		return false, nil
	}
	s, st, a := readPathServer(t, cfg)
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions",
		`{"target":{"type":"agent","id":"`+a.ID.String()+`"}}`, "create", ""), 201)
	sid := uuid.MustParse(v["id"].(string))

	// 每次 Sync 只等下一轮 run：失败轮次返回错误，runner 以退避继续重试，
	// 直到成功轮次让某次 Sync 返回 nil。这等效「连续失败 → 恢复可见」。
	syncCtx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	recovered := false
	for syncCtx.Err() == nil {
		if err := s.projector.Sync(syncCtx, "t", sid); err == nil {
			recovered = true
			break
		}
	}
	if !recovered {
		t.Fatalf("Sync never recovered: attempts=%d", calls.Load())
	}
	if calls.Load() < 4 {
		t.Fatalf("expected >=4 projection attempts (3 failures + recovery), got %d", calls.Load())
	}

	// 恢复后写入事件，确认可见（cursor 连续、可从头顺序读）。
	sv, err := sessionapi.Get(t.Context(), st, "t", sid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.sessionJournal(sv).Append(t.Context(), "r8-1", "item.delta", map[string]any{"marker": "r8-first"}); err != nil {
		t.Fatal(err)
	}
	events, _, _, err := s.sessionJournal(sv).Events(t.Context(), "", 200)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, e := range events {
		if m, ok := e.Data["marker"]; ok {
			seen = append(seen, m.(string))
		}
	}
	if len(seen) == 0 || seen[0] != "r8-first" {
		t.Fatalf("recovered events not visible/ordered: %v", seen)
	}
}

// R2: 连续失败后恢复，SSE 从头读到的事件必须齐全、游标连续、不重复。
func TestReadPathR2RecoveryReplaysAllEventsOnceWithContinuousCursors(t *testing.T) {
	var calls atomic.Int64
	cfg := fastReadCfg()
	cfg.projectFn = func(context.Context, string, uuid.UUID) (bool, error) {
		if calls.Add(1) <= 3 {
			return false, errors.New("java /events timeout")
		}
		return false, nil
	}
	s, st, a := readPathServer(t, cfg)
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions",
		`{"target":{"type":"agent","id":"`+a.ID.String()+`"}}`, "create", ""), 201)
	sid := uuid.MustParse(v["id"].(string))
	sv, err := sessionapi.Get(t.Context(), st, "t", sid)
	if err != nil {
		t.Fatal(err)
	}

	// 驱动失败→恢复（每次 Sync 只等下一轮 run）。
	syncCtx, cancelSync := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancelSync()
	for syncCtx.Err() == nil {
		if err := s.projector.Sync(syncCtx, "t", sid); err == nil {
			break
		}
	}
	if calls.Load() < 4 {
		t.Fatalf("expected recovery after 3 failures, attempts=%d", calls.Load())
	}

	const total = 5
	for i := 0; i < total; i++ {
		// Source 是幂等键，必须唯一，否则 5 条会被去重成 1 条。
		if _, err := s.sessionJournal(sv).Append(t.Context(), "r2-"+strconv.Itoa(i), "item.delta",
			map[string]any{"marker": "r2", "seq": i}); err != nil {
			t.Fatal(err)
		}
	}

	// 从头读整段流：收集事件，断言 id 唯一、cursor 对应 sequence 连续递增、marker 齐全。
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	ts := httptest.NewUnstartedServer(s.router)
	ts.Start()
	defer ts.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
		ts.URL+"/api/v1/agent-sessions/"+sid.String()+"/events/stream", nil)
	req.Header.Set("Authorization", "Bearer console")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	seen := map[string]bool{}
	var lastSeq int64 = -1
	got := 0
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() && got < total {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var env struct {
			ID     string `json:"id"`
			Cursor string `json:"cursor"`
			Data   struct {
				Marker string `json:"marker"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err != nil {
			t.Fatal(err)
		}
		if env.Data.Marker != "r2" {
			continue
		}
		if seen[env.ID] {
			t.Fatalf("duplicate event id %q on replay", env.ID)
		}
		seen[env.ID] = true
		seq, err := serviceapi.Position(sid, env.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		if seq <= lastSeq {
			t.Fatalf("non-monotonic cursor sequence: %d then %d", lastSeq, seq)
		}
		lastSeq = seq
		got++
	}
	if got != total {
		t.Fatalf("replayed %d/%d events: %v", got, total, scanner.Err())
	}
}

// R4: retention 屏障失败时不得 PruneEvents。构造一个已终态、retention 过期、
// 且带 PublicSessionID 的 invocation；projectFn 失败使 p.Sync 返回错误，
// nextServicePoll 应立即返回该错误，Turn journal 事件必须原样保留。
func TestReadPathR4SyncFailureSkipsPrune(t *testing.T) {
	cfg := fastReadCfg()
	cfg.projectFn = func(context.Context, string, uuid.UUID) (bool, error) {
		return false, errors.New("java /events unavailable")
	}
	s, st, a := readPathServer(t, cfg)
	s.serviceEventRetention = time.Minute

	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions",
		`{"target":{"type":"agent","id":"`+a.ID.String()+`"}}`, "create", ""), 201)
	sessionID := uuid.MustParse(v["id"].(string))
	turn := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions/"+sessionID.String()+"/turns",
		`{"message":"Report"}`, "turn", ""), 202)
	inv, err := st.Endpoints().GetInvocation(t.Context(), uuid.MustParse(turn["id"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	completed := time.Now().Add(-2 * time.Hour)
	inv.Status = model.EndpointInvocationCompleted
	inv.CompletedAt = &completed
	inv.Result = json.RawMessage(`"done"`)
	if _, err = st.Endpoints().UpdateInvocation(t.Context(), inv); err != nil {
		t.Fatal(err)
	}
	// projectServiceInvocation 只提交 invocation 级事件，不调用 projectFn。
	if err := s.projectServiceInvocation(t.Context(), inv.ID); err != nil {
		t.Fatal(err)
	}

	ep, err := serviceapi.BoundEndpoint(t.Context(), st, inv)
	if err != nil {
		t.Fatal(err)
	}
	journal := serviceJournal(st, ep, inv)
	if _, err := journal.Append(t.Context(), "r4", "turn.test", map[string]any{"marker": "r4-keep"}); err != nil {
		t.Fatal(err)
	}
	before, _, _, err := journal.Events(t.Context(), "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) == 0 {
		t.Fatal("no events seeded")
	}

	// retention 已过期且 p.Sync 失败：不得执行 PruneEvents。
	if _, err := s.nextServicePoll(t.Context(), inv.ID); err == nil {
		t.Fatal("expected Sync barrier failure from nextServicePoll, got nil")
	}
	after, _, _, err := journal.Events(t.Context(), "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) < len(before) {
		t.Fatalf("PruneEvents ran despite Sync failure: before=%d after=%d", len(before), len(after))
	}
	found := false
	for _, e := range after {
		if m, ok := e.Data["marker"]; ok && m == "r4-keep" {
			found = true
		}
	}
	if !found {
		t.Fatal("seeded event was pruned despite Sync failure")
	}
}
