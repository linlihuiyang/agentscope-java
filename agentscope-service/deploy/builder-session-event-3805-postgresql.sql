-- =============================================================================
-- PR #3805 — managed Session event sequence counter + immutable event identity
--
-- Source of truth: docs/v2/en/service/operations.md (Upgrade section).
-- Target schema:   dp  (Dataplane default_schema / currentSchema=dp).
--                  The 240 deployment uses POSTGRES_DB=builder,
--                  POSTGRES_USER=builder.
--
-- When to run:
--   * ddl-auto=update (240 default): Hibernate creates both tables on
--     startup. This script is idempotent and can be run before startup to
--     pre-create them, or afterwards to verify the schema.
--   * ddl-auto=validate|none: run this BEFORE starting the updated writers.
--
-- Deployment prerequisites (operations.md):
--   1. Stop ALL old event writers before the upgrade.
--   2. Do NOT mix replicas using MAX(seq)+1 with replicas using the counter.
--   3. Include both tables in backups.
--   4. Existing transcripts initialize their counter / identity refs on first
--      use; large transcripts may take longer on that first write.
--   5. Rolling back images does not establish that an older version can read
--      a newer schema -- rehearse against a test copy first.
--
-- Run with, for example:
--   docker exec -i agentscope-service-db-1 psql -U builder -d builder \
--     -f - < agentscope-service/deploy/builder-session-event-3805-postgresql.sql
-- =============================================================================

BEGIN;

SET search_path TO dp;

CREATE TABLE IF NOT EXISTS builder_session_event_sequence (
    session_id VARCHAR(64) NOT NULL PRIMARY KEY,
    next_seq BIGINT
);

CREATE TABLE IF NOT EXISTS builder_session_event_identity (
    event_id VARCHAR(64) NOT NULL PRIMARY KEY,
    session_id VARCHAR(64),
    event_row_id BIGINT
);

CREATE INDEX IF NOT EXISTS ix_session_event_identity_session
    ON builder_session_event_identity (session_id);

COMMIT;

-- Verify (optional):
--   SELECT tablename FROM pg_tables WHERE schemaname = 'dp'
--     AND tablename IN ('builder_session_event_sequence',
--                       'builder_session_event_identity');
