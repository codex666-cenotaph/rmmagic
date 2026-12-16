-- Re-link CloudManager servers to re-enrolled devices.
--
-- A machine that is enrolled again (for example after the switch to hybrid
-- post-quantum device keys, docs/CRYPTO.md) comes back as a NEW device.
-- CloudManager still points at the old device entry, so the server shows
-- offline and its tasks are queued for a device that never connects again.
--
-- CloudManager refers to a device in exactly one place:
-- cloud_servers.device_id. Tenants, clusters, proxies, ports, domains,
-- backups, migrations and tasks all hang off cloud_servers.id, so moving
-- that one column re-links everything and changes nothing on the hosts.
--
-- For every cloud server whose device has no usable (hybrid) key any more,
-- this looks for its replacement: an active Linux device of the same tenant
-- with the same hostname and a hybrid key that is not a cloud server yet
-- (and has the same machine-id, when both entries reported one). It changes
-- nothing unless every such server has exactly one replacement that was
-- seen in the last 10 minutes.
--
-- Dry run (default; shows the plan, changes nothing):
--   psql -f relink-cloud-servers.sql
-- Apply (one transaction, all servers or none):
--   psql -v apply=1 -f relink-cloud-servers.sql
--
-- Run it as the database owner (the migration role), not as rmm_app. The
-- old device entries are left as they are: decommission them in the
-- dashboard once CloudManager is green. The apply run prints the statements
-- that undo it.

\set ON_ERROR_STOP on
\if :{?apply}
\else
  \set apply 0
\endif
\pset pager off

BEGIN;

CREATE TEMP TABLE relink_plan ON COMMIT DROP AS
WITH stale AS (
    SELECT cs.id AS server_id, cs.tenant_id, cs.name AS server, d.id AS old_device, d.hostname,
           lower(nullif(hw.data->>'machine_id', '')) AS machine_id
    FROM cloud_servers cs
    JOIN devices d ON d.id = cs.device_id
    LEFT JOIN inventory_hw hw ON hw.device_id = d.id
    WHERE NOT EXISTS (
        SELECT 1 FROM device_credentials c
        WHERE c.device_id = d.id AND c.revoked_at IS NULL AND c.key_scheme = 'ed25519+ml-dsa-65')
), cand AS (
    SELECT s.server_id, n.id AS new_device, n.last_seen_at,
           EXISTS (
               SELECT 1 FROM collectors c
               WHERE c.status = 'active' AND c.machine_id <> ''
                 AND lower(c.machine_id) = lower(nhw.data->>'machine_id')) AS collector_host
    FROM stale s
    JOIN devices n ON n.tenant_id = s.tenant_id AND n.id <> s.old_device
                  AND lower(n.hostname) = lower(s.hostname)
                  AND n.status = 'active' AND n.os = 'linux'
    LEFT JOIN inventory_hw nhw ON nhw.device_id = n.id
    WHERE EXISTS (
              SELECT 1 FROM device_credentials c
              WHERE c.device_id = n.id AND c.revoked_at IS NULL AND c.key_scheme = 'ed25519+ml-dsa-65')
      AND NOT EXISTS (SELECT 1 FROM cloud_servers x WHERE x.device_id = n.id)
      AND (s.machine_id IS NULL OR nullif(nhw.data->>'machine_id', '') IS NULL
           OR s.machine_id = lower(nhw.data->>'machine_id'))
), agg AS (
    SELECT server_id, count(*) AS candidates,
           (array_agg(new_device))[1] AS new_device,
           max(last_seen_at) AS new_last_seen,
           bool_or(collector_host) AS collector_host
    FROM cand GROUP BY server_id
)
SELECT s.server_id, s.tenant_id, s.server, s.hostname, s.old_device,
       CASE WHEN a.candidates = 1 THEN a.new_device END AS new_device,
       CASE WHEN a.candidates = 1 THEN a.new_last_seen END AS new_last_seen,
       CASE
           WHEN a.candidates IS NULL THEN 'no re-enrolled device with this hostname (active, Linux, hybrid key)'
           WHEN a.candidates > 1 THEN a.candidates || ' re-enrolled devices have this hostname: decommission the extra ones first'
           WHEN a.collector_host THEN 'a hardware collector runs on the new device'
           WHEN a.new_last_seen IS NULL OR a.new_last_seen < now() - interval '10 minutes'
               THEN 'the new device was not seen in the last 10 minutes'
           ELSE ''
       END AS problem
FROM stale s LEFT JOIN agg a USING (server_id);

\echo
\echo 'Cloud servers whose device must be re-linked:'
SELECT server, hostname, old_device, new_device,
       to_char(new_last_seen, 'YYYY-MM-DD HH24:MI:SS TZ') AS new_last_seen,
       CASE WHEN problem = '' THEN 'ok' ELSE problem END AS status
FROM relink_plan ORDER BY server;

SELECT count(*) AS total, count(*) FILTER (WHERE problem <> '') AS bad FROM relink_plan \gset
SELECT (:total = 0) AS nothing, (:bad > 0) AS blocked \gset

\echo 'Still attached to the old device entries (not moved; for your information):'
SELECT p.server,
       (SELECT count(*) FROM jobs j WHERE j.device_id = p.old_device AND j.status IN ('pending', 'sent', 'running')) AS unfinished_jobs,
       (SELECT count(*) FROM alerts a WHERE a.device_id = p.old_device AND a.status = 'firing') AS firing_alerts,
       (SELECT count(*) FROM bmc_targets b WHERE b.device_id = p.old_device) AS bmc_links
FROM relink_plan p ORDER BY p.server;

\if :nothing
  \echo 'Nothing to do: every cloud server is linked to a device with a hybrid key.'
  ROLLBACK;
\elif :blocked
  \echo 'NOT APPLIED:' :bad 'of' :total 'server(s) have no single, live replacement (see status above). Nothing was changed.'
  ROLLBACK;
\elif :apply
  UPDATE cloud_servers cs
  SET device_id = p.new_device, updated_at = now()
  FROM relink_plan p
  WHERE cs.id = p.server_id AND cs.device_id = p.old_device;

  INSERT INTO audit_log (tenant_id, actor_type, action, target_type, target_id, details)
  SELECT tenant_id, 'system', 'cloud.server.relink', 'cloud_server', server_id,
         jsonb_build_object('name', server, 'hostname', hostname,
                            'old_device_id', old_device, 'new_device_id', new_device,
                            'by', 'deploy/scripts/relink-cloud-servers.sql')
  FROM relink_plan;

  \echo
  \echo 'APPLIED. To undo, run these as the database owner:'
  \pset tuples_only on
  SELECT format('UPDATE cloud_servers SET device_id = %L, updated_at = now() WHERE id = %L AND device_id = %L;',
                old_device, server_id, new_device)
  FROM relink_plan ORDER BY server;
  \pset tuples_only off
  COMMIT;
\else
  \echo 'DRY RUN: nothing was changed. Run again with  -v apply=1  to re-link these' :total 'server(s).'
  ROLLBACK;
\endif
