package store

const tune = "UPDATE pg_settings SET setting = '1' WHERE name = 'lock_timeout'"

// synchronous_commit is boot-verified.
const durability = "synchronous_commit"
