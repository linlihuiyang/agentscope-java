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
package io.agentscope.builder.web.managed;

import io.agentscope.builder.control.ControlPlaneClient;
import io.agentscope.builder.control.ControlPlaneClient.ManagedExecutionScope;
import io.agentscope.builder.control.ManagedEventOutbox;
import io.agentscope.builder.web.catalog.HarnessAgentBuildService;
import io.agentscope.builder.web.managed.service.DeletedSessionRegistry;
import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.managed.service.SessionEventScope;
import io.agentscope.builder.web.persistence.jpa.SessionExportSourceEntity;
import io.agentscope.builder.web.persistence.jpa.SessionExportSourceRepository;
import io.agentscope.core.agent.RuntimeContext;
import io.agentscope.core.session.SessionEvent;
import io.agentscope.core.session.SessionExportSink;
import io.agentscope.core.session.SessionKey;
import io.agentscope.core.session.SessionLog;
import io.agentscope.core.session.SessionLogExporter;
import io.agentscope.core.session.SessionLogStore;
import java.util.ArrayDeque;
import java.util.HashMap;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CompletionException;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ConcurrentMap;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.data.domain.PageRequest;
import org.springframework.data.domain.Sort;
import org.springframework.http.HttpStatus;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionSynchronization;
import org.springframework.transaction.support.TransactionSynchronizationManager;
import org.springframework.web.server.ResponseStatusException;

/** Repairable committed-fact outbox. This never builds an agent or executes a model/tool. */
@Service
public class SessionNativeLogService {
    private final SessionLogStore store;
    private final ManagedEventOutbox outbox;
    private final SessionEventLog events;
    private final SessionExportSourceRepository sources;
    private final DeletedSessionRegistry deleted;
    private int page;
    private static final Logger LOG = LoggerFactory.getLogger(SessionNativeLogService.class);

    /** Native events a single bounded refresh may export, shared by inbox and main log. */
    private static final int REFRESH_EVENT_BUDGET = 200;

    /** At most one bounded refresh per session; readers join, repair skips a busy session. */
    private final ConcurrentMap<String, CompletableFuture<Void>> inFlight =
            new ConcurrentHashMap<>();

    /** Public assistant item facts used to detect a duplicate final revision before append. */
    private record FinalAssistantSnapshot(Object content, Object status) {}

    private static boolean hasNonEmptyText(Object content) {
        if (!(content instanceof List<?> blocks)) return false;
        for (Object block : blocks) {
            if (block instanceof Map<?, ?> item
                    && "text".equals(item.get("type"))
                    && item.get("text") != null
                    && !String.valueOf(item.get("text")).isEmpty()) return true;
        }
        return false;
    }

    private static String assistantCompletionKey(Map<String, Object> payload) {
        Object value = payload.get("item");
        if (!(value instanceof Map<?, ?> item)
                || !"assistant".equalsIgnoreCase(String.valueOf(item.get("role")))) return null;
        Object messageId = item.get("message_id");
        if (messageId == null) return null;
        return payload.get("turn_id") + "|" + messageId;
    }

    private static FinalAssistantSnapshot assistantCompletionSnapshot(Map<String, Object> payload) {
        Map<?, ?> item = (Map<?, ?>) payload.get("item");
        return new FinalAssistantSnapshot(item.get("content"), item.get("status"));
    }

    /** Look up the prior assistant item among already committed public events (cross-sink). */
    private FinalAssistantSnapshot findCommittedAssistant(String session, String key) {
        for (SessionEventDto event : events.list(session, List.of("item.completed"))) {
            if (key.equals(assistantCompletionKey(event.payload())))
                return assistantCompletionSnapshot(event.payload());
        }
        return null;
    }

    public SessionNativeLogService(
            SessionLogStore store,
            SessionEventLog events,
            SessionExportSourceRepository sources,
            DeletedSessionRegistry deleted,
            ManagedEventOutbox outbox) {
        this.store = store;
        this.events = events;
        this.sources = sources;
        this.deleted = deleted;
        this.outbox = outbox;
    }

    public void beginAdmission(
            ManagedSessionDto session, String admission, ManagedExecutionScope scope) {
        register(session);
        outbox.beginAdmission(session.id(), admission, ControlPlaneClient.eventScope(scope));
    }

    public void bindRun(ManagedSessionDto session, String admission, String run) {
        outbox.bindRun(admission, run, open(session).head().seq());
    }

    public void renewAdmission(String admission) {
        outbox.renewAdmission(admission);
    }

    public void finishAdmission(String admission) {
        outbox.finishAdmission(admission);
    }

    /** Called only for terminal CP Attempts; expired execution writers cannot append again. */
    public Map<String, Object> mirrorStatus(String session, String attempt) {
        boolean finished =
                outbox.freezeAttemptIfFinished(
                        session,
                        attempt,
                        admissions -> {
                            long now = System.currentTimeMillis();
                            SessionLog log = null;
                            var source = sources.findById(session).orElse(null);
                            if (source != null) {
                                var context =
                                        RuntimeContext.builder()
                                                .userId(source.userId)
                                                .sessionId(session)
                                                .build();
                                log =
                                        store.open(
                                                new SessionKey(
                                                        source.userId, source.agentId, session),
                                                context);
                            }
                            var head = log == null ? null : log.head();
                            for (var admission : admissions) {
                                if (!admission.finished && admission.leaseUntil > now) return false;
                                if (head != null
                                        && admission.runId != null
                                        && admission.runId.equals(head.owner())
                                        && head.leaseUntil() > now) return false;
                            }
                            // Fence even a writer that has not acquired yet. A paused
                            // bind->subscribe
                            // continuation must not start after a terminal readiness response.
                            if (log != null) {
                                for (var admission : admissions) {
                                    if (admission.runId != null) log.sealWriter(admission.runId);
                                }
                            }
                            return true;
                        });
        if (finished) {
            // Each exported event must commit its SQL transaction before its native export
            // cursor advances. Do not nest this export inside the terminal fence transaction.
            refresh(session);
            outbox.sealAttempt(session, attempt);
        }
        var status = outbox.status(session, attempt);
        return Map.of(
                "pending",
                status.pending(),
                "last_enqueued_seq",
                status.lastEnqueuedSeq(),
                "last_delivered_seq",
                status.lastDeliveredSeq(),
                "execution_finished",
                finished,
                "ready",
                finished && status.pending() == 0);
    }

    public void register(ManagedSessionDto session) {
        if (sources.existsById(session.id())) {
            sources.findById(session.id())
                    .ifPresent(
                            source -> {
                                boolean changed = false;
                                if (source.parentSessionId == null
                                        && source.agentDefinitionRef == null) {
                                    source.agentDefinitionRef =
                                            escapeDefinitionSegment(session.agentId());
                                    changed = true;
                                }
                                if (source.parentSessionId == null
                                        && source.agentDefinitionVersion == null
                                        && session.agentVersion() != null) {
                                    source.agentDefinitionVersion =
                                            String.valueOf(session.agentVersion());
                                    changed = true;
                                }
                                if (changed) sources.save(source);
                            });
            return;
        }
        var source = new SessionExportSourceEntity();
        source.sessionId = session.id();
        source.userId = session.ownerId();
        source.agentId = HarnessAgentBuildService.sessionLogAgentId(session);
        source.agentDefinitionRef = escapeDefinitionSegment(session.agentId());
        source.agentDefinitionVersion =
                session.agentVersion() == null ? null : String.valueOf(session.agentVersion());
        sources.save(source);
    }

    public SessionExportSink sink(String session) {
        var source = sources.findById(session).orElse(null);
        boolean child = source != null && source.parentSessionId != null;
        var attribution = new LinkedHashMap<String, Object>();
        attribution.put("session_id", session);
        attribution.put("execution_node_id", session);
        if (source != null) {
            if (source.agentDefinitionRef != null)
                attribution.put("agent_definition_ref", source.agentDefinitionRef);
            if (source.agentDefinitionVersion != null)
                attribution.put("agent_definition_version", source.agentDefinitionVersion);
            attribution.put("root_session_id", rootSessionId(source));
            if (source.parentSessionId != null) {
                attribution.put("parent_execution_node_id", source.parentSessionId);
            }
        }
        var committed = new HashMap<String, FinalAssistantSnapshot>();
        return new SessionExportSink() {
            public String name() {
                return "agentscope-service-public-v1";
            }

            public void accept(SessionEvent event) {
                var projected = CommittedSessionEventProjector.project(event, attribution);
                if (child
                        && Set.of(
                                        "turn/start",
                                        "turn/resumed",
                                        "turn/completed",
                                        "turn/failed",
                                        "turn/cancelled",
                                        "turn/interrupted",
                                        "turn/suspended")
                                .contains(event.type())) {
                    String status =
                            switch (event.type()) {
                                case "turn/start", "turn/resumed" -> "running";
                                case "turn/suspended" -> "requires_action";
                                default -> event.type().substring(5);
                            };
                    projected =
                            Optional.of(
                                    new CommittedSessionEventProjector.Event(
                                            "turn." + status,
                                            Map.of(
                                                    "turn_id",
                                                    event.turnId(),
                                                    "status",
                                                    status,
                                                    "source",
                                                    Map.of("native_event_id", event.eventId()))));
                }
                if (event.type().equals("turn/output")
                        && projected.isPresent()
                        && projected.get().type().equals("item.completed")) {
                    Map<String, Object> payload = projected.get().payload();
                    String key = assistantCompletionKey(payload);
                    FinalAssistantSnapshot current = assistantCompletionSnapshot(payload);
                    if (key != null && hasNonEmptyText(current.content())) {
                        FinalAssistantSnapshot prior = committed.get(key);
                        if (prior == null) prior = findCommittedAssistant(session, key);
                        if (current.equals(prior)) return;
                    }
                }
                projected.ifPresent(
                        p -> {
                            if (child)
                                events.appendIdempotentLocal(
                                        session, p.type(), p.payload(), event.eventId());
                            else
                                events.appendIdempotentScoped(
                                        session,
                                        p.type(),
                                        p.payload(),
                                        event.eventId(),
                                        event.executionRunId() == null
                                                ? SessionEventScope.NONE
                                                : outbox.scopeForRun(
                                                                session, event.executionRunId())
                                                        .forNativeFact());
                            if (event.type().equals("message/assistant")
                                    && p.type().equals("item.completed")) {
                                String key = assistantCompletionKey(p.payload());
                                if (key != null)
                                    committed.put(key, assistantCompletionSnapshot(p.payload()));
                            }
                        });
            }
        };
    }

    private String rootSessionId(SessionExportSourceEntity source) {
        var visited = new HashSet<String>();
        var current = source;
        while (current.parentSessionId != null) {
            if (!visited.add(current.sessionId)) return "unattributed";
            current = sources.findById(current.parentSessionId).orElse(null);
            if (current == null) return "unattributed";
        }
        return visited.add(current.sessionId) ? current.sessionId : "unattributed";
    }

    public SessionLog open(ManagedSessionDto session) {
        var context =
                RuntimeContext.builder().userId(session.ownerId()).sessionId(session.id()).build();
        return store.open(
                new SessionKey(
                        session.ownerId(),
                        HarnessAgentBuildService.sessionLogAgentId(session),
                        session.id()),
                context);
    }

    public SessionLog openChild(ManagedSessionDto parent, String childSession) {
        var parentLog = open(parent);
        String childAgent = null;
        for (var event : parentLog.scan(0, parentLog.head().seq()))
            if (event.type().equals("subagent/spawned")
                    && childSession.equals(event.data().get("childSessionId")))
                childAgent = (String) event.data().get("childLogAgentId");
        if (childAgent == null)
            throw new ResponseStatusException(
                    HttpStatus.NOT_FOUND, "Child session is not linked to this parent");
        return store.open(
                new SessionKey(parent.ownerId(), childAgent, childSession),
                RuntimeContext.builder().userId(parent.ownerId()).sessionId(childSession).build());
    }

    /** Resolve only descendants recorded in the owner's native logs, never arbitrary session IDs. */
    public Map<String, SessionLog> descendants(ManagedSessionDto parent) {
        record PendingNode(String sessionId, SessionLog log, String definitionRef) {}
        var result = new LinkedHashMap<String, SessionLog>();
        var pending = new ArrayDeque<PendingNode>();
        pending.add(
                new PendingNode(
                        parent.id(), open(parent), escapeDefinitionSegment(parent.agentId())));
        String definitionVersion =
                parent.agentVersion() == null ? null : String.valueOf(parent.agentVersion());
        while (!pending.isEmpty()) {
            var node = pending.removeFirst();
            for (var event : node.log().scan(0, node.log().head().seq())) {
                if (!event.type().equals("subagent/spawned")) continue;
                String id = (String) event.data().get("childSessionId");
                String agent = (String) event.data().get("childLogAgentId");
                String childDefinition = (String) event.data().get("childAgentId");
                if (id == null || agent == null || id.equals(parent.id()) || result.containsKey(id))
                    continue;
                if (result.size() >= 256)
                    throw new ResponseStatusException(
                            HttpStatus.CONFLICT, "Child traversal limit exceeded");
                var source = sources.findById(id).orElseGet(SessionExportSourceEntity::new);
                if (source.sessionId != null
                        && (!parent.ownerId().equals(source.userId)
                                || !agent.equals(source.agentId)))
                    throw new ResponseStatusException(
                            HttpStatus.CONFLICT, "Child identity conflict");
                source.sessionId = id;
                source.userId = parent.ownerId();
                source.agentId = agent;
                source.parentSessionId = node.sessionId();
                String definitionRef =
                        node.definitionRef()
                                + "/"
                                + escapeDefinitionSegment(
                                        childDefinition == null ? agent : childDefinition);
                source.agentDefinitionRef = definitionRef;
                source.agentDefinitionVersion = definitionVersion;
                sources.save(source);
                var child =
                        store.open(
                                new SessionKey(parent.ownerId(), agent, id),
                                RuntimeContext.builder()
                                        .userId(parent.ownerId())
                                        .sessionId(id)
                                        .build());
                result.put(id, child);
                pending.add(new PendingNode(id, child, definitionRef));
                refresh(id);
            }
        }
        return result;
    }

    private static String escapeDefinitionSegment(String value) {
        return value.replace("~", "~0").replace("/", "~1");
    }

    public void refreshDescendant(ManagedSessionDto parent, String child) {
        if (!descendants(parent).containsKey(child))
            throw new ResponseStatusException(
                    HttpStatus.NOT_FOUND, "Child session is not linked to this parent");
    }

    /**
     * One flight per session: the first caller does the bounded work and later readers of the same
     * session wait for that result instead of starting another drain. The flight is removed on
     * completion so a later poll can refresh again. Different sessions never block each other.
     */
    private void runFlight(String session, boolean waitForExisting, Runnable work) {
        CompletableFuture<Void> fresh = new CompletableFuture<>();
        CompletableFuture<Void> existing = inFlight.putIfAbsent(session, fresh);
        if (existing != null) {
            if (!waitForExisting) return;
            try {
                existing.join();
            } catch (CompletionException error) {
                Throwable cause = error.getCause();
                if (cause instanceof RuntimeException runtime) throw runtime;
                if (cause instanceof Error failure) throw failure;
                throw error;
            }
            return;
        }
        // ACK 经 acknowledgeAfterCommit 延迟到 afterCommit；flight 必须持有到事务收尾之后才能释放，
        // 否则等待者 join 到 fresh 后立即读旧游标重放，撞上尚未提交的 ACK → 409 / 重复导出。
        // afterCompletion 在 afterCommit 之后触发、提交/回滚都会触发，既不抢跑也不泄漏；
        // 非事务上下文没有延迟 ACK，立即释放，行为与原来一致。
        boolean deferred = false;
        try {
            work.run();
            if (TransactionSynchronizationManager.isActualTransactionActive()) {
                TransactionSynchronizationManager.registerSynchronization(
                        new TransactionSynchronization() {
                            @Override
                            public void afterCompletion(int status) {
                                fresh.complete(null);
                                inFlight.remove(session, fresh);
                            }
                        });
                deferred = true;
            }
        } catch (RuntimeException | Error error) {
            fresh.completeExceptionally(error);
            throw error;
        } finally {
            if (!deferred) {
                fresh.complete(null);
                inFlight.remove(session, fresh);
            }
        }
    }

    public void refresh(String session) {
        runFlight(session, true, () -> sources.findById(session).ifPresent(this::drain));
    }

    private void drain(SessionExportSourceEntity source) {
        if (deleted.isDeleted(source.sessionId)) return;
        var context =
                RuntimeContext.builder().userId(source.userId).sessionId(source.sessionId).build();
        var log =
                store.open(
                        new SessionKey(source.userId, source.agentId, source.sessionId), context);
        // One shared budget: a slow inbox must neither starve the main log nor double the latency.
        // 串行化由 runFlight 保证；flight 持有到事务 afterCompletion（ACK 落库之后）才释放，
        // 避免等待者读旧游标重放撞上尚未提交的 ACK。
        int remaining = REFRESH_EVENT_BUDGET;
        remaining -= export(source.sessionId, log.inbox(), sink(source.sessionId), remaining);
        if (remaining > 0) {
            export(source.sessionId, log, sink(source.sessionId), remaining);
        }
    }

    private int export(String session, SessionLog log, SessionExportSink sink, int budget) {
        // backfill / refresh() / repair() all go through here: acknowledge once per bounded
        // batch instead of once per native event, cutting cursor-row writes by the batch factor.
        return new SessionLogExporter(log, sink)
                .drainBatch(
                        acknowledgement ->
                                acknowledgeAfterCommit(session, sink.name(), acknowledgement),
                        budget);
    }

    private void acknowledgeAfterCommit(String session, String sink, Runnable acknowledgement) {
        if (!TransactionSynchronizationManager.isActualTransactionActive()) {
            acknowledgement.run();
            return;
        }
        // Event appends join command admission/recovery transactions. A cursor must never
        // acknowledge SQL events that could still roll back with that enclosing transaction.
        TransactionSynchronizationManager.registerSynchronization(
                new TransactionSynchronization() {
                    @Override
                    public void afterCommit() {
                        try {
                            acknowledgement.run();
                        } catch (RuntimeException error) {
                            // SQL is already committed. Keep the cursor available for repair
                            // without failing the command or skipping later commit callbacks.
                            LOG.warn(
                                    "Session {} export cursor for sink {} pending retry: {}",
                                    session,
                                    sink,
                                    error.toString());
                        }
                    }
                });
    }

    @Scheduled(fixedDelayString = "${builder.agent-api.export-poll-ms:5000}")
    public synchronized void repair() {
        var batch = sources.findAll(PageRequest.of(page, 100, Sort.by("sessionId")));
        for (var source : batch) {
            try {
                runFlight(source.sessionId, false, () -> drain(source));
            } catch (RuntimeException error) {
                LOG.warn("Session {} export pending retry: {}", source.sessionId, error.toString());
            }
        }
        page = batch.hasNext() ? page + 1 : 0;
    }
}
