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
-- Run once by an operator against the data-plane database. New environments
-- get the same index from PostgresDialect.storeCreateTableDdls().
-- CREATE INDEX CONCURRENTLY must NOT run in a transaction block, so this file
-- deliberately contains no BEGIN/COMMIT.

-- StoreSessionStorage.listPaths() now lists keys with
--   namespace_path = ? AND item_key COLLATE "C" >=/> ? AND item_key COLLATE "C" < ?
--   ORDER BY item_key COLLATE "C" LIMIT ?
-- The default-collation primary key cannot serve those ranges or that ordering,
-- so without this index every page is a Seq Scan + sort (the old 18s/refresh bug).
-- C collation makes a code-point prefix range equivalent to startsWith(prefix).
CREATE INDEX CONCURRENTLY IF NOT EXISTS agentscope_store_ns_key_c_idx
    ON dp.agentscope_store (namespace_path, item_key COLLATE "C");

-- Verify after the build finishes:
-- SELECT i.indisvalid, pg_get_indexdef(i.indexrelid)
-- FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
-- WHERE c.relname = 'agentscope_store_ns_key_c_idx';
-- Expect indisvalid = true. If a failed CONCURRENTLY left an invalid index,
-- IF NOT EXISTS will not repair it:
-- DROP INDEX CONCURRENTLY IF EXISTS dp.agentscope_store_ns_key_c_idx; then rerun.
--
-- Plan check (adapt the prefix to a real key, e.g. from
-- SELECT item_key FROM dp.agentscope_store ORDER BY item_key LIMIT 1):
-- EXPLAIN (ANALYZE, BUFFERS)
-- SELECT item_key FROM dp.agentscope_store
-- WHERE namespace_path = <global session-log namespace>
--   AND item_key COLLATE "C" >= '<logical session prefix>/commits/'
--   AND item_key COLLATE "C" <  '<logical session prefix>/commits0'
-- ORDER BY item_key COLLATE "C" LIMIT 256;
-- Expect Index Scan (or Index Only Scan) using agentscope_store_ns_key_c_idx,
-- rows in the tens for one session, and no Sort node.
