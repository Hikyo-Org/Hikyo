package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
)

// withAuthHint appends one next-step hint to a 401/403/404 refusal, derived
// only from the artifact this client holds. The server's message stays first
// and unchanged; the server's uniform answers are not touched.
func (c *Client) withAuthHint(ctx context.Context, path string, status int, err error) error {
	var ce *Error
	if c.noForbiddenHint && status == http.StatusForbidden {
		c.skippedForbiddenPath = path
		return err
	}
	if c.noHints || c.Bearer == "" || (status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusNotFound) || !errors.As(err, &ce) {
		return err
	}
	return c.withHint(err, c.authHint(ctx, path, status))
}

// withHint appends hint to err's message; an empty hint or a non-CLI error is
// returned unchanged.
func (c *Client) withHint(err error, hint string) error {
	var ce *Error
	if hint == "" || !errors.As(err, &ce) {
		return err
	}
	hinted := *ce
	hinted.Err = fmt.Errorf("%w\nhint: %s", ce.Err, hint)
	var partial *partialCopyError
	if errors.As(err, &partial) {
		return &partialCopyError{error: &hinted, committed: partial.committed}
	}
	return &hinted
}

// instanceFlag pins a pasted recovery command to the instance of the refused
// request, so HIKYO_INSTANCE or a context cannot redirect it elsewhere.
func (c *Client) instanceFlag() string {
	if c.Entry.Name == "" {
		return ""
	}
	return " --instance " + shellWord(c.Entry.Name)
}

// scopeFlags carries the immutable org, project and environment IDs of the
// refused request path into a recovery command, because `hikyo dev session`
// needs them even when the original command received them only as flags. It
// reads only the leading /orgs/{org_}/projects/{prj_}/environments/{env_}
// chain and stops at the first segment that is not an immutable ID of that
// kind, so a name or an action route such as /environments/clone yields no
// flag rather than a wrong one.
func scopeFlags(path string) string {
	path, _, _ = strings.Cut(path, "?")
	segs := strings.Split(strings.Trim(strings.TrimPrefix(path, api.PathPrefix), "/"), "/")
	var out string
	for i, dim := range []struct{ collection, prefix, flag string }{
		{"orgs", "org_", "--org"}, {"projects", "prj_", "--project"}, {"environments", "env_", "--env"},
	} {
		if len(segs) < 2*i+2 || segs[2*i] != dim.collection {
			break
		}
		id, err := url.PathUnescape(segs[2*i+1])
		if err != nil || !isImmutableID(dim.prefix, id) {
			break
		}
		out += " " + dim.flag + " " + shellWord(id)
	}
	return out
}

// isImmutableID reports whether value is prefix followed by a canonical UUID, the
// form the API issues for every ID (`^[a-z]{2,8}_[0-9a-fA-F-]{36}$`). uuid.Parse
// alone also accepts 32-hex, braced and urn: spellings, which the API never issues.
func isImmutableID(prefix, value string) bool {
	rest, ok := strings.CutPrefix(value, prefix)
	if !ok || len(rest) != 36 {
		return false
	}
	_, err := uuid.Parse(rest)
	return err == nil
}

// loginCommand re-establishes the session under the refused request's trust
// entry name, which login would otherwise derive from the host.
func (c *Client) loginCommand() string {
	cmd := "hikyo login " + shellWord(c.Entry.Origin)
	if c.Entry.Name != "" {
		cmd += " --name " + shellWord(c.Entry.Name)
	}
	return cmd
}

// developerRenewalHint is the recovery for a developer credential the server no
// longer accepts. scope carries the org, project and environment flags the new
// session needs.
func (c *Client) developerRenewalHint(scope string) string {
	return "this developer credential was rejected; run `hikyo dev session revoke --id <id>" + c.instanceFlag() + "`, then `hikyo dev session" + c.instanceFlag() + scope + "`"
}

func (c *Client) authHint(ctx context.Context, path string, status int) string {
	developer := crypto.ParseArtifact(c.Bearer, crypto.ArtifactDeveloperCredential) == nil
	machine := c.machine || crypto.ParseArtifact(c.Bearer, crypto.ArtifactWorkload) == nil ||
		crypto.ParseArtifact(c.Bearer, crypto.ArtifactAutomation) == nil
	human := !machine && !developer && crypto.ParseArtifact(c.Bearer, crypto.ArtifactCLISession) == nil
	audit := status == http.StatusNotFound && (strings.Contains(path, "/audit") || strings.Contains(path, "offboarding"))
	switch {
	case status == http.StatusUnauthorized && developer:
		return c.developerRenewalHint(scopeFlags(path))
	case status == http.StatusUnauthorized && machine:
		return "the machine credential was rejected (invalid, expired or revoked; the server does not say which); mint a new one with `hikyo sa credential mint --sa <id>" + c.instanceFlag() + "`"
	case audit && machine:
		return "not found can also mean the credential lacks audit read on this scope"
	case !human:
		return "" // unrecognised token shape: no claim about it
	}
	who, err := c.probeWhoAmI(ctx)
	if status == http.StatusUnauthorized {
		// Some routes answer a uniform 401 to a live session (a wrong step-up
		// code, a credential reset), so only whoami can say the session ended.
		var ce *Error
		if errors.As(err, &ce) && ce.Code == ExitAuth {
			return "your session ended (signed out, expired, or ended by a change to your access); run `" + c.loginCommand() + "`"
		}
		return ""
	}
	if who.EnrolmentRequired != nil && *who.EnrolmentRequired {
		// The enrolment gate refuses everything but factor enrolment (#1853);
		// step-up comes only after a factor stands.
		return c.enrolmentHint()
	}
	if hint := c.stepUpHint(who); hint != "" {
		return hint
	}
	if audit {
		return "not found can also mean you lack audit-read on this scope"
	}
	return ""
}

// probeWhoAmI asks whoami about this session without hints, so it cannot
// recurse. The caller decides what a probe failure means; none replaces the
// original error.
func (c *Client) probeWhoAmI(ctx context.Context) (apigen.WhoAmI, error) {
	probe := *c
	probe.noHints = true
	var who apigen.WhoAmI
	err := probe.Do(ctx, http.MethodGet, api.PathPrefix+"/auth/whoami", nil, &who)
	return who, err
}

func (c *Client) stepUpHint(who apigen.WhoAmI) string {
	if who.InstanceAuthorityWithheld == nil || *who.InstanceAuthorityWithheld != "instance-step-up" {
		return ""
	}
	// `account factor step-up` proves only a TOTP code; a passkey account
	// proves it by signing in again, which the browser login carries.
	if who.InstanceStepUpPasskey != nil && *who.InstanceStepUpPasskey {
		return "this session cannot use instance authority until you sign in again with a passkey: `" + c.loginCommand() + "`"
	}
	if c.noTOTPStepUpHint {
		return ""
	}
	return "this session cannot use instance authority until you run `hikyo account factor step-up" + c.instanceFlag() + "`"
}

// enrolmentHint is the recovery for a session the enrolment gate confines.
func (c *Client) enrolmentHint() string {
	inst := c.instanceFlag()
	return "this account has no second factor yet and this session may only enrol one; run `hikyo account factor enrol-totp" + inst +
		"`, then `hikyo account factor confirm-totp" + inst + "`, then `hikyo account factor step-up" + inst + "`"
}
