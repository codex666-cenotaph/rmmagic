-- One-time agent upgrade jobs. Agents installed before update signing was
-- set up carry no trusted update keys and refuse every update offer, so the
-- server replaces them once through the script channel they do support.
-- The job runs a server-provided script snapshot with no library script
-- behind it (script_id NULL); the agent receives it as an ordinary script.

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('script', 'package_install', 'package_remove', 'agent_upgrade'));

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
