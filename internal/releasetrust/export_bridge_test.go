package releasetrust

// BridgeDeniedSigners returns the denied recovery key digests.
func BridgeDeniedSigners() []string { return bridgeDeniedSigners }

// SameRekorV1Log reports whether a checkpoint origin is a shard of the pinned log.
func SameRekorV1Log(origin, pinned string) bool { return sameRekorV1Log(origin, pinned) }
