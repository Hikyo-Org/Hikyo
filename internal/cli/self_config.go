package cli

import (
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

func runSelfConfig(ctx context.Context, ios IO, sub string, args []string) error {
	var format, to, idempotency string
	var revision, expected int64
	var confirm, confirmRestored bool
	state, flags, err := parseCommon("instance-config "+sub, ios, args, func(fs *flag.FlagSet) {
		fs.StringVar(&format, "o", "table", "output format: table or json")
		fs.Int64Var(&revision, "revision", 0, "exact published revision")
		fs.Int64Var(&expected, "expected-generation", -1, "generation observed before this decision")
		fs.StringVar(&to, "to", "", "test email recipient")
		fs.StringVar(&idempotency, "idempotency-key", "", "stable key for retrying this exact apply")
		fs.BoolVar(&confirm, "yes", false, "confirm adoption after preview")
		fs.BoolVar(&confirmRestored, "confirm-restored-credentials", false, "confirm reviewed credentials and reconciled access grants after restore")
	})
	if err != nil {
		return err
	}
	if err := flags.checkNoPositionals("instance-config " + sub); err != nil {
		return err
	}
	output, err := ParseFormat(format)
	if err != nil {
		return err
	}
	client, artifact, err := authenticatedClient(state, ios, flags)
	if err != nil {
		return err
	}
	human, err := requireHumanSession("managed instance configuration", artifact)
	if err != nil {
		return err
	}
	var status apigen.InstanceConfigStatus
	if err := client.Do(ctx, http.MethodGet, "/api/v1/instance/config", nil, &status); err != nil {
		return err
	}
	if confirmRestored && sub != "apply" {
		return failf(ExitUsage, "--confirm-restored-credentials is only valid for apply")
	}
	if sub == "status" {
		return renderSelfConfig(ios, output, status)
	}
	if sub == "cancel" {
		if status.Job == nil || status.Job.State != apigen.InstanceConfigJobStatePreparing {
			return failf(ExitRefused, "no apply is being prepared")
		}
		_, _ = fmt.Fprintf(ios.Stderr, "Cancelling the apply of revision %d started %s.\n", status.Job.Revision, status.Job.CreatedAt.UTC().Format(time.RFC3339))
		var cancelled apigen.InstanceConfigStatus
		if err := client.Do(ctx, http.MethodPost, "/api/v1/instance/config/apply/cancel", apigen.InstanceConfigCancelRequest{JobId: status.Job.Id}, &cancelled); err != nil {
			return err
		}
		return renderSelfConfig(ios, output, cancelled)
	}
	target := apigen.SelfConfigReauthIntent{OwnerInstanceId: status.OwnerInstanceId, Action: apigen.SelfConfigReauthIntentAction(sub), Revision: revision, ExpectedGeneration: expected, To: to, ConfirmRestoredCredentials: confirmRestored}
	var binding apigen.InstanceConfigBinding
	if status.Managed {
		if status.Binding == nil {
			return failf(ExitInternal, "managed configuration has no binding")
		}
		binding = *status.Binding
		target.SchemaVersion = binding.SchemaVersion
	}
	operation := "self-config.apply"
	var applyRequest *apigen.InstanceConfigApplyRequest
	// Refused on a headless host before any durable request, so no prepared
	// job is created for a ceremony that cannot be approved here.
	var open func(string) error
	var openErr error
	if idempotency == "" {
		idempotency = rand.Text()
	}
	switch sub {
	case "adopt":
		var preview apigen.InstanceConfigAdoptionPreview
		if err := client.Do(ctx, http.MethodGet, "/api/v1/instance/config/adoption", nil, &preview); err != nil {
			return err
		}
		if !confirm {
			return Render(ios.Stdout, output, Table{Columns: []string{"OWNER", "KEY"}, Rows: adoptionRows(preview), JSON: preview})
		}
		fmt.Fprintf(ios.Stderr, "Adopt configuration on %s. Imported key names: %v.\n", preview.OwnerInstanceId, preview.ConfiguredKeys)
		target.Action = "adopt"
		target.SchemaVersion = preview.SchemaVersion
		target.Revision = 0
		target.ExpectedGeneration = 0
		target.PreviewToken = preview.PreviewToken
		target.To = ""
		operation = "self-config.adopt"
		if open, openErr = browserOnlyOpener(ios, client.Entry.Name, operation); openErr != nil {
			return openErr
		}
	case "apply", "test-email":
		if !status.Managed || revision < 1 || expected < 1 {
			return failf(ExitUsage, "%s needs a managed project, --revision N and --expected-generation N", sub)
		}
		if sub == "test-email" {
			if to == "" {
				return failf(ExitUsage, "test-email needs --to ADDRESS")
			}
			target.Action = "mail-test"
			operation = "self-config.test"
			if open, openErr = browserOnlyOpener(ios, client.Entry.Name, operation); openErr != nil {
				return openErr
			}
		} else if to != "" {
			return failf(ExitUsage, "--to is only valid for test-email")
		} else {
			if open, openErr = browserOnlyOpener(ios, client.Entry.Name, operation); openErr != nil {
				return openErr
			}
			// Emit the exact retry key before the first durable request. A
			// preparation or browser failure must not hide a live job's key.
			fmt.Fprintf(ios.Stderr, "Apply retry key: --idempotency-key %s (revision %d, expected generation %d).\n", idempotency, revision, expected)
			prepareOnly := true
			request := apigen.InstanceConfigApplyRequest{
				Revision: revision, ExpectedGeneration: expected, SchemaVersion: target.SchemaVersion,
				IdempotencyKey: idempotency, ConfirmRestoredCredentials: confirmRestored, PrepareOnly: &prepareOnly,
			}
			var prepared apigen.InstanceConfigStatus
			if err := client.Do(ctx, http.MethodPost, "/api/v1/instance/config/apply", request, &prepared); err != nil {
				return err
			}
			// A retry of a finished apply has nothing left to authorize.
			if job := prepared.Job; job != nil && finishedApply(job.State) {
				if err := uncommittedApply(job, idempotency); err != nil {
					return err
				}
				if job.State == apigen.InstanceConfigJobStatePartial {
					_, _ = fmt.Fprintln(ios.Stderr, "The apply committed but is only partially applied; see -o json or the configuration page.")
				}
				return renderSelfConfig(ios, output, prepared)
			}
			if prepared.Job == nil || prepared.Job.Prepared == nil || !*prepared.Job.Prepared {
				return failf(ExitRefused, "instance-config apply did not finish preparing the exact deployment plan; retry with --idempotency-key %s", idempotency)
			}
			request.PrepareOnly = nil
			request.PlanDigest = prepared.Job.PlanDigest
			applyRequest = &request
			target.PlanDigest = prepared.Job.PlanDigest
			if prepared.Job.PlanDigest != nil {
				fmt.Fprintf(ios.Stderr, "Prepared controlled deployment plan %s. Review this digest before browser authorization.\n", *prepared.Job.PlanDigest)
			} else {
				fmt.Fprintln(ios.Stderr, "Prepared configuration apply; no controlled deployment rollout is required.")
			}
		}
	default:
		return failf(ExitUsage, "unknown configuration action %q", sub)
	}
	fmt.Fprintf(ios.Stderr, "Authorize %s on owner %s, revision %d, generation %d in the browser.\n", target.Action, target.OwnerInstanceId, target.Revision, target.ExpectedGeneration)
	if err := runCLIReauthHandoffTarget(ctx, client, state, human, "self-config", operation, nil, nil, &target, open); err != nil {
		return err
	}
	switch sub {
	case "adopt":
		err = client.Do(ctx, http.MethodPost, "/api/v1/instance/config/adoption", apigen.InstanceConfigAdoptRequest{PreviewToken: target.PreviewToken, IdempotencyKey: idempotency}, &status)
	case "apply":
		if applyRequest == nil {
			return failf(ExitInternal, "instance-config apply plan was not prepared")
		}
		// A fresh value: decoding over the earlier read would keep the old job's error.
		var applied apigen.InstanceConfigStatus
		err = client.Do(ctx, http.MethodPost, "/api/v1/instance/config/apply", *applyRequest, &applied)
		status = applied
	case "test-email":
		var result apigen.InstanceConfigMailTestResult
		err = client.Do(ctx, http.MethodPost, "/api/v1/instance/config/mail/test", apigen.InstanceConfigMailTestRequest{Revision: revision, ExpectedGeneration: expected, SchemaVersion: target.SchemaVersion, To: openapi_types.Email(to)}, &result)
		if err != nil {
			return err
		}
		return Render(ios.Stdout, output, Table{Columns: []string{"REVISION", "SENT"}, Rows: [][]string{{strconv.FormatInt(result.Revision, 10), strconv.FormatBool(result.Sent)}}, JSON: result})
	}
	if err != nil {
		return err
	}
	if sub == "apply" {
		if err := uncommittedApply(status.Job, idempotency); err != nil {
			return err
		}
	}
	if sub == "adopt" {
		fmt.Fprintln(ios.Stderr, "Adoption created scoped grants. Sign in again to use the new authority.")
	}
	return renderSelfConfig(ios, output, status)
}

// finishedApply reports a job that is past authorization: committed or ended.
func finishedApply(state apigen.InstanceConfigJobState) bool {
	switch state {
	case apigen.InstanceConfigJobStatePending, apigen.InstanceConfigJobStatePartial, apigen.InstanceConfigJobStateCompleted, apigen.InstanceConfigJobStateFailed:
		return true
	}
	return false
}

// uncommittedApply is the failure of an apply that answered without committing:
// its job ended while the browser authorized (someone cancelled it, or it
// expired), or the nodes were not ready in time.
func uncommittedApply(job *apigen.InstanceConfigJob, idempotency string) error {
	switch {
	case job != nil && job.State == apigen.InstanceConfigJobStatePreparing:
		return failf(ExitRefused, "the apply did not commit: it is still preparing; retry with --idempotency-key %s", idempotency)
	// The server reports a superseded job as failed too, but only a committed
	// job can be superseded.
	case job != nil && job.State == apigen.InstanceConfigJobStateFailed && job.Error != nil && *job.Error == "superseded":
		return failf(ExitRefused, "the apply committed, but a later apply superseded it; check instance-config status")
	case job != nil && job.State == apigen.InstanceConfigJobStateFailed:
		reason := ""
		if job.Error != nil {
			reason = ": " + *job.Error
		}
		return failf(ExitRefused, "the apply did not commit%s", reason)
	}
	return nil
}

func renderSelfConfig(ios IO, format Format, status apigen.InstanceConfigStatus) error {
	revision := func(r *int64) string {
		if r == nil {
			return "none"
		}
		return strconv.FormatInt(*r, 10)
	}
	return Render(ios.Stdout, format, Table{Columns: []string{"OWNER", "STATE", "GENERATION", "DESIRED REVISION", "LATEST REVISION"}, Rows: [][]string{{status.OwnerInstanceId, string(status.State), strconv.FormatInt(status.Generation, 10), revision(status.DesiredRevision), revision(status.LatestRevision)}}, JSON: status})
}
func adoptionRows(preview apigen.InstanceConfigAdoptionPreview) [][]string {
	rows := make([][]string, 0, len(preview.ConfiguredKeys))
	for _, key := range preview.ConfiguredKeys {
		rows = append(rows, []string{preview.OwnerInstanceId, key})
	}
	return rows
}
