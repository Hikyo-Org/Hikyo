package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// `adapter test` answers a conflict, and the contract has to declare it: an
// unreachable receiver (#1820), a refused test (#2333), and a target changed
// while it was being tested, which the operation could answer before.
func TestAdapterConnectionTestDeclaresItsConflicts(t *testing.T) {
	doc, err := api.Doc()
	if err != nil {
		t.Fatal(err)
	}
	operation := doc.Paths.Find("/api/v1/orgs/{org}/projects/{project}/adapter-targets/{target}/test").Post
	for name, cause := range map[string]error{
		"unreachable receiver": adapter.ReceiverUnreachable(errors.New("dial 10.0.0.1")),
		"target changed":       fmt.Errorf("%w: adapter target changed while testing", domain.ErrConflict),
		"refused test":         adapter.ConnectionRefusal(adapter.ForgejoProvider, adapter.ErrVersionFloor),
		"plain refusal":        adapter.ConnectionRefusal(adapter.ForgejoProvider, adapter.SafeTransportError(errors.New("dial 10.0.0.1"))),
	} {
		status := wireErrorFor(cause).status
		if status != http.StatusConflict || operation.Responses.Value(strconv.Itoa(status)) == nil {
			t.Errorf("%s: status %d, want a declared 409", name, status)
		}
	}
	malformed := errors.Join(domain.ErrInvalid, adapter.InputError("github-actions: classic PAT refused"))
	if policy := wireErrorFor(malformed); policy.status != http.StatusBadRequest || deref(policy.body(malformed).Error.Detail) != "github-actions: classic PAT refused" {
		t.Errorf("malformed credential: status %d detail %v, want 400 naming the reason", policy.status, policy.body(malformed).Error.Detail)
	}
	if got := wireErrorFor(adapter.ReceiverUnreachable(errors.New("dial 10.0.0.1"))).body(adapter.ReceiverUnreachable(errors.New("dial 10.0.0.1"))); got.Error.Detail == nil ||
		*got.Error.Detail != "receiver unreachable or untrusted: it gave no valid answer" {
		t.Errorf("detail = %v", got.Error.Detail)
	}
}
