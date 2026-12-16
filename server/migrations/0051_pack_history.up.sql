-- Monitoring pack history for reports (docs/PACKS.md, "History").
--
-- 1. Rule state changes per device / pack / rule / instance: time in each
--    state is computed exactly from them (the state at the start of a
--    period is the last change before it). Written by the worker when a
--    stored rule state changes (device_rule_states), only for packs that
--    are assigned and detected; 'none' = the result does not exist (pack
--    unassigned or undetected, rule off, instance gone).
-- 2. Numeric monitor values rolled up per hour (min / avg / max / last),
--    sampled by the worker at most every 5 minutes.
--
-- Both are partitioned by month like device_stats (a default partition
-- catches the rest) and pruned per tenant by the worker after
-- log_retention_settings.pack_history_days (default 90).

CREATE TABLE pack_rule_transitions (
    tenant_id  uuid        NOT NULL,
    device_id  uuid        NOT NULL,
    pack_id    text        NOT NULL,
    rule_id    text        NOT NULL,
    instance   text        NOT NULL DEFAULT '',
    at         timestamptz NOT NULL,
    from_state text        NOT NULL CHECK (from_state IN ('healthy', 'warning', 'critical', 'unknown', 'none')),
    to_state   text        NOT NULL CHECK (to_state IN ('healthy', 'warning', 'critical', 'unknown', 'none')),
    message    text        NOT NULL DEFAULT '',
    value      jsonb,
    PRIMARY KEY (device_id, pack_id, rule_id, instance, at)
) PARTITION BY RANGE (at);
CREATE INDEX pack_rule_transitions_tenant_idx ON pack_rule_transitions (tenant_id, at);
CREATE INDEX pack_rule_transitions_pack_idx ON pack_rule_transitions (tenant_id, pack_id, at);

CREATE TABLE pack_value_hourly (
    tenant_id  uuid        NOT NULL,
    device_id  uuid        NOT NULL,
    pack_id    text        NOT NULL,
    monitor_id text        NOT NULL,
    value_name text        NOT NULL,
    instance   text        NOT NULL DEFAULT '',
    hour       timestamptz NOT NULL,
    n          int         NOT NULL,
    sum        float8      NOT NULL,
    min        float8      NOT NULL,
    max        float8      NOT NULL,
    last       float8      NOT NULL,
    last_at    timestamptz NOT NULL,
    PRIMARY KEY (device_id, pack_id, monitor_id, value_name, instance, hour)
) PARTITION BY RANGE (hour);
CREATE INDEX pack_value_hourly_tenant_idx ON pack_value_hourly (tenant_id, hour);
CREATE INDEX pack_value_hourly_pack_idx ON pack_value_hourly (tenant_id, pack_id, monitor_id, value_name, hour);

CREATE TABLE pack_rule_transitions_default PARTITION OF pack_rule_transitions DEFAULT;
CREATE TABLE pack_value_hourly_default PARTITION OF pack_value_hourly DEFAULT;
DO $$
DECLARE
    m date := date_trunc('month', now())::date - interval '1 month';
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['pack_rule_transitions', 'pack_value_hourly'] LOOP
        FOR i IN 0..3 LOOP
            EXECUTE format(
                'CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
                t || '_' || to_char(m + (i || ' months')::interval, 'YYYYMM'), t,
                m + (i || ' months')::interval,
                m + ((i + 1) || ' months')::interval);
        END LOOP;
    END LOOP;
END
$$;

GRANT SELECT, INSERT, UPDATE, DELETE ON pack_rule_transitions, pack_value_hourly TO rmm_app;
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['pack_rule_transitions', 'pack_value_hourly'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = (SELECT current_tenant_id()))
             WITH CHECK (tenant_id = (SELECT current_tenant_id()))', t);
    END LOOP;
END
$$;

-- Retention of pack history, next to the job log retention.
ALTER TABLE log_retention_settings
    ADD COLUMN pack_history_days int NOT NULL DEFAULT 90
        CHECK (pack_history_days BETWEEN 7 AND 730);
