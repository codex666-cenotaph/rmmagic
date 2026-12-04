-- Restoring single files/folders from a snapshot: recorded next to the
-- backups and full restores, with what was restored and how.
ALTER TABLE cloud_backups DROP CONSTRAINT IF EXISTS cloud_backups_kind_check;
ALTER TABLE cloud_backups ADD CONSTRAINT cloud_backups_kind_check
    CHECK (kind IN ('backup', 'restore', 'file_restore'));
-- file_restore: the paths asked for (relative to the tenant folder), and
-- 'beside' (into a "Restored <date>" folder) or 'overwrite'.
ALTER TABLE cloud_backups ADD COLUMN IF NOT EXISTS paths text[];
ALTER TABLE cloud_backups ADD COLUMN IF NOT EXISTS restore_mode text
    CHECK (restore_mode IN ('beside', 'overwrite'));

-- Templates: a hook run after files were restored into a live stack (e.g.
-- Nextcloud's files:scan), and the folder the snapshot browser opens in.
ALTER TABLE cloud_templates ADD COLUMN IF NOT EXISTS post_file_restore text NOT NULL DEFAULT '';
ALTER TABLE cloud_templates ADD COLUMN IF NOT EXISTS file_root text NOT NULL DEFAULT '';

-- The snapshot browser's listing and search, and the file restore itself.
ALTER TABLE cloud_tasks DROP CONSTRAINT IF EXISTS cloud_tasks_action_check;
ALTER TABLE cloud_tasks ADD CONSTRAINT cloud_tasks_action_check
    CHECK (action IN ('probe', 'browse', 'health', 'cleanup',
                      'provision', 'start', 'stop', 'deprovision',
                      'migrate_prepare', 'migrate_sync', 'migrate_final', 'migrate_finalize',
                      'migrate_rollback', 'migrate_revoke', 'migrate_remove_source',
                      'backup', 'backup_check', 'restore',
                      'upgrade', 'manifest', 'discover',
                      'snapshot_ls', 'snapshot_find', 'file_restore'));
