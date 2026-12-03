-- Free-form tags per script, so a large library can be filtered on the
-- Scripts page (a script has one category but any number of tags).
ALTER TABLE scripts ADD COLUMN tags text[] NOT NULL DEFAULT '{}';
CREATE INDEX scripts_tags_idx ON scripts USING gin (tags);
