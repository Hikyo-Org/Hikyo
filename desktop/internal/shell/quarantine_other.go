//go:build !darwin

package shell

// Quarantine is a no-op off macOS: the shell ships on macOS only, and the
// pure Go logic is tested elsewhere.
func Quarantine(string) error { return nil }
