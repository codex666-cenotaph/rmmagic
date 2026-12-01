-- Free-text category per script (e.g. "Diagnostics", "Maintenance") so a
-- large script library can be grouped in the dashboard.
ALTER TABLE scripts ADD COLUMN category text NOT NULL DEFAULT '';
