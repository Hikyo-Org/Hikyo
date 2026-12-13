-- The store never issues SET synchronous_commit.
SHOW synchronous_commit;
SELECT current_setting('synchronous_commit');
SELECT set_config('lock_timeout', '100', true), set_config('statement_timeout', '100', true);
SELECT setting FROM pg_settings WHERE name = 'synchronous_commit';
UPDATE pg_settings SET setting = '1' WHERE name = 'lock_timeout';
SELECT 'synchronous_commit';
