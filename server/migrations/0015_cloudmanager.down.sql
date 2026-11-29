UPDATE roles SET permissions = array_remove(array_remove(permissions, 'cloud.read'), 'cloud.manage')
WHERE is_builtin = true;

DROP TABLE IF EXISTS cloud_tenant_health;
DROP TABLE IF EXISTS cloud_tasks;
DROP TABLE IF EXISTS cloud_tenants;
DROP TABLE IF EXISTS cloud_servers;
DROP TABLE IF EXISTS cloud_settings;

DELETE FROM job_outputs WHERE job_id IN (SELECT id FROM jobs WHERE kind = 'cloud_task');
DELETE FROM jobs WHERE kind = 'cloud_task';

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_payload_ck;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_payload_ck CHECK (
    (kind = 'script'
        AND script_id IS NOT NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind = 'agent_upgrade'
        AND script_id IS NULL AND script_body IS NOT NULL AND language IS NOT NULL)
    OR
    (kind IN ('package_install', 'package_remove') AND spec IS NOT NULL)
);
ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('script', 'package_install', 'package_remove', 'agent_upgrade'));
