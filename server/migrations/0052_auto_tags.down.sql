-- Back to manual tags only. Devices keep the tags people set; automatic
-- tags disappear (and with them whatever they targeted). Imported packs
-- that grant tags no longer parse on the older server (unknown field
-- "tags") and are skipped there until updated; packs without scripts
-- return to "not_required" so the old approval check holds.
DROP TABLE device_away_periods;
ALTER TABLE device_pack_health DROP COLUMN away_since, DROP COLUMN back_at, DROP COLUMN tree_as_of;

ALTER TABLE monitoring_packs DROP CONSTRAINT monitoring_packs_approval_required_check;
UPDATE monitoring_packs
SET approval = 'not_required', approved_digest = NULL, approved_by = NULL, approved_at = NULL
WHERE NOT has_scripts AND approval <> 'not_required';
ALTER TABLE monitoring_packs ADD CONSTRAINT monitoring_packs_check1
    CHECK ((approval = 'not_required') = (NOT has_scripts));
ALTER TABLE monitoring_packs DROP COLUMN grants_tags;

DELETE FROM device_pack_detections WHERE probe_index >= 100;
ALTER TABLE device_pack_detections DROP CONSTRAINT device_pack_detections_probe_index_check;
ALTER TABLE device_pack_detections ADD CONSTRAINT device_pack_detections_probe_index_check
    CHECK (probe_index BETWEEN 0 AND 19);

DROP TABLE pack_settings;
DROP TABLE device_tag_suppressions;
DROP TABLE device_tag_grants;

UPDATE devices SET tags = manual_tags;
ALTER TABLE devices DROP COLUMN manual_tags;
