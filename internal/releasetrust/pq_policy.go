package releasetrust

// The operator's own release trust posture (DEC-14 amended). Install, update
// and startup paths call Admit on every release they are about to trust, in
// addition to the unchanged classical verification. Nothing here is read from a
// release, a bundle or the trust channel: the PQ anchor is a local file the
// operator pinned by fingerprint.

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/gofrs/flock"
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

// NotWeakerThan reports why a coordinator under s must not replace a server
// under server: s would accept a release on less than the server demands. It
// compares what applies, so an unset value and an explicit default are equal,
// and a coordinator stricter than the server passes. Root and evidence paths are
// local to each side and are not compared.
func (s ReleaseTrustSettings) NotWeakerThan(server ReleaseTrustSettings) error {
	if err := server.Validate(); err != nil {
		return fmt.Errorf("the server's release trust settings are invalid: %w", err)
	}
	if err := s.Validate(); err != nil {
		return fmt.Errorf("the coordinator's release trust settings are invalid: %w", err)
	}
	if !server.Strict() {
		return nil
	}
	own, err := s.approved()
	if err != nil {
		return err
	}
	theirs, err := server.approved()
	if err != nil {
		return err
	}
	unknown := 0
	for digest := range own {
		if !theirs[digest] {
			unknown++
		}
	}
	var change string
	switch {
	case !server.Pinned() && !s.Strict():
		change = "set HIKYO_RELEASE_TRUST to strict for the coordinator"
	case server.Pinned() && !s.Strict():
		// Pinning alone would be refused beside a stated compat.
		change = "set HIKYO_RELEASE_TRUST to strict for the coordinator and pin the server's PQ root with HIKYO_PQ_ROOT_FILE and HIKYO_PQ_ROOT_SHA256"
	case server.Pinned() && !s.Pinned():
		change = "pin the server's PQ root for the coordinator with HIKYO_PQ_ROOT_FILE and HIKYO_PQ_ROOT_SHA256"
	case server.Pinned() && s.PQRootSHA256 != server.PQRootSHA256:
		change = "the PQ root pins differ; pin the same root on both sides"
	case unknown > 0:
		change = fmt.Sprintf("the coordinator approves %d release digest(s) the server does not; add them to HIKYO_RELEASE_APPROVED_SHA256 on the server or remove them from the coordinator", unknown)
	default:
		return nil
	}
	return fmt.Errorf("the coordinator is weaker than the server (server: %s; coordinator: %s): %s", server.describe(len(theirs)), s.describe(len(own)), change)
}

// describe names a posture for the operator. A pin is shortened to tell two
// apart; the public maintenance status redacts long tokens.
func (s ReleaseTrustSettings) describe(approved int) string {
	if !s.Strict() {
		return ReleaseTrustCompat
	}
	pin := "no PQ root"
	if s.Pinned() {
		pin = "PQ root " + s.PQRootSHA256[:12]
	}
	return fmt.Sprintf("%s, %s, %d approved digest(s)", ReleaseTrustStrict, pin, approved)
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
			return p.verifyEvidence(a, set)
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

// installedMarkPath is the sibling of statePath that RecordInstall keeps.
// install/install.sh.in and install/upgrade-nightly.sh know it by this name.
func installedMarkPath(statePath string) string {
	return filepath.Join(filepath.Dir(statePath), strings.TrimSuffix(filepath.Base(statePath), ".json")+"-installed.json")
}

// RootStateDirectory is where `sudo hikyo upgrade` records and where the
// nightly bridge always looks. Fixed, so that the HOME or HIKYO_STATE_DIR kept
// by sudo cannot move it. A variable only so that tests can point it elsewhere.
var RootStateDirectory = "/root/.local/state/hikyo"

// InstallsAsRoot reports whether installs also take the root lock. Linux only:
// there is no `hikyo upgrade`, and no writable /root, elsewhere. A variable
// only so that tests can set it.
var InstallsAsRoot = func() bool { return runtime.GOOS == "linux" && os.Geteuid() == 0 }

// LockInstall excludes every other writer of the installed-release mark beside
// statePath, install.sh included. A path that replaces an executable holds it
// from before RecordInstall until the replacement is done, so that two runs
// cannot leave the mark and the executable disagreeing. As root it also takes
// the lock in RootStateDirectory, so that `sudo hikyo update` with a kept HOME
// excludes `sudo hikyo upgrade`; the root lock always comes first. It does not
// wait, so it cannot deadlock, and under compat, where nothing is recorded, it
// locks nothing.
func (p ReleasePolicy) LockInstall(statePath string) (unlock func() error, err error) {
	var held []*flock.Flock
	unlock = func() (err error) {
		for _, lock := range slices.Backward(held) {
			err = errors.Join(err, lock.Unlock())
		}
		return err
	}
	if !p.strict {
		return unlock, nil
	}
	paths := []string{installLockPath(statePath)}
	if InstallsAsRoot() {
		paths = []string{installLockPath(filepath.Join(RootStateDirectory, "release-trust.json")), paths[0]}
	}
	var files []fs.FileInfo
	for _, path := range paths {
		lock, err := stateLock(path)
		if err != nil {
			return nil, errors.Join(err, unlock())
		}
		file, err := os.Stat(path)
		if err != nil {
			return nil, errors.Join(err, unlock())
		}
		// Root's state directory under another spelling: locking it twice would
		// refuse this very run.
		if slices.ContainsFunc(files, func(held fs.FileInfo) bool { return os.SameFile(held, file) }) {
			continue
		}
		files = append(files, file)
		locked, err := lock.TryLock()
		if err != nil || !locked {
			if err == nil {
				err = errors.New("another Hikyo process is installing a release")
			}
			return nil, errors.Join(err, unlock())
		}
		held = append(held, lock)
	}
	return unlock, nil
}

func installLockPath(statePath string) string {
	return strings.TrimSuffix(installedMarkPath(statePath), ".json") + ".lock"
}

// stateLock prepares a lock file only its owner can open, so that no other
// local user can hold it and block every install.
func stateLock(path string) (*flock.Flock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(file.Chmod(0o600), file.Close()); err != nil {
		return nil, err
	}
	return flock.New(path), nil
}

// RecordInstall is called, after Admit and under LockInstall, by a path that
// replaces the running executable. Under strict trust it refuses to move below, or sideways from,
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
	path := installedMarkPath(statePath)
	previous, err := readMark(path, "installed release")
	if err != nil {
		return err
	}
	if err := notBelow(mark, previous); err != nil {
		return err
	}
	// The floor holds no manifest digest. At its sequence only the release
	// already installed, or the one PQ verification named there, is recorded.
	if mark != previous && floor.ReleaseSequence > 0 && mark.Sequence == uint64(floor.ReleaseSequence) {
		verified, err := readMark(verifiedReleasePath(statePath), "PQ-verified release")
		if err != nil {
			return err
		}
		if mark != verified {
			return pqErr(ErrPQRollback, "release is not the PQ-verified release at its sequence")
		}
	}
	if err := writeMark(path, mark); err != nil {
		return err
	}
	// The state directory may be new: its entry must survive a crash too.
	ancestry, err := filedurability.DirectoryAncestry(filepath.Dir(path))
	if err != nil {
		return err
	}
	// Every ancestor: an earlier run may have created one and failed here.
	for _, ancestor := range ancestry[1:] {
		err := syncDirectory(ancestor)
		if errors.Is(err, fs.ErrPermission) {
			// An unreadable parent (a 0711 /home) may hold the new entry too:
			// flush everything instead, as install.sh does.
			err = syncFilesystems()
		}
		if err != nil {
			return fmt.Errorf("make the installed-release record durable: %w", err)
		}
	}
	return nil
}

// RecordAdmittedInstall is RecordInstall for a caller that holds the release
// material but did not verify it against this state directory. A floor written
// before the verified-release record existed names no manifest, so a refusal
// there is settled by PQ verification of this release; a digest approval never
// passes at the floor sequence.
func (p ReleasePolicy) RecordAdmittedInstall(a ReleaseAdmission, statePath string) error {
	refusal := p.RecordInstall(a.Mark, statePath)
	if !errors.Is(refusal, ErrPQRollback) {
		return refusal
	}
	verified, err := readMark(verifiedReleasePath(statePath), "PQ-verified release")
	if err != nil || verified != (ReleaseMark{}) {
		return errors.Join(refusal, err)
	}
	a.StatePath, a.Installed, a.ReadOnly, a.Preparation = statePath, ReleaseMark{}, false, false
	if err := p.Admit(a); err != nil {
		return errors.Join(refusal, err)
	}
	return p.RecordInstall(a.Mark, statePath)
}

var (
	syncDirectory   = filedurability.SyncDirectory
	syncFilesystems = filedurability.SyncFilesystems
)

// verifiedReleasePath names the sibling of the PQ floor that holds the release
// whose verification last reached the release stage.
func verifiedReleasePath(statePath string) string {
	return strings.TrimSuffix(PQFloorPath(statePath), ".json") + "-release.json"
}

// readMark returns the zero mark when the file does not exist.
func readMark(path, what string) (ReleaseMark, error) {
	var mark ReleaseMark
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return mark, nil
	case err != nil:
		return mark, pqErr(ErrPQMalformed, "persisted "+what+" is unreadable")
	}
	if len(raw) > 1024 || definitions.DecodeStrict(raw, &mark) != nil || mark.Sequence < 1 || mark.Manifest.Validate() != nil {
		return ReleaseMark{}, pqErr(ErrPQMalformed, "persisted "+what)
	}
	return mark, nil
}

func writeMark(path string, mark ReleaseMark) error {
	raw, err := json.Marshal(mark, jsonwire.Stable)
	if err != nil {
		return err
	}
	return writeStateFile(path, append(raw, '\n'))
}

// verifyEvidence runs the whole PQ chain from the operator's evidence
// directory: keyset.json, keyset.sigset.json, keys/<file>,
// snapshots/<metadata SHA-256>/<document>.sigset.json and
// releases/<manifest SHA-256>.sigset.json.
func (p ReleasePolicy) verifyEvidence(a ReleaseAdmission, manifestSet []byte) (err error) {
	if !a.Snapshot.Valid() || !a.Release.Valid() {
		return pqErr(ErrPQScope, "no PQ signer exists for this release")
	}
	// The floor is read, verified against and replaced as one step.
	if a.StatePath != "" && !a.ReadOnly {
		lock, lockErr := stateLock(PQFloorPath(a.StatePath) + ".lock")
		if lockErr == nil {
			lockErr = lock.Lock()
		}
		if lockErr != nil {
			return pqErr(ErrPQMalformed, "persisted PQ floor cannot be locked")
		}
		defer func() { err = errors.Join(err, lock.Unlock()) }()
	}
	floor, err := p.readFloor(a.StatePath)
	if err != nil {
		return err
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
		// A prepared older release may verify below the persisted release
		// sequence; keep the highest.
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
	// Before the floor, so RecordInstall never sees the new floor without it.
	if a.StatePath != "" && !a.ReadOnly {
		name := !a.Preparation
		// A preparation names its release too when that release is, or raises,
		// the floor: it could not be installed otherwise. It never renames one.
		if !name && !floor.above(a.Mark.Sequence) {
			previous, err := readMark(verifiedReleasePath(a.StatePath), "PQ-verified release")
			if err != nil {
				return err
			}
			name = a.Mark.Sequence > previous.Sequence
		}
		if name {
			if err := writeMark(verifiedReleasePath(a.StatePath), a.Mark); err != nil {
				return err
			}
		}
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
