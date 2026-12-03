-- (Numbered 0023: the cloud migration/backup work was first numbered
-- 0018-0020 on its branch while main used those numbers. Written to be
-- re-runnable; databases that ran the old numbering are rewound by
-- 'rmmserver fix-migration-history', see docker-entrypoint.sh.)
--
-- CloudManager: moving/copying tenants between cloud servers, and
-- scheduled backups.
--
-- Migration (move) and copy run as a chain of cloud tasks driven by the
-- server (see internal/cloud/migrate.go):
--   prepare (target)  install rsync/sshd, authorize a one-off SSH key that
--                     may only rsync into the tenant's target folder,
--                     pre-pull images, check the backup destination
--   sync    (source)  live rsync passes while the tenant keeps running
--   final   (source)  freeze (stop the stack), delta rsync; a copy
--                     restarts the source right away
--   finalize (target) revoke the key, deploy the stack with the target's
--                     ports and host, start it
-- then the tenant record switches server (move) or the copy goes live.
-- Downtime is only final + finalize.
--
-- Backups use restic from each tenant's current server to a destination
-- configured in CloudManager settings (local/NFS path, SFTP or S3), one
-- repository per tenant, on a policy (interval, retention). A tenant's
-- policy moves with it when the destination is reachable from the target.

-- 'migrating': a move or copy is in progress; 'restoring': a backup is
-- being restored over the stack.
ALTER TABLE cloud_tenants DROP CONSTRAINT IF EXISTS cloud_tenants_status_check;
ALTER TABLE cloud_tenants ADD CONSTRAINT cloud_tenants_status_check
    CHECK (status IN ('pending', 'provisioning', 'running', 'starting', 'stopping',
                      'stopped', 'deprovisioning', 'deprovisioned', 'error',
                      'migrating', 'restoring'));

ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore'));

-- Backup destinations: where restic repositories live. config holds the
-- non-secret location (path / host / bucket); secrets_sealed the restic
-- repository password and the SSH key or S3 credentials.
CREATE TABLE IF NOT EXISTS cloud_backup_destinations (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid        NOT NULL REFERENCES tenants(id),
    name           text        NOT NULL CHECK (length(trim(name)) > 0),
    kind           text        NOT NULL CHECK (kind IN ('local', 'sftp', 's3')),
    config         jsonb       NOT NULL DEFAULT '{}',
    secrets_sealed bytea       NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
ALTER TABLE cloud_backup_destinations ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON cloud_backup_destinations;
CREATE POLICY tenant_isolation ON cloud_backup_destinations USING (tenant_id = current_tenant_id());

-- Backup policies: schedule + retention, bound to one destination.
CREATE TABLE IF NOT EXISTS cloud_backup_policies (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid        NOT NULL REFERENCES tenants(id),
    name           text        NOT NULL CHECK (length(trim(name)) > 0),
    destination_id uuid        NOT NULL REFERENCES cloud_backup_destinations(id),
    interval_hours int         NOT NULL DEFAULT 24 CHECK (interval_hours BETWEEN 1 AND 720),
    -- UTC hour to run at, for daily-or-longer intervals (NULL = any time)
    run_at_hour    int         CHECK (run_at_hour IS NULL OR run_at_hour BETWEEN 0 AND 23),
    keep_last      int         NOT NULL DEFAULT 7 CHECK (keep_last BETWEEN 0 AND 1000),
    keep_daily     int         NOT NULL DEFAULT 7 CHECK (keep_daily BETWEEN 0 AND 1000),
    keep_weekly    int         NOT NULL DEFAULT 4 CHECK (keep_weekly BETWEEN 0 AND 1000),
    keep_monthly   int         NOT NULL DEFAULT 6 CHECK (keep_monthly BETWEEN 0 AND 1000),
    enabled        boolean     NOT NULL DEFAULT true,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name),
    CHECK (keep_last + keep_daily + keep_weekly + keep_monthly > 0)
);
ALTER TABLE cloud_backup_policies ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON cloud_backup_policies;
CREATE POLICY tenant_isolation ON cloud_backup_policies USING (tenant_id = current_tenant_id());

ALTER TABLE cloud_tenants
    ADD COLUMN IF NOT EXISTS backup_policy_id uuid REFERENCES cloud_backup_policies(id);

ALTER TABLE cloud_settings
    ADD COLUMN IF NOT EXISTS default_backup_policy_id uuid REFERENCES cloud_backup_policies(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS migration_parallel int NOT NULL DEFAULT 2 CHECK (migration_parallel BETWEEN 1 AND 10);

-- Backup and restore runs (one per task), with the restic snapshot made.
CREATE TABLE IF NOT EXISTS cloud_backups (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid        NOT NULL REFERENCES tenants(id),
    cloud_tenant_id uuid        REFERENCES cloud_tenants(id) ON DELETE CASCADE,
    tenant_name     text        NOT NULL,
    policy_id       uuid        REFERENCES cloud_backup_policies(id) ON DELETE SET NULL,
    destination_id  uuid        REFERENCES cloud_backup_destinations(id) ON DELETE SET NULL,
    server_id       uuid        REFERENCES cloud_servers(id) ON DELETE SET NULL,
    job_id          uuid        REFERENCES jobs(id) ON DELETE SET NULL,
    kind            text        NOT NULL CHECK (kind IN ('backup', 'restore')),
    trigger         text        NOT NULL DEFAULT 'schedule' CHECK (trigger IN ('schedule', 'manual')),
    status          text        NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed')),
    snapshot_id     text,
    snapshot_time   timestamptz,
    -- restore: the snapshot restored from
    source_snapshot text,
    added_bytes     bigint,
    total_bytes     bigint,
    -- the snapshot no longer exists (retention removed it)
    pruned          boolean     NOT NULL DEFAULT false,
    error           text,
    started_at      timestamptz NOT NULL DEFAULT now(),
    finished_at     timestamptz
);
ALTER TABLE cloud_backups ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON cloud_backups;
CREATE POLICY tenant_isolation ON cloud_backups USING (tenant_id = current_tenant_id());
CREATE INDEX IF NOT EXISTS cloud_backups_tenant_idx ON cloud_backups (cloud_tenant_id, started_at DESC);

-- Last reachability check of a destination from a server.
CREATE TABLE IF NOT EXISTS cloud_backup_reachability (
    tenant_id      uuid        NOT NULL REFERENCES tenants(id),
    destination_id uuid        NOT NULL REFERENCES cloud_backup_destinations(id) ON DELETE CASCADE,
    server_id      uuid        NOT NULL REFERENCES cloud_servers(id) ON DELETE CASCADE,
    ok             boolean     NOT NULL,
    error          text,
    checked_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (destination_id, server_id)
);
ALTER TABLE cloud_backup_reachability ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON cloud_backup_reachability;
CREATE POLICY tenant_isolation ON cloud_backup_reachability USING (tenant_id = current_tenant_id());

-- A move or copy of one tenant to another server.
CREATE TABLE IF NOT EXISTS cloud_migrations (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          uuid        NOT NULL REFERENCES tenants(id),
    kind               text        NOT NULL CHECK (kind IN ('move', 'copy')),
    -- the tenant being moved / copied from
    cloud_tenant_id    uuid        REFERENCES cloud_tenants(id) ON DELETE SET NULL,
    -- copy: the new tenant record; move: same as cloud_tenant_id
    target_tenant_id   uuid        REFERENCES cloud_tenants(id) ON DELETE SET NULL,
    tenant_name        text        NOT NULL,
    target_name        text        NOT NULL,
    source_server_id   uuid        NOT NULL REFERENCES cloud_servers(id),
    target_server_id   uuid        NOT NULL REFERENCES cloud_servers(id),
    source_path        text        NOT NULL,
    target_path        text        NOT NULL,
    -- ports reserved on the target (also guarded by NextCloudPorts)
    target_nextcloud_port  int     NOT NULL,
    target_onlyoffice_port int     NOT NULL,
    target_db_port         int     NOT NULL,
    -- address the source reaches the target's sshd at
    transfer_host      text        NOT NULL,
    ssh_port           int,
    target_host_key    text,
    -- one-off ed25519 key, sealed; dropped when the migration ends
    ssh_key_sealed     bytea,
    ssh_public_key     text        NOT NULL,
    -- status of the source tenant when the migration started
    source_status      text        NOT NULL,
    -- options
    auto_cutover       boolean     NOT NULL DEFAULT true,
    remove_source      boolean     NOT NULL DEFAULT false,
    start_target       boolean     NOT NULL DEFAULT true,
    -- backup policy check on the target
    backup_policy_id   uuid        REFERENCES cloud_backup_policies(id) ON DELETE SET NULL,
    backup_reachable   boolean,
    status             text        NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    stage              text        NOT NULL DEFAULT 'queued'
        CHECK (stage IN ('queued', 'prepare', 'sync', 'ready', 'final', 'finalize',
                         'rollback', 'revoke', 'remove_source', 'done')),
    -- what the failure / cancel path is recovering from
    failed_stage       text,
    live_passes        int         NOT NULL DEFAULT 0,
    last_pass_seconds  int,
    transferred_bytes  bigint      NOT NULL DEFAULT 0,
    cancel_requested   boolean     NOT NULL DEFAULT false,
    cutover_requested  boolean     NOT NULL DEFAULT false,
    frozen_at          timestamptz,
    unfrozen_at        timestamptz,
    error              text,
    warnings           text[]      NOT NULL DEFAULT '{}',
    log                text        NOT NULL DEFAULT '',
    active_job_id      uuid        REFERENCES jobs(id) ON DELETE SET NULL,
    created_by         uuid        REFERENCES users(id),
    created_at         timestamptz NOT NULL DEFAULT now(),
    started_at         timestamptz,
    finished_at        timestamptz,
    updated_at         timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE cloud_migrations ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON cloud_migrations;
CREATE POLICY tenant_isolation ON cloud_migrations USING (tenant_id = current_tenant_id());
CREATE INDEX IF NOT EXISTS cloud_migrations_created_idx ON cloud_migrations (created_at DESC);
-- one active migration per tenant
CREATE UNIQUE INDEX IF NOT EXISTS cloud_migrations_active_uq ON cloud_migrations (cloud_tenant_id)
    WHERE status IN ('queued', 'running');

GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_backup_destinations TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_backup_policies     TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_backups             TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_backup_reachability TO rmm_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON cloud_migrations          TO rmm_app;
