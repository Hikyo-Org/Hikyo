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

// printRenameImpact lists, before a rename, what will see the new variable
// name: the adapter targets that carry the key and the workloads that report
// delivery, as far as the caller may see them. A rename is live at once, and it
// stays one command: nothing is asked.
func printRenameImpact(ctx context.Context, client *Client, stderr io.Writer, project, keyID string) {
	_, _ = fmt.Fprintln(stderr, "renaming is live at once: consumers get the new variable name, not the old one")
	found := 0
	// A refusal means "not yours to see" and says nothing; anything else is
	// named so an empty list is not read as "no consumers".
	list := func(what, path string, out any) bool {
		err := client.Do(ctx, http.MethodGet, path, nil, out)
		var refusal *Error
		hidden := errors.As(err, &refusal) && (refusal.Code == ExitRefused || refusal.Code == ExitNotFound)
		if err != nil && !hidden {
			_, _ = fmt.Fprintf(stderr, "warning: could not list %s: %v\n", what, err)
		}
		return err == nil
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
				_, _ = fmt.Fprintf(stderr, "  adapter target %s: %s %s/%s from %s\n", target.Id, adapter.Provider,
					target.DestinationOwner, target.DestinationName, names[target.EnvironmentId])
			}
		}
	}
	for _, env := range environments.Items {
		var delivery apigen.DeliveryTargetList
		if !list("consumers of "+env.Name, project+"/environments/"+url.PathEscape(env.Id)+"/delivery-targets", &delivery) {
			continue
		}
		for _, target := range delivery.Targets {
			found++
			_, _ = fmt.Fprintf(stderr, "  consumer in %s: %s/%s (%s, last report %s)\n", env.Name,
				target.Target.Namespace, target.Target.Name, target.PrincipalId, target.ReportedAt.UTC().Format(time.RFC3339))
		}
	}
	if found == 0 {
		_, _ = fmt.Fprintln(stderr, "  no adapter target or reporting consumer of this key is visible to you")
	}
}
