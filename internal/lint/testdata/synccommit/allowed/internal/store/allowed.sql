-- The store never issues SET synchronous_commit.
SHOW synchronous_commit;
SELECT current_setting('synchronous_commit');
SELECT set_config('lock_timeout', '100', true), set_config('statement_timeout', '100', true);
SELECT setting FROM pg_settings WHERE name = 'synchronous_commit';
UPDATE pg_settings SET setting = '1' WHERE name = 'lock_timeout';
SELECT 'synchronous_commit';
SELECT set_config('synchronous_commit_foo', 'off', true);
SELECT set_config(setting_name => 'synchronous_commit_foo', new_value => 'off', is_local => true);
UPDATE pg_settings SET setting = '1' WHERE name = 'synchronous_commit_foo';
SELECT set_config('synchronous_commit.custom', 'off', true);
SELECT set_config(setting_name => 'synchronous_commit.custom', new_value => 'off', is_local => true);
UPDATE pg_settings SET setting = '1' WHERE name = 'synchronous_commit.custom';
UPDATE pg_settings SET setting = '1' WHERE name = $$synchronous_commit.custom$$;
SELECT set_config($1a$synchronous_commit$1a$, 'off', true);
