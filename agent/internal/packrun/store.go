package packrun

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/codex666-cenotaph/rmmagic/shared/packbundle"
)

// BundleFile in the agent state dir keeps the last verified bundle, so
// monitors resume after a restart before the server is reachable. It is
// written 0600 in the root-only state dir and verified again on load.
const BundleFile = "packs-bundle.json"

type storedBundle struct {
	Envelope packbundle.Envelope `json:"envelope"`
	// LastIssuedMs is the issued-at of the newest bundle accepted, kept
	// so an older bundle is refused after a restart too.
	LastIssuedMs int64 `json:"last_issued_ms"`
}

func (r *Runner) path() string {
	if r.StateDir == "" {
		return ""
	}
	return filepath.Join(r.StateDir, BundleFile)
}

func (r *Runner) save(env packbundle.Envelope, issuedMs int64) error {
	p := r.path()
	if p == "" {
		return nil
	}
	raw, err := json.Marshal(storedBundle{Envelope: env, LastIssuedMs: issuedMs})
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	// WriteFile keeps the mode of an existing file; make sure.
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (r *Runner) load() (*storedBundle, error) {
	p := r.path()
	if p == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st storedBundle
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}
