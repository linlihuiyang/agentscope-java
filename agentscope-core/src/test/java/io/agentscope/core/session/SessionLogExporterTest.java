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
package io.agentscope.core.session;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

class SessionLogExporterTest {
    private SessionLog log;
    private final List<Long> received = new ArrayList<>();
    private SessionExportSink sink;

    @BeforeEach
    void prepare() {
        log = new InMemorySessionLogStore().open(new SessionKey("user", "agent", "session"), null);
        var writer = log.acquire("writer", Duration.ofMinutes(1));
        log.commit(
                writer,
                "batch",
                0,
                List.of(
                        new SessionEvent(1, "one", 1, 1, "run/start", null, "turn", true, "{}"),
                        new SessionEvent(1, "two", 2, 2, "run/end", null, "turn", true, "{}")));
        log.release(writer);
        sink =
                new SessionExportSink() {
                    public String name() {
                        return "test";
                    }

                    public void accept(SessionEvent event) {
                        received.add(event.seq());
                    }
                };
    }

    private SessionExportSink noopSink() {
        return new SessionExportSink() {
            public String name() {
                return sink.name();
            }

            public void accept(SessionEvent event) {}
        };
    }

    @Test
    void defaultDrainAcknowledgesEachEventAndDoesNotReplay() {
        var exporter = new SessionLogExporter(log, sink);
        exporter.drain();
        exporter.drain();
        assertEquals(List.of(1L, 2L), received);
        assertEquals(2, log.exportCursor(sink.name()));
    }

    @Test
    void deferredAcknowledgementsAdvanceInOrderAndTolerateAnotherExporter() {
        var acknowledgements = new ArrayList<Runnable>();
        new SessionLogExporter(log, sink).drain(acknowledgements::add);
        assertEquals(0, log.exportCursor(sink.name()));
        acknowledgements.get(0).run();
        assertEquals(1, log.exportCursor(sink.name()));
        new SessionLogExporter(log, sink).drain();
        acknowledgements.get(1).run();
        assertEquals(2, log.exportCursor(sink.name()));
        assertEquals(List.of(1L, 2L, 2L), received);
    }

    @Test
    void discardingAcknowledgementsLeavesEventsAvailableForReplay() {
        new SessionLogExporter(log, sink).drain(ignored -> {});
        assertEquals(0, log.exportCursor(sink.name()));
        new SessionLogExporter(log, sink).drain();
        assertEquals(List.of(1L, 2L, 1L, 2L), received);
    }

    @Test
    void failedSinkDoesNotAcknowledgeTheFailedEvent() {
        var acknowledgements = new ArrayList<Runnable>();
        var failing =
                new SessionExportSink() {
                    public String name() {
                        return sink.name();
                    }

                    public void accept(SessionEvent event) {
                        if (event.seq() == 2) throw new IllegalStateException("delivery failed");
                    }
                };
        assertThrows(
                IllegalStateException.class,
                () -> new SessionLogExporter(log, failing).drain(acknowledgements::add));
        assertEquals(1, acknowledgements.size());
        assertEquals(0, log.exportCursor(sink.name()));
    }

    @Test
    void batchDrainCoalescesAcknowledgementsIntoOneCursorAdvance() {
        var acknowledgements = new ArrayList<Runnable>();
        new SessionLogExporter(log, sink).drainBatch(acknowledgements::add);
        assertEquals(List.of(1L, 2L), received);
        assertEquals(1, acknowledgements.size());
        assertEquals(0, log.exportCursor(sink.name()));
        acknowledgements.get(0).run();
        assertEquals(2, log.exportCursor(sink.name()));
        new SessionLogExporter(log, sink).drainBatch(acknowledgements::add);
        assertEquals(1, acknowledgements.size(), "a caught-up drain must not acknowledge again");
    }

    @Test
    void batchDrainConfirmsTheFinalPartialBatch() {
        var writer = log.acquire("more-writer", Duration.ofMinutes(1));
        var more = new ArrayList<SessionEvent>();
        for (long seq = 3; seq <= 250; seq++) {
            more.add(
                    new SessionEvent(
                            1, "e" + seq, seq, seq, "run/start", null, "turn", true, "{}"));
        }
        log.commit(writer, "more", 2, more);
        log.release(writer);

        var acknowledgements = new ArrayList<Runnable>();
        new SessionLogExporter(log, sink).drainBatch(acknowledgements::add);
        assertEquals(2, acknowledgements.size(), "200-full batch + 50-event tail");
        assertEquals(0, log.exportCursor(sink.name()));
        acknowledgements.get(0).run();
        assertEquals(200, log.exportCursor(sink.name()));
        acknowledgements.get(1).run();
        assertEquals(250, log.exportCursor(sink.name()));
        assertEquals(250, received.size());
    }

    @Test
    void batchDrainFailureDoesNotAcknowledgeOrSkipTheFailedBatch() {
        var acknowledgements = new ArrayList<Runnable>();
        var failing =
                new SessionExportSink() {
                    public String name() {
                        return sink.name();
                    }

                    public void accept(SessionEvent event) {
                        if (event.seq() == 2) throw new IllegalStateException("delivery failed");
                    }
                };
        assertThrows(
                IllegalStateException.class,
                () -> new SessionLogExporter(log, failing).drainBatch(acknowledgements::add));
        assertEquals(0, acknowledgements.size(), "a failed batch must not be acknowledged");
        assertEquals(0, log.exportCursor(sink.name()));
        // Replay the whole batch; native event ids make re-delivery idempotent.
        new SessionLogExporter(log, sink).drainBatch(acknowledgements::add);
        assertEquals(List.of(1L, 2L), received);
        assertEquals(1, acknowledgements.size());
        acknowledgements.get(0).run();
        assertEquals(2, log.exportCursor(sink.name()));
    }

    @Test
    void concurrentBatchExportersCanReplayTheSameBatchWithoutCursorConflict() throws Exception {
        var first = new ArrayList<Runnable>();
        var second = new ArrayList<Runnable>();
        var start = new CountDownLatch(1);
        ExecutorService pool = Executors.newFixedThreadPool(2);
        try {
            var a =
                    pool.submit(
                            () -> {
                                start.await();
                                new SessionLogExporter(log, noopSink()).drainBatch(first::add);
                                return null;
                            });
            var b =
                    pool.submit(
                            () -> {
                                start.await();
                                new SessionLogExporter(log, noopSink()).drainBatch(second::add);
                                return null;
                            });
            start.countDown();
            a.get();
            b.get();
        } finally {
            pool.shutdownNow();
        }
        assertEquals(1, first.size());
        assertEquals(1, second.size());
        first.get(0).run();
        // Both exporters replayed the same prefix; the second ACK must be a safe no-op.
        second.get(0).run();
        assertEquals(2, log.exportCursor(sink.name()));
    }

    @Test
    void batchAcksFromExportersWithDifferentHeadsAreIdempotent() {
        var first = new ArrayList<Runnable>();
        var second = new ArrayList<Runnable>();
        new SessionLogExporter(log, noopSink()).drainBatch(first::add);
        var writer = log.acquire("later-writer", Duration.ofMinutes(1));
        log.commit(
                writer,
                "later",
                2,
                List.of(
                        new SessionEvent(1, "three", 3, 3, "run/start", null, "turn", true, "{}"),
                        new SessionEvent(1, "four", 4, 4, "run/start", null, "turn", true, "{}")));
        log.release(writer);
        new SessionLogExporter(log, noopSink()).drainBatch(second::add);
        assertEquals(1, first.size());
        assertEquals(1, second.size());
        second.get(0).run();
        // An older ACK (expected=0, next=2) must not throw after the cursor reached 4.
        first.get(0).run();
        assertEquals(4, log.exportCursor(sink.name()));
    }

    @Test
    void highSeqCannotCommitBeforeLowerSeqSoTheCursorNeverSkipsIt() {
        var fresh =
                new InMemorySessionLogStore()
                        .open(new SessionKey("user", "agent", "high-first"), null);
        var writer = fresh.acquire("writer", Duration.ofMinutes(1));
        // 高序号先提交: a commit carrying only seq=3 at expected=0 must be rejected.
        assertThrows(
                SessionLogException.class,
                () ->
                        fresh.commit(
                                writer,
                                "high-first",
                                0,
                                List.of(
                                        new SessionEvent(
                                                1,
                                                "three",
                                                3,
                                                3,
                                                "run/start",
                                                null,
                                                "turn",
                                                true,
                                                "{}"))));
        assertEquals(0, fresh.head().seq());
        // 低序号后提交: only the contiguous prefix can become visible to the exporter.
        fresh.commit(
                writer,
                "low-after",
                0,
                List.of(
                        new SessionEvent(1, "one", 1, 1, "run/start", null, "turn", true, "{}"),
                        new SessionEvent(1, "two", 2, 2, "run/start", null, "turn", true, "{}"),
                        new SessionEvent(1, "three", 3, 3, "run/start", null, "turn", true, "{}")));
        fresh.release(writer);
        var acknowledgements = new ArrayList<Runnable>();
        new SessionLogExporter(fresh, sink).drainBatch(acknowledgements::add);
        assertEquals(1, acknowledgements.size());
        acknowledgements.get(0).run();
        assertEquals(3, fresh.exportCursor(sink.name()));
    }

    @Test
    void boundedDrainStopsAtTheBudgetAndResumesFromTheCursor() {
        var writer = log.acquire("budget-writer", Duration.ofMinutes(1));
        var more = new ArrayList<SessionEvent>();
        for (long seq = 3; seq <= 250; seq++) {
            more.add(
                    new SessionEvent(
                            1, "e" + seq, seq, seq, "run/start", null, "turn", true, "{}"));
        }
        log.commit(writer, "more", 2, more);
        log.release(writer);
        var first = new ArrayList<Runnable>();
        assertEquals(200, new SessionLogExporter(log, sink).drainBatch(first::add, 200));
        assertEquals(200, received.size());
        assertEquals(1, first.size());
        first.get(0).run();
        assertEquals(200, log.exportCursor(sink.name()));
        var second = new ArrayList<Runnable>();
        assertEquals(50, new SessionLogExporter(log, sink).drainBatch(second::add, 200));
        assertEquals(250, received.size());
        assertEquals(1, second.size());
        second.get(0).run();
        assertEquals(250, log.exportCursor(sink.name()));
    }

    @Test
    void boundedDrainAcknowledgesTheShortTailWhenBudgetCutsIn() {
        var acknowledgements = new ArrayList<Runnable>();
        assertEquals(1, new SessionLogExporter(log, sink).drainBatch(acknowledgements::add, 1));
        assertEquals(List.of(1L), received);
        assertEquals(1, acknowledgements.size());
        acknowledgements.get(0).run();
        assertEquals(1, log.exportCursor(sink.name()));
    }
}
