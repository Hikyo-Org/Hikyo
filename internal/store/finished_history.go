package store

// FinishedHistoryLimit is how many finished rows a listing keeps next to its
// live ones. Finished rows are never deleted, so without it the listing grows
// for the life of its environment.
const FinishedHistoryLimit = 200

// LiveRequestLimit is how many live access requests a listing keeps, and how
// many of the caller's own it adds to them.
const LiveRequestLimit = 1000

// TrimFinishedHistory cuts finished rows, given most recently finished first,
// to FinishedHistoryLimit and reports whether any were left out. A query must
// read at least one row past the limit for that report to be true.
func TrimFinishedHistory[T any](finished []T) ([]T, bool) {
	if len(finished) <= FinishedHistoryLimit {
		return finished, false
	}
	return finished[:FinishedHistoryLimit], true
}
