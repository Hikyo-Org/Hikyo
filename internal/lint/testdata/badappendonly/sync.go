package badappendonly // want "appendonly: sync.go changes synchronous_commit"

// A Go file of the analyzed subtree: the per-package scan finds the statement.
const downgrade = "SET synchronous_commit = off"
