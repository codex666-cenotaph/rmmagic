DELETE FROM cloud_tasks WHERE action IN ('snapshot_ls', 'snapshot_find', 'file_restore');
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover'));
ALTER TABLE cloud_templates DROP COLUMN IF EXISTS file_root;
ALTER TABLE cloud_templates DROP COLUMN IF EXISTS post_file_restore;
DELETE FROM cloud_backups WHERE kind = 'file_restore';
ALTER TABLE cloud_backups DROP COLUMN IF EXISTS restore_mode;
ALTER TABLE cloud_backups DROP COLUMN IF EXISTS paths;
ALTER TABLE cloud_backups DROP CONSTRAINT IF EXISTS cloud_backups_kind_check;
ALTER TABLE cloud_backups ADD CONSTRAINT cloud_backups_kind_check CHECK (kind IN ('backup', 'restore'));
