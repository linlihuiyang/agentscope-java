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

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyInt;
import static org.mockito.ArgumentMatchers.anyList;
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.ArgumentMatchers.anyMap;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.argThat;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.doAnswer;
import static org.mockito.Mockito.doThrow;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.times;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.persistence.jpa.SessionActionCommandRepository;
import io.agentscope.builder.web.persistence.jpa.SessionTurnCommandEntity;
import io.agentscope.builder.web.persistence.jpa.SessionTurnCommandRepository;
import io.agentscope.builder.web.toolbus.ToolConfirmationCoordinator;
import io.agentscope.core.session.SessionEvent;
import io.agentscope.core.session.SessionLog;
import io.agentscope.core.session.SessionLogException;
import java.lang.reflect.Field;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.UUID;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.mockito.ArgumentCaptor;
import org.springframework.transaction.support.TransactionCallback;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * Recovery-path regression: fair pending rotation, one-second bounded flush, and immediate
 * terminal for a deleted session or a missing export source.
 */
class SessionTurnInboxRecoveryTest {
    private SessionTurnCommandRepository repository;
    private SessionNativeLogService nativeLogs;
    private SessionEventLog events;
    private SessionTurnInbox inbox;
    private DataSessionService sessions;
    private String worker;
    private final List<SessionTurnCommandEntity> candidates = new ArrayList<>();
    private final Map<String, SessionLog> logsBySession = new HashMap<>();

    @BeforeEach
    void prepare() throws Exception {
        repository = mock(SessionTurnCommandRepository.class);
        events = mock(SessionEventLog.class);
        nativeLogs = mock(SessionNativeLogService.class);
        sessions = mock(DataSessionService.class);
        var tx = mock(TransactionTemplate.class);
        doAnswer(
                        call -> {
                            ((java.util.function.Consumer<Object>) call.getArgument(0))
                                    .accept(null);
                            return null;
                        })
                .when(tx)
                .executeWithoutResult(any());
        // The recovery terminal decision now runs under the shared export flight; in this unit
        // fixture there is no concurrent repair, so just run the decision immediately.
        doAnswer(
                        call -> {
                            ((Runnable) call.getArgument(2)).run();
                            return null;
                        })
                .when(nativeLogs)
                .underExportFlight(anyString(), any(Duration.class), any(Runnable.class));
        when(tx.execute(any()))
                .thenAnswer(
                        call ->
                                ((TransactionCallback<?>) call.getArgument(0))
                                        .doInTransaction(null));
        inbox =
                new SessionTurnInbox(
                        repository,
                        tx,
                        sessions,
                        mock(SessionTurnRunner.class),
                        events,
                        nativeLogs,
                        mock(SessionActionCommandRepository.class),
                        mock(ToolConfirmationCoordinator.class));

        Field workerField = SessionTurnInbox.class.getDeclaredField("worker");
        workerField.setAccessible(true);
        worker = UUID.randomUUID().toString();
        workerField.set(inbox, worker);

        when(nativeLogs.open(any()))
                .thenAnswer(
                        call -> {
                            ManagedSessionDto dto = call.getArgument(0);
                            return logsBySession.get(dto.id());
                        });
        when(repository.findTop100ByStatusInAndLeaseUntilLessThanOrderByCreatedAtAsc(
                        anyList(), anyLong()))
                .thenAnswer(call -> List.copyOf(candidates));
        when(repository.findDispatchable(any())).thenReturn(List.of());
    }

    private static SessionEvent fact(long seq, String type, String status, String turnId) {
        return new SessionEvent(
                1,
                "e-" + seq,
                seq,
                seq,
                type,
                "run",
                turnId,
                true,
                "{\"status\":\"" + status + "\"}");
    }

    private SessionTurnCommandEntity pending(String id, String session, long pendingSince) {
        var dto = mock(ManagedSessionDto.class);
        when(dto.id()).thenReturn(session);
        when(sessions.get("user", session)).thenReturn(dto);

        var sessionLog = mock(SessionLog.class);
        when(sessionLog.head()).thenReturn(new SessionLog.Head(5, 0, "", 0, ""));
        when(sessionLog.readAfter(anyLong(), anyInt()))
                .thenReturn(
                        List.of(
                                fact(1, "run/start", "running", id),
                                fact(5, "run/end", "completed", id)));
        logsBySession.put(session, sessionLog);

        var row = new SessionTurnCommandEntity();
        row.id = id;
        row.sessionId = session;
        row.userId = "user";
        row.status = "running";
        row.workerId = "other-worker";
        row.nativeStartSeq = 1;
        row.leaseUntil = 0;
        row.updatedAt = pendingSince;
        when(repository.findById(id)).thenReturn(Optional.of(row));
        when(repository.lockById(id)).thenReturn(Optional.of(row));
        candidates.add(row);
        return row;
    }

    @Test
    void pendingFlushesUseOneSecondBoundAndRotateByActualAttempt() {
        long recent = System.currentTimeMillis() - 60_000;
        var a = pending("a", "session-a", recent);
        var b = pending("b", "session-b", recent);
        when(nativeLogs.exportCursor(anyString())).thenReturn(3L);
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-a"), anyLong(), any());
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-b"), anyLong(), any());

        inbox.dispatch();
        inbox.dispatch();

        // One bounded flush per tick, but not the fixed createdAt first every time: A then B.
        var flushed = ArgumentCaptor.forClass(String.class);
        verify(nativeLogs, times(2)).flushThrough(flushed.capture(), anyLong(), any());
        assertThat(flushed.getAllValues()).containsExactly("session-a", "session-b");
        var durations = ArgumentCaptor.forClass(Duration.class);
        verify(nativeLogs, times(2)).flushThrough(anyString(), anyLong(), durations.capture());
        assertThat(durations.getAllValues())
                .allSatisfy(d -> assertThat(d).isEqualTo(Duration.ofSeconds(1)));
        // A single conflict cannot fail a turn or rewrite a public terminal.
        assertThat(a.status).isEqualTo("running");
        assertThat(b.status).isEqualTo("running");
        verify(events, never()).appendCommand(anyString(), eq("turn.failed"), anyMap(), any());
    }

    @Test
    void bodyPublishedAfterSnapshotNeverWritesFailed() {
        // Regression: the initial read saw cursor=3 (body hidden), the flush threw, repair then
        // advanced the cursor to 5. The re-check under the export flight must see 5 and complete;
        // writing failed here would produce "body first, failed later", violating the contract.
        long old =
                System.currentTimeMillis()
                        - SessionTurnInbox.FINAL_EXPORT_PENDING_TIMEOUT_MS
                        - 1000;
        var a = pending("a", "session-a", old);
        when(nativeLogs.exportCursor("session-a")).thenReturn(3L, 5L);
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-a"), anyLong(), any());

        inbox.dispatch();

        assertThat(a.status).isEqualTo("completed");
        assertThat(a.errorCode).isNull();
        verify(events).appendCommand(eq("session-a"), eq("turn.completed"), anyMap(), any());
        verify(events, never()).appendCommand(anyString(), eq("turn.failed"), anyMap(), any());
    }

    @Test
    void neverAttemptedTurnIsNotFailedAfterFiveMinutes() {
        long old =
                System.currentTimeMillis()
                        - SessionTurnInbox.FINAL_EXPORT_PENDING_TIMEOUT_MS
                        - 1000;
        var a = pending("a", "session-a", old);
        var b = pending("b", "session-b", old);
        // Both rows are already pending (first tick cleared workerId and stamped updatedAt).
        a.workerId = null;
        b.workerId = null;
        when(nativeLogs.exportCursor(anyString())).thenReturn(3L);
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-a"), anyLong(), any());

        inbox.dispatch();

        // A got the only flush and may fail; B never got a flush, so it must stay running even
        // though its pending clock is already past five minutes.
        assertThat(a.status).isEqualTo("failed");
        assertThat(a.errorCode).isEqualTo(SessionNativeLogService.FINAL_EXPORT_FAILED);
        assertThat(b.status).isEqualTo("running");
        verify(nativeLogs, never()).flushThrough(eq("session-b"), anyLong(), any());
    }

    @Test
    void pendingStateIsPreservedAcrossTicks() {
        long recent = System.currentTimeMillis() - 60_000;
        var a = pending("a", "session-a", recent);
        when(nativeLogs.exportCursor(anyString())).thenReturn(3L);
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-a"), anyLong(), any());

        inbox.dispatch();
        long firstPendingSince = a.updatedAt;
        // Pending release must not renew the 60s worker lease: it stays at the current tick.
        assertThat(a.leaseUntil).isLessThanOrEqualTo(System.currentTimeMillis() + 1000);
        inbox.dispatch();
        assertThat(a.updatedAt).isEqualTo(firstPendingSince);
        assertThat(a.leaseUntil).isLessThanOrEqualTo(System.currentTimeMillis() + 1000);
        verify(events, never()).appendCommand(anyString(), eq("turn.failed"), anyMap(), any());
    }

    @Test
    void deletedSessionGoesStraightToCancelled() {
        var a = pending("a", "session-a", System.currentTimeMillis() - 60_000);
        when(nativeLogs.exportCursor("session-a"))
                .thenThrow(new SessionNativeLogService.SessionDeletedException("deleted"));

        inbox.dispatch();

        assertThat(a.status).isEqualTo("cancelled");
        assertThat(a.errorCode).isEqualTo("session_deleted");
        verify(events)
                .appendCommand(
                        eq("session-a"),
                        eq("turn.cancelled"),
                        argThat(m -> "session_deleted".equals(m.get("error_code"))),
                        any());
    }

    @Test
    void failedTurnWithLateBodyStaysFailed() {
        // A late body published by repair after final_export_failed stays visible but the turn is
        // never flipped back to completed: dispatch only considers running/cancel_requested rows.
        var a = pending("a", "session-a", System.currentTimeMillis() - 60_000);
        a.status = "failed";
        a.errorCode = SessionNativeLogService.FINAL_EXPORT_FAILED;
        when(nativeLogs.exportCursor("session-a")).thenReturn(5L);

        inbox.dispatch();

        assertThat(a.status).isEqualTo("failed");
        assertThat(a.errorCode).isEqualTo(SessionNativeLogService.FINAL_EXPORT_FAILED);
        verify(nativeLogs, never()).flushThrough(anyString(), anyLong(), any());
    }

    @Test
    void cancelShiftsPendingClockOnceButFlushesDoNot() {
        long recent = System.currentTimeMillis() - 60_000;
        var a = pending("a", "session-a", recent);
        a.workerId = null;
        when(nativeLogs.exportCursor(anyString())).thenReturn(3L);
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-a"), anyLong(), any());

        inbox.dispatch();
        long beforeCancel = a.updatedAt;
        inbox.cancel("user", "session-a", "a");
        long afterCancel = a.updatedAt;
        assertThat(afterCancel).isGreaterThanOrEqualTo(beforeCancel);
        assertThat(a.status).isEqualTo("cancel_requested");

        inbox.dispatch();
        inbox.dispatch();
        // cancel() shifts updatedAt once; recovery flushes must not keep refreshing it.
        assertThat(a.updatedAt).isEqualTo(afterCancel);
    }

    @Test
    void missingExportSourceGoesStraightToFailed() {
        var a = pending("a", "session-a", System.currentTimeMillis() - 60_000);
        when(nativeLogs.exportCursor("session-a"))
                .thenThrow(new SessionNativeLogService.ExportSourceMissingException("missing"));

        inbox.dispatch();

        assertThat(a.status).isEqualTo("failed");
        assertThat(a.errorCode).isEqualTo("export_source_missing");
        verify(events)
                .appendCommand(
                        eq("session-a"),
                        eq("turn.failed"),
                        argThat(m -> "export_source_missing".equals(m.get("error_code"))),
                        any());
    }

    @Test
    void finishFlushIsRegisteredSoNextTickDoesNotFavourTheSameRow() throws Exception {
        long recent = System.currentTimeMillis() - 60_000;
        var a = pending("a", "session-a", recent);
        var b = pending("b", "session-b", recent);
        a.workerId = worker;
        when(nativeLogs.exportCursor(anyString())).thenReturn(3L);
        doThrow(new SessionLogException("conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session-a"), anyLong(), any());

        // finish() performs a real flush that stays pending; it must count as this process's
        // attempt so the next tick gives the single flush slot to the never-attempted B.
        invokeFinish("a", "completed", null);
        inbox.dispatch();

        verify(nativeLogs, times(1)).flushThrough(eq("session-a"), anyLong(), any());
        verify(nativeLogs).flushThrough(eq("session-b"), anyLong(), any());
        assertThat(a.status).isEqualTo("running");
        assertThat(b.status).isEqualTo("running");
    }

    private void invokeFinish(String id, String outcome, Throwable error) throws Exception {
        Method method =
                SessionTurnInbox.class.getDeclaredMethod(
                        "finish", String.class, String.class, Throwable.class);
        method.setAccessible(true);
        try {
            method.invoke(inbox, id, outcome, error);
        } catch (InvocationTargetException e) {
            Throwable cause = e.getCause();
            if (cause instanceof Exception exception) throw exception;
            if (cause instanceof Error failure) throw failure;
            throw e;
        }
    }
}
