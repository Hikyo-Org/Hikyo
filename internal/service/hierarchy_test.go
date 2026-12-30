package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// The grammar guards are the one piece of non-trivial branching this ticket adds
// below the transport, and nothing above them can be reached with a bad name —
// so they get the check.
func TestNameAndFolderPathGrammar(t *testing.T) {
	for _, bad := range []string{"", " leading", "trailing ", "with\ttab", strings.Repeat("x", maxNameBytes+1)} {
		if err := checkName("organisation name", bad); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("checkName(%q) = %v, want ErrInvalid", bad, err)
		}
	}
	if err := checkName("environment name", "dorp\u202e"); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("checkName with a direction control = %v, want ErrInvalid", err)
	}
	if err := checkName("environment name", "\u05e4\u05e8\u05d5\u05d3\u200f"); err != nil {
		t.Errorf("checkName with a right-to-left mark = %v, want it allowed", err)
	}
	if err := checkFolderPath("db\u202ex/creds"); err != nil {
		t.Errorf("checkFolderPath with a direction control = %v, want it allowed", err)
	}
	if err := checkName("organisation name", "Acme Platform"); err != nil {
		t.Errorf("a legitimate name was refused: %v", err)
	}

	for _, bad := range []string{
		"", "/leading", "trailing/", "double//segment", ".", "..", "a/../b",
		strings.Repeat("a/", maxFolderPathSegs) + "a",
		strings.Repeat("x", maxFolderPathLen+1),
	} {
		if err := checkFolderPath(bad); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("checkFolderPath(%q) = %v, want ErrInvalid", bad, err)
		}
	}
	for _, ok := range []string{"shared", "services/api", "a/b/c"} {
		if err := checkFolderPath(ok); err != nil {
			t.Errorf("checkFolderPath(%q) refused a legitimate path: %v", ok, err)
		}
	}
	// The message reads as a sentence, which is the point of `what`.
	err := checkFolderPath("a//b")
	if got := err.Error(); !strings.Contains(got, "folder path segment must not be empty") {
		t.Errorf("message %q does not read naturally", got)
	}
}

// These writers refuse before touching storage, so they need no database.
func TestNameWritersRefuseDirectionControls(t *testing.T) {
	const override = "ops\u202eadmin"
	ctx := t.Context()
	refused := []struct {
		name string
		call func() error
	}{
		{"bootstrap username", func() error { _, err := (&Auth{}).BootstrapAdmin(ctx, override, "Ops", "response"); return err }},
		{"bootstrap display name", func() error { _, err := (&Auth{}).BootstrapAdmin(ctx, "ops", override, "response"); return err }},
		{"privacy username", func() error { _, err := (&Auth{}).CorrectPrivacySubject(ctx, "prn_1", override, "Ops"); return err }},
		{"privacy display name", func() error { _, err := (&Auth{}).CorrectPrivacySubject(ctx, "prn_1", "ops", override); return err }},
	}
	for _, tc := range refused {
		if err := tc.call(); err == nil || !strings.Contains(err.Error(), "text direction controls") {
			t.Errorf("%s = %v, want a direction control refusal", tc.name, err)
		}
	}
	if _, err := (&Identities{}).CreateServiceAccount(ctx, Actor{}, domain.Scope{}, override, domain.PrincipalClass("")); !errors.Is(err, ErrServiceAccountName) {
		t.Errorf("service account = %v, want ErrServiceAccountName", err)
	}
}

// An address or a command may name an organisation, project or environment by id
// or by name, so none may take a name in the form of an id.
func TestNameWritersRefuseIDForm(t *testing.T) {
	ctx := t.Context()
	project := domain.Scope{Org: "org_1", Project: "prj_1"}
	environment := domain.Scope{Org: "org_1", Project: "prj_1", Env: "env_1"}
	writers := map[string]func(name string) error{
		"org create":     func(name string) error { _, err := (&Orgs{}).Create(ctx, Actor{}, name, true, nil); return err },
		"org rename":     func(name string) error { _, err := (&Orgs{}).Rename(ctx, Actor{}, "org_1", name); return err },
		"project create": func(name string) error { _, err := (&Projects{}).Create(ctx, Actor{}, "org_1", name); return err },
		"project rename": func(name string) error { _, err := (&Projects{}).Rename(ctx, Actor{}, project, name); return err },
		"env create": func(name string) error {
			_, _, err := (&Environments{}).create(ctx, Actor{}, project, name, "", nil, nil)
			return err
		},
		"env rename": func(name string) error {
			_, err := (&Environments{}).RenameConfirming(ctx, Actor{}, environment, name, nil, nil)
			return err
		},
	}
	for writer, call := range writers {
		for _, name := range []string{
			"org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab",
			"prj_0193F0B4-1F2A-7C31-9C1E-2A4B6D8E0FAB",
			"env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab",
			"org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab\u200b",
			"org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab\ufe0f",
			"org_\u034f0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab",
			"org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab\u3164",
			"ORG_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab",
		} {
			if err := call(name); !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "form of a Hikyo id") {
				t.Errorf("%s %q = %v, want an id form refusal", writer, name, err)
			}
		}
	}
	for _, name := range []string{"org_staging", "env_prod", "org-org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab"} {
		if err := checkNewName("organisation name", name); err != nil {
			t.Errorf("legitimate name %q refused: %v", name, err)
		}
	}
	// Rule selectors and stored rows still accept a name from before the rule.
	if err := checkName("environment name", "env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fab"); err != nil {
		t.Errorf("an existing name was refused: %v", err)
	}
}
