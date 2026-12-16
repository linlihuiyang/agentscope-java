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

import java.util.function.Consumer;

/** Durable outbox cursor. A lost ACK re-delivers the same immutable event, never re-executes it. */
public final class SessionLogExporter {
    private final SessionLog log;
    private final SessionExportSink sink;

    /** Maximum native events whose cursor acknowledgement is coalesced in batch mode. */
    private static final int BATCH_SIZE = 200;

    public SessionLogExporter(SessionLog log, SessionExportSink sink) {
        this.log = log;
        this.sink = sink;
    }

    public void drain() {
        drain(Runnable::run);
    }

    /**
     * Exports a stable prefix, handing each cursor acknowledgement to the caller. A transactional
     * sink must run these acknowledgements in order after commit, and discard them on rollback.
     * Until acknowledged, the same immutable events remain available for replay.
     */
    public synchronized void drain(Consumer<Runnable> acknowledge) {
        long cursor = log.exportCursor(sink.name());
        for (var event : log.scan(cursor, log.head().seq())) {
            sink.accept(event);
            long expected = cursor;
            long next = event.seq();
            acknowledge.accept(() -> log.advanceExportCursor(sink.name(), expected, next));
            cursor = next;
        }
    }

    /**
     * Batch-mode export: at most 200 native events share one cursor acknowledgement. The
     * acknowledgement is handed to the caller only after every event in the batch has been accepted,
     * so a batch that fails part-way never advances the cursor and the whole batch is replayed (native
     * event ids make replay idempotent). A trailing batch shorter than 200 is acknowledged as well.
     * Transactional sinks must still run these acknowledgements after commit and discard them on
     * rollback.
     */
    public synchronized void drainBatch(Consumer<Runnable> acknowledge) {
        drainBatch(acknowledge, Integer.MAX_VALUE);
    }

    /**
     * Bounded variant: accepts at most {@code maxEvents} native events and returns how many were
     * accepted. Calling again resumes from the last acknowledged cursor. The budget applies to one
     * log; callers that export several logs must divide it among them.
     */
    public synchronized int drainBatch(Consumer<Runnable> acknowledge, int maxEvents) {
        if (maxEvents <= 0) return 0;
        long cursor = log.exportCursor(sink.name());
        long through = log.head().seq();
        long batchStart = cursor;
        long lastSeq = cursor;
        int inBatch = 0;
        int accepted = 0;
        for (var event : log.scan(cursor, through)) {
            if (accepted == maxEvents) break;
            sink.accept(event);
            lastSeq = event.seq();
            accepted++;
            if (++inBatch == BATCH_SIZE) {
                acknowledgeBatch(acknowledge, batchStart, lastSeq);
                batchStart = lastSeq;
                inBatch = 0;
            }
        }
        // A trailing batch shorter than BATCH_SIZE must be confirmed too.
        if (inBatch > 0) {
            acknowledgeBatch(acknowledge, batchStart, lastSeq);
        }
        return accepted;
    }

    private void acknowledgeBatch(Consumer<Runnable> acknowledge, long expected, long next) {
        acknowledge.accept(() -> log.advanceExportCursor(sink.name(), expected, next));
    }
}
