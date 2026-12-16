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
package io.agentscope.builder.web.api;

import io.agentscope.builder.web.managed.AgentSessionView;
import io.agentscope.builder.web.managed.AgentSessionViewStore;
import io.agentscope.builder.web.managed.DataSessionService;
import io.agentscope.builder.web.managed.SessionBudgetService;
import io.agentscope.builder.web.managed.SessionEventCursor;
import io.agentscope.builder.web.managed.SessionEventDto;
import io.agentscope.builder.web.managed.SessionEventPreviewBus;
import io.agentscope.builder.web.managed.SessionNativeLogService;
import io.agentscope.builder.web.managed.SessionUsageService;
import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.core.session.SessionLogCursorConflictException;
import io.agentscope.core.session.SessionLogException;
import io.agentscope.core.util.JsonUtils;
import io.micrometer.core.instrument.Counter;
import io.micrometer.core.instrument.MeterRegistry;
import io.micrometer.core.instrument.simple.SimpleMeterRegistry;
import java.time.Duration;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.Map;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.dao.DataAccessException;
import org.springframework.http.HttpStatus;
import org.springframework.http.MediaType;
import org.springframework.http.codec.ServerSentEvent;
import org.springframework.security.core.Authentication;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RequestHeader;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.server.ResponseStatusException;
import reactor.core.publisher.Flux;
import reactor.core.publisher.Mono;
import reactor.core.scheduler.Schedulers;

/** Versioned Agent-as-a-Service read API, projected exclusively from durable public facts. */
@RestController
@RequestMapping("/api/v1/agent-sessions")
public final class AgentSessionEventsController {
    private static final Logger log = LoggerFactory.getLogger(AgentSessionEventsController.class);
    private static final String REFRESH_CONFLICT_METRIC =
            "agentscope.session.poll_refresh_conflict_degraded";
    private static final String REFRESH_FAILURE_METRIC =
            "agentscope.session.poll_refresh_failure_degraded";

    private final DataSessionService sessions;
    private final SessionEventLog events;
    private final SessionEventPreviewBus previews;
    private final SessionNativeLogService nativeLogs;
    private final AgentSessionViewStore views;
    private final SessionBudgetService budgets;
    private final SessionUsageService usage;
    private final Counter refreshConflictDegraded;
    private final Counter refreshFailureDegraded;

    /**
     * Test / back-compatibility constructor only: counters are backed by a throwaway {@link
     * SimpleMeterRegistry} and are never exported. Production uses the {@link Autowired}
     * constructor below so the real registry is injected.
     */
    public AgentSessionEventsController(
            DataSessionService sessions,
            SessionEventLog events,
            SessionEventPreviewBus previews,
            SessionNativeLogService nativeLogs,
            AgentSessionViewStore views,
            SessionBudgetService budgets,
            SessionUsageService usage) {
        this(
                sessions,
                events,
                previews,
                nativeLogs,
                views,
                budgets,
                usage,
                new SimpleMeterRegistry());
    }

    @Autowired
    public AgentSessionEventsController(
            DataSessionService sessions,
            SessionEventLog events,
            SessionEventPreviewBus previews,
            SessionNativeLogService nativeLogs,
            AgentSessionViewStore views,
            SessionBudgetService budgets,
            SessionUsageService usage,
            MeterRegistry meterRegistry) {
        this.sessions = sessions;
        this.events = events;
        this.previews = previews;
        this.nativeLogs = nativeLogs;
        this.views = views;
        this.budgets = budgets;
        this.usage = usage;
        // Fixed names, no tags: a storage failure must be countable, not hidden in warn logs, and
        // a session id must not become a high-cardinality tag.
        this.refreshConflictDegraded = meterRegistry.counter(REFRESH_CONFLICT_METRIC);
        this.refreshFailureDegraded = meterRegistry.counter(REFRESH_FAILURE_METRIC);
    }

    private static boolean publicEvent(SessionEventDto event) {
        return AgentSessionView.isPublic(event);
    }

    private static Map<String, Object> envelope(SessionEventDto event) {
        return AgentSessionView.envelope(event);
    }

    private static long cursor(String id, String value) {
        try {
            return SessionEventCursor.decode(id, value);
        } catch (IllegalArgumentException error) {
            throw new ResponseStatusException(HttpStatus.BAD_REQUEST, error.getMessage());
        }
    }

    @GetMapping("/{id}/events/{eventId}")
    public Mono<Map<String, Object>> event(
            @PathVariable String id, @PathVariable String eventId, Authentication auth) {
        return Mono.fromCallable(
                        () -> {
                            sessions.get((String) auth.getPrincipal(), id);
                            var event = events.getByEventId(eventId);
                            if (!id.equals(event.sessionId()) || !publicEvent(event))
                                throw new ResponseStatusException(HttpStatus.NOT_FOUND);
                            return envelope(event);
                        })
                .subscribeOn(Schedulers.boundedElastic());
    }

    @GetMapping("/{id}/events")
    public Mono<Map<String, Object>> list(
            @PathVariable String id,
            @RequestParam(required = false) String after,
            @RequestParam(defaultValue = "100") int limit,
            Authentication auth) {
        if (limit < 1 || limit > 1000)
            return Mono.error(
                    new ResponseStatusException(HttpStatus.BAD_REQUEST, "limit must be 1..1000"));
        long seq = cursor(id, after);
        return Mono.fromCallable(
                        () -> {
                            long started = System.nanoTime();
                            sessions.get((String) auth.getPrincipal(), id);
                            long refreshStart = System.nanoTime();
                            // P1: 轮询刷新遇到导出游标冲突时降级为已提交事件，不能把 409 传播给
                            // 控制面轮询（否则控制面进入十几秒指数退避，放大正文投递延迟）。
                            // 严格最终屏障在 Runner/Inbox 收尾路径，不在此处，故这里 best-effort
                            // 只影响本次读取的新鲜度，不削弱成功终态前的严格导出保证。
                            try {
                                nativeLogs.refresh(id);
                            } catch (SessionLogCursorConflictException conflict) {
                                // A benign cursor race only costs freshness; keep it a warn and a
                                // dedicated counter so it cannot mask a real storage failure.
                                refreshConflictDegraded.increment();
                                log.warn(
                                        "Polling refresh cursor conflict for session {}: {}",
                                        id,
                                        conflict.toString());
                            } catch (SessionLogException | DataAccessException failure) {
                                // Real persistence failures must stay visible, not be silently
                                // downgraded as another benign conflict. Repository lookups inside
                                // refresh() throw DataAccessException directly (unwrapped), so it
                                // belongs on this path too rather than escaping as a bare 500.
                                refreshFailureDegraded.increment();
                                log.error(
                                        "Polling refresh storage failure for session {}: {}",
                                        id,
                                        failure.toString());
                            }
                            long refreshMs = (System.nanoTime() - refreshStart) / 1_000_000;
                            if (seq > events.highWatermark(id))
                                throw new ResponseStatusException(
                                        HttpStatus.CONFLICT,
                                        "Cursor is ahead of retained session history; refresh"
                                                + " snapshot");
                            long through = events.highWatermark(id);
                            var page = new ArrayList<Map<String, Object>>();
                            long next = seq;
                            int pageCalls = 0;
                            int rawRows = 0;
                            long pageQueryStart = System.nanoTime();
                            while (next < through && page.size() < limit) {
                                pageCalls++;
                                var batch =
                                        events.page(
                                                id,
                                                next,
                                                through,
                                                Math.min(256, limit - page.size()));
                                if (batch.isEmpty()) {
                                    next = through;
                                    break;
                                }
                                rawRows += batch.size();
                                for (var event : batch) {
                                    next = event.seq();
                                    if (publicEvent(event)) page.add(envelope(event));
                                }
                            }
                            long pageQueryMs = (System.nanoTime() - pageQueryStart) / 1_000_000;
                            long totalMs = (System.nanoTime() - started) / 1_000_000;
                            // Split an /events request into refresh vs paging so a slow catch-up
                            // can be attributed without changing what is returned. Mirror the
                            // control-plane convention: slow samples at info, fast at debug.
                            var timing =
                                    "events read id={} limit={} total_ms={} refresh_ms={}"
                                            + " page_query_ms={} page_calls={} raw_rows={}"
                                            + " public_rows={}";
                            if (totalMs >= 1000) {
                                log.info(
                                        timing,
                                        id,
                                        limit,
                                        totalMs,
                                        refreshMs,
                                        pageQueryMs,
                                        pageCalls,
                                        rawRows,
                                        page.size());
                            } else {
                                log.debug(
                                        timing,
                                        id,
                                        limit,
                                        totalMs,
                                        refreshMs,
                                        pageQueryMs,
                                        pageCalls,
                                        rawRows,
                                        page.size());
                            }
                            return Map.<String, Object>of(
                                    "data",
                                    page,
                                    "next_cursor",
                                    SessionEventCursor.encode(id, next),
                                    "has_more",
                                    next < through);
                        })
                .subscribeOn(Schedulers.boundedElastic());
    }

    static boolean logicalTurnStatus(String type) {
        return switch (type) {
            case "turn.accepted",
                    "turn.queued",
                    "turn.running",
                    "turn.completed",
                    "turn.failed",
                    "turn.cancelled",
                    "turn.interrupted",
                    "turn.requires_action",
                    "turn.cancel_requested" ->
                    true;
            default -> false;
        };
    }

    @GetMapping("/{id}/snapshot")
    public Mono<Map<String, Object>> snapshot(@PathVariable String id, Authentication auth) {
        return Mono.fromCallable(
                        () -> {
                            var session = sessions.get((String) auth.getPrincipal(), id);
                            nativeLogs.refresh(id);
                            Map<String, Object> result = new LinkedHashMap<>(views.read(id));
                            result.put("session", session);
                            result.put(
                                    "usage",
                                    budgets.priceUsage((Map<String, Object>) result.get("usage")));
                            return result;
                        })
                .subscribeOn(Schedulers.boundedElastic());
    }

    @GetMapping("/{id}/resources/{resource}")
    public Mono<Map<String, Object>> resourcePage(
            @PathVariable String id,
            @PathVariable String resource,
            @RequestParam(required = false) String after,
            @RequestParam(defaultValue = "100") int limit,
            Authentication auth) {
        return Mono.fromCallable(
                        () -> {
                            sessions.get((String) auth.getPrincipal(), id);
                            nativeLogs.refresh(id);
                            return views.page(id, resource.replace('-', '_'), after, limit);
                        })
                .subscribeOn(Schedulers.boundedElastic());
    }

    @GetMapping("/{id}/tools")
    public Mono<Map<String, Object>> tools(@PathVariable String id, Authentication auth) {
        return resource(id, auth, "tools");
    }

    @GetMapping("/{id}/inputs")
    public Mono<Map<String, Object>> inputs(@PathVariable String id, Authentication auth) {
        return resource(id, auth, "inputs");
    }

    @GetMapping("/{id}/subagents")
    public Mono<Map<String, Object>> subagents(@PathVariable String id, Authentication auth) {
        return resource(id, auth, "subagents");
    }

    private Mono<Map<String, Object>> resource(String id, Authentication auth, String resource) {
        return snapshot(id, auth)
                .map(view -> Map.of("data", view.get(resource), "as_of", view.get("as_of")));
    }

    @GetMapping("/{id}/artifacts")
    public Mono<Map<String, Object>> artifacts(@PathVariable String id, Authentication auth) {
        return snapshot(id, auth)
                .map(view -> Map.of("data", view.get("artifacts"), "as_of", view.get("as_of")));
    }

    @GetMapping("/{id}/usage")
    public Mono<Map<String, Object>> usage(
            @PathVariable String id,
            @RequestParam(defaultValue = "false", name = "include_children")
                    boolean includeChildren,
            Authentication auth) {
        return Mono.fromCallable(
                        () ->
                                usage.read(
                                        sessions.get((String) auth.getPrincipal(), id),
                                        includeChildren))
                .subscribeOn(Schedulers.boundedElastic());
    }

    @GetMapping("/{id}/items")
    public Mono<Map<String, Object>> items(@PathVariable String id, Authentication auth) {
        return snapshot(id, auth)
                .map(view -> Map.of("data", view.get("items"), "as_of", view.get("as_of")));
    }

    @GetMapping("/{id}/required-actions")
    public Mono<Map<String, Object>> requiredActions(@PathVariable String id, Authentication auth) {
        return snapshot(id, auth)
                .map(
                        view ->
                                Map.of(
                                        "data",
                                        view.get("required_actions"),
                                        "as_of",
                                        view.get("as_of")));
    }

    @GetMapping(value = "/{id}/events/stream", produces = MediaType.TEXT_EVENT_STREAM_VALUE)
    public Flux<ServerSentEvent<String>> stream(
            @PathVariable String id,
            @RequestParam(required = false) String after,
            @RequestHeader(value = "Last-Event-ID", required = false) String lastEventId,
            @RequestParam(defaultValue = "false") boolean preview,
            Authentication auth) {
        long seq = Math.max(cursor(id, after), cursor(id, lastEventId));
        return Mono.fromCallable(
                        () -> {
                            var session = sessions.get((String) auth.getPrincipal(), id);
                            nativeLogs.refresh(id);
                            if (seq > events.highWatermark(id))
                                throw new ResponseStatusException(
                                        HttpStatus.CONFLICT,
                                        "Cursor is ahead of retained session history; refresh"
                                                + " snapshot");
                            return session;
                        })
                .subscribeOn(Schedulers.boundedElastic())
                .flatMapMany(
                        ignored -> {
                            Flux<ServerSentEvent<String>> durable =
                                    events.subscribe(id, seq)
                                            .filter(AgentSessionEventsController::publicEvent)
                                            .map(
                                                    event ->
                                                            ServerSentEvent.<String>builder(
                                                                            JsonUtils.getJsonCodec()
                                                                                    .toJson(
                                                                                            envelope(
                                                                                                    event)))
                                                                    .id(
                                                                            SessionEventCursor
                                                                                    .encode(
                                                                                            id,
                                                                                            event
                                                                                                    .seq()))
                                                                    .event(event.type())
                                                                    .build());
                            Flux<ServerSentEvent<String>> heartbeat =
                                    Flux.interval(Duration.ofSeconds(15))
                                            .map(
                                                    tick ->
                                                            ServerSentEvent.<String>builder()
                                                                    .comment("keepalive")
                                                                    .build());
                            return Flux.merge(durable, heartbeat);
                        });
    }
}
