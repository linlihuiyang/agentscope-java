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
--
-- =============================================================================
-- 240 MAINTENANCE-WINDOW ONLY. HUMAN-EXECUTED. NOT AN UPGRADE MIGRATION.
--
-- This script is never invoked by application startup, Go migrations, Hibernate,
-- or any normal upgrade/deploy path. An operator runs it manually with psql in a
-- declared maintenance window on the 240 test environment. It is IRREVERSIBLE
-- except by restoring the whole database from the maintenance-window backup
-- (never restore an old dump onto a database that already produced new sessions).
--
-- Prerequisites, all mandatory:
--   1. Record the pre-cleanup sizes (STEP 0), stop SDK ingress and every Java
--      (data/scheduler/gateway) and Go (control) writer; keep writes stopped
--      until the new-session smoke test finishes.
--   2. Take a full pg_dump backup plus workspace/artifact/volume snapshots and
--      the matching Vault key.
--   3. Rehearse this exact script on a restored copy of that backup; confirm
--      the residual checks and non-session sentinels pass there first.
--   4. Verify the target is 240 (host, database, schema, tenants) before running.
--      -- VERIFY ON 240: every table, namespace family, tenant value and FK below
--         must be confirmed against the live pg_catalog / rt.dp_kv inventory.
--
-- Scope: rt = Control Plane storage schema (CONTROL_PLANE_STORAGE_DSN
-- search_path=rt), dp = Java Dataplane schema (BUILDER_DB_URL currentSchema=dp),
-- cp = product schema (untouched). Non-session business definitions -- accounts,
-- Agents, Applications, credentials, Vault, endpoints, orchestration definitions,
-- runtime profiles/pools/hosts, webhook/automation definitions -- are preserved.
-- rt.dp_kv is a GENERAL KV store (application credentials, runtime presence,
-- generic DP Store data): it is NEVER truncated and NEVER deleted from without
-- both an explicit tenant and an explicit namespace allowlist (STEP 4).
--
-- Names were derived from local sources, not copied from another version:
--   service-controlplane/internal/store/postgres/migrations/*.up.sql
--   service-controlplane/internal/store/{types.go,postgres/kv.go},
--     internal/invocation/journal.go, internal/httpapi/service_*.go,
--     internal/httpapi/dpstore_handler.go, internal/sessionapi/session.go
--   service-common/.../persistence/jpa/*Entity.java
--   service-dataplane/src/main/resources/db/manual/*.sql
--   service-dataplane/src/main/java/.../managed/{AgentSessionViewStore,
--     SessionBudgetService,SessionFileService,SessionWebhookService}.java,
--     .../config/DataPlaneConfig.java, extensions-controlplane/store/*.java
-- BaseStore ns_path segments are joined with chr(31) (store.JoinNamespacePath),
-- while Go service-API paths embed literal '/' characters. Both forms appear in
-- rt.dp_kv and are handled separately below.
--
-- Usage (psql variables are required so a wrong environment fails loudly):
--   psql -v ON_ERROR_STOP=1 \
--        -v purge_db='<240 database, e.g. builder>' \
--        -v cp_tenant='<control-plane tenant used by service API KV>' \
--        -v dp_tenant='<hosted-store tenant: {namespace}/{agentName}>' \
--        -f agentscope-service/deploy/purge-session-runtime-history-postgresql.sql
-- =============================================================================

\set ON_ERROR_STOP on

-- =============================================================================
-- STEP 0 -- READ ONLY. Run and archive this output before any delete.
-- The recorded sizes are for cleanup reconciliation only; never mix them with
-- post-cleanup performance measurements.
-- =============================================================================
SELECT current_database() AS target_db, current_user AS db_user,
       inet_server_addr() AS server_addr, inet_server_port() AS server_port;

-- -- VERIFY ON 240: expected 240 host/database, and no other writer connections.
-- SELECT pid, usename, application_name, state, query
--   FROM pg_stat_activity
--  WHERE datname = current_database() AND pid <> pg_backend_pid();

SELECT count(*) AS outbox_rows,
       count(*) FILTER (WHERE delivered_at = 0) AS outbox_pending,
       count(*) FILTER (WHERE delivered_at <> 0) AS outbox_delivered
  FROM dp.builder_session_event_outbox;
SELECT count(*) AS java_session_event_rows FROM dp.builder_session_event;
SELECT count(*) AS go_session_event_rows FROM rt.session_events;
SELECT count(*) AS dp_kv_rows FROM rt.dp_kv;
-- Inventory of every KV namespace; save the FULL result on 240, not just the top.
SELECT tenant, ns_path, count(*) AS rows
  FROM rt.dp_kv
 GROUP BY tenant, ns_path
 ORDER BY rows DESC;

-- -- VERIFY ON 240: FK closure, session-named tables and namespace families.
-- SELECT conrelid::regclass AS child, confrelid::regclass AS parent, conname
--   FROM pg_constraint WHERE contype = 'f' ORDER BY 1, 2;
-- SELECT schemaname, tablename FROM pg_tables
--  WHERE schemaname IN ('rt','dp') AND (tablename LIKE '%session%' OR tablename LIKE 'builder_coord%')
--  ORDER BY 1, 2;
-- SELECT relname AS sequence_name FROM pg_class
--  WHERE relkind = 'S' AND relnamespace IN ('rt'::regnamespace, 'dp'::regnamespace);

BEGIN;

-- =============================================================================
-- STEP 1 -- Fail fast on a wrong database, tenant or schema.
-- =============================================================================
CREATE TEMP TABLE purge_target (expected_db text, cp_tenant text, dp_tenant text) ON COMMIT DROP;
INSERT INTO purge_target VALUES (:'purge_db', :'cp_tenant', :'dp_tenant');

DO $$
DECLARE v_db text; v_cp text; v_dp text; v_cols int;
BEGIN
    SELECT expected_db, cp_tenant, dp_tenant INTO v_db, v_cp, v_dp FROM purge_target;
    IF coalesce(v_db, '') = '' OR current_database() <> v_db THEN
        RAISE EXCEPTION 'wrong target database: expected %, connected to %', v_db, current_database();
    END IF;
    IF coalesce(v_cp, '') = '' OR coalesce(v_dp, '') = '' OR v_cp = v_dp THEN
        RAISE EXCEPTION 'cp_tenant and dp_tenant must be distinct, verified 240 values';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'rt')
       OR NOT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'dp') THEN
        RAISE EXCEPTION 'expected rt and dp schemas are missing';
    END IF;
    SELECT count(*) INTO v_cols FROM information_schema.columns
     WHERE table_schema = 'rt' AND table_name = 'dp_kv'
       AND column_name IN ('tenant', 'ns_path', 'item_key');
    IF v_cols <> 3 THEN
        RAISE EXCEPTION 'rt.dp_kv(tenant, ns_path, item_key) changed -- re-verify 240 schema';
    END IF;
    -- The configured tenants must actually occur in the 240 KV store.
    IF NOT EXISTS (SELECT 1 FROM rt.dp_kv WHERE tenant = v_cp)
       OR NOT EXISTS (SELECT 1 FROM rt.dp_kv WHERE tenant = v_dp) THEN
        RAISE EXCEPTION 'configured tenants not found in rt.dp_kv -- re-verify 240 values';
    END IF;
END $$;

-- =============================================================================
-- STEP 2 -- Explicit session-runtime table allowlist.
-- Every table below is session/turn/attempt runtime data or its derived view.
-- This list mirrors the two TRUNCATE statements in STEP 5 and drives the schema,
-- FK-closure and residual checks. Non-session definitions are absent on purpose.
-- =============================================================================
CREATE TEMP TABLE purge_tables (schema_name text, table_name text,
                                PRIMARY KEY (schema_name, table_name)) ON COMMIT DROP;
INSERT INTO purge_tables (schema_name, table_name) VALUES
  -- Java Dataplane (dp): JPA entities + manual SQL migrations.
  ('dp','builder_session'),
  ('dp','builder_session_event'),
  ('dp','builder_session_event_outbox'),
  ('dp','builder_session_event_fence'),
  ('dp','builder_session_event_identity'),
  ('dp','builder_session_event_sequence'),
  ('dp','builder_session_execution_scope'),
  ('dp','builder_session_export_source'),
  ('dp','builder_session_turn_command'),
  ('dp','builder_session_action_command'),
  ('dp','builder_agent_state'),             -- session-scoped agent state
  ('dp','builder_coord_work'),             -- session leases / work queue
  ('dp','builder_coord_lease'),
  ('dp','builder_coord_hitl'),
  ('dp','builder_coord_worker'),
  -- Go Control Plane storage (rt): runtime facts and derived views.
  -- -- VERIFY ON 240: the Go work/run tables below are session-scoped runtime
  --    history, not business definitions; confirm this boundary on 240.
  ('rt','sessions'),
  ('rt','session_events'),
  ('rt','session_turns'),
  ('rt','session_commands'),
  ('rt','session_snapshots'),
  ('rt','context_snapshots'),
  ('rt','session_transcript_index'),
  ('rt','token_usage_metrics'),
  ('rt','chat_conversations'),
  ('rt','endpoint_conversations'),
  ('rt','endpoint_invocations'),
  ('rt','execution_attempts'),
  ('rt','agent_tasks'),
  ('rt','agent_task_inputs'),
  ('rt','orchestration_runs'),
  ('rt','orchestration_run_nodes'),
  ('rt','orchestration_run_edges'),
  ('rt','orchestration_run_team_snapshots'),
  ('rt','orchestration_run_events'),
  ('rt','dp_tasks'),                       -- session-scoped hosted task records
  ('rt','dp_async_tools');                -- session-scoped async tool records

-- Schema validation: nothing is deleted if any expected table is absent.
DO $$
DECLARE v_missing text;
BEGIN
    SELECT string_agg(format('%s.%s', t.schema_name, t.table_name), ', ')
      INTO v_missing
      FROM purge_tables t
     WHERE NOT EXISTS (SELECT 1 FROM pg_tables p
                       WHERE p.schemaname = t.schema_name AND p.tablename = t.table_name);
    IF v_missing IS NOT NULL THEN
        RAISE EXCEPTION '240 schema differs -- missing tables: %', v_missing;
    END IF;
END $$;

-- FK justification for TRUNCATE without CASCADE: no unlisted table may reference
-- a table in the allowlist. If 240 has an extra FK, fail instead of cascading
-- into a non-session definition table.
DO $$
DECLARE v_bad text;
BEGIN
    SELECT string_agg(format('%s.%s -> %s.%s (%s)', cn.nspname, c.relname,
                             pn.nspname, p.relname, co.conname), ', ')
      INTO v_bad
      FROM pg_constraint co
      JOIN pg_class c  ON c.oid = co.conrelid
      JOIN pg_namespace cn ON cn.oid = c.relnamespace
      JOIN pg_class p  ON p.oid = co.confrelid
      JOIN pg_namespace pn ON pn.oid = p.relnamespace
     WHERE co.contype = 'f'
       AND EXISTS (SELECT 1 FROM purge_tables t
                    WHERE t.schema_name = pn.nspname AND t.table_name = p.relname)
       AND NOT EXISTS (SELECT 1 FROM purge_tables t
                       WHERE t.schema_name = cn.nspname AND t.table_name = c.relname);
    IF v_bad IS NOT NULL THEN
        RAISE EXCEPTION 'unexpected FK into the purge set -- re-verify 240: %', v_bad;
    END IF;
END $$;

-- =============================================================================
-- STEP 3 -- rt.dp_kv allowlist and non-session sentinel inventory (BEFORE).
-- ns_path = exact namespace, ns_regex = anchored regex for a per-ID family.
-- Every delete in STEP 4 is tenant + namespace conditioned on THIS allowlist.
-- -- VERIFY ON 240: confirm each row against the STEP 0 namespace inventory
--    before the maintenance window; add missing families only after review.
-- =============================================================================
CREATE TEMP TABLE purge_kv_allowlist (
    tenant text NOT NULL,
    ns_path text,
    ns_regex text,
    CONSTRAINT purge_kv_one_matcher CHECK ((ns_path IS NULL) <> (ns_regex IS NULL))
) ON COMMIT DROP;

-- Exact Go service-API namespaces (control-plane tenant).
INSERT INTO purge_kv_allowlist (tenant, ns_path) VALUES
  (:'cp_tenant', 'service-sessions'),                  -- public Session facts
  (:'cp_tenant', 'service-api/native-turns'),           -- native Turn mapping
  (:'cp_tenant', 'service-api/native-cursors'),         -- native cursor state
  (:'cp_tenant', 'service-session-native-cursors');     -- managed Session cursor state

-- Exact BaseStore namespaces (hosted-store tenant); chr(31) is the segment separator.
INSERT INTO purge_kv_allowlist (tenant, ns_path) VALUES
  (:'dp_tenant', 'runtime' || chr(31) || 'agent-api' || chr(31) || 'resource-pages'),
  (:'dp_tenant', 'runtime' || chr(31) || 'sessions' || chr(31) || '__agentscope_session_log_v1__');

-- Session webhook index (fixed internal tenant, service_session_webhooks.go).
INSERT INTO purge_kv_allowlist (tenant, ns_path) VALUES
  ('__agentscope_service_internal__', 'service-session-webhook-index');

-- Per-ID Go families: journal (head/snapshot/source receipts AND /events),
-- projection checkpoints, source receipts, cursors, commands, webhook deliveries,
-- and Session file resources. [0-9a-f-]{36} matches a canonical UUID only.
INSERT INTO purge_kv_allowlist (tenant, ns_regex) VALUES
  (:'cp_tenant', '^service-api/invocations/[0-9a-f-]{36}(/events)?$'),
  (:'cp_tenant', '^service-session-projection/[0-9a-f-]{36}$'),
  (:'cp_tenant', '^service-api/projections/[0-9a-f-]{36}$'),
  (:'cp_tenant', '^service-api/run-cursors/[0-9a-f-]{36}$'),
  (:'cp_tenant', '^service-api/commands/[0-9a-f-]{36}$'),
  (:'cp_tenant', '^service-api/webhooks/[0-9a-f-]{36}$'),
  (:'cp_tenant', '^service-session-files/[0-9a-f-]{36}$');

-- Session-scoped BaseStore view caches, budget ledgers and file records.
INSERT INTO purge_kv_allowlist (tenant, ns_regex)
SELECT :'dp_tenant', '^runtime' || chr(31) || 'agent-api' || chr(31) || f || chr(31) || '[^' || chr(31) || ']+$'
  FROM (VALUES ('views'), ('budgets'), ('files')) AS v(f);

-- Non-session sentinel inventory: every KV namespace OUTSIDE the allowlist.
-- Compared after cleanup so any accidental non-session delete rolls back.
-- -- VERIFY ON 240: confirmed non-session KV namespaces include
--    'application-credentials/%', 'service-runtime/presence',
--    'service-runtime/commands/...', 'runtime<US>agent-api<US>webhooks',
--    'runtime<US>agent-api<US>webhook-deliveries<US>...' (US = chr(31));
--    dp_locks, dp_bus_entries, dp_snapshots, endpoint_rate_windows and
--    agent_metrics are non-session runtime state and are also preserved.
CREATE TEMP TABLE purge_kv_sentinel_before ON COMMIT DROP AS
SELECT k.tenant, k.ns_path, count(*) AS rows
  FROM rt.dp_kv k
 WHERE NOT EXISTS (
       SELECT 1 FROM purge_kv_allowlist a
        WHERE a.tenant = k.tenant
          AND (k.ns_path = a.ns_path OR k.ns_path ~ a.ns_regex))
 GROUP BY k.tenant, k.ns_path;

-- Mandatory non-session sentinel: application credentials must exist before
-- cleanup (and survive it). runtime presence and generic DP Store data are
-- covered by the inventory above.
DO $$
DECLARE v_creds bigint;
BEGIN
    SELECT count(*) INTO v_creds FROM rt.dp_kv WHERE ns_path LIKE 'application-credentials/%';
    IF v_creds = 0 THEN
        RAISE EXCEPTION 'application-credentials sentinel missing -- wrong tenant or target';
    END IF;
END $$;

-- Definition-table counts, taken before cleanup for the post-cleanup check.
CREATE TEMP TABLE purge_definitions (schema_name text, table_name text,
                                     PRIMARY KEY (schema_name, table_name)) ON COMMIT DROP;
INSERT INTO purge_definitions (schema_name, table_name) VALUES
  ('rt','schema_migrations'), ('rt','applications'), ('rt','agents'),
  ('rt','agent_bindings'), ('rt','agent_instances'), ('rt','endpoints'),
  ('rt','endpoint_releases'), ('rt','endpoint_credentials'),
  ('rt','orchestration_definitions'), ('rt','orchestration_revisions'),
  ('rt','runtime_profiles'), ('rt','runtime_pools'), ('rt','runtime_hosts'),
  ('dp','builder_user'), ('dp','builder_agent'), ('dp','builder_agent_version'),
  ('dp','builder_environment'), ('dp','builder_vault'), ('dp','builder_vault_credential');

CREATE TEMP TABLE purge_definition_before (schema_name text, table_name text, rows bigint) ON COMMIT DROP;
DO $$
DECLARE r record; n bigint;
BEGIN
    FOR r IN SELECT * FROM purge_definitions LOOP
        EXECUTE format('SELECT count(*) FROM %I.%I', r.schema_name, r.table_name) INTO n;
        INSERT INTO purge_definition_before VALUES (r.schema_name, r.table_name, n);
    END LOOP;
END $$;

-- =============================================================================
-- STEP 4 -- rt.dp_kv deletes: ONLY tenant + explicit namespace allowlist.
-- DELETE (never TRUNCATE, never a bare DELETE) so non-session KV stays intact.
-- All statements are idempotent and restricted to verified tenants.
-- =============================================================================

-- 4a. Exact namespace allowlist, written as literal IN (...) lists.
DELETE FROM rt.dp_kv
 WHERE tenant = :'cp_tenant'
   AND ns_path IN ('service-sessions', 'service-api/native-turns',
                   'service-api/native-cursors', 'service-session-native-cursors');

DELETE FROM rt.dp_kv
 WHERE tenant = :'dp_tenant'
   AND ns_path IN ('runtime' || chr(31) || 'agent-api' || chr(31) || 'resource-pages',
                   'runtime' || chr(31) || 'sessions' || chr(31) || '__agentscope_session_log_v1__');

DELETE FROM rt.dp_kv
 WHERE tenant = '__agentscope_service_internal__'
   AND ns_path IN ('service-session-webhook-index');

-- 4b. Per-ID families, restricted to the anchored regex rows of the allowlist.
DELETE FROM rt.dp_kv k
 WHERE k.tenant IN (SELECT tenant FROM purge_kv_allowlist WHERE ns_regex IS NOT NULL)
   AND EXISTS (SELECT 1 FROM purge_kv_allowlist a
                WHERE a.tenant = k.tenant AND a.ns_regex IS NOT NULL
                  AND k.ns_path ~ a.ns_regex);

-- =============================================================================
-- STEP 5 -- Session-only SQL tables. TRUNCATE without CASCADE is deliberate:
-- STEP 2 verified the FK closure, so no unlisted (definition) table can be
-- cascaded into; listing all related tables in one statement resolves the
-- child -> parent order atomically (endpoint_invocations -> endpoint_conversations,
-- chat_conversations -> sessions ON DELETE CASCADE). A new FK on 240 makes the
-- statement fail and the whole transaction roll back instead of over-deleting.
-- RESTART IDENTITY resets IDENTITY/BIGSERIAL counters so the performance
-- baseline starts from an empty runtime domain. Standalone fencing sequences
-- (dp_lock_fencing_seq, execution_attempt_fencing_seq) are intentionally NOT
-- reset: dp_locks rows and old fencing tokens may still exist.
-- =============================================================================
TRUNCATE TABLE
  rt.sessions, rt.session_events, rt.session_turns, rt.session_commands,
  rt.session_snapshots, rt.context_snapshots, rt.session_transcript_index,
  rt.token_usage_metrics, rt.chat_conversations, rt.endpoint_conversations,
  rt.endpoint_invocations, rt.execution_attempts, rt.agent_tasks,
  rt.agent_task_inputs, rt.orchestration_runs, rt.orchestration_run_nodes,
  rt.orchestration_run_edges, rt.orchestration_run_team_snapshots,
  rt.orchestration_run_events, rt.dp_tasks, rt.dp_async_tools
RESTART IDENTITY;

TRUNCATE TABLE
  dp.builder_session, dp.builder_session_event, dp.builder_session_event_outbox,
  dp.builder_session_event_fence, dp.builder_session_event_identity,
  dp.builder_session_event_sequence, dp.builder_session_execution_scope,
  dp.builder_session_export_source, dp.builder_session_turn_command,
  dp.builder_session_action_command, dp.builder_agent_state,
  dp.builder_coord_work, dp.builder_coord_lease, dp.builder_coord_hitl,
  dp.builder_coord_worker
RESTART IDENTITY;

-- Remaining session-scoped runtime state that must not be swept into a
-- non-session table: pending control-plane outbox events for attempt/task
-- aggregates, and expired Java gate/lease rows. Both use explicit predicates.
-- -- VERIFY ON 240: aggregate_type values and dp_locks.lock_name prefixes.
DELETE FROM rt.control_outbox
 WHERE delivered_at IS NULL
   AND aggregate_type IN ('execution-attempt', 'execution', 'agent-task', 'agent_task');

DELETE FROM rt.dp_locks
 WHERE tenant = :'dp_tenant'
   AND (lock_name LIKE 'turn:%' OR lock_name LIKE 'session:%');

-- =============================================================================
-- STEP 6 -- Post-cleanup residual, sentinel and schema validation.
-- Any failure here aborts the transaction (all deletes roll back).
-- =============================================================================
DO $$
DECLARE r record; n bigint;
BEGIN
    FOR r IN SELECT * FROM purge_tables LOOP
        EXECUTE format('SELECT count(*) FROM %I.%I', r.schema_name, r.table_name) INTO n;
        IF n <> 0 THEN
            RAISE EXCEPTION 'residual session rows in %.%: %', r.schema_name, r.table_name, n;
        END IF;
    END LOOP;
    FOR r IN SELECT * FROM purge_definitions LOOP
        EXECUTE format('SELECT count(*) FROM %I.%I', r.schema_name, r.table_name) INTO n;
        IF n <> (SELECT rows FROM purge_definition_before b
                  WHERE b.schema_name = r.schema_name AND b.table_name = r.table_name) THEN
            RAISE EXCEPTION 'non-session definition count changed: %.%', r.schema_name, r.table_name;
        END IF;
    END LOOP;
END $$;

-- Residuals inside every allowlist entry (exact paths and anchored families).
CREATE TEMP TABLE purge_kv_residual ON COMMIT DROP AS
SELECT a.tenant, coalesce(a.ns_path, a.ns_regex) AS namespace, c.rows
  FROM purge_kv_allowlist a
 CROSS JOIN LATERAL (
       SELECT count(*) AS rows FROM rt.dp_kv k
        WHERE k.tenant = a.tenant
          AND (k.ns_path = a.ns_path OR k.ns_path ~ a.ns_regex)
     ) c
 WHERE c.rows <> 0;

DO $$
DECLARE v_residual text; v_diff text; v_creds bigint;
BEGIN
    SELECT string_agg(format('%s / %s: %s rows', tenant, namespace, rows), ', ')
      INTO v_residual FROM purge_kv_residual;
    IF v_residual IS NOT NULL THEN
        RAISE EXCEPTION 'residual session KV rows: %', v_residual;
    END IF;

    -- Non-session namespace inventory must be byte-for-byte unchanged.
    SELECT string_agg(format('%s / %s: %s', tenant, ns_path, rows), ', ') INTO v_diff
      FROM (
            (SELECT tenant, ns_path, rows FROM purge_kv_sentinel_before
             EXCEPT
             SELECT k.tenant, k.ns_path, count(*) FROM rt.dp_kv k
              WHERE NOT EXISTS (SELECT 1 FROM purge_kv_allowlist a
                                WHERE a.tenant = k.tenant
                                  AND (k.ns_path = a.ns_path OR k.ns_path ~ a.ns_regex))
              GROUP BY k.tenant, k.ns_path)
            UNION ALL
            (SELECT k.tenant, k.ns_path, count(*) FROM rt.dp_kv k
              WHERE NOT EXISTS (SELECT 1 FROM purge_kv_allowlist a
                                WHERE a.tenant = k.tenant
                                  AND (k.ns_path = a.ns_path OR k.ns_path ~ a.ns_regex))
              GROUP BY k.tenant, k.ns_path
             EXCEPT
             SELECT tenant, ns_path, rows FROM purge_kv_sentinel_before)
           ) d;
    IF v_diff IS NOT NULL THEN
        RAISE EXCEPTION 'non-session KV namespace inventory changed: %', v_diff;
    END IF;

    SELECT count(*) INTO v_creds FROM rt.dp_kv WHERE ns_path LIKE 'application-credentials/%';
    IF v_creds = 0 THEN
        RAISE EXCEPTION 'application-credentials sentinel lost';
    END IF;
END $$;

COMMIT;

-- =============================================================================
-- STEP 7 -- READ ONLY audit output after COMMIT (repeat STEP 0 for the record).
-- Also inspect invalid indexes: a failed CREATE INDEX CONCURRENTLY can leave
-- indisvalid=false; this script does not create or drop indexes.
-- =============================================================================
SELECT count(*) AS outbox_rows FROM dp.builder_session_event_outbox;
SELECT count(*) AS go_session_event_rows FROM rt.session_events;
SELECT count(*) AS dp_kv_rows FROM rt.dp_kv;
SELECT schemaname, tablename, indexname
  FROM pg_indexes
 WHERE schemaname IN ('rt','dp')
   AND indexname IN (SELECT i.relname FROM pg_index x JOIN pg_class i ON i.oid = x.indexrelid
                     WHERE NOT x.indisvalid)
 ORDER BY 1, 2, 3;
