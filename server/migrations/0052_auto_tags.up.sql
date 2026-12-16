-- Automatic device tags and offline end-user devices (docs/PACKS.md,
-- "Automatic tags" and "Offline devices").
--
-- 1. devices.tags stays the effective tag set that every targeting
--    feature reads (tag-scoped pack assignments, script jobs and
--    schedules, OS update policies, deployment rules, search, reports).
--    The tags people set move to devices.manual_tags; the worker keeps
--       tags = manual_tags ∪ (granted automatic tags − suppressed tags)
--    (never both "server" and "workstation" from automatic grants).
--    Existing tags are all manual: nothing changes for them.
ALTER TABLE devices ADD COLUMN manual_tags text[] NOT NULL DEFAULT '{}';
UPDATE devices SET manual_tags = tags;

-- One row per (device, pack, tag) a pack grants or is about to grant /
-- revoke. granted: the pack grants the tag now. observed / streak /
-- streak_since: hysteresis (a change needs the opposite observation on
-- consecutive passes over a minimum time; unknown breaks a streak and
-- never changes a grant).
CREATE TABLE device_tag_grants (
    tenant_id    uuid        NOT NULL REFERENCES tenants(id),
    device_id    uuid        NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    pack_id      text        NOT NULL,
    tag          text        NOT NULL CHECK (tag ~ '^[a-z0-9][a-z0-9_-]{0,31}$'),
    granted      boolean     NOT NULL,
    observed     text        NOT NULL CHECK (observed IN ('positive', 'negative', 'unknown')),
    streak       int         NOT NULL DEFAULT 0 CHECK (streak >= 0),
    streak_since timestamptz,
    reason       text        NOT NULL DEFAULT '',
    changed_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, pack_id, tag)
);
CREATE INDEX device_tag_grants_tenant_idx ON device_tag_grants (tenant_id, tag) WHERE granted;

-- A person removed an automatic tag from a device: it stays off however
-- many packs grant it, until the suppression is lifted.
CREATE TABLE device_tag_suppressions (
    tenant_id  uuid        NOT NULL REFERENCES tenants(id),
    device_id  uuid        NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    tag        text        NOT NULL CHECK (tag ~ '^[a-z0-9][a-z0-9_-]{0,31}$'),
    created_by uuid        REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, tag)
);
CREATE INDEX device_tag_suppressions_tenant_idx ON device_tag_suppressions (tenant_id);

-- Tenant switches for monitoring packs. No row = defaults.
CREATE TABLE pack_settings (
    tenant_id    uuid        PRIMARY KEY REFERENCES tenants(id),
    auto_tagging boolean     NOT NULL DEFAULT true,
    updated_at   timestamptz NOT NULL DEFAULT now()
);

-- Agent-side probes of tag conditions report under indexes 100-299
-- (packs.TagProbeIndex) next to the detection probes (0-19).
ALTER TABLE device_pack_detections DROP CONSTRAINT device_pack_detections_probe_index_check;
ALTER TABLE device_pack_detections ADD CONSTRAINT device_pack_detections_probe_index_check
    CHECK (probe_index BETWEEN 0 AND 19 OR probe_index BETWEEN 100 AND 299);

-- 2. Imported packs that grant tags change targeting, so they need a
--    person's approval like packs with scripts. Existing rows grant none:
--    their approval state does not change.
ALTER TABLE monitoring_packs ADD COLUMN grants_tags boolean NOT NULL DEFAULT false;
ALTER TABLE monitoring_packs DROP CONSTRAINT monitoring_packs_check1;
ALTER TABLE monitoring_packs ADD CONSTRAINT monitoring_packs_approval_required_check
    CHECK ((approval = 'not_required') = (NOT has_scripts AND NOT grants_tags));

-- 3. Offline devices: a device that is offline and does not run the
--    Agent pack's "offline" rule (a workstation) keeps its last health
--    tree. away_since: when it went offline (NULL while online);
--    back_at: when it reconnected (the tree is kept until fresh data
--    arrives, at most a few minutes); tree_as_of: when the shown tree
--    was computed.
ALTER TABLE device_pack_health
    ADD COLUMN away_since timestamptz,
    ADD COLUMN back_at    timestamptz,
    ADD COLUMN tree_as_of timestamptz;

-- Offline periods of such devices, so reports count their offline time
-- as "no data" instead of time in the last known state (exact, recorded
-- by the worker when the device goes and comes back).
CREATE TABLE device_away_periods (
    tenant_id  uuid        NOT NULL REFERENCES tenants(id),
    device_id  uuid        NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    started_at timestamptz NOT NULL,
    ended_at   timestamptz,
    PRIMARY KEY (device_id, started_at),
    CHECK (ended_at IS NULL OR ended_at >= started_at)
);
CREATE INDEX device_away_periods_tenant_idx ON device_away_periods (tenant_id, started_at);
CREATE UNIQUE INDEX device_away_periods_open_idx ON device_away_periods (device_id) WHERE ended_at IS NULL;

GRANT SELECT, INSERT, UPDATE, DELETE ON device_tag_grants, device_tag_suppressions, pack_settings,
                                         device_away_periods TO rmm_app;
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['device_tag_grants', 'device_tag_suppressions', 'pack_settings', 'device_away_periods'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = (SELECT current_tenant_id()))
             WITH CHECK (tenant_id = (SELECT current_tenant_id()))', t);
    END LOOP;
END
$$;
