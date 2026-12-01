DROP TABLE IF EXISTS cloud_migrations;
DROP TABLE IF EXISTS cloud_backup_reachability;
DROP TABLE IF EXISTS cloud_backups;
ALTER TABLE cloud_settings DROP COLUMN IF EXISTS default_backup_policy_id,
                           DROP COLUMN IF EXISTS migration_parallel;
ALTER TABLE cloud_tenants DROP COLUMN IF EXISTS backup_policy_id;
DROP TABLE IF EXISTS cloud_backup_policies;
DROP TABLE IF EXISTS cloud_backup_destinations;

DELETE FROM cloud_tasks WHERE action NOT IN ('probe', 'browse', 'health', 'cleanup',
                                             'provision', 'start', 'stop', 'deprovision');
ALTER TABLE cloud_tasks DROP CONSTRAINT cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision'));

UPDATE cloud_tenants SET status = 'error' WHERE status IN ('migrating', 'restoring');
ALTER TABLE cloud_tenants DROP CONSTRAINT cloud_tenants_status_check;
ALTER TABLE cloud_tenants ADD CONSTRAINT cloud_tenants_status_check
    CHECK (status IN ('pending', 'provisioning', 'running', 'starting', 'stopping',
                      'stopped', 'deprovisioning', 'deprovisioned', 'error'));
