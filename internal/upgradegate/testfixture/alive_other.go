//go:build !unix

package testfixture

// processAlive cannot probe another process here, so no template is reaped.
func processAlive(int) bool { return true }
