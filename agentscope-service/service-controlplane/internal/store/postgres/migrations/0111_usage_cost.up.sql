CREATE TABLE usage_facts (
    id BIGSERIAL PRIMARY KEY,
    tenant TEXT NOT NULL,
    namespace TEXT NOT NULL,
    source TEXT NOT NULL,
    external_fact_id TEXT NOT NULL,
    granularity TEXT NOT NULL,
    root_agent_id TEXT,
    root_session_id TEXT,
    execution_node_id TEXT,
    model_config_ref TEXT,
    provider TEXT,
    model TEXT,
    started_at TIMESTAMPTZ NOT NULL,
    pricing_status TEXT NOT NULL,
    revision BIGINT NOT NULL,
    snapshot JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    UNIQUE (tenant, source, external_fact_id)
);

CREATE INDEX idx_usage_facts_tenant_time ON usage_facts (tenant, namespace, started_at);
CREATE INDEX idx_usage_facts_agent_time ON usage_facts (tenant, namespace, root_agent_id, started_at);
CREATE INDEX idx_usage_facts_execution ON usage_facts (root_session_id, execution_node_id);
CREATE INDEX idx_usage_facts_unpriced ON usage_facts (pricing_status, model_config_ref, started_at);

CREATE TABLE usage_fact_revisions (
    id BIGSERIAL PRIMARY KEY,
    fact_fk BIGINT NOT NULL REFERENCES usage_facts(id) ON DELETE CASCADE,
    revision BIGINT NOT NULL,
    snapshot JSONB NOT NULL,
    source_event_id TEXT,
    change_type TEXT NOT NULL,
    received_at TIMESTAMPTZ NOT NULL,
    UNIQUE (fact_fk, revision)
);

CREATE TABLE model_price_versions (
    id BIGSERIAL PRIMARY KEY,
    scope TEXT NOT NULL,
    tenant TEXT,
    model_config_ref TEXT,
    provider TEXT,
    model TEXT,
    currency TEXT NOT NULL,
    input_rate NUMERIC(38, 18) NOT NULL,
    output_rate NUMERIC(38, 18) NOT NULL,
    cached_input_rate NUMERIC(38, 18),
    cache_creation_rate NUMERIC(38, 18),
    effective_from TIMESTAMPTZ NOT NULL,
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    CHECK (scope IN ('platform', 'tenant')),
    CHECK (input_rate >= 0 AND output_rate >= 0),
    CHECK (cached_input_rate IS NULL OR cached_input_rate >= 0),
    CHECK (cache_creation_rate IS NULL OR cache_creation_rate >= 0),
    CHECK (model_config_ref IS NOT NULL OR provider IS NOT NULL AND model IS NOT NULL)
);

CREATE INDEX idx_model_price_resolution ON model_price_versions
    (scope, tenant, model_config_ref, provider, model, effective_from DESC, id DESC);

CREATE TABLE usage_projector_state (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    last_event_id BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL
);

INSERT INTO usage_projector_state (singleton, last_event_id, updated_at)
SELECT TRUE, COALESCE((SELECT MAX(id) FROM session_events), 0), now()
ON CONFLICT (singleton) DO NOTHING;
