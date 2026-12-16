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
import static org.mockito.ArgumentMatchers.anyLong;
import static org.mockito.ArgumentMatchers.anyMap;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.argThat;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.ArgumentMatchers.isNull;
import static org.mockito.Mockito.doAnswer;
import static org.mockito.Mockito.doThrow;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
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
import java.lang.reflect.Method;
import java.util.List;
import java.util.Optional;
import java.util.UUID;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * P0 strict-closeout regression: Inbox.finish() only publishes a success terminal state after the
 * final body is public (PUBLIC cursor >= run/end seq). A failure stays pending without a public
 * terminal, and {@code final_export_failed} is carried in both DB errorCode and the public event.
 */
class SessionTurnFinishExportFailureTest {
    private SessionTurnCommandRepository repository;
    private SessionNativeLogService nativeLogs;
    private SessionEventLog events;
    private SessionTurnInbox inbox;
    private SessionTurnCommandEntity row;
    private SessionLog log;
    private DataSessionService sessions;
    private String worker;

    @BeforeEach
    void prepare() throws Exception {
        repository = mock(SessionTurnCommandRepository.class);
        events = mock(SessionEventLog.class);
        nativeLogs = mock(SessionNativeLogService.class);
        sessions = mock(DataSessionService.class);
        log = mock(SessionLog.class);
        var tx = mock(TransactionTemplate.class);
        doAnswer(
                        call -> {
                            ((java.util.function.Consumer<Object>) call.getArgument(0))
                                    .accept(null);
                            return null;
                        })
                .when(tx)
                .executeWithoutResult(any());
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

        when(sessions.get("user", "session")).thenReturn(mock(ManagedSessionDto.class));
        when(nativeLogs.open(any())).thenReturn(log);

        row = new SessionTurnCommandEntity();
        row.id = "turn";
        row.sessionId = "session";
        row.userId = "user";
        row.status = "running";
        row.workerId = worker;
        row.nativeStartSeq = 1;
        when(repository.findById("turn")).thenReturn(Optional.of(row));
        when(repository.lockById("turn")).thenReturn(Optional.of(row));
    }

    private void facts(long headSeq, SessionEvent... facts) {
        when(log.head()).thenReturn(new SessionLog.Head(headSeq, 0, "", 0, ""));
        when(log.readAfter(anyLong(), anyInt())).thenReturn(List.of(facts));
    }

    private static SessionEvent fact(long seq, String type, String status) {
        return new SessionEvent(
                1,
                "e-" + seq,
                seq,
                seq,
                type,
                "run",
                "turn",
                true,
                "{\"status\":\"" + status + "\"}");
    }

    @Test
    void bodyAlreadyVisibleWritesCompletedWithoutReflush() throws Exception {
        facts(5, fact(1, "run/start", "running"), fact(5, "run/end", "completed"));
        when(nativeLogs.exportCursor("session")).thenReturn(5L);

        invokeFinish("completed", null);

        assertThat(row.status).isEqualTo("completed");
        assertThat(row.leaseUntil).isZero();
        assertThat(row.errorCode).isNull();
        verify(nativeLogs, never()).flushThrough(anyString(), anyLong(), any());
        verify(events).appendCommand(eq("session"), eq("turn.completed"), anyMap(), isNull());
    }

    @Test
    void conflictThenFlushSuccessWritesCompleted() throws Exception {
        facts(5, fact(1, "run/start", "running"), fact(5, "run/end", "completed"));
        when(nativeLogs.exportCursor("session")).thenReturn(3L, 5L);

        invokeFinish("completed", null);

        assertThat(row.status).isEqualTo("completed");
        verify(nativeLogs).flushThrough(eq("session"), eq(5L), any());
    }

    @Test
    void exportFailureKeepsTurnRunningAsPendingWithoutPublicTerminal() throws Exception {
        facts(5, fact(1, "run/start", "running"), fact(5, "run/end", "completed"));
        when(nativeLogs.exportCursor("session")).thenReturn(3L);
        doThrow(new SessionLogException("Export cursor conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session"), eq(5L), any());

        invokeFinish("completed", null);

        // No public success and no worker_lost; the turn stays running as pending and is due again.
        assertThat(row.status).isEqualTo("running");
        assertThat(row.workerId).isNull();
        assertThat(row.leaseUntil).isGreaterThan(0);
        verify(events, never()).appendCommand(eq("session"), eq("turn.completed"), anyMap(), any());
        verify(events, never())
                .appendCommand(
                        anyString(),
                        anyString(),
                        argThat(m -> "worker_lost".equals(m.get("reason"))),
                        any());
    }

    @Test
    void finalExportFailureWritesUnifiedErrorCodeAndPublicPayload() throws Exception {
        facts(5, fact(1, "run/start", "running"), fact(5, "run/end", "failed"));
        when(nativeLogs.exportCursor("session")).thenReturn(5L);

        invokeFinish(
                "failed",
                new SessionNativeLogService.FinalExportFailedException("export timed out"));

        assertThat(row.status).isEqualTo("failed");
        assertThat(row.errorCode).isEqualTo("final_export_failed");
        verify(events)
                .appendCommand(
                        eq("session"),
                        eq("turn.failed"),
                        argThat(
                                m ->
                                        "final_export_failed".equals(m.get("error_code"))
                                                && "final_export_failed".equals(m.get("reason"))),
                        isNull());
    }

    @Test
    void latestRunEndWinsAcrossMultiplePhysicalRuns() throws Exception {
        // A second physical run (continuation) supersedes the first: recoverOutcome must use the
        // newest run/end.seq=7, not the stale completed run/end.seq=3.
        facts(
                7,
                fact(1, "run/start", "running"),
                fact(3, "run/end", "completed"),
                fact(4, "run/start", "running"),
                fact(7, "run/end", "completed"));
        when(nativeLogs.exportCursor("session")).thenReturn(5L);

        invokeFinish("completed", null);

        verify(nativeLogs).flushThrough(eq("session"), eq(7L), any());
        assertThat(row.status).isEqualTo("completed");
    }

    @Test
    void successWithoutRunEndFailsInsteadOfPublishingSuccess() throws Exception {
        facts(2, fact(1, "run/start", "running"), fact(2, "turn/output", "completed"));
        when(nativeLogs.exportCursor("session")).thenReturn(2L);

        invokeFinish("completed", null);

        assertThat(row.status).isEqualTo("failed");
        verify(events, never()).appendCommand(eq("session"), eq("turn.completed"), anyMap(), any());
    }

    private void invokeFinish(String outcome, Throwable error) throws Exception {
        Method finish =
                SessionTurnInbox.class.getDeclaredMethod(
                        "finish", String.class, String.class, Throwable.class);
        finish.setAccessible(true);
        finish.invoke(inbox, "turn", outcome, error);
    }
}
