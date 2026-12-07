ALTER TABLE external_deliveries
    ADD COLUMN platform_privacy_status TEXT,
    ADD COLUMN platform_privacy_checked_at TIMESTAMPTZ;

ALTER TABLE external_deliveries
    ADD CONSTRAINT external_deliveries_platform_privacy_status_check
    CHECK (platform_privacy_status IS NULL OR platform_privacy_status IN ('private', 'unlisted', 'public'));
