-- Copyright 2024-2026 the original author or authors.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--     http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

-- Online migration for an existing PostgreSQL deployment (e.g. 240).
-- Run once by an operator against the data-plane database; the application does
-- not execute this file. CREATE INDEX CONCURRENTLY must NOT run in a transaction
-- block, so this script deliberately contains no BEGIN/COMMIT.
--
-- New environments get the same index from
-- service-dataplane/src/main/resources/db/manual/agent-event-mirror-outbox-postgresql.sql
-- (ordinary CREATE INDEX inside the manual migration transaction).
--
-- Predicate must match the query's constant `delivered_at = 0` condition so that
-- even a generic JDBC prepared plan can prove the partial index applies.
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_event_outbox_pending
    ON dp.builder_session_event_outbox (session_id, event_seq)
    WHERE delivered_at = 0;

-- Verify after the build finishes:
-- SELECT i.indisvalid, pg_get_indexdef(i.indexrelid)
-- FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
-- WHERE c.relname = 'ix_event_outbox_pending';
-- Expect indisvalid = true and a definition containing `WHERE (delivered_at = 0)`.
-- If CONCURRENTLY left an invalid index, `IF NOT EXISTS` will not repair it:
-- DROP INDEX CONCURRENTLY IF EXISTS dp.ix_event_outbox_pending; then rerun this file.
-- Read-only plan check (no EXPLAIN ANALYZE on production):
-- EXPLAIN SELECT * FROM dp.builder_session_event_outbox
-- WHERE delivered_at = 0 AND next_attempt_at <= 0 AND lease_until <= 0
--   AND event_seq = (SELECT MIN(older.event_seq) FROM dp.builder_session_event_outbox older
--                    WHERE older.session_id = builder_session_event_outbox.session_id
--                      AND older.delivered_at = 0)
-- ORDER BY created_at, event_seq LIMIT 32;
