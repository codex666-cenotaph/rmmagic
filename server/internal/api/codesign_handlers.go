package api

import (
	"context"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/authenticode"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// codesignCache memoises Authenticode inspection by binary sha256: release
// binaries are immutable, so a result never goes stale.
var codesignCache sync.Map // sha256 hex -> codesignResult

type codesignResult struct {
	info authenticode.Info
	err  string
}

type codesignReleaseJSON struct {
	ReleaseID uuid.UUID `json:"release_id"`
	Version   string    `json:"version"`
	Channel   string    `json:"channel"`
	OS        string    `json:"os"`
	Arch      string    `json:"arch"`
	CreatedAt time.Time `json:"created_at"`
	SHA256    string    `json:"sha256"`
	// Status: signed | unsigned | invalid | external | error
	Status       string             `json:"status"`
	Error        string             `json:"error,omitempty"`
	Authenticode *authenticode.Info `json:"authenticode,omitempty"`
}

// handleCodesignStatus reports the Authenticode signature of the Windows
// agent installers actually handed out: the newest downloadable Windows
// release per channel/arch. Read-only: signing itself is configured on the
// server host (deploy.sh --setup-codesign), never through the API.
func (s *Server) handleCodesignStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var releases []store.AgentRelease
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		releases, err = store.ListReleases(ctx, tx, "")
		return err
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}

	// Newest-first list: keep the first downloadable one per channel/arch.
	seen := map[string]bool{}
	var pick []store.AgentRelease
	for _, rel := range releases {
		if rel.OS != "windows" || (rel.StorageKey == "" && rel.URL == "") {
			continue
		}
		k := rel.Channel + "/" + rel.Arch
		if !seen[k] {
			seen[k] = true
			pick = append(pick, rel)
		}
	}
	sort.SliceStable(pick, func(i, j int) bool {
		if pick[i].Channel != pick[j].Channel {
			return pick[i].Channel == "stable" // stable first
		}
		return pick[i].Arch < pick[j].Arch
	})

	out := make([]codesignReleaseJSON, 0, len(pick))
	for _, rel := range pick {
		out = append(out, s.inspectRelease(ctx, rel))
	}
	writeJSON(w, http.StatusOK, map[string]any{"releases": out})
}

func (s *Server) inspectRelease(ctx context.Context, rel store.AgentRelease) codesignReleaseJSON {
	res := codesignReleaseJSON{
		ReleaseID: rel.ID, Version: rel.Version, Channel: rel.Channel, OS: rel.OS,
		Arch: rel.Arch, CreatedAt: rel.CreatedAt, SHA256: rel.SHA256,
	}
	if rel.StorageKey == "" {
		res.Status = "external"
		res.Error = "hosted externally; the server can't inspect it"
		return res
	}
	if v, ok := codesignCache.Load(rel.SHA256); ok {
		return applyResult(res, v.(codesignResult))
	}
	if s.Blobs == nil {
		res.Status, res.Error = "error", "release storage not configured"
		return res
	}
	rc, _, err := s.Blobs.Get(ctx, rel.StorageKey)
	if err != nil {
		s.Log.Error("codesign: read release blob", "release_id", rel.ID, "error", err)
		res.Status, res.Error = "error", "could not read the release binary"
		return res
	}
	data, err := io.ReadAll(io.LimitReader(rc, maxReleaseUpload+1))
	rc.Close()
	if err != nil {
		res.Status, res.Error = "error", "could not read the release binary"
		return res
	}
	var cr codesignResult
	cr.info, err = authenticode.Inspect(data)
	if err != nil {
		cr.err = err.Error()
	}
	codesignCache.Store(rel.SHA256, cr)
	return applyResult(res, cr)
}

func applyResult(res codesignReleaseJSON, cr codesignResult) codesignReleaseJSON {
	info := cr.info
	switch {
	case cr.err != "":
		res.Status, res.Error = "error", cr.err
	case !info.Signed:
		res.Status = "unsigned"
	case !info.IntegrityOK:
		res.Status, res.Error = "invalid", info.IntegrityError
	default:
		res.Status = "signed"
	}
	if info.Signed {
		res.Authenticode = &info
	}
	return res
}
