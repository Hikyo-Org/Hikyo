package domain

// ErrServiceAccountRetention refuses to delete a service account that dynamic
// leases, drafts, definition plans, approval requests or a policy still name.
var ErrServiceAccountRetention error = serviceAccountRetentionError{}

type serviceAccountRetentionError struct{}

func (serviceAccountRetentionError) Error() string {
	return "records that name the service account prevent deletion"
}
func (serviceAccountRetentionError) Unwrap() error { return ErrConflict }
func (serviceAccountRetentionError) SafeDetail() string {
	return "A dynamic lease, draft, definition plan or approval request still names this service account, or a policy lists it as a bypasser. Revoke its credentials instead: that works separately and stops its access to Hikyo. Revoke active leases separately. Nothing changed."
}
