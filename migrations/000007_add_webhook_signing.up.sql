ALTER TABLE api_keys
    ADD COLUMN encrypted_signing_secret BYTEA;

ALTER TABLE jobs
    ADD COLUMN api_key_id UUID REFERENCES api_keys(id);

ALTER TABLE cron_jobs
    ADD COLUMN api_key_id UUID REFERENCES api_keys(id);

CREATE INDEX IF NOT EXISTS idx_jobs_api_key_id
    ON jobs(api_key_id)
    WHERE api_key_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_cron_jobs_api_key_id
    ON cron_jobs(api_key_id)
    WHERE api_key_id IS NOT NULL;
