DROP INDEX IF EXISTS idx_cron_jobs_api_key_id;
DROP INDEX IF EXISTS idx_jobs_api_key_id;

ALTER TABLE cron_jobs
    DROP COLUMN IF EXISTS api_key_id;

ALTER TABLE jobs
    DROP COLUMN IF EXISTS api_key_id;

ALTER TABLE api_keys
    DROP COLUMN IF EXISTS encrypted_signing_secret;
