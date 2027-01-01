package app

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// This adapter runs signed intermediate health checks on loopback only. The
// final image's health gate runs in this process without starting its workers.
// InstallBinary intentionally selects a child path, never replaces the image.
type unattendedProcessHost struct {
	cfg       *config.Config
	root      []byte
	directory string
	target    selfupdate.PreparedNightly
	options   UnattendedUpgradeOptions
	candidate string
	command   *exec.Cmd
	done      chan error
	logPath   string
}

func (h *unattendedProcessHost) FenceAndStop(ctx context.Context) error {
	if h.command == nil {
		return nil
	}
	command, done := h.command, h.done
	h.command, h.done = nil, nil
	defer os.Remove(h.logPath)
	_ = command.Process.Signal(os.Interrupt)
	stop, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case <-done:
		return nil
	case <-stop.Done():
		_ = command.Process.Kill()
		<-done
		return nil
	}
}

func (h *unattendedProcessHost) Migrate(ctx context.Context, candidate string, evidence hostupgrade.RuntimeEvidence) ([]byte, error) {
	if h.options.Progress != nil {
		h.options.Progress("migration")
	}
	applyUnattendedEvidence(h.cfg, evidence)
	command, closeCredential, err := h.child(ctx, candidate, "migrate")
	if err != nil {
		return nil, err
	}
	defer closeCredential()
	// The child's output can name configuration and row values, so as on the
	// host route it goes to a private file, never to the log.
	var output tailBuffer
	command.Stdout, command.Stderr = io.Discard, &output
	// An earlier run's output must never be read as this one's.
	path := filepath.Join(h.directory, migrationErrorFile)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove the earlier migration output: %w", err)
	}
	if err := command.Run(); err != nil {
		if writeErr := writeAutomaticFile(path, output, 0600); writeErr != nil {
			return nil, fmt.Errorf("authenticated migration candidate failed: %w (its error output could not be saved: %w)", err, writeErr)
		}
		return nil, fmt.Errorf("authenticated migration candidate failed: %w; its error output is in %s", err, path)
	}
	return nil, nil
}

// migrationErrorFile sits beside the journal.
const migrationErrorFile = "migration-error.log"

// tailBuffer keeps the end of a stream, where a failing command says why.
type tailBuffer []byte

func (b *tailBuffer) Write(p []byte) (int, error) {
	const limit = 64 << 10
	*b = append(*b, p...)
	if extra := len(*b) - limit; extra > 0 {
		*b = (*b)[extra:]
	}
	return len(p), nil
}

func (h *unattendedProcessHost) InstallBinary(_ context.Context, candidate, digest string) error {
	actual, err := fileDigest(candidate)
	if err != nil || strings.TrimPrefix(actual, "sha256:") != digest {
		return errors.New("candidate executable differs from authenticated payload")
	}
	h.candidate = candidate
	return nil
}

func (h *unattendedProcessHost) ConfigureRuntime(_ context.Context, evidence hostupgrade.RuntimeEvidence) error {
	applyUnattendedEvidence(h.cfg, evidence)
	return nil
}

// Complete records the image before the journal says "complete": the restore commands
// go by that record, and nothing could correct it once the database is lost.
func (h *unattendedProcessHost) Complete(context.Context) error {
	image := h.target
	image.BundleDirectory = h.cfg.Upgrade.BundleDirectory
	return recordUnattendedImage(h.directory, image)
}
func (h *unattendedProcessHost) PrunePublic(hostupgrade.RuntimeEvidence) error { return nil }

func (h *unattendedProcessHost) StartCandidate(ctx context.Context, digest string, final bool, timeout time.Duration) error {
	if h.options.Progress != nil {
		h.options.Progress("health-check")
	}
	if final {
		_, err := databaseGate(ctx, h.cfg, h.root, upgradegate.Boot)
		return err
	}
	actual, err := fileDigest(h.candidate)
	if err != nil || strings.TrimPrefix(actual, "sha256:") != digest || h.command != nil {
		return errors.New("intermediate candidate is not a verified stopped executable")
	}
	command, closeCredential, err := h.child(ctx, h.candidate, "server", "--auto-migrate=false", "--listen=localhost:0", "--operational-listen=127.0.0.1:0")
	if err != nil {
		return err
	}
	defer closeCredential()
	log, err := os.CreateTemp(h.directory, "candidate-*.log")
	if err != nil {
		return err
	}
	defer log.Close()
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		os.Remove(log.Name())
		return err
	}
	h.command, h.done, h.logPath = command, make(chan error, 1), log.Name()
	done := h.done
	go func() { done <- command.Wait() }()
	check, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	for {
		select {
		case err := <-done:
			h.command, h.done = nil, nil
			return fmt.Errorf("intermediate health candidate exited: %w", err)
		case <-check.Done():
			return errors.New("intermediate health candidate did not prove readiness before timeout")
		case <-ticker.C:
			info, err := log.Stat()
			if err != nil {
				return err
			}
			if info.Size() > 1<<20 {
				return errors.New("intermediate health candidate log exceeds bound")
			}
			raw, err := io.ReadAll(io.NewSectionReader(log, 0, info.Size()))
			if err != nil {
				return err
			}
			for _, line := range bytes.Split(raw, []byte("\n")) {
				var event struct {
					Message     string `json:"msg"`
					Operational string `json:"operational_addr"`
				}
				if json.Unmarshal(line, &event) != nil || !strings.HasPrefix(event.Message, "maintenance active;") || !strings.HasPrefix(event.Operational, "127.0.0.1:") {
					continue
				}
				all := true
				for path, expected := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusServiceUnavailable} {
					request, err := http.NewRequestWithContext(check, http.MethodGet, "http://"+event.Operational+path, nil)
					if err != nil {
						return err
					}
					response, err := client.Do(request)
					if err != nil {
						all = false
						break
					}
					response.Body.Close()
					if response.StatusCode != expected {
						all = false
						break
					}
				}
				if all {
					return nil
				}
			}
		}
	}
}

func (h *unattendedProcessHost) child(ctx context.Context, executable string, args ...string) (*exec.Cmd, func(), error) {
	credential, credentialPath, err := unattendedRootCredential(h.cfg, h.root)
	if err != nil {
		return nil, nil, err
	}
	closeCredential := func() {
		if credential != nil {
			credential.Close()
		}
	}
	values := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.HasPrefix(key, "HIKYO_UPGRADE_") || key == "HIKYO_ROOT_KEY" || key == "HIKYO_ROOT_KEY_FILE" {
			continue
		}
		values[key] = value
	}
	values["HIKYO_DB"] = h.cfg.Store.DSN
	if h.cfg.Store.Engine == config.EngineSQLite {
		values["HIKYO_DB"] = "sqlite:" + h.cfg.Store.Path
	}
	values["HIKYO_UPGRADE_BUNDLE"], values["HIKYO_UPGRADE_STATE_DIR"] = h.cfg.Upgrade.BundleDirectory, h.cfg.Upgrade.StateDirectory
	values["HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY"] = h.cfg.Upgrade.OperatorPublicKeyFile
	values["HIKYO_UPGRADE_TARGET_MANIFEST"] = h.cfg.Upgrade.TargetManifestSHA256
	values["HIKYO_UPGRADE_EVIDENCE"], values["HIKYO_UPGRADE_BACKUP"] = h.cfg.Upgrade.EvidenceDirectory, h.cfg.Upgrade.CiphertextPath
	maps.Copy(values, h.cfg.Upgrade.PolicyEnvironment())
	values["HIKYO_ROOT_KEY_FILE"] = credentialPath
	command := exec.CommandContext(ctx, executable, args...)
	if credential != nil {
		command.ExtraFiles = []*os.File{credential}
	}
	for key, value := range values {
		command.Env = append(command.Env, key+"="+value)
	}
	return command, closeCredential, nil
}
