-- OS updates and upgrades (Windows, Linux, macOS).
--
-- Every host-side step is a server-built script job (kind 'os_update'),
-- exactly like agent_upgrade and cloud_task jobs: the script snapshot
-- travels in the job, so every agent version already deployed can scan
-- for and install OS updates without an agent rebuild. The job's
-- parameters carry what to do (RMM_PARAM_ACTION=scan|install, ...).
--
-- device_os_status:   one row per device, the latest scan result: the OS
--                     name, version and build, the newest version the
--                     device's own update source offers, the pending
--                     updates and whether a reboot is pending. Written by
--                     the gateway when an os_update job's result arrives.
--
-- os_update_policies: the automation. Binds an install configuration
--                     (what to install, reboot behaviour) to a scope and a
--                     device class, on a schedule: a weekly maintenance
--                     window (servers) or a daily time (other endpoints).
--                     The worker fires each policy once per window; the
--                     jobs expire when the window closes, so an offline
--                     device never patches outside it.

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('script', 'package_install', 'package_remove', 'agent_upgrade',
                    'cloud_task', 'os_update'));

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_payload_ck;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_payload_ck CHECK (
    (kind = 'script'
        AND script_id IS NOT NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('agent_upgrade', 'cloud_task', 'os_update')
        AND script_id IS NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('package_install', 'package_remove') AND spec IS NOT NULL)
);

-- In-flight lookups ("does this device already have an OS update job
-- queued or running?") only ever look at os_update jobs.
CREATE INDEX jobs_os_update_device_idx ON jobs (device_id, created_at DESC)
    WHERE kind = 'os_update';

CREATE TABLE device_os_status (
    device_id         uuid        PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    tenant_id         uuid        NOT NULL REFERENCES tenants(id),
    -- "Windows 11 Pro", "Ubuntu", "macOS"
    os_name           text        NOT NULL DEFAULT '',
    -- "23H2", "22.04.4 LTS", "14.6.1"
    os_version        text        NOT NULL DEFAULT '',
    -- "22631.4602", "5.15.0-105-generic" (kernel), "23G93"
    os_build          text        NOT NULL DEFAULT '',
    -- 'server' | 'workstation', as detected on the device ('' = unknown).
    -- The 'server' device tag overrides it for policy targeting.
    detected_class    text        NOT NULL DEFAULT ''
                      CHECK (detected_class IN ('', 'server', 'workstation')),
    -- update source: wua, apt, dnf, yum, zypper, softwareupdate
    source            text        NOT NULL DEFAULT '',
    -- the newest OS version the device's update source offers ('' = the
    -- device is on the newest version it can see)
    latest_version    text        NOT NULL DEFAULT '',
    -- a feature/major release upgrade is available (Windows feature
    -- update, macOS major version, Ubuntu release)
    upgrade_available boolean     NOT NULL DEFAULT false,
    pending_count     integer     NOT NULL DEFAULT 0,
    security_count    integer     NOT NULL DEFAULT 0,
    reboot_required   boolean     NOT NULL DEFAULT false,
    -- [{"id","title","version","current","security","category","reboot"}]
    updates           jsonb       NOT NULL DEFAULT '[]',
    -- last scan error ('' = the scan worked)
    error             text        NOT NULL DEFAULT '',
    scanned_at        timestamptz,
    -- the last install run's outcome
    last_install_at     timestamptz,
    last_install_status text      NOT NULL DEFAULT '',
    last_install_count  integer   NOT NULL DEFAULT 0,
    -- when set, the worker queues a fresh scan once this time has passed
    -- (after an install that rebooted the device)
    rescan_at         timestamptz,
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX device_os_status_tenant_idx ON device_os_status (tenant_id);

CREATE TABLE os_update_policies (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        uuid        NOT NULL REFERENCES tenants(id),
    name             text        NOT NULL CHECK (length(trim(name)) > 0),
    enabled          boolean     NOT NULL DEFAULT true,
    -- where it applies (same model as app_deployment_rules)
    scope_type       text        NOT NULL CHECK (scope_type IN ('tenant','customer','site','device')),
    scope_id         uuid,
    -- which devices in scope: servers, workstations (every other
    -- endpoint), or all
    device_class     text        NOT NULL DEFAULT 'all'
                     CHECK (device_class IN ('all', 'server', 'workstation')),
    -- empty = every OS; otherwise a subset of linux/windows/darwin
    os_filter        text[]      NOT NULL DEFAULT '{}',
    -- 'maintenance_window': on the chosen weekdays; 'daily': every day
    schedule_kind    text        NOT NULL CHECK (schedule_kind IN ('maintenance_window', 'daily')),
    -- 0 = Sunday .. 6 = Saturday; ignored for 'daily'
    days_of_week     smallint[]  NOT NULL DEFAULT '{}',
    -- local start time "HH:MM" in the policy's time zone
    start_time       text        NOT NULL CHECK (start_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
    -- window length: jobs not started by then expire
    duration_minutes integer     NOT NULL DEFAULT 180 CHECK (duration_minutes BETWEEN 30 AND 1440),
    timezone         text        NOT NULL DEFAULT 'UTC',
    -- 'all' updates or 'security' only
    include          text        NOT NULL DEFAULT 'all' CHECK (include IN ('all', 'security')),
    -- also install feature/major-version upgrades
    allow_upgrades   boolean     NOT NULL DEFAULT false,
    -- 'never' | 'if_required' | 'always'
    reboot           text        NOT NULL DEFAULT 'if_required'
                     CHECK (reboot IN ('never', 'if_required', 'always')),
    -- start of the last window the worker fired (once per window)
    last_window_at   timestamptz,
    last_run_at      timestamptz,
    last_job_count   integer     NOT NULL DEFAULT 0,
    created_by       uuid        REFERENCES users(id) ON DELETE SET NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope_type = 'tenant') = (scope_id IS NULL)),
    CHECK (schedule_kind = 'daily' OR cardinality(days_of_week) > 0)
);
CREATE INDEX os_update_policies_tenant_idx ON os_update_policies (tenant_id, name);

-- Policy-created jobs point back at their policy for the run history.
ALTER TABLE jobs
    ADD COLUMN os_update_policy_id uuid REFERENCES os_update_policies(id) ON DELETE SET NULL;

GRANT SELECT, INSERT, UPDATE, DELETE ON device_os_status, os_update_policies TO rmm_app;

DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['device_os_status', 'os_update_policies'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I TO rmm_app
             USING (tenant_id = current_tenant_id())
             WITH CHECK (tenant_id = current_tenant_id())', t);
    END LOOP;
END
$$;

-- Permissions: osupdates.install runs OS updates on devices (Technician
-- and up), osupdates.manage edits the automation policies (Admin and up).
UPDATE roles SET permissions = array_append(permissions, 'osupdates.install')
WHERE is_builtin = true
  AND name IN ('Owner', 'Admin', 'Technician')
  AND NOT ('osupdates.install' = ANY (permissions));
UPDATE roles SET permissions = array_append(permissions, 'osupdates.manage')
WHERE is_builtin = true
  AND name IN ('Owner', 'Admin')
  AND NOT ('osupdates.manage' = ANY (permissions));
