package filedurability

// SyncFilesystems has no Windows equivalent; SyncDirectory never fails there.
func SyncFilesystems() error { return nil }
