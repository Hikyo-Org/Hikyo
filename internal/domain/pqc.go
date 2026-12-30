package domain

import "time"

// PQCompatDegradedFrom is the DEC-05 (amended) date from which diagnostics
// report a deprecated compatibility profile as degraded: the Ed25519-only
// rollout authority, encrypted webhook protocol 1, the compat TLS listener,
// pairing protocol v1 and the compat instance-admin step-up. It is one date for
// every install, so a late upgrade or a posture change cannot restart it.
//
// shortcut: DEC-05 counts 180 days from the first release containing these
// rules. That release does not exist yet, so this counts from 2026-12-04, which
// can only be early; set it to the release date plus 180 days when the release
// is cut. Docs and chart values quote the date too (grep 2027-06-02).
// Webhook protocol 1 is the exception: the owner fixed its date at 2027-06-02
// (2026-12-30), so give it its own constant before moving this one.
var PQCompatDegradedFrom = time.Date(2027, time.June, 2, 0, 0, 0, 0, time.UTC)
