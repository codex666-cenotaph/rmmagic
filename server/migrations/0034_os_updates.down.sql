UPDATE roles SET permissions = array_remove(array_remove(permissions, 'osupdates.install'), 'osupdates.manage')
WHERE is_builtin = true;

ALTER TABLE jobs DROP COLUMN IF EXISTS os_update_policy_id;
DROP TABLE IF EXISTS os_update_policies;
DROP TABLE IF EXISTS device_os_status;
DROP INDEX IF EXISTS jobs_os_update_device_idx;

DELETE FROM job_outputs WHERE job_id IN (SELECT id FROM jobs WHERE kind = 'os_update');
DELETE FROM jobs WHERE kind = 'os_update';

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_payload_ck;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_payload_ck CHECK (
    (kind = 'script'
        AND script_id IS NOT NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('agent_upgrade', 'cloud_task')
        AND script_id IS NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('package_install', 'package_remove') AND spec IS NOT NULL)
);
ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('script', 'package_install', 'package_remove', 'agent_upgrade', 'cloud_task'));
