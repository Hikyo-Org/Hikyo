package service

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

func TestValidateAccountProfile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile ProfileUpdate
		valid   bool
	}{
		{"valid", ProfileUpdate{Username: "marc", DisplayName: "Marc Went"}, true},
		{"blank username", ProfileUpdate{DisplayName: "Marc"}, false},
		{"blank legacy name", ProfileUpdate{Username: "marc"}, true},
		{"whitespace", ProfileUpdate{Username: " marc", DisplayName: "Marc"}, false},
		{"control", ProfileUpdate{Username: "marc", DisplayName: "Marc\n"}, false},
		{"direction control", ProfileUpdate{Username: "marc", DisplayName: "Ma\u202erc"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateAccountProfile(tc.profile); (err == nil) != tc.valid {
				t.Fatalf("validation=%v want valid=%v", err, tc.valid)
			}
		})
	}
}

// Every path that writes a username applies refuseAtUsername, so none can leave
// an account that sign-in and recovery (which read "@" as an email) cannot reach.
func TestRefuseAtUsername(t *testing.T) {
	if err := refuseAtUsername("alice"); err != nil {
		t.Fatalf("plain username: %v", err)
	}
	if err := refuseAtUsername("alice@example.test"); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("username with @ = %v, want invalid", err)
	}
}
