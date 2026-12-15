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
	"time"

	"sigs.k8s.io/controller-runtime/pkg/log"
)

const publicEventsPageLimit = 200

// projectionCost aggregates the work of one projectPublicSession call. Journal
// fields measure the Go invocation-journal replay; java fields measure the
// Java /events HTTP catch-up that feeds chain 5. It is observation only and
// never changes which events are projected.
type projectionCost struct {
	journalPages       int
	journalFullPages   int
	journalEmptyPages  int
	journalEvents      int
	journalPageLatency time.Duration
	javaRequests       int
	javaEvents         int
	javaFullPages      int
	javaEmptyPages     int
	javaPageLatency    time.Duration
	javaFailedRequests int
	javaFailedLatency  time.Duration
}

type projectionCostKey struct{}

func withProjectionCost(ctx context.Context, cost *projectionCost) context.Context {
	return context.WithValue(ctx, projectionCostKey{}, cost)
}

// recordJavaEventsPage attributes one Java /events HTTP catch-up page to the
// enclosing projectPublicSession call. Calls outside a projection are ignored.
// Only full publicEventsPageLimit catch-up pages count toward the phase-two warning gate.
func recordJavaEventsPage(ctx context.Context, events, limit int, latency time.Duration) {
	cost, _ := ctx.Value(projectionCostKey{}).(*projectionCost)
	if cost == nil {
		return
	}
	cost.javaRequests++
	cost.javaEvents += events
	cost.javaPageLatency += latency
	switch {
	case events == 0:
		cost.javaEmptyPages++
	case events == limit && limit >= publicEventsPageLimit:
		cost.javaFullPages++
	}
}

// recordJavaEventsPageFailure records a Java /events request that errored out
// (typically the 15s client timeout). Such a page is invisible to
// recordJavaEventsPage because callers return before recording it, which made
// java_requests/java_page_latency_ms undercount the real catch-up cost. Kept as
// a separate counter so failures never inflate the full/empty warning gates.
func recordJavaEventsPageFailure(ctx context.Context, latency time.Duration) {
	cost, _ := ctx.Value(projectionCostKey{}).(*projectionCost)
	if cost == nil {
		return
	}
	cost.javaFailedRequests++
	cost.javaFailedLatency += latency
}

// maskSessionID keeps instrumentation samples joinable by session without
// writing the complete identifier into logs (plan section 4.7).
func maskSessionID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8] + "…"
}

// log emits one structured sample per projection so load tests can compute p95;
// normal deployments only log samples that cross the warning gates.
func (c *projectionCost) log(ctx context.Context, sessionID string, elapsed, lockWait, hold time.Duration) {
	fields := []any{
		"session_id", maskSessionID(sessionID),
		"duration_ms", elapsed.Milliseconds(),
		"lock_wait_ms", lockWait.Milliseconds(),
		"hold_ms", hold.Milliseconds(),
		"journal_pages", c.journalPages,
		"journal_full_pages", c.journalFullPages,
		"journal_empty_pages", c.journalEmptyPages,
		"journal_events", c.journalEvents,
		"journal_page_latency_ms", c.journalPageLatency.Milliseconds(),
		"java_requests", c.javaRequests,
		"java_events", c.javaEvents,
		"java_full_pages", c.javaFullPages,
		"java_empty_pages", c.javaEmptyPages,
		"java_page_latency_ms", c.javaPageLatency.Milliseconds(),
		"java_failed_requests", c.javaFailedRequests,
		"java_failed_latency_ms", c.javaFailedLatency.Milliseconds(),
	}
	logger := log.FromContext(ctx).WithName("session-projection")
	if elapsed > 5*time.Second || c.javaFullPages > 5 {
		logger.Info("slow public session projection", fields...)
		return
	}
	logger.V(1).Info("public session projection", fields...)
}

// logPublicSessionRead emits one structured sample per snapshot/events request.
// Failures and samples the caller marks slow are always logged; full samples are
// V(1) and require --zap-log-level=debug (or a development logger) during load
// tests. A long-lived SSE stream is not slow just because it stayed open.
func logPublicSessionRead(ctx context.Context, msg, sessionID string, status int, elapsed time.Duration, slow bool, extra ...any) {
	fields := append([]any{
		"session_id", maskSessionID(sessionID),
		"duration_ms", elapsed.Milliseconds(),
		"status", status,
	}, extra...)
	logger := log.FromContext(ctx).WithName("session-projection")
	if status >= 500 || slow {
		logger.Info(msg, fields...)
		return
	}
	logger.V(1).Info(msg, fields...)
}
