//go:build !ui

package webui

import "io/fs"

// assets reports no application. The binary is an API server; the serving
// rules in internal/server answer a browser at `/` with a page saying the UI is
// not built in, and every other document request with the contract's 404.
func assets() fs.FS { return nil }
