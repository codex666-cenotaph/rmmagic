-- Device lists show whether ScreenConnect is installed. Deciding it took a
-- scan of every device's whole service list on every list call (about a
-- second at 5,000 devices); it is now worked out once per services upload.
ALTER TABLE device_services
    ADD COLUMN screenconnect boolean NOT NULL DEFAULT false,
    ADD COLUMN service_count int     NOT NULL DEFAULT 0;
UPDATE device_services SET
    screenconnect = EXISTS (SELECT 1 FROM jsonb_array_elements(services) AS s
                            WHERE lower(s->>'name') LIKE '%screenconnect%'
                               OR lower(s->>'name') LIKE '%connectwisecontrol%'),
    service_count = jsonb_array_length(services);
