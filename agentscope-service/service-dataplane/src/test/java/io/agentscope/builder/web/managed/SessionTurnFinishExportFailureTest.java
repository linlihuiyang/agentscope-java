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
import static org.mockito.ArgumentMatchers.anyMap;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.argThat;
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
import io.agentscope.core.session.SessionLogException;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.Optional;
import java.util.UUID;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * P0-2 回归：Turn 收尾的最终导出失败（如 Export cursor conflict）不能跳过 Turn 终态、不能让
 * 续租停止后落到 60s 租约超时被补写成 worker_lost。导出失败由 repair() 周期从实际游标重放。
 */
class SessionTurnFinishExportFailureTest {
    private SessionTurnCommandRepository repository;
    private SessionNativeLogService nativeLogs;
    private SessionEventLog events;
    private SessionTurnInbox inbox;
    private SessionTurnCommandEntity row;
    private String worker;

    @BeforeEach
    void prepare() throws Exception {
        repository = mock(SessionTurnCommandRepository.class);
        events = mock(SessionEventLog.class);
        nativeLogs = mock(SessionNativeLogService.class);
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
                        mock(DataSessionService.class),
                        mock(SessionTurnRunner.class),
                        events,
                        nativeLogs,
                        mock(SessionActionCommandRepository.class),
                        mock(ToolConfirmationCoordinator.class));

        // 反射注入本测试可控的 worker id，并认领一条 running 的 Turn
        Field workerField = SessionTurnInbox.class.getDeclaredField("worker");
        workerField.setAccessible(true);
        worker = UUID.randomUUID().toString();
        workerField.set(inbox, worker);

        row = new SessionTurnCommandEntity();
        row.id = "turn";
        row.sessionId = "session";
        row.userId = "user";
        row.status = "running";
        row.workerId = worker;
        row.nativeStartSeq = -1; // recoverOutcome 跳过，直接采用传入 outcome
        when(repository.findById("turn")).thenReturn(Optional.of(row));
        when(repository.lockById("turn")).thenReturn(Optional.of(row));
    }

    @Test
    void exportConflictDoesNotSkipTerminalStateOrWriteWorkerLost() throws Exception {
        doThrow(new SessionLogException("Export cursor conflict"))
                .when(nativeLogs)
                .refresh("session");

        invokeFinish("completed", null);

        // 终态必须已写入，且不是 worker_lost
        assertThat(row.status).isEqualTo("completed");
        assertThat(row.leaseUntil).isZero();
        assertThat(row.errorCode).isNull();
        verify(repository).save(row);
        verify(events)
                .appendCommand(
                        org.mockito.ArgumentMatchers.eq("session"),
                        org.mockito.ArgumentMatchers.eq("turn.completed"),
                        anyMap(),
                        isNull());
        // 不能出现 worker_lost 原因
        verify(events, never())
                .appendCommand(
                        anyString(),
                        anyString(),
                        argThat(m -> "worker_lost".equals(m.get("reason"))),
                        any());
    }

    private void invokeFinish(String outcome, Throwable error) throws Exception {
        Method finish =
                SessionTurnInbox.class.getDeclaredMethod(
                        "finish", String.class, String.class, Throwable.class);
        finish.setAccessible(true);
        finish.invoke(inbox, "turn", outcome, error);
    }
}
