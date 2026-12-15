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
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	serviceapi "github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/invocation"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/sessionapi"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/google/uuid"
)

// lockCountingStore counts WithSessionLock acquisitions so the projection
// catch-up cost cannot silently regress to one lock per event.
type lockCountingStore struct {
	store.Store
	locks atomic.Int64
}

func (s *lockCountingStore) WithSessionLock(ctx context.Context, sessionKey string, fn func(context.Context) error) error {
	s.locks.Add(1)
	return s.Store.WithSessionLock(ctx, sessionKey, fn)
}

func TestPublicSessionEventCatchUpDoesNotLockPerEvent(t *testing.T) {
	s, st, a := sessionTestFixture(t)
	body := `{"target":{"type":"agent","id":"` + a.ID.String() + `"}}`
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions", body, "create", ""), 201)
	base := "/api/v1/agent-sessions/" + v["id"].(string)
	turn := decodeSessionTest(t, sessionTestRequest(s, "POST", base+"/turns", `{"message":"hello"}`, "turn", ""), 202)

	const seeded = 200
	journal := serviceapi.Journal{Store: st, Tenant: "t", InvocationID: uuid.MustParse(turn["id"].(string))}
	for n := 0; n < seeded; n++ {
		if _, err := journal.Append(t.Context(), fmt.Sprintf("seed-%d", n), "item.delta", map[string]any{"item_id": "m", "content": []any{map[string]any{"type": "text", "text": "x"}}}); err != nil {
			t.Fatal(err)
		}
	}

	counting := &lockCountingStore{Store: st}
	countingServer := NewServer(ServerOptions{Store: counting, AuthToken: "console", DefaultTenant: "t", DefaultNamespace: "n"})
	page := decodeSessionTest(t, sessionTestRequest(countingServer, "GET", base+"/events?limit=1000", "", "", ""), 200)
	deltas := 0
	for _, raw := range page["data"].([]any) {
		if raw.(map[string]any)["type"] == "item.delta" {
			deltas++
		}
	}
	if deltas != seeded {
		t.Fatalf("projected %d of %d seeded events", deltas, seeded)
	}
	// One lock per projected event would need at least `seeded` acquisitions;
	// batched projection stays proportional to pages, not events.
	if got := counting.locks.Load(); got > seeded/2 {
		t.Fatalf("event catch-up acquired %d session locks for %d events", got, seeded)
	}
}

// One projection must emit one structured sample with the work it did, so load
// tests can aggregate pages, event counts, durations and lock behaviour.
func TestPublicSessionProjectionCostEmitsOneAggregatedSample(t *testing.T) {
	s, st, a := sessionTestFixture(t)
	body := `{"target":{"type":"agent","id":"` + a.ID.String() + `"}}`
	v := decodeSessionTest(t, sessionTestRequest(s, "POST", "/api/v1/agent-sessions", body, "create", ""), 201)
	base := "/api/v1/agent-sessions/" + v["id"].(string)
	turn := decodeSessionTest(t, sessionTestRequest(s, "POST", base+"/turns", `{"message":"hello"}`, "turn", ""), 202)

	const seeded = 600
	journal := serviceapi.Journal{Store: st, Tenant: "t", InvocationID: uuid.MustParse(turn["id"].(string))}
	batch := make([]serviceapi.BatchEvent, 0, seeded)
	for n := 0; n < seeded; n++ {
		batch = append(batch, serviceapi.BatchEvent{Source: fmt.Sprintf("cost-%d", n), Type: "item.delta", Data: map[string]any{"item_id": "m", "content": []any{map[string]any{"type": "text", "text": "x"}}}})
	}
	if _, err := journal.AppendBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	session, err := sessionapi.Get(t.Context(), st, "t", uuid.MustParse(v["id"].(string)))
	if err != nil {
		t.Fatal(err)
	}

	var samples []string
	logger := funcr.New(func(prefix, args string) { samples = append(samples, args) }, funcr.Options{Verbosity: 2})
	if err := s.projectPublicSession(logr.NewContext(t.Context(), logger), session); err != nil {
		t.Fatal(err)
	}
	var projection string
	for _, sample := range samples {
		if strings.Contains(sample, "public session projection") {
			projection = sample
		}
	}
	if projection == "" {
		t.Fatalf("no projection cost sample in %v", samples)
	}
	for _, field := range []string{
		"session_id", "duration_ms", "lock_wait_ms", "hold_ms",
		"journal_pages", "journal_full_pages", "journal_empty_pages", "journal_events", "journal_page_latency_ms",
		"java_requests", "java_events", "java_full_pages", "java_empty_pages", "java_page_latency_ms",
	} {
		if !strings.Contains(projection, `"`+field+`"=`) {
			t.Fatalf("projection sample missing %s: %s", field, projection)
		}
	}
	wantFullPages := seeded / publicEventsPageLimit
	re := regexp.MustCompile(`"journal_full_pages"=(\d+)`)
	match := re.FindStringSubmatch(projection)
	if len(match) != 2 || match[1] != strconv.Itoa(wantFullPages) {
		t.Fatalf("expected %d full journal replay pages: %s", wantFullPages, projection)
	}
	if !strings.Contains(projection, `"java_requests"=0`) {
		t.Fatalf("no Java /events catch-up expected in this fixture: %s", projection)
	}
	if strings.Contains(projection, session.ID.String()) {
		t.Fatalf("projection sample leaked the full session id: %s", projection)
	}
}

// Java /events HTTP catch-up pages, not Go journal replay pages, drive the
// phase-two warning gate (plan section 4.7).
func TestRecordJavaEventsPageAggregatesJavaCatchUp(t *testing.T) {
	cost := &projectionCost{}
	ctx := withProjectionCost(context.Background(), cost)
	recordJavaEventsPage(ctx, publicEventsPageLimit, publicEventsPageLimit, 20*time.Millisecond)
	recordJavaEventsPage(ctx, 0, publicEventsPageLimit, 5*time.Millisecond)
	// A full native page is not a full public catch-up page.
	recordJavaEventsPage(ctx, nativeEventsPageLimit, nativeEventsPageLimit, 10*time.Millisecond)
	recordJavaEventsPage(context.Background(), 1, publicEventsPageLimit, time.Millisecond)
	if cost.javaRequests != 3 || cost.javaEvents != publicEventsPageLimit+nativeEventsPageLimit ||
		cost.javaFullPages != 1 || cost.javaEmptyPages != 1 || cost.javaPageLatency != 35*time.Millisecond {
		t.Fatalf("unexpected Java catch-up aggregation: %+v", cost)
	}
	if cost.journalPages != 0 || cost.journalFullPages != 0 {
		t.Fatalf("Java pages must not be counted as journal replay pages: %+v", cost)
	}
}

// A Java /events page that times out returns before recordJavaEventsPage, so it
// is invisible to java_requests/java_page_latency_ms. The failure recorder must
// surface that cost as its own counter without inflating the warning gates.
func TestRecordJavaEventsPageFailureIsTrackedSeparately(t *testing.T) {
	cost := &projectionCost{}
	ctx := withProjectionCost(context.Background(), cost)
	recordJavaEventsPageFailure(ctx, 15*time.Second)
	recordJavaEventsPageFailure(ctx, 5*time.Second)
	recordJavaEventsPageFailure(context.Background(), time.Second) // no cost in ctx: ignored
	recordJavaEventsPage(ctx, publicEventsPageLimit, publicEventsPageLimit, 20*time.Millisecond)
	if cost.javaFailedRequests != 2 || cost.javaFailedLatency != 20*time.Second {
		t.Fatalf("unexpected failure aggregation: %+v", cost)
	}
	// A failed page must not be mistaken for a successful empty/full page.
	if cost.javaRequests != 1 || cost.javaFullPages != 1 || cost.javaEmptyPages != 0 {
		t.Fatalf("failed pages inflated the success counters: %+v", cost)
	}
}

func TestPublicSessionProjectionCostGateUsesJavaCatchUpPages(t *testing.T) {
	const sessionID = "12345678-aaaa-bbbb-cccc-123456789abc"
	if got := maskSessionID(sessionID); got != "12345678…" {
		t.Fatalf("unexpected masked session id %q", got)
	}
	if got := maskSessionID("short"); got != "short" {
		t.Fatalf("unexpected masked short id %q", got)
	}

	var samples []string
	logger := funcr.New(func(prefix, args string) { samples = append(samples, args) }, funcr.Options{})
	ctx := logr.NewContext(context.Background(), logger)
	cost := &projectionCost{journalFullPages: 6, javaFullPages: 1}
	cost.log(ctx, sessionID, time.Second, 0, 0)
	if len(samples) != 0 {
		t.Fatalf("journal pages must not trigger the Info gate: %v", samples)
	}

	samples = nil
	cost = &projectionCost{javaFullPages: 6}
	cost.log(ctx, sessionID, time.Second, 0, 0)
	if len(samples) != 1 || !strings.Contains(samples[0], "slow public session projection") {
		t.Fatalf("six full Java catch-up pages must be logged at Info: %v", samples)
	}
	if !strings.Contains(samples[0], "12345678…") || strings.Contains(samples[0], sessionID) {
		t.Fatalf("slow projection sample must mask the session id: %v", samples)
	}
}

func TestLogPublicSessionReadLogsFailuresAtInfo(t *testing.T) {
	var samples []string
	logger := funcr.New(func(prefix, args string) { samples = append(samples, args) }, funcr.Options{})
	ctx := logr.NewContext(context.Background(), logger)
	logPublicSessionRead(ctx, "public session snapshot", "12345678-aaaa-bbbb-cccc-123456789abc", 200, time.Millisecond, false)
	if len(samples) != 0 {
		t.Fatalf("fast successful reads are full (V(1)) samples only: %v", samples)
	}
	logPublicSessionRead(ctx, "public session snapshot", "12345678-aaaa-bbbb-cccc-123456789abc", 500, time.Millisecond, false, "stream", false)
	if len(samples) != 1 || !strings.Contains(samples[0], `"status"=500`) {
		t.Fatalf("failed reads must be logged at Info with a status for 500 ratios: %v", samples)
	}
}
