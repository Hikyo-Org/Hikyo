package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

// printRenameImpact lists, before a rename, the adapter targets that hold the
// key (they refuse the rename) and the workloads whose operator reports
// delivery, as far as the caller may see them. It asks nothing.
func printRenameImpact(ctx context.Context, client *Client, stderr io.Writer, project, keyID string) {
	_, _ = fmt.Fprintln(stderr, "a rename is live at once: consumers get the new variable name, not the old one")
	found, incomplete := 0, false
	// A refusal means "not yours to see"; anything else is named as well.
	list := func(what, path string, out any) bool {
		err := client.Do(ctx, http.MethodGet, path, nil, out)
		if err == nil {
			return true
		}
		incomplete = true
		var refusal *Error
		if !errors.As(err, &refusal) || (refusal.Code != ExitRefused && refusal.Code != ExitNotFound) {
			_, _ = fmt.Fprintf(stderr, "warning: could not list %s: %v\n", what, err)
		}
		return false
	}
	var environments apigen.EnvironmentList
	names := map[string]string{}
	if list("environments", project+"/environments", &environments) {
		for _, env := range environments.Items {
			names[env.Id] = env.Name
		}
	}
	var adapters apigen.AdapterList
	if list("adapters", project+"/adapters", &adapters) {
		for _, adapter := range adapters.Items {
			for _, target := range adapter.Targets {
				if !slices.ContainsFunc(target.Keys, func(k apigen.AdapterTargetKey) bool { return k.KeyId == keyID }) {
					continue
				}
				found++
				env := cleanName(names[target.EnvironmentId])
				if env == "" {
					env = target.EnvironmentId
				}
				_, _ = fmt.Fprintf(stderr, "  adapter target %s: %s %s/%s from %s; it blocks the rename until the key is removed from it\n",
					target.Id, adapter.Provider, cleanName(target.DestinationOwner), cleanName(target.DestinationName), env)
			}
		}
	}
	for _, env := range environments.Items {
		var delivery apigen.DeliveryTargetList
		if !list("consumers of "+cleanName(env.Name), project+"/environments/"+url.PathEscape(env.Id)+"/delivery-targets", &delivery) {
			continue
		}
		for _, target := range delivery.Targets {
			found++
			// The id tells apart equal namespace/name pairs from different clusters.
			_, _ = fmt.Fprintf(stderr, "  operator target %s in %s: %s/%s (%s, %s, last report %s)\n", target.Id, cleanName(env.Name),
				cleanName(target.Target.Namespace), cleanName(target.Target.Name), target.PrincipalId, target.State, target.ReportedAt.UTC().Format(time.RFC3339))
		}
	}
	if found == 0 {
		_, _ = fmt.Fprintln(stderr, "  no adapter target holding this key and no Kubernetes operator target is visible to you")
	}
	if incomplete {
		_, _ = fmt.Fprintln(stderr, "  this list may be incomplete: some sources could not be read")
	}
	_, _ = fmt.Fprintln(stderr, "  `hikyo run`, CI jobs and exports are not tracked here")
}
