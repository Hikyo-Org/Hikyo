UPDATE pg_settings SET setting = 'off' WHERE name = $tag$synchronous_commit$tag$;
