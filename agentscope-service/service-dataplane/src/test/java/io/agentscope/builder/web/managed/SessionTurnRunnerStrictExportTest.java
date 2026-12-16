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
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.argThat;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.ArgumentMatchers.isNull;
import static org.mockito.Mockito.doThrow;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.times;
import static org.mockito.Mockito.verify;

import io.agentscope.builder.control.ControlPlaneClient;
import io.agentscope.builder.control.ControlPlaneClient.ManagedExecutionScope;
import io.agentscope.builder.web.catalog.HarnessAgentBuildService;
import io.agentscope.builder.web.coord.CoordinationStore;
import io.agentscope.builder.web.coord.TurnLeaseService;
import io.agentscope.builder.web.managed.service.DeletedSessionRegistry;
import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.toolbus.ToolConfirmationCoordinator;
import io.agentscope.core.session.SessionLogException;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.test.util.ReflectionTestUtils;

/**
 * P0 strict barrier on the Runner: the final body must be exported before any success status, and
 * a persistent export failure must map to an explicit IDLE + {@code final_export_failed} failure
 * (never a normal success terminal). Tests invoke the private barrier helpers directly with a mock
 * {@link SessionNativeLogService} and a short total deadline; no production fault-injection hook is
 * introduced.
 */
class SessionTurnRunnerStrictExportTest {
    private SessionTurnRunner runner;
    private SessionNativeLogService nativeLogs;
    private DataSessionService sessionService;
    private SessionEventLog eventLog;
    private HandsLeaseService handsLeaseService;
    private ManagedSessionDto session;

    @BeforeEach
    void prepare() throws Exception {
        nativeLogs = mock(SessionNativeLogService.class);
        sessionService = mock(DataSessionService.class);
        eventLog = mock(SessionEventLog.class);
        handsLeaseService = mock(HandsLeaseService.class);
        runner =
                new SessionTurnRunner(
                        mock(HarnessAgentBuildService.class),
                        sessionService,
                        eventLog,
                        mock(SessionEventPreviewBus.class),
                        mock(DataEnvironmentService.class),
                        handsLeaseService,
                        mock(TurnLeaseService.class),
                        mock(CoordinationStore.class),
                        mock(DeletedSessionRegistry.class),
                        mock(ControlPlaneClient.class),
                        mock(ToolConfirmationCoordinator.class),
                        mock(AgentRunRegistry.class));
        ReflectionTestUtils.setField(runner, "nativeLogs", nativeLogs);
        session =
                new ManagedSessionDto(
                        "session", "owner", null, null, null, null, null, null, null, List.of(),
                        List.of(), List.of(), null, null, 0, 0, null);
    }

    @Test
    void conflictsThenSuccessSucceedsWithinBudget() throws Exception {
        setDeadlineMs(2000);
        doThrow(new SessionLogException("Export cursor conflict"))
                .doThrow(new SessionLogException("Export cursor conflict"))
                .doNothing()
                .when(nativeLogs)
                .flushThrough(eq("session"), eq(100L), any());

        invokeStrictFinalExport(100L);

        verify(nativeLogs, times(3)).flushThrough(eq("session"), eq(100L), any(Duration.class));
    }

    @Test
    void persistentConflictThrowsFinalExportFailedWithinTotalDeadline() throws Exception {
        setDeadlineMs(300);
        doThrow(new SessionLogException("Export cursor conflict"))
                .when(nativeLogs)
                .flushThrough(eq("session"), eq(100L), any());

        long start = System.nanoTime();
        assertThatThrownBy(() -> invokeStrictFinalExport(100L))
                .isInstanceOf(SessionNativeLogService.FinalExportFailedException.class);
        long elapsedMs = (System.nanoTime() - start) / 1_000_000;
        // The 60s-style budget is not restarted per retry: a 300ms total deadline elapses in a
        // bounded time instead of stacking multiple internal timeouts.
        assertThat(elapsedMs).isLessThan(2000);
    }

    @Test
    void terminalFailureIsNotRetried() throws Exception {
        setDeadlineMs(60000);
        doThrow(new SessionNativeLogService.FinalExportFailedException("timed out"))
                .when(nativeLogs)
                .flushThrough(eq("session"), eq(100L), any());

        assertThatThrownBy(() -> invokeStrictFinalExport(100L))
                .isInstanceOf(SessionNativeLogService.FinalExportFailedException.class);
        verify(nativeLogs, times(1)).flushThrough(eq("session"), eq(100L), any(Duration.class));
    }

    @Test
    void finalExportFailureMapsToIdleAndExplicitErrorCode() throws Exception {
        invokeFailTurn(new SessionNativeLogService.FinalExportFailedException("export timed out"));

        verify(sessionService)
                .updateStatus(
                        eq("owner"),
                        eq("session"),
                        eq(DataSessionService.STATUS_IDLE),
                        argThat(
                                (Map<String, Object> reason) ->
                                        reason.get("error") instanceof Map<?, ?> error
                                                && "final_export_failed".equals(error.get("code"))
                                                && "next_turn".equals(error.get("retry_status"))),
                        any());
        verify(eventLog)
                .appendScoped(
                        eq("session"),
                        eq(SessionEventTypes.SESSION_ERROR),
                        argThat(
                                (Map<String, Object> payload) ->
                                        payload.get("error") instanceof Map<?, ?> error
                                                && "final_export_failed".equals(error.get("code"))),
                        isNull(),
                        any());
        verify(handsLeaseService).release("session", "lease");
    }

    @Test
    void deletedSessionUsesSessionDeletedCode() throws Exception {
        assertFailTurnCode(
                new SessionNativeLogService.SessionDeletedException("deleted"),
                SessionNativeLogService.SESSION_DELETED);
    }

    @Test
    void missingExportSourceUsesExportSourceMissingCode() throws Exception {
        assertFailTurnCode(
                new SessionNativeLogService.ExportSourceMissingException("missing"),
                SessionNativeLogService.EXPORT_SOURCE_MISSING);
    }

    /** Even the outer catch's generic "turn_failed" is overridden by the export terminal code. */
    private void assertFailTurnCode(Throwable error, String expectedCode) throws Exception {
        invokeFailTurn(error);
        verify(sessionService)
                .updateStatus(
                        eq("owner"),
                        eq("session"),
                        eq(DataSessionService.STATUS_TERMINATED),
                        argThat(
                                (Map<String, Object> reason) ->
                                        expectedCode.equals(errorCodeOf(reason))),
                        any());
        verify(eventLog)
                .appendScoped(
                        eq("session"),
                        eq(SessionEventTypes.SESSION_ERROR),
                        argThat(
                                (Map<String, Object> payload) ->
                                        expectedCode.equals(errorCodeOf(payload))),
                        isNull(),
                        any());
    }

    private static String errorCodeOf(Map<String, Object> wrapper) {
        Object error = wrapper.get("error");
        return error instanceof Map<?, ?> detail ? String.valueOf(detail.get("code")) : null;
    }

    private void setDeadlineMs(long ms) {
        ReflectionTestUtils.setField(runner, "finalExportTimeoutMs", ms);
    }

    private void invokeStrictFinalExport(long target) throws Exception {
        invoke(
                "strictFinalExport",
                new Class<?>[] {ManagedSessionDto.class, long.class},
                session,
                target);
    }

    private void invokeFailTurn(Throwable error) throws Exception {
        invoke(
                "failTurn",
                new Class<?>[] {
                    ManagedSessionDto.class,
                    Throwable.class,
                    String.class,
                    ManagedExecutionScope.class,
                    String.class
                },
                session,
                error,
                "ignored",
                null,
                "lease");
    }

    private void invoke(String name, Class<?>[] types, Object... args) throws Exception {
        Method method = SessionTurnRunner.class.getDeclaredMethod(name, types);
        method.setAccessible(true);
        try {
            method.invoke(runner, args);
        } catch (InvocationTargetException error) {
            Throwable cause = error.getCause();
            if (cause instanceof Exception exception) throw exception;
            if (cause instanceof Error failure) throw failure;
            throw error;
        }
    }
}
