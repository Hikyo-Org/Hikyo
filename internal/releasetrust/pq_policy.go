package releasetrust

// The operator's own release trust posture (DEC-14 amended). Install, update
// and startup paths call Admit on every release they are about to trust, in
// addition to the unchanged classical verification. Nothing here is read from a
// release, a bundle or the trust channel: the PQ anchor is a local file the
// operator pinned by fingerprint.

import (
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

const (
	ReleaseTrustCompat = "compat"
	ReleaseTrustStrict = "strict"

	// CompatWarning is the DEC-05 (amended) startup warning.
	CompatWarning = "release trust is compat: releases are accepted on classical signatures only (DEC-05, DEC-14); pin a PQ root or set HIKYO_RELEASE_TRUST=strict"

	maxApprovedDigests = 64
)

// ReleaseTrustSettings are the unparsed operator settings. The zero value is
// compat.
type ReleaseTrustSettings struct {
	Mode           string // HIKYO_RELEASE_TRUST
	PQRootFile     string // HIKYO_PQ_ROOT_FILE
	PQRootSHA256   string // HIKYO_PQ_ROOT_SHA256
	PQEvidenceDir  string // HIKYO_PQ_EVIDENCE_DIR
	ApprovedSHA256 string // HIKYO_RELEASE_APPROVED_SHA256, comma-separated manifest digests
}

// ReleaseTrustKeys names every variable ReleaseTrustSettingsFrom reads.
var ReleaseTrustKeys = []string{"HIKYO_RELEASE_TRUST", "HIKYO_PQ_ROOT_FILE", "HIKYO_PQ_ROOT_SHA256", "HIKYO_PQ_EVIDENCE_DIR", "HIKYO_RELEASE_APPROVED_SHA256"}

func ReleaseTrustSettingsFrom(getenv func(string) string) ReleaseTrustSettings {
	return ReleaseTrustSettings{
		Mode:           getenv("HIKYO_RELEASE_TRUST"),
		PQRootFile:     getenv("HIKYO_PQ_ROOT_FILE"),
		PQRootSHA256:   getenv("HIKYO_PQ_ROOT_SHA256"),
		PQEvidenceDir:  getenv("HIKYO_PQ_EVIDENCE_DIR"),
		ApprovedSHA256: getenv("HIKYO_RELEASE_APPROVED_SHA256"),
	}
}

func (s ReleaseTrustSettings) Pinned() bool { return s.PQRootFile != "" || s.PQRootSHA256 != "" }

// Strict reports whether releases need more than classical verification. A pin
// implies strict.
func (s ReleaseTrustSettings) Strict() bool { return s.Mode == ReleaseTrustStrict || s.Pinned() }

func (s ReleaseTrustSettings) approved() (map[releaseidentity.Digest]bool, error) {
	out := map[releaseidentity.Digest]bool{}
	if s.ApprovedSHA256 == "" {
		return out, nil
	}
	values := strings.Split(s.ApprovedSHA256, ",")
	if len(values) > maxApprovedDigests {
		return nil, pqErr(ErrPQBound, "HIKYO_RELEASE_APPROVED_SHA256")
	}
	for _, value := range values {
		digest := releaseidentity.Digest(strings.TrimSpace(value))
		if digest.Validate() != nil {
			return nil, pqErr(ErrPQMalformed, "HIKYO_RELEASE_APPROVED_SHA256 needs lowercase SHA-256 values")
		}
		out[digest] = true
	}
	return out, nil
}

// Validate checks the settings without reading any file.
func (s ReleaseTrustSettings) Validate() error {
	switch {
	case s.Mode != "" && s.Mode != ReleaseTrustCompat && s.Mode != ReleaseTrustStrict:
		return pqErr(ErrPQMalformed, "HIKYO_RELEASE_TRUST must be compat or strict")
	case (s.PQRootFile == "") != (s.PQRootSHA256 == ""):
		return pqErr(ErrPQScope, "HIKYO_PQ_ROOT_FILE and HIKYO_PQ_ROOT_SHA256 must be set together")
	case s.Pinned() && s.Mode == ReleaseTrustCompat:
		return pqErr(ErrPQScope, "a pinned PQ root cannot run under HIKYO_RELEASE_TRUST=compat")
	case s.PQEvidenceDir != "" && !s.Pinned():
		return pqErr(ErrPQScope, "HIKYO_PQ_EVIDENCE_DIR needs a pinned PQ root")
	case s.ApprovedSHA256 != "" && !s.Strict():
		return pqErr(ErrPQScope, "HIKYO_RELEASE_APPROVED_SHA256 needs strict release trust")
	case s.Pinned() && releaseidentity.Digest(s.PQRootSHA256).Validate() != nil:
		return pqErr(ErrPQMalformed, "HIKYO_PQ_ROOT_SHA256 must be a lowercase SHA-256")
	}
	_, err := s.approved()
	return err
}

// ReleasePolicy is a loaded posture. The zero value is compat and admits
// everything the classical rules admit.
type ReleasePolicy struct {
	strict   bool
	pin      PQPin
	evidence string
	approved map[releaseidentity.Digest]bool
}

func LoadReleasePolicy(s ReleaseTrustSettings) (ReleasePolicy, error) {
	if err := s.Validate(); err != nil {
		return ReleasePolicy{}, err
	}
	if !s.Strict() {
		return ReleasePolicy{}, nil
	}
	approved, err := s.approved()
	if err != nil {
		return ReleasePolicy{}, err
	}
	// A mistyped evidence path would otherwise look like "no signature set" and
	// fall through to the digest gate.
	if s.PQEvidenceDir != "" {
		if info, err := os.Stat(s.PQEvidenceDir); err != nil || !info.IsDir() {
			return ReleasePolicy{}, pqErr(ErrPQScope, "HIKYO_PQ_EVIDENCE_DIR is not a readable directory")
		}
	}
	policy := ReleasePolicy{strict: true, approved: approved, evidence: s.PQEvidenceDir}
	if s.Pinned() {
		if policy.pin, err = loadPQPin(s.PQRootFile, releaseidentity.Digest(s.PQRootSHA256)); err != nil {
			return ReleasePolicy{}, err
		}
	}
	return policy, nil
}

// loadPQPin checks the fingerprint of the whole root document before anything
// in it is interpreted; the root names every key by full SHA-256, and the key
// files sit beside it.
func loadPQPin(path string, fingerprint releaseidentity.Digest) (PQPin, error) {
	directory := filepath.Dir(path)
	raw, err := readBounded(directory, filepath.Base(path))
	if err != nil {
		return PQPin{}, pqErr(ErrPQScope, "pinned PQ root is unreadable")
	}
	if releaseidentity.Hash(raw) != fingerprint {
		return PQPin{}, pqErr(ErrPQScope, "PQ root differs from the pinned fingerprint")
	}
	var root PQRoot
	if err := decodeDocument(raw, &root); err != nil {
		return PQPin{}, pqErr(ErrPQMalformed, "root")
	}
	files := map[string][]byte{}
	for _, key := range root.PQ.Recovery {
		if !releaseidentity.SafeName(key.PublicKey) {
			return PQPin{}, pqErr(ErrPQMalformed, "root key file name")
		}
		if files[key.PublicKey], err = readBounded(directory, key.PublicKey); err != nil {
			return PQPin{}, pqErr(ErrPQScope, "recovery key unavailable beside the pinned root")
		}
	}
	return NewPQPin(raw, files)
}

func readBounded(directory, name string) ([]byte, error) {
	file, err := os.OpenInRoot(directory, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, pqErr(ErrPQMalformed, "not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, MaxDocumentBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > MaxDocumentBytes {
		return nil, pqErr(ErrPQBound, "operator trust file")
	}
	return raw, nil
}

// ReleaseMark identifies one release in the sequence order. The zero value
// bounds nothing.
type ReleaseMark struct {
	Sequence uint64                 `json:"sequence"`
	Manifest releaseidentity.Digest `json:"manifest_sha256"`
}

// ReleaseAdmission is one release a caller is about to trust, after its
// unchanged classical verification.
type ReleaseAdmission struct {
	Mark        ReleaseMark
	ManifestRaw []byte
	// Snapshot, Material and Release are zero for historical keyed releases,
	// which have no PQ signer.
	Snapshot Snapshot
	Material SnapshotMaterial
	Release  VerifiedRelease
	// Installed is what the caller knows is already running; a digest approval
	// never goes below it.
	Installed ReleaseMark
	// StatePath is the sibling SnapshotFloor state file; empty remembers
	// nothing. ReadOnly reads the PQ floor but never writes it.
	StatePath string
	ReadOnly  bool
	// Preparation marks staging of a release (possibly an older one, as route or
	// source evidence). Nothing is installed by it: sequence order is enforced
	// by RecordInstall or the startup gate that later runs the release.
	Preparation bool
}

// NewReleaseAdmission describes a release verified under snapshot.
func NewReleaseAdmission(snapshot Snapshot, material SnapshotMaterial, release VerifiedRelease, manifestRaw []byte) ReleaseAdmission {
	identity := release.Identity()
	return ReleaseAdmission{Mark: ReleaseMark{Sequence: identity.Sequence, Manifest: identity.ManifestSHA256}, ManifestRaw: manifestRaw, Snapshot: snapshot, Material: material, Release: release}
}

// Admit applies strict release trust. With a PQ signature set for the release in
// the operator's evidence directory, every pinned algorithm must verify and a
// digest never overrides a failed verification. Without one (nightlies, keyed
// releases), the release manifest must match an operator-supplied digest. Neither
// path lowers or sidesteps the sequence: unless the admission is a preparation,
// nothing below the PQ-verified or installed release passes.
func (p ReleasePolicy) Admit(a ReleaseAdmission) error {
	if !p.strict {
		return nil
	}
	// The approved digest covers the release manifest, the document that carries
	// the sequence number and every artifact digest, so neither rests on a
	// classical signature. Both are read from exactly those bytes.
	var manifest struct {
		ReleaseSequence uint64 `json:"release_sequence"`
	}
	if a.Mark.Sequence < 1 || releaseidentity.Hash(a.ManifestRaw) != a.Mark.Manifest || json.Unmarshal(a.ManifestRaw, &manifest) != nil || manifest.ReleaseSequence != a.Mark.Sequence {
		return pqErr(ErrPQScope, "release identity differs from the release manifest")
	}
	floor, err := p.readFloor(a.StatePath)
	if err != nil {
		return err
	}
	if !a.Preparation {
		if err := notBelow(a.Mark, a.Installed); err != nil {
			return err
		}
	}
	if p.evidence != "" {
		set, err := readBounded(p.evidence, "releases/"+string(a.Mark.Manifest)+".sigset.json")
		if err == nil {
			return p.verifyEvidence(a, floor, set)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if !p.approved[a.Mark.Manifest] {
		return pqErr(ErrPQMissing, "no PQ signature set for release manifest "+string(a.Mark.Manifest)+"; confirm that SHA-256 through a second channel, then add it to HIKYO_RELEASE_APPROVED_SHA256")
	}
	// The floor holds no manifest digest, so at its own sequence only the
	// release already running is known not to be a substitute. That holds for a
	// preparation too: RecordInstall cannot tell the substitute apart later.
	atFloor := floor.ReleaseSequence > 0 && a.Mark.Sequence == uint64(floor.ReleaseSequence)
	if !a.Preparation && floor.above(a.Mark.Sequence) || atFloor && a.Mark != a.Installed {
		return pqErr(ErrPQRollback, "a digest cannot approve a release below, or in place of, the PQ-verified release")
	}
	return nil
}

// readFloor returns the persisted PQ floor beside statePath, zero without a pin
// or before the first PQ verification.
func (p ReleasePolicy) readFloor(statePath string) (PQFloor, error) {
	var floor PQFloor
	if statePath == "" || !p.pin.Valid() {
		return floor, nil
	}
	raw, err := os.ReadFile(PQFloorPath(statePath))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return floor, nil
	case err != nil:
		return floor, pqErr(ErrPQMalformed, "persisted PQ floor is unreadable")
	}
	if floor, err = DecodePQFloor(raw); err != nil {
		return PQFloor{}, err
	}
	return floor, floor.check(p.pin)
}

// above reports whether the PQ-verified release sequence is higher than sequence.
func (f PQFloor) above(sequence uint64) bool {
	return f.ReleaseSequence > 0 && sequence < uint64(f.ReleaseSequence)
}

// notBelow keeps progression sequence-only: nothing lower than bound, and
// nothing else at its sequence. The identical release (a restart) passes.
func notBelow(mark, bound ReleaseMark) error {
	if mark.Sequence < bound.Sequence || (mark.Sequence == bound.Sequence && mark.Manifest != bound.Manifest) {
		return pqErr(ErrPQRollback, "release is below, or differs at the sequence of, the installed release")
	}
	return nil
}

// RecordInstall is called, after Admit, by a path that replaces the running
// executable. Under strict trust it refuses to move below, or sideways from,
// the last release installed this way, and remembers the new one.
func (p ReleasePolicy) RecordInstall(mark ReleaseMark, statePath string) error {
	if !p.strict {
		return nil
	}
	if statePath == "" || mark.Sequence < 1 || mark.Manifest.Validate() != nil {
		return pqErr(ErrPQScope, "installed release identity")
	}
	floor, err := p.readFloor(statePath)
	if err != nil {
		return err
	}
	if floor.above(mark.Sequence) {
		return pqErr(ErrPQRollback, "release is below the PQ-verified sequence")
	}
	path := filepath.Join(filepath.Dir(statePath), strings.TrimSuffix(filepath.Base(statePath), ".json")+"-installed.json")
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		var previous ReleaseMark
		if len(raw) > 1024 || definitions.DecodeStrict(raw, &previous) != nil || previous.Sequence < 1 || previous.Manifest.Validate() != nil {
			return pqErr(ErrPQMalformed, "persisted installed release")
		}
		if err := notBelow(mark, previous); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return pqErr(ErrPQMalformed, "persisted installed release is unreadable")
	}
	if raw, err = json.Marshal(mark, jsonwire.Stable); err != nil {
		return err
	}
	return writeStateFile(path, append(raw, '\n'))
}

// verifyEvidence runs the whole PQ chain from the operator's evidence
// directory: keyset.json, keyset.sigset.json, keys/<file>,
// snapshots/<metadata SHA-256>/<document>.sigset.json and
// releases/<manifest SHA-256>.sigset.json.
func (p ReleasePolicy) verifyEvidence(a ReleaseAdmission, floor PQFloor, manifestSet []byte) error {
	if !a.Snapshot.Valid() || !a.Release.Valid() {
		return pqErr(ErrPQScope, "no PQ signer exists for this release")
	}
	var failure error
	read := func(name string) []byte {
		raw, err := readBounded(p.evidence, name)
		if err != nil && failure == nil {
			failure = pqErr(ErrPQMissing, "PQ evidence file "+name)
		}
		return raw
	}
	sets := PQSnapshotSets{Keyset: read("keyset.json"), KeysetSet: read("keyset.sigset.json"), KeyFiles: map[string][]byte{}}
	snapshot := "snapshots/" + string(releaseidentity.Hash(a.Material.Metadata)) + "/"
	sets.MetadataSet, sets.CatalogSet = read(snapshot+"metadata.sigset.json"), read(snapshot+"catalog.sigset.json")
	if len(a.Material.StablePolicy) > 0 {
		sets.StablePolicySet = read(snapshot + "stable-policy.sigset.json")
	}
	if a.Material.NightlyPolicy != nil {
		sets.NightlyPolicySet = read(snapshot + "nightly-policy.sigset.json")
	}
	var keyset PQKeyset
	if failure == nil && (decodeDocument(sets.Keyset, &keyset) != nil || len(keyset.Keys) > 64) {
		failure = pqErr(ErrPQMalformed, "keyset")
	}
	// Return before the loop: an oversized keyset must not drive key file reads.
	if failure != nil {
		return failure
	}
	for _, key := range keyset.Keys {
		if !releaseidentity.SafeName(key.PublicKey) {
			return pqErr(ErrPQMalformed, "keyset key file name")
		}
		sets.KeyFiles[key.PublicKey] = read("keys/" + key.PublicKey)
	}
	if failure != nil {
		return failure
	}
	persist := func(next PQFloor) error {
		if a.StatePath == "" || a.ReadOnly || next.zero() {
			return nil
		}
		// shortcut: a prepared older release may verify below the persisted release
		// sequence; keep the highest. Needs a locked read-modify-write if two
		// processes ever share one state directory without the caller's lock.
		if floor.ReleaseSequence > next.ReleaseSequence {
			next.ReleaseSequence, next.ReleasePin = floor.ReleaseSequence, floor.ReleasePin
		}
		raw, err := EncodePQFloor(next)
		if err != nil {
			return err
		}
		return writeStateFile(PQFloorPath(a.StatePath), raw)
	}
	verified, next, err := VerifyPQSnapshot(p.pin, a.Snapshot, a.Material, sets, floor)
	if err != nil {
		// A keyset that verified before a later refusal is authority on its own.
		return errors.Join(err, persist(next))
	}
	stage := next
	if a.Preparation {
		stage.ReleaseSequence, stage.ReleasePin = 0, ""
	}
	released, err := VerifyPQRelease(p.pin, verified, a.Snapshot, a.Release, a.ManifestRaw, manifestSet, stage)
	if err != nil {
		return errors.Join(err, persist(next))
	}
	return persist(released)
}

func writeStateFile(path string, raw []byte) (err error) {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".release-trust-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temporary.Name()) }() // gone after the rename
	_, writeErr := temporary.Write(raw)
	if err := errors.Join(temporary.Chmod(0o600), writeErr, temporary.Sync(), temporary.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	return filedurability.SyncDirectory(filepath.Dir(path))
}
