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
import static org.mockito.ArgumentMatchers.anyMap;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.ArgumentMatchers.argThat;
import static org.mockito.ArgumentMatchers.eq;
import static org.mockito.Mockito.atLeast;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.never;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import io.agentscope.builder.control.ManagedEventOutbox;
import io.agentscope.builder.web.catalog.HarnessAgentBuildService;
import io.agentscope.builder.web.managed.service.DeletedSessionRegistry;
import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.managed.service.SessionEventScope;
import io.agentscope.builder.web.persistence.jpa.SessionExportSourceEntity;
import io.agentscope.builder.web.persistence.jpa.SessionExportSourceRepository;
import io.agentscope.core.session.InMemorySessionLogStore;
import io.agentscope.core.session.SessionEvent;
import io.agentscope.core.session.SessionKey;
import io.agentscope.core.session.SessionLog;
import java.time.Duration;
import java.util.List;
import java.util.Optional;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.mockito.ArgumentCaptor;
import org.springframework.data.domain.PageImpl;
import org.springframework.data.domain.Pageable;
import org.springframework.transaction.TransactionDefinition;
import org.springframework.transaction.support.AbstractPlatformTransactionManager;
import org.springframework.transaction.support.DefaultTransactionStatus;
import org.springframework.transaction.support.TransactionTemplate;

/**
 * P0-1 回归：同一 session 的并发导出必须串行化且 ACK 不交错，消除 {@code Export cursor conflict}。
 *
 * <p>覆盖：任务 A 在事务中导出并暂缓 afterCommit ACK；任务 B 并发触发更大批次的 refresh。验证
 * B 等待 A 的事务收尾（而非读到旧游标），无 409、游标单调、事件全部进入投影、ACK 不重复不跳过；
 * 另外覆盖事务回滚（不 ACK）与 ACK 失败后从实际游标重放。
 */
class SessionExportFlightTest {
    private final SessionEventLog events = mock(SessionEventLog.class);
    private final SessionExportSourceRepository sources = mock(SessionExportSourceRepository.class);
    private InMemorySessionLogStore store;
    private SessionLog log;
    private SessionNativeLogService service;
    private String sinkName;
    private static final String SESSION = "session";

    private final TransactionTemplate tx =
            new TransactionTemplate(
                    new AbstractPlatformTransactionManager() {
                        @Override
                        protected Object doGetTransaction() {
                            return new Object();
                        }

                        @Override
                        protected void doBegin(Object transaction, TransactionDefinition def) {}

                        @Override
                        protected void doCommit(DefaultTransactionStatus status) {}

                        @Override
                        protected void doRollback(DefaultTransactionStatus status) {}
                    });

    @BeforeEach
    void prepare() {
        store = new InMemorySessionLogStore();
        log = store.open(new SessionKey("user", "agent", SESSION), null);
        var source = new SessionExportSourceEntity();
        source.sessionId = SESSION;
        source.userId = "user";
        source.agentId = "agent";
        when(sources.findById(SESSION)).thenReturn(Optional.of(source));
        when(sources.findAll(any(Pageable.class))).thenReturn(new PageImpl<>(List.of(source)));
        service =
                new SessionNativeLogService(
                        store,
                        events,
                        sources,
                        new DeletedSessionRegistry(),
                        mock(ManagedEventOutbox.class));
        sinkName = service.sink(SESSION).name();
    }

    @Test
    void registeredSourceAgentIdMatchesOpenSessionLogAgentId() {
        var session = mock(ManagedSessionDto.class);
        when(session.id()).thenReturn(SESSION);
        when(session.ownerId()).thenReturn("user");
        when(session.agentId()).thenReturn("agent");
        when(session.agentVersion()).thenReturn(7);

        service.register(session);

        var saved = ArgumentCaptor.forClass(SessionExportSourceEntity.class);
        verify(sources).save(saved.capture());
        assertThat(saved.getValue().agentId)
                .isEqualTo(HarnessAgentBuildService.sessionLogAgentId(session));
    }

    @Test
    void concurrentRefreshWaitsForInFlightAckAndProgressesMonotonically() throws Exception {
        // 先提交 3 条原生 run/start 事件
        appendRunStarts(3);

        AtomicReference<Throwable> failure = new AtomicReference<>();
        CountDownLatch firstHoldsFlight = new CountDownLatch(1);
        CountDownLatch releaseFirst = new CountDownLatch(1);
        CountDownLatch secondDone = new CountDownLatch(1);

        // 用真实 sink 采集进入投影的事件 id
        Set<String> projected = ConcurrentHashMap.newKeySet();
        when(events.appendIdempotentScoped(
                        eq(SESSION),
                        anyString(),
                        anyMap(),
                        anyString(),
                        eq(SessionEventScope.NONE)))
                .thenAnswer(
                        call -> {
                            projected.add(call.getArgument(3));
                            return null;
                        });

        ExecutorService pool = Executors.newFixedThreadPool(2);
        try {
            // 任务 A：事务中 refresh，暂缓 afterCommit ACK，直到 releaseFirst 放行
            pool.submit(
                    () -> {
                        try {
                            tx.executeWithoutResult(
                                    status -> {
                                        service.refresh(SESSION);
                                        firstHoldsFlight.countDown();
                                        try {
                                            releaseFirst.await(5, TimeUnit.SECONDS);
                                        } catch (InterruptedException e) {
                                            Thread.currentThread().interrupt();
                                        }
                                    });
                        } catch (Throwable t) {
                            failure.compareAndSet(null, t);
                        }
                    });

            assertThat(firstHoldsFlight.await(5, TimeUnit.SECONDS)).isTrue();
            // 此刻 A 持有 flight 且 ACK 尚未提交，游标仍为 0
            assertThat(log.exportCursor(sinkName)).isZero();

            // 任务 B：并发 refresh。它必须等待 A 收尾后才拿到 flight，并重新读游标导出。
            pool.submit(
                    () -> {
                        try {
                            service.refresh(SESSION);
                        } catch (Throwable t) {
                            failure.compareAndSet(null, t);
                        } finally {
                            secondDone.countDown();
                        }
                    });

            Thread.sleep(150);
            // B 仍在等 flight，不会抢跑读到旧游标
            assertThat(log.exportCursor(sinkName)).isZero();
            releaseFirst.countDown();

            assertThat(secondDone.await(5, TimeUnit.SECONDS)).isTrue();
            assertThat(failure.get()).isNull();
            // A 提交 ACK 后 B 从实际游标重放；最终游标单调推进到全部事件，无冲突
            assertThat(log.exportCursor(sinkName)).isEqualTo(3L);
            assertThat(projected).containsExactlyInAnyOrder("e-1", "e-2", "e-3");
            // 每个原生事件只入投影一次（幂等 sink 由 appendIdempotentScoped 保证语义，
            // 这里断言无重复 ACK 导致的游标跳变）
            verify(events, atLeast(3))
                    .appendIdempotentScoped(
                            eq(SESSION),
                            anyString(),
                            anyMap(),
                            anyString(),
                            eq(SessionEventScope.NONE));
        } finally {
            releaseFirst.countDown();
            pool.shutdownNow();
        }
    }

    @Test
    void rolledBackAckIsNotAppliedAndRepairReplaysFromActualCursor() {
        appendRunStarts(1);
        tx.executeWithoutResult(
                status -> {
                    service.refresh(SESSION);
                    status.setRollbackOnly();
                });
        // 回滚：afterCommit 不执行，游标保持 0
        assertThat(log.exportCursor(sinkName)).isZero();
        service.repair();
        assertThat(log.exportCursor(sinkName)).isEqualTo(1L);
    }

    @Test
    void flushThroughLoopsPastSingleBatchToReachTarget() {
        // 250 条积压超过单批 200 上限；strict flush 必须循环到目标水位，不是只跑一批。
        appendRunStarts(250);
        service.flushThrough(SESSION, 250L, Duration.ofSeconds(10));
        assertThat(log.exportCursor(sinkName)).isEqualTo(250L);
    }

    @Test
    void flushThroughRejectsMissingSourceAndOuterTransaction() {
        assertThatThrownBy(() -> service.flushThrough("missing", 1L, Duration.ofSeconds(1)))
                .isInstanceOf(SessionNativeLogService.ExportSourceMissingException.class);

        appendRunStarts(1);
        org.springframework.transaction.support.TransactionSynchronizationManager
                .initSynchronization();
        org.springframework.transaction.support.TransactionSynchronizationManager
                .setActualTransactionActive(true);
        try {
            assertThatThrownBy(() -> service.flushThrough(SESSION, 1L, Duration.ofSeconds(1)))
                    .isInstanceOf(IllegalStateException.class);
        } finally {
            org.springframework.transaction.support.TransactionSynchronizationManager.clear();
        }
    }

    @Test
    void flushThroughSkipsIllegalFinalBodyWithoutPoisoningCursor() {
        // 防御性非法正文投影失败不得把 native fact 变成永久毒事件：记 ERROR/counter，跳过并
        // 允许游标前进，后续 Turn 仍能导出。
        var registry = new io.micrometer.core.instrument.simple.SimpleMeterRegistry();
        var metered =
                new SessionNativeLogService(
                        store,
                        events,
                        sources,
                        new DeletedSessionRegistry(),
                        mock(ManagedEventOutbox.class),
                        registry);

        var writer = log.acquire("writer", Duration.ofMinutes(1));
        log.commit(
                writer,
                "bad-final",
                0,
                List.of(
                        new SessionEvent(
                                1,
                                "bad",
                                1,
                                1,
                                "turn/output",
                                null,
                                "turn",
                                true,
                                "{\"status\":\"completed\"}")));
        log.release(writer);

        metered.flushThrough(SESSION, 1L, Duration.ofSeconds(1));
        assertThat(log.exportCursor(sinkName)).isEqualTo(1L);
        assertThat(registry.counter(SessionNativeLogService.FINAL_OUTPUT_DROPPED_METRIC).count())
                .isEqualTo(1.0);

        // A later valid final body still exports: the bad fact did not poison the cursor.
        var writer2 = log.acquire("writer2", Duration.ofMinutes(1));
        log.commit(
                writer2,
                "good-final",
                1,
                List.of(
                        new SessionEvent(
                                1,
                                "good",
                                2,
                                2,
                                "turn/output",
                                null,
                                "turn",
                                true,
                                "{\"status\":\"completed\",\"message\":{\"id\":\"m1\","
                                        + "\"role\":\"assistant\",\"content\":[{\"type\":\"text\","
                                        + "\"text\":\"ok\"}]}}")));
        log.release(writer2);
        metered.flushThrough(SESSION, 2L, Duration.ofSeconds(1));
        assertThat(log.exportCursor(sinkName)).isEqualTo(2L);
        assertThat(registry.counter(SessionNativeLogService.FINAL_OUTPUT_DROPPED_METRIC).count())
                .isEqualTo(1.0);
        // A normal Recorder success always projects to item.completed with final_output=true.
        verify(events)
                .appendIdempotentScoped(
                        eq(SESSION),
                        eq("item.completed"),
                        argThat(m -> Boolean.TRUE.equals(m.get("final_output"))),
                        eq("good"),
                        eq(SessionEventScope.NONE));
    }

    @Test
    void duplicateFinalBodyAlreadyPublicStillAdvancesCursor() {
        // message/assistant already published this assistant item: the turn/output projection is
        // deduplicated (no second append) but its cursor must still be ACKed past the fact.
        var prior = new java.util.LinkedHashMap<String, Object>();
        prior.put("turn_id", "turn");
        var item = new java.util.LinkedHashMap<String, Object>();
        item.put("role", "assistant");
        item.put("message_id", "m1");
        item.put("content", List.of(java.util.Map.of("type", "text", "text", "ok")));
        item.put("status", "completed");
        prior.put("item", item);
        when(events.list(SESSION, List.of("item.completed")))
                .thenReturn(
                        List.of(
                                new SessionEventDto(
                                        "prior", SESSION, 1, "item.completed", prior, null, 0)));

        var writer = log.acquire("writer", Duration.ofMinutes(1));
        log.commit(
                writer,
                "dup",
                0,
                List.of(
                        new SessionEvent(
                                1,
                                "dup",
                                1,
                                1,
                                "turn/output",
                                null,
                                "turn",
                                true,
                                "{\"status\":\"completed\",\"message\":{\"id\":\"m1\","
                                        + "\"role\":\"assistant\",\"content\":[{\"type\":\"text\","
                                        + "\"text\":\"ok\"}]}}")));
        log.release(writer);

        service.flushThrough(SESSION, 1L, Duration.ofSeconds(1));
        assertThat(log.exportCursor(sinkName)).isEqualTo(1L);
        verify(events, never())
                .appendIdempotentScoped(
                        eq(SESSION), eq("item.completed"), anyMap(), eq("dup"), any());
    }

    @Test
    @SuppressWarnings("unchecked")
    void flushThroughFlightWaitIsBoundedToAboutOneSecond() throws Exception {
        appendRunStarts(1);
        var field = SessionNativeLogService.class.getDeclaredField("inFlight");
        field.setAccessible(true);
        var inFlight =
                (java.util.concurrent.ConcurrentMap<
                                String, java.util.concurrent.CompletableFuture<Void>>)
                        field.get(service);
        var held = new java.util.concurrent.CompletableFuture<Void>();
        inFlight.put(SESSION, held);
        try {
            long start = System.nanoTime();
            assertThatThrownBy(() -> service.flushThrough(SESSION, 1L, Duration.ofSeconds(1)))
                    .isInstanceOf(SessionNativeLogService.FinalExportFailedException.class);
            long elapsedMs = (System.nanoTime() - start) / 1_000_000;
            // Wall-clock bound with generous margin: the shared deadline is one second, not five.
            assertThat(elapsedMs).isGreaterThanOrEqualTo(900).isLessThan(2500);
        } finally {
            held.complete(null);
            inFlight.remove(SESSION, held);
        }
    }

    @Test
    @SuppressWarnings("unchecked")
    void flushThroughWaitsForFlightWithinSharedDeadline() throws Exception {
        appendRunStarts(1);
        // Hold the shared export flight directly so the strict flush must wait on it.
        var field = SessionNativeLogService.class.getDeclaredField("inFlight");
        field.setAccessible(true);
        var inFlight =
                (java.util.concurrent.ConcurrentMap<
                                String, java.util.concurrent.CompletableFuture<Void>>)
                        field.get(service);
        var held = new java.util.concurrent.CompletableFuture<Void>();
        inFlight.put(SESSION, held);
        try {
            // 200ms 总预算内拿不到 flight，必须明确失败而不是伪成功。
            assertThatThrownBy(() -> service.flushThrough(SESSION, 1L, Duration.ofMillis(200)))
                    .isInstanceOf(SessionNativeLogService.FinalExportFailedException.class);
            assertThat(log.exportCursor(sinkName)).isZero();
        } finally {
            held.complete(null);
            inFlight.remove(SESSION, held);
        }
    }

    private void appendRunStarts(int n) {
        var writer = log.acquire("writer", Duration.ofMinutes(1));
        for (int i = 1; i <= n; i++) {
            log.commit(
                    writer,
                    "commit-" + i,
                    i - 1,
                    List.of(
                            new SessionEvent(
                                    1, "e-" + i, i, i, "run/start", null, "turn", true, "{}")));
        }
        log.release(writer);
    }
}
