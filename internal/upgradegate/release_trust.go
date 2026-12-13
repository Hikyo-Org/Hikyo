package upgradegate

import (
	"fmt"
	"path/filepath"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
)

// admitRelease applies the operator's own release trust to the executing build,
// after the unchanged classical verification and before anything is written.
// applied is the release the datastore already runs, if any.
func admitRelease(request Request, bundle upgradebundle.Bundle, identity releaseidentity.Identity, applied releaseidentity.Source, readOnly bool) error {
	policy, err := releasetrust.LoadReleasePolicy(request.ReleaseTrust)
	if err != nil {
		return fmt.Errorf("release trust settings: %w", err)
	}
	admission, err := bundle.Admission(identity)
	if err != nil {
		return err
	}
	if applied.IsRelease() {
		admission.Installed = releasetrust.ReleaseMark{Sequence: applied.Release.Sequence, Manifest: applied.Release.ManifestSHA256}
	}
	if request.StateDirectory != "" {
		admission.StatePath = filepath.Join(request.StateDirectory, "release-trust.json")
	}
	admission.ReadOnly = readOnly
	if err := policy.Admit(admission); err != nil {
		return fmt.Errorf("release trust: %w", err)
	}
	return nil
}
