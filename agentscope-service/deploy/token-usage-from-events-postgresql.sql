-- =============================================================================
-- Token usage from durable events (workaround for stalled projection tables)
--
-- Target schema: rt  (240 deployment uses POSTGRES_DB=builder,
--                     POSTGRES_USER=builder).
--
-- Background:
--   rt.token_usage_metrics and rt.session_snapshots are fed by Level-1 session
--   snapshots (TokenUsageDelta in token_delta.go). On the 240 standalone
--   deployment that feed never produces rows: no dataplane is self-registered
--   (rt.data_planes = 0) and the ASDP SessionReport carries no prompt/completion
--   token (tokens_in/out on the events are all 0). The accurate per-call usage is
--   nevertheless recorded in full on each span.model_request_end event under
--   framework_meta->'usage'.
--
--   These queries read that jsonb directly, so they work on historical data
--   without redeploying any service. They are READ-ONLY.
--
-- Source of truth: span.model_request_end events whose framework_meta has a
--   'usage' key. One such event == one model call. Summing the per-call counters
--   gives the session/period totals.
--
--   To avoid double-counting a call that emitted more than one usage event, the
--   inner query uses DISTINCT ON model_call_id and keeps the latest event per
--   call (id DESC), mirroring the product's model_call_id dedup. model_call_id
--   lives at framework_meta->>'model_call_id' (top level, not inside usage).
--
-- Run with, for example:
--   docker exec -i agentscope-service-db-1 psql -U builder -d builder \
--     -f - < agentscope-service/deploy/token-usage-from-events-postgresql.sql
-- =============================================================================

-- 1) Aggregate for a single session. Substitute the session_fk (runtime session
--    UUID; equals rt.sessions.id) below.
WITH usage AS (
    SELECT DISTINCT ON (framework_meta->>'model_call_id')
           framework_meta->'usage' AS u
    FROM rt.session_events
    WHERE session_fk = 'a474bc45-fc0f-4c5f-a4c3-ff2f985ad3e5'   -- <session_fk>
      AND event_type = 'span.model_request_end'
      AND framework_meta ? 'usage'
    ORDER BY framework_meta->>'model_call_id', id DESC
)
SELECT
    count(*)                                             AS calls,
    coalesce(sum((u->>'inputTokens')::bigint), 0)        AS input_tokens,
    coalesce(sum((u->>'outputTokens')::bigint), 0)       AS output_tokens,
    coalesce(sum((u->>'reasoningTokens')::bigint), 0)    AS reasoning_tokens,
    coalesce(sum((u->>'cachedTokens')::bigint), 0)       AS cached_tokens,
    coalesce(sum((u->>'totalTokens')::bigint), 0)        AS total_tokens_reported,
    round(coalesce(sum((u->>'time')::numeric), 0), 3)    AS llm_time_s
FROM usage;

-- 2) Per-session totals for a time window (UTC), most expensive first.
--    Substitute the from/to timestamps below.
WITH usage AS (
    SELECT DISTINCT ON (e.framework_meta->>'model_call_id')
           e.session_fk, e.framework_meta->'usage' AS u
    FROM rt.session_events e
    WHERE e.event_type = 'span.model_request_end'
      AND e.framework_meta ? 'usage'
      AND e.occurred_at >= '2026-12-15 00:00:00+00'      -- <from>
      AND e.occurred_at <  '2026-12-18 00:00:00+00'      -- <to>
    ORDER BY e.framework_meta->>'model_call_id', e.id DESC
)
SELECT
    u.session_fk,
    s.session_id,
    s.agent_name,
    count(*)                                             AS calls,
    coalesce(sum((u.u->>'inputTokens')::bigint), 0)      AS input_tokens,
    coalesce(sum((u.u->>'outputTokens')::bigint), 0)     AS output_tokens,
    coalesce(sum((u.u->>'reasoningTokens')::bigint), 0)  AS reasoning_tokens,
    coalesce(sum((u.u->>'cachedTokens')::bigint), 0)     AS cached_tokens,
    coalesce(sum((u.u->>'totalTokens')::bigint), 0)      AS total_tokens_reported,
    round(coalesce(sum((u.u->>'time')::numeric), 0), 3)  AS llm_time_s
FROM usage u
LEFT JOIN rt.sessions s ON s.id = u.session_fk
GROUP BY u.session_fk, s.session_id, s.agent_name
ORDER BY input_tokens DESC NULLS LAST;

-- 3) System-wide totals for a time window (UTC).
WITH usage AS (
    SELECT DISTINCT ON (framework_meta->>'model_call_id')
           framework_meta->'usage' AS u
    FROM rt.session_events
    WHERE event_type = 'span.model_request_end'
      AND framework_meta ? 'usage'
      AND occurred_at >= '2026-12-15 00:00:00+00'        -- <from>
      AND occurred_at <  '2026-12-18 00:00:00+00'        -- <to>
    ORDER BY framework_meta->>'model_call_id', id DESC
)
SELECT
    count(*)                                             AS calls,
    coalesce(sum((u->>'inputTokens')::bigint), 0)        AS input_tokens,
    coalesce(sum((u->>'outputTokens')::bigint), 0)       AS output_tokens,
    coalesce(sum((u->>'reasoningTokens')::bigint), 0)    AS reasoning_tokens,
    coalesce(sum((u->>'cachedTokens')::bigint), 0)       AS cached_tokens,
    coalesce(sum((u->>'totalTokens')::bigint), 0)        AS total_tokens_reported,
    round(coalesce(sum((u->>'time')::numeric), 0), 3)    AS llm_time_s
FROM usage;
