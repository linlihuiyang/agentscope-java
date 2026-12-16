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

import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.persistence.jpa.SessionActionCommandEntity;
import io.agentscope.builder.web.persistence.jpa.SessionActionCommandRepository;
import io.agentscope.builder.web.persistence.jpa.SessionTurnCommandEntity;
import io.agentscope.builder.web.persistence.jpa.SessionTurnCommandRepository;
import io.agentscope.builder.web.toolbus.ToolConfirmationCoordinator;
import io.agentscope.core.session.JournalSessionLog;
import io.agentscope.core.session.SessionInteractions;
import io.agentscope.core.session.SessionRecovery;
import io.agentscope.core.util.JsonUtils;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.data.domain.PageRequest;
import org.springframework.http.HttpStatus;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.transaction.support.TransactionTemplate;
import org.springframework.web.server.ResponseStatusException;

/** Durable FIFO admission. Interrupted workers require explicit resume; uncertain tools are never replayed blindly. */
@Service
public final class SessionTurnInbox {
    private final SessionTurnCommandRepository repository;
    private final TransactionTemplate tx;
    private final DataSessionService sessions;
    private final SessionTurnRunner runner;
    private final SessionEventLog events;
    private final SessionNativeLogService nativeLogs;
    private final SessionActionCommandRepository actionCommands;
    private final ToolConfirmationCoordinator confirmations;
    private final String worker = UUID.randomUUID().toString();
    private final Set<String> active = ConcurrentHashMap.newKeySet();
    private static final Logger LOG = LoggerFactory.getLogger(SessionTurnInbox.class);

    /**
     * How long a turn may stay pending with a successfully recorded run/end but a final body that
     * is still not public before it is explicitly failed. Independent of the 5s repair/export poll.
     */
    static final long FINAL_EXPORT_PENDING_TIMEOUT_MS = Duration.ofMinutes(5).toMillis();

    /** Bounded single recovery flush so one pending turn cannot stall the shared scheduler. */
    private static final Duration FINAL_EXPORT_ATTEMPT_TIMEOUT = Duration.ofSeconds(1);

    /** Single shared error code for an explicit final-export failure, in DB and public events. */
    static final String FINAL_EXPORT_FAILED = SessionNativeLogService.FINAL_EXPORT_FAILED;

    /**
     * When this process last actually called flush for a turn, used only for local fairness: the
     * oldest actual attempt goes first and a five-minute failure requires at least one attempt.
     * Intentionally not persisted — after a restart the row must be flushed once before it can
     * fail, and that first flush re-seeds the map.
     */
    private final ConcurrentHashMap<String, Long> finalExportAttemptAt = new ConcurrentHashMap<>();

    public SessionTurnInbox(
            SessionTurnCommandRepository repository,
            TransactionTemplate tx,
            DataSessionService sessions,
            SessionTurnRunner runner,
            SessionEventLog events,
            SessionNativeLogService nativeLogs,
            SessionActionCommandRepository actionCommands,
            ToolConfirmationCoordinator confirmations) {
        this.repository = repository;
        this.tx = tx;
        this.sessions = sessions;
        this.runner = runner;
        this.events = events;
        this.nativeLogs = nativeLogs;
        this.actionCommands = actionCommands;
        this.confirmations = confirmations;
    }

    public record Turn(
            String id, String sessionId, String status, long createdAt, String errorCode) {}

    private static Turn view(SessionTurnCommandEntity row) {
        return new Turn(row.id, row.sessionId, row.status, row.createdAt, row.errorCode);
    }

    /** Durable recovery facts for one expired row, read outside the database transaction. */
    private static final class Recovery {
        final SessionTurnCommandEntity row;
        final RecoveredOutcome outcome;
        final boolean success;
        boolean bodyVisible;
        RuntimeException terminalError;

        Recovery(
                SessionTurnCommandEntity row,
                RecoveredOutcome outcome,
                boolean success,
                boolean bodyVisible) {
            this.row = row;
            this.outcome = outcome;
            this.success = success;
            this.bodyVisible = bodyVisible;
        }
    }

    public Turn accept(String user, String session, String key, String message) {
        return accept(user, session, key, new AgentSessionInput(message, null).normalized());
    }

    public Turn accept(String user, String session, String key, Map<String, Object> input) {
        sessions.get(user, session);
        if (key == null || key.isBlank() || key.length() > 256)
            throw new ResponseStatusException(
                    HttpStatus.BAD_REQUEST, "Idempotency-Key must contain 1..256 characters");
        String id =
                JournalSessionLog.hash(
                        (user + "\n" + session + "\n" + key).getBytes(StandardCharsets.UTF_8));
        String request = JsonUtils.getJsonCodec().toJson(input);
        try {
            return tx.execute(
                    status -> {
                        var found = repository.findById(id);
                        if (found.isPresent()) return replay(found.get(), request);
                        var row = new SessionTurnCommandEntity();
                        row.id = id;
                        row.sessionId = session;
                        row.userId = user;
                        row.requestJson = request;
                        row.status = "queued";
                        row.createdAt = System.currentTimeMillis();
                        row.updatedAt = row.createdAt;
                        repository.saveAndFlush(row);
                        var admitted =
                                events.appendCommand(
                                        session,
                                        "turn.accepted",
                                        Map.of("turn_id", id, "status", "queued"),
                                        "cmd_" + id.substring(0, 56));
                        row.admissionSeq = admitted.seq();
                        repository.save(row);
                        return view(row);
                    });
        } catch (RuntimeException error) {
            var found = repository.findById(id);
            if (found.isPresent()) return replay(found.get(), request);
            throw error;
        }
    }

    public record Answer(
            String request_id, Boolean allow, String reason, String output, Boolean is_error) {}

    public Turn answer(String user, String session, String turn, String key, List<Answer> answers) {
        var managed = sessions.get(user, session);
        if (key == null
                || key.isBlank()
                || key.length() > 256
                || answers == null
                || answers.isEmpty()
                || answers.size() > 100)
            throw new ResponseStatusException(
                    HttpStatus.BAD_REQUEST, "A key and 1..100 action answers are required");
        String id =
                JournalSessionLog.hash(
                        (user + "\n" + session + "\naction\n" + key)
                                .getBytes(StandardCharsets.UTF_8));
        String request = JsonUtils.getJsonCodec().toJson(answers);
        return tx.execute(
                status -> {
                    var row =
                            repository
                                    .lockById(turn)
                                    .orElseThrow(
                                            () ->
                                                    new ResponseStatusException(
                                                            HttpStatus.NOT_FOUND));
                    if (!row.userId.equals(user) || !row.sessionId.equals(session))
                        throw new ResponseStatusException(HttpStatus.NOT_FOUND);
                    var existing = actionCommands.findById(id);
                    if (existing.isPresent()) {
                        if (!existing.get().turnId.equals(turn)
                                || !existing.get().requestJson.equals(request))
                            throw new ResponseStatusException(
                                    HttpStatus.CONFLICT,
                                    "Idempotency-Key reused with different answers");
                        return view(row);
                    }
                    if (!row.status.equals("requires_action") && !row.status.equals("running"))
                        throw new ResponseStatusException(
                                HttpStatus.CONFLICT, "Turn is not waiting for actions");
                    var pending = SessionInteractions.pending(nativeLogs.open(managed));
                    var alreadyAccepted = new HashSet<String>();
                    for (var prior : actionCommands.findByTurnIdOrderByCreatedAtAsc(turn))
                        if (!"rejected".equals(prior.deliveryStatus))
                            for (var raw :
                                    JsonUtils.getJsonCodec()
                                            .fromJson(prior.requestJson, List.class))
                                alreadyAccepted.add(
                                        String.valueOf(((Map<?, ?>) raw).get("request_id")));
                    var normalized = new ArrayList<Map<String, Object>>();
                    var seen = new HashSet<String>();
                    for (var answer : answers) {
                        var fact = pending.get(answer.request_id());
                        if (fact == null
                                || !fact.turnId().equals(turn)
                                || !seen.add(answer.request_id())
                                || alreadyAccepted.contains(answer.request_id()))
                            throw new ResponseStatusException(
                                    HttpStatus.CONFLICT,
                                    "Action is stale, duplicate or belongs to another turn");
                        if (row.status.equals("running")
                                && !"service_ticket".equals(fact.data().get("protocol")))
                            throw new ResponseStatusException(
                                    HttpStatus.CONFLICT,
                                    "Wait for the suspended turn before answering");
                        String kind = String.valueOf(fact.data().get("kind"));
                        var value = new LinkedHashMap<String, Object>();
                        value.put("request_id", answer.request_id());
                        value.put("kind", kind);
                        value.put("call", fact.data().get("call"));
                        if (kind.equals("confirmation")) {
                            if (answer.allow() == null)
                                throw new ResponseStatusException(
                                        HttpStatus.BAD_REQUEST, "Confirmation requires allow");
                            value.put("allow", answer.allow());
                            value.put("reason", answer.reason());
                        } else if (kind.equals("external_execution")) {
                            if (answer.output() == null)
                                throw new ResponseStatusException(
                                        HttpStatus.BAD_REQUEST,
                                        "External execution requires output");
                            value.put("output", answer.output());
                            value.put("is_error", Boolean.TRUE.equals(answer.is_error()));
                        } else
                            throw new ResponseStatusException(
                                    HttpStatus.BAD_REQUEST, "Unsupported action kind");
                        normalized.add(value);
                    }
                    var command = new SessionActionCommandEntity();
                    command.id = id;
                    command.turnId = turn;
                    command.requestJson = request;
                    command.createdAt = System.currentTimeMillis();
                    command.deliveryStatus = row.status.equals("running") ? "queued" : "applied";
                    actionCommands.saveAndFlush(command);
                    if (!row.status.equals("running")) {
                        row.continuationId = id;
                        row.continuationJson = JsonUtils.getJsonCodec().toJson(normalized);
                        row.status = "queued";
                        row.workerId = null;
                        row.leaseUntil = 0;
                        row.updatedAt = System.currentTimeMillis();
                        repository.save(row);
                        events.appendCommand(
                                session,
                                "turn.queued",
                                Map.of(
                                        "turn_id",
                                        turn,
                                        "status",
                                        "queued",
                                        "reason",
                                        "actions_accepted"),
                                null);
                    }
                    for (var answer : answers)
                        events.appendCommand(
                                session,
                                "required_action.accepted",
                                Map.of(
                                        "turn_id",
                                        turn,
                                        "request_id",
                                        answer.request_id(),
                                        "command_id",
                                        id,
                                        "status",
                                        "queued"),
                                null);
                    return view(row);
                });
    }

    private Turn replay(SessionTurnCommandEntity row, String request) {
        if (!JsonUtils.getJsonCodec()
                .fromJson(row.requestJson, Map.class)
                .equals(JsonUtils.getJsonCodec().fromJson(request, Map.class)))
            throw new ResponseStatusException(
                    HttpStatus.CONFLICT, "Idempotency-Key reused with different input");
        return view(row);
    }

    public List<Turn> list(String user, String session) {
        sessions.get(user, session);
        return repository.findBySessionIdOrderByCreatedAtAsc(session).stream()
                .map(SessionTurnInbox::view)
                .toList();
    }

    public Turn get(String user, String session, String id) {
        sessions.get(user, session);
        var row =
                repository
                        .findById(id)
                        .orElseThrow(() -> new ResponseStatusException(HttpStatus.NOT_FOUND));
        if (!session.equals(row.sessionId) || !user.equals(row.userId))
            throw new ResponseStatusException(HttpStatus.NOT_FOUND);
        return view(row);
    }

    public List<Map<String, Object>> actions(String user, String session, String turn) {
        get(user, session, turn);
        var pending = SessionInteractions.pending(nativeLogs.open(sessions.get(user, session)));
        return actionCommands.findByTurnIdOrderByCreatedAtAsc(turn).stream()
                .map(
                        command -> {
                            var answers =
                                    JsonUtils.getJsonCodec()
                                            .fromJson(command.requestJson, List.class);
                            var ids =
                                    answers.stream()
                                            .map(
                                                    raw ->
                                                            String.valueOf(
                                                                    ((Map<?, ?>) raw)
                                                                            .get("request_id")))
                                            .toList();
                            String state =
                                    command.deliveryStatus.equals("rejected")
                                            ? "rejected"
                                            : ids.stream().noneMatch(pending::containsKey)
                                                    ? "resolved"
                                                    : "accepted";
                            return Map.<String, Object>of(
                                    "command_id",
                                    command.id,
                                    "turn_id",
                                    turn,
                                    "request_ids",
                                    ids,
                                    "status",
                                    state,
                                    "created_at",
                                    command.createdAt);
                        })
                .toList();
    }

    public Turn resume(String user, String session, String id) {
        return resume(user, session, id, null);
    }

    public Turn resume(String user, String session, String id, String key) {
        sessions.get(user, session);
        if (key != null && (key.isBlank() || key.length() > 256))
            throw new ResponseStatusException(
                    HttpStatus.BAD_REQUEST, "Idempotency-Key must contain 1..256 characters");
        String eventId =
                key == null
                        ? null
                        : JournalSessionLog.hash(
                                (user + "\n" + session + "\nresume\n" + key)
                                        .getBytes(StandardCharsets.UTF_8));
        return tx.execute(
                status -> {
                    var row =
                            repository
                                    .lockById(id)
                                    .orElseThrow(
                                            () ->
                                                    new ResponseStatusException(
                                                            HttpStatus.NOT_FOUND));
                    if (!row.sessionId.equals(session) || !row.userId.equals(user))
                        throw new ResponseStatusException(HttpStatus.NOT_FOUND);
                    // final_export_failed means the native run already reached a terminal state;
                    // resuming would replay the original model input and tool side effects. Retry
                    // must be a brand-new turn, never this one.
                    if (FINAL_EXPORT_FAILED.equals(row.errorCode))
                        throw new ResponseStatusException(
                                HttpStatus.CONFLICT,
                                "final_export_failed turns cannot be resumed; submit a new turn");
                    if (eventId != null) {
                        var receipt = events.findByEventId(eventId);
                        if (receipt.isPresent()) {
                            if (!id.equals(receipt.get().payload().get("turn_id")))
                                throw new ResponseStatusException(
                                        HttpStatus.CONFLICT,
                                        "Idempotency-Key reused for another resumed turn");
                            return view(row);
                        }
                    }
                    if (!row.status.equals("interrupted")
                            && !row.status.equals("failed")
                            && !(row.status.equals("requires_action")
                                    && SessionInteractions.pending(
                                                    nativeLogs.open(sessions.get(user, session)))
                                            .isEmpty()))
                        throw new ResponseStatusException(
                                HttpStatus.CONFLICT,
                                "Only an interrupted, failed, or paused turn without unanswered"
                                        + " actions can be resumed");
                    row.status = "queued";
                    events.appendCommand(
                            session,
                            "turn.queued",
                            Map.of("turn_id", id, "status", "queued", "reason", "explicit_resume"),
                            eventId);
                    row.errorCode = null;
                    row.workerId = null;
                    row.leaseUntil = 0;
                    row.updatedAt = System.currentTimeMillis();
                    repository.save(row);
                    return view(row);
                });
    }

    public Turn cancel(String user, String session, String id) {
        sessions.get(user, session);
        return tx.execute(
                status -> {
                    var row =
                            repository
                                    .lockById(id)
                                    .orElseThrow(
                                            () ->
                                                    new ResponseStatusException(
                                                            HttpStatus.NOT_FOUND));
                    if (!row.sessionId.equals(session) || !row.userId.equals(user))
                        throw new ResponseStatusException(HttpStatus.NOT_FOUND);
                    if (Set.of("requires_action", "interrupted", "failed").contains(row.status)) {
                        SessionRecovery.cancelPending(
                                nativeLogs.open(sessions.get(user, session)), id);
                        nativeLogs.refresh(session);
                    }
                    if (Set.of("queued", "requires_action", "interrupted", "failed")
                            .contains(row.status)) row.status = "cancelled";
                    else if (row.status.equals("running")) row.status = "cancel_requested";
                    else return view(row);
                    // For a pending final-export turn this shifts the five-minute start once,
                    // because later ticks read pendingSince from updatedAt when workerId is null.
                    // It must not refresh on every recovery flush.
                    row.updatedAt = System.currentTimeMillis();
                    repository.save(row);
                    events.appendCommand(
                            row.sessionId,
                            "turn." + row.status,
                            Map.of("turn_id", id, "status", row.status),
                            null);
                    return view(row);
                });
    }

    @Scheduled(fixedDelayString = "${builder.agent-api.inbox-poll-ms:1000}")
    public void dispatch() {
        long now = System.currentTimeMillis();
        deliverConfirmations();
        for (String id : List.copyOf(active))
            tx.executeWithoutResult(
                    status -> {
                        var row = repository.lockById(id).orElse(null);
                        if (row != null
                                && worker.equals(row.workerId)
                                && Set.of("running", "cancel_requested").contains(row.status)) {
                            if (row.status.equals("cancel_requested"))
                                runner.cancelDurableTurn(row.sessionId, row.id);
                            row.leaseUntil = now + 60000;
                            repository.save(row);
                        }
                    });
        // Read durable facts and the public cursor for every expired row outside any transaction.
        // A deleted session or a missing export source is a terminal fact, not an invisible body.
        var recoveries = new ArrayList<Recovery>();
        for (var candidate :
                repository.findTop100ByStatusInAndLeaseUntilLessThanOrderByCreatedAtAsc(
                        List.of("running", "cancel_requested"), now)) {
            RecoveredOutcome recovered = null;
            boolean success = false;
            boolean bodyVisible = false;
            RuntimeException terminalError = null;
            try {
                recovered = recoverOutcome(candidate);
                success = recovered != null && isSuccessOutcome(recovered.outcome());
                if (success)
                    bodyVisible =
                            nativeLogs.exportCursor(candidate.sessionId) >= recovered.runEndSeq();
            } catch (SessionNativeLogService.SessionDeletedException
                    | SessionNativeLogService.ExportSourceMissingException error) {
                terminalError = error;
            }
            Recovery recovery = new Recovery(candidate, recovered, success, bodyVisible);
            recovery.terminalError = terminalError;
            recoveries.add(recovery);
        }

        // At most one potentially-blocking final-export flush per tick, but never the fixed
        // createdAt first: the row with the oldest actual attempt goes first and a row that never
        // got a flush (attemptAt 0) wins, so pending turns rotate fairly.
        Recovery flushTarget = null;
        for (var recovery : recoveries) {
            if (recovery.terminalError != null || !recovery.success || recovery.bodyVisible)
                continue;
            if (flushTarget == null || attemptAt(recovery.row.id) < attemptAt(flushTarget.row.id))
                flushTarget = recovery;
        }
        if (flushTarget != null) {
            // Always give the selected row a real flush, even when its pending clock is already
            // past five minutes: a row that never got a flush must not fail without one first.
            // The timeout only gates the failure decision in the transaction below.
            try {
                attemptFinalExport(
                        flushTarget.row.id,
                        flushTarget.row.sessionId,
                        flushTarget.outcome.runEndSeq());
                flushTarget.bodyVisible =
                        nativeLogs.exportCursor(flushTarget.row.sessionId)
                                >= flushTarget.outcome.runEndSeq();
            } catch (SessionNativeLogService.SessionDeletedException
                    | SessionNativeLogService.ExportSourceMissingException error) {
                flushTarget.terminalError = error;
            } catch (RuntimeException error) {
                LOG.warn(
                        "Session {} final export recovery pending: {}",
                        flushTarget.row.sessionId,
                        error.toString());
            }
        }

        final long tick = now;
        for (var recovery : recoveries) {
            var candidate = recovery.row;
            final RecoveredOutcome outcome = recovery.outcome;
            final boolean successRun = recovery.success;
            final RuntimeException terminalError = recovery.terminalError;
            Runnable decide =
                    () ->
                            tx.executeWithoutResult(
                                    status -> {
                                        var row = repository.lockById(candidate.id).orElseThrow();
                                        if (!row.status.equals("running")
                                                && !row.status.equals("cancel_requested")) return;
                                        if (worker.equals(row.workerId)
                                                && active.contains(row.id)) {
                                            if (row.status.equals("cancel_requested"))
                                                runner.cancelDurableTurn(row.sessionId, row.id);
                                            row.leaseUntil = tick + 60000;
                                            repository.save(row);
                                            return;
                                        }
                                        // A concurrent claimant renewed the lease; never overwrite
                                        // it with a stale snapshot read before the lock.
                                        if (row.leaseUntil >= tick) return;

                                        if (terminalError != null) {
                                            writeExportSourceTerminalLocked(
                                                    row, terminalError, tick);
                                            return;
                                        }
                                        boolean visible = false;
                                        RuntimeException lateTerminal = null;
                                        if (successRun) {
                                            // Re-read the watermark under the export flight held by
                                            // the caller: repair cannot publish the body between
                                            // the earlier snapshot and this terminal decision, so a
                                            // visible body can never be followed by a failed write.
                                            try {
                                                visible =
                                                        nativeLogs.exportCursor(candidate.sessionId)
                                                                >= outcome.runEndSeq();
                                            } catch (SessionNativeLogService.SessionDeletedException
                                                    | SessionNativeLogService
                                                                    .ExportSourceMissingException
                                                            error) {
                                                lateTerminal = error;
                                            }
                                        }
                                        if (lateTerminal != null) {
                                            writeExportSourceTerminalLocked(
                                                    row, lateTerminal, tick);
                                            return;
                                        }
                                        if (successRun && visible) {
                                            // Body is public: complete with the recorded outcome.
                                            // Never flip a visible body to a later failure.
                                            clearFinalExportAttempt(row.id);
                                            row.status = outcome.outcome();
                                            row.errorCode = null;
                                            row.workerId = null;
                                            row.leaseUntil = 0;
                                            row.updatedAt = tick;
                                            repository.save(row);
                                            events.appendCommand(
                                                    row.sessionId,
                                                    "turn." + row.status,
                                                    Map.of("turn_id", row.id, "status", row.status),
                                                    null);
                                            return;
                                        }
                                        if (successRun) {
                                            // pendingSince is the first pending tick: workerId is
                                            // cleared then and updatedAt is preserved on later
                                            // ticks. cancel() may shift it once.
                                            long pendingSince =
                                                    row.workerId != null ? tick : row.updatedAt;
                                            boolean attempted =
                                                    finalExportAttemptAt.containsKey(row.id);
                                            if (attempted
                                                    && tick - pendingSince
                                                            >= FINAL_EXPORT_PENDING_TIMEOUT_MS) {
                                                // Body never became visible within five minutes AND
                                                // this process actually flushed at least once:
                                                // explicit failure. A row that never got a flush
                                                // must first receive one, even past five minutes.
                                                clearFinalExportAttempt(row.id);
                                                row.status = "failed";
                                                row.errorCode = FINAL_EXPORT_FAILED;
                                                row.workerId = null;
                                                row.leaseUntil = 0;
                                                row.updatedAt = tick;
                                                repository.save(row);
                                                events.appendCommand(
                                                        row.sessionId,
                                                        "turn.failed",
                                                        failurePayload(
                                                                row.id,
                                                                FINAL_EXPORT_FAILED,
                                                                "failed"),
                                                        null);
                                            } else {
                                                // Keep running as pending. First entry stamps
                                                // updatedAt, later ticks preserve the original
                                                // time. Due again next tick.
                                                if (row.workerId != null) row.updatedAt = tick;
                                                row.workerId = null;
                                                row.leaseUntil = tick;
                                                repository.save(row);
                                            }
                                            return;
                                        }
                                        // No recoverable successful run/end: original crash path.
                                        clearFinalExportAttempt(row.id);
                                        String recorded =
                                                outcome == null ? null : outcome.outcome();
                                        row.status = recorded == null ? "interrupted" : recorded;
                                        row.errorCode = recorded == null ? "worker_lost" : null;
                                        row.workerId = null;
                                        row.leaseUntil = 0;
                                        row.updatedAt = tick;
                                        repository.save(row);
                                        events.appendCommand(
                                                row.sessionId,
                                                "turn." + row.status,
                                                Map.of(
                                                        "turn_id",
                                                        row.id,
                                                        "status",
                                                        row.status,
                                                        "reason",
                                                        "worker_lost",
                                                        "requires_explicit_resume",
                                                        recorded == null),
                                                null);
                                    });
            if (successRun) {
                // Linearize the visibility re-check and terminal write against repair: repair
                // skips a busy session, so it cannot publish the body while we decide failed vs
                // completed. A flight still busy past the bound defers the row to the next tick;
                // never write failed on an undecided visibility snapshot.
                try {
                    nativeLogs.underExportFlight(
                            candidate.sessionId, FINAL_EXPORT_ATTEMPT_TIMEOUT, decide);
                } catch (SessionNativeLogService.FinalExportFailedException error) {
                    LOG.warn(
                            "Session {} final export decision deferred: {}",
                            candidate.sessionId,
                            error.toString());
                }
            } else {
                decide.run();
            }
        }
        for (var candidate : repository.findDispatchable(PageRequest.of(0, 100))) {
            if (active.size() >= 32) return;
            var claimed =
                    tx.execute(
                            status -> {
                                var row = repository.lockById(candidate.id).orElseThrow();
                                if (!row.status.equals("queued")) return null;
                                row.status = "running";
                                row.nativeStartSeq = -1;
                                row.workerId = worker;
                                row.leaseUntil = System.currentTimeMillis() + 60000;
                                row.updatedAt = System.currentTimeMillis();
                                repository.save(row);
                                events.appendCommand(
                                        row.sessionId,
                                        "turn.running",
                                        Map.of("turn_id", row.id, "status", "running"),
                                        null);
                                return row;
                            });
            if (claimed == null) continue;
            active.add(claimed.id);
            try {
                var session = sessions.get(claimed.userId, claimed.sessionId);
                long sourceSeq = nativeLogs.open(session).head().seq();
                tx.executeWithoutResult(
                        status -> {
                            var row = repository.lockById(claimed.id).orElseThrow();
                            if (!worker.equals(row.workerId))
                                throw new IllegalStateException("Command ownership changed");
                            row.nativeStartSeq = sourceSeq;
                            repository.save(row);
                        });
                var input = JsonUtils.getJsonCodec().fromJson(claimed.requestJson, Map.class);
                if (claimed.continuationJson == null)
                    runner.runDurableTurnAsync(
                            session,
                            AgentSessionInput.messages(input, claimed.id),
                            claimed.id,
                            (status, error) -> finish(claimed.id, status, error));
                else
                    runner.resumeDurableTurnAsync(
                            session,
                            claimed.continuationId,
                            claimed.continuationJson,
                            claimed.id,
                            (status, error) -> finish(claimed.id, status, error));
            } catch (ResponseStatusException error) {
                if (error.getStatusCode().value() == 409) requeue(claimed.id);
                else finish(claimed.id, "failed", error);
            } catch (RuntimeException error) {
                finish(claimed.id, "failed", error);
            }
        }
    }

    private void deliverConfirmations() {
        for (var command : actionCommands.findTop100ByDeliveryStatusOrderByCreatedAtAsc("queued")) {
            var turn = repository.findById(command.turnId).orElse(null);
            if (turn == null) continue;
            boolean waiting = false;
            var rejectedIds = new HashSet<String>();
            var answers = JsonUtils.getJsonCodec().fromJson(command.requestJson, List.class);
            for (var raw : answers) {
                var answer = (Map<?, ?>) raw;
                var result =
                        confirmations.resolvePersonal(
                                turn.sessionId,
                                String.valueOf(answer.get("request_id")),
                                Boolean.TRUE.equals(answer.get("allow")),
                                (String) answer.get("reason"));
                if (result == ToolConfirmationCoordinator.DecisionResult.NOT_FOUND
                        && System.currentTimeMillis() - command.createdAt < 60000) {
                    waiting = true;
                    continue;
                }
                if (result != ToolConfirmationCoordinator.DecisionResult.RESOLVED
                        && result != ToolConfirmationCoordinator.DecisionResult.IDEMPOTENT)
                    rejectedIds.add(String.valueOf(answer.get("request_id")));
            }
            if (waiting) continue;
            // Fence competing workers and commit delivery outcome with its public facts.
            tx.executeWithoutResult(
                    status -> {
                        var locked = repository.lockById(command.turnId).orElse(null);
                        var current = actionCommands.findById(command.id).orElse(null);
                        if (locked == null
                                || current == null
                                || !"queued".equals(current.deliveryStatus)) return;
                        var pending =
                                SessionInteractions.pending(
                                        nativeLogs.open(sessions.get(turn.userId, turn.sessionId)));
                        current.deliveryStatus = rejectedIds.isEmpty() ? "applied" : "rejected";
                        actionCommands.save(current);
                        for (String requestId : rejectedIds) {
                            var data = new LinkedHashMap<String, Object>();
                            data.put("turn_id", turn.id);
                            data.put("command_id", command.id);
                            data.put("request_id", requestId);
                            data.put("status", "rejected");
                            data.put("reason", "ticket_not_resolvable");
                            var fact = pending.get(requestId);
                            data.put("pending", fact != null);
                            if (fact != null) {
                                data.put("kind", fact.data().get("kind"));
                                data.put("tool_call", fact.data().get("call"));
                            }
                            events.appendCommand(
                                    turn.sessionId,
                                    "required_action.rejected",
                                    data,
                                    "rej_"
                                            + JournalSessionLog.hash(
                                                            (command.id + ":" + requestId)
                                                                    .getBytes(
                                                                            StandardCharsets.UTF_8))
                                                    .substring(0, 56));
                        }
                    });
        }
    }

    /** Pure read of the latest durable facts for a turn; no export side effect. */
    private record RecoveredOutcome(String outcome, long runEndSeq) {}

    /**
     * Read the latest valid run/end for this turn from the main native log. {@code run/start}
     * clears any prior result so multiple physical runs and continuations resolve to the newest
     * run/end. No refresh/flush here: native log reads stay outside the database transaction.
     */
    private RecoveredOutcome recoverOutcome(SessionTurnCommandEntity row) {
        if (row.nativeStartSeq < 0) return null;
        var session = sessions.get(row.userId, row.sessionId);
        var log = nativeLogs.open(session);
        long cursor = row.nativeStartSeq, upper = log.head().seq();
        String outcome = null;
        long runEndSeq = -1;
        while (cursor < upper) {
            var batch = log.readAfter(cursor, 256);
            if (batch.isEmpty()) break;
            for (var fact : batch) {
                if (fact.seq() > upper) break;
                if (row.id.equals(fact.turnId())) {
                    if (fact.type().equals("run/start")) {
                        outcome = null;
                        runEndSeq = -1;
                    }
                    if (fact.type().equals("run/end")) {
                        outcome = String.valueOf(fact.data().get("status"));
                        runEndSeq = fact.seq();
                    }
                }
                cursor = fact.seq();
            }
        }
        if (outcome == null) return null;
        return new RecoveredOutcome(
                outcome.equals("suspended") ? "requires_action" : outcome, runEndSeq);
    }

    /** Only a successful run/end gets the final-body watermark barrier. */
    private static boolean isSuccessOutcome(String outcome) {
        return "completed".equals(outcome) || "requires_action".equals(outcome);
    }

    private static String finalExportErrorCode(Throwable error) {
        if (error == null) return null;
        String exportCode = SessionNativeLogService.exportTerminalCode(error);
        return exportCode != null ? exportCode : error.getClass().getSimpleName();
    }

    /** The last actual flush attempt for local fairness; 0 means never flushed this process. */
    private long attemptAt(String id) {
        return finalExportAttemptAt.getOrDefault(id, 0L);
    }

    private void clearFinalExportAttempt(String id) {
        finalExportAttemptAt.remove(id);
    }

    /** The single flush entry point: every real attempt is registered for fair rotation. */
    private void attemptFinalExport(String turnId, String sessionId, long targetSeq) {
        finalExportAttemptAt.put(turnId, System.currentTimeMillis());
        nativeLogs.flushThrough(sessionId, targetSeq, FINAL_EXPORT_ATTEMPT_TIMEOUT);
    }

    /** One failure payload shape for final-export, deleted and missing-source terminals. */
    private static Map<String, Object> failurePayload(String turnId, String code, String status) {
        var payload = new LinkedHashMap<String, Object>();
        payload.put("turn_id", turnId);
        payload.put("status", status);
        payload.put("reason", code);
        payload.put("error_code", code);
        return payload;
    }

    /** Only carry a machine code for the export terminals; ordinary failures keep the old shape. */
    private static Map<String, Object> terminalPayload(String turnId, String status, String code) {
        if (FINAL_EXPORT_FAILED.equals(code)
                || SessionNativeLogService.EXPORT_SOURCE_MISSING.equals(code)
                || SessionNativeLogService.SESSION_DELETED.equals(code))
            return failurePayload(turnId, code, status);
        return Map.of("turn_id", turnId, "status", status);
    }

    /** A Runner-side terminal export error goes through the same locked terminal write. */
    private void writeTerminalFromRunner(String id, RuntimeException error) {
        active.remove(id);
        tx.executeWithoutResult(
                status -> {
                    var row = repository.lockById(id).orElse(null);
                    if (row == null || !worker.equals(row.workerId)) return;
                    writeExportSourceTerminalLocked(row, error, System.currentTimeMillis());
                });
    }

    /** Called under the row lock from dispatch: deleted => cancelled, missing source => failed. */
    private void writeExportSourceTerminalLocked(
            SessionTurnCommandEntity row, RuntimeException error, long tick) {
        boolean deleted = error instanceof SessionNativeLogService.SessionDeletedException;
        String status = deleted ? "cancelled" : "failed";
        String code =
                deleted
                        ? SessionNativeLogService.SESSION_DELETED
                        : SessionNativeLogService.EXPORT_SOURCE_MISSING;
        clearFinalExportAttempt(row.id);
        active.remove(row.id);
        row.status = status;
        row.errorCode = code;
        row.workerId = null;
        row.leaseUntil = 0;
        row.updatedAt = tick;
        repository.save(row);
        events.appendCommand(
                row.sessionId, "turn." + status, failurePayload(row.id, code, status), null);
    }

    private void requeue(String id) {
        active.remove(id);
        tx.executeWithoutResult(
                status -> {
                    var row = repository.lockById(id).orElseThrow();
                    if (!worker.equals(row.workerId)) return;
                    row.status = row.status.equals("cancel_requested") ? "cancelled" : "queued";
                    row.workerId = null;
                    row.leaseUntil = 0;
                    repository.save(row);
                    events.appendCommand(
                            row.sessionId,
                            "turn." + row.status,
                            Map.of(
                                    "turn_id",
                                    row.id,
                                    "status",
                                    row.status,
                                    "reason",
                                    "admission_retry"),
                            null);
                });
    }

    private void finish(String id, String outcome, Throwable error) {
        try {
            var completed = repository.findById(id).orElseThrow();

            // Read durable facts outside the transaction. Cancelled and success outcomes both
            // resolve from the latest run/end; failed/interrupted keep their existing error path.
            RecoveredOutcome recovered = null;
            boolean cancelled = outcome.equals("cancelled");
            boolean successRequested = isSuccessOutcome(outcome);
            boolean closeoutInvariantFailure = false;

            if (cancelled || successRequested) {
                recovered = recoverOutcome(completed);
                if (recovered == null) {
                    if (cancelled) {
                        // No durable fact yet: defer to cancel_requested for the next dispatch
                        // tick.
                        tx.executeWithoutResult(
                                status -> {
                                    var row = repository.lockById(id).orElse(null);
                                    if (row == null || !worker.equals(row.workerId)) return;
                                    row.status = "cancel_requested";
                                    row.workerId = null;
                                    row.leaseUntil = System.currentTimeMillis() + 5000;
                                    repository.save(row);
                                });
                        return;
                    }
                    // A success outcome with no run/end is a closeout invariant failure: never
                    // publish success in that case.
                    closeoutInvariantFailure = true;
                    error = new IllegalStateException("Successful turn is missing a run/end fact");
                } else if (successRequested) {
                    try {
                        if (nativeLogs.exportCursor(completed.sessionId) >= recovered.runEndSeq()) {
                            // Body already public: no re-export and no later flip to failed.
                        } else {
                            // A is done but the body is not yet public: strict re-export before
                            // writing the terminal state, all outside the transaction.
                            try {
                                attemptFinalExport(id, completed.sessionId, recovered.runEndSeq());
                            } catch (SessionNativeLogService.SessionDeletedException
                                    | SessionNativeLogService.ExportSourceMissingException
                                            terminalError) {
                                writeTerminalFromRunner(id, terminalError);
                                return;
                            } catch (RuntimeException exportError) {
                                // Body still not visible: keep the turn running as pending and let
                                // dispatch watermark recovery finish it, with no public terminal.
                                active.remove(id);
                                tx.executeWithoutResult(
                                        status -> {
                                            var row = repository.lockById(id).orElse(null);
                                            if (row == null
                                                    || !worker.equals(row.workerId)
                                                    || (!row.status.equals("running")
                                                            && !row.status.equals(
                                                                    "cancel_requested"))) return;
                                            if (row.workerId != null)
                                                row.updatedAt = System.currentTimeMillis();
                                            row.workerId = null;
                                            row.leaseUntil = System.currentTimeMillis();
                                            repository.save(row);
                                        });
                                return;
                            }
                        }
                    } catch (SessionNativeLogService.SessionDeletedException
                            | SessionNativeLogService.ExportSourceMissingException terminalError) {
                        writeTerminalFromRunner(id, terminalError);
                        return;
                    }
                }
            }

            final String effective =
                    error instanceof SessionNativeLogService.SessionDeletedException
                            ? "cancelled"
                            : closeoutInvariantFailure
                                    ? "failed"
                                    : (cancelled || successRequested
                                            ? recovered.outcome()
                                            : outcome);
            final Throwable finalError = error;
            tx.executeWithoutResult(
                    status -> {
                        var row = repository.lockById(id).orElseThrow();
                        if (!worker.equals(row.workerId)
                                || (!row.status.equals("running")
                                        && !row.status.equals("cancel_requested"))) return;
                        clearFinalExportAttempt(row.id);
                        String code = finalExportErrorCode(finalError);
                        row.status = effective;
                        row.updatedAt = System.currentTimeMillis();
                        row.leaseUntil = 0;
                        row.errorCode = code;
                        repository.save(row);
                        events.appendCommand(
                                row.sessionId,
                                "turn." + row.status,
                                terminalPayload(row.id, row.status, code),
                                null);
                    });
        } finally {
            active.remove(id);
        }
    }
}
