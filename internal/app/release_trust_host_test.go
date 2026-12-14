package app

import "testing"

type environmentHost map[string]string

func (h environmentHost) Environment() map[string]string { return h }

func TestHostReleaseTrustNeverDefaultsFromAnUnreadEnvironment(t *testing.T) {
	if _, err := hostReleaseTrust(environmentHost{}); err == nil {
		t.Fatal("an unread host environment passed for compat")
	}
	trust, err := hostReleaseTrust(environmentHost{"HIKYO_DB": "sqlite:/var/lib/hikyo/hikyo.db", "HIKYO_RELEASE_TRUST": "strict"})
	if err != nil || !trust.Strict() {
		t.Fatalf("strict posture lost: %+v %v", trust, err)
	}
}
