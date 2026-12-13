package api

import (
	"net/http"

	"github.com/codex666-cenotaph/rmmagic/server/internal/changelog"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// handleVersion reports the build this server runs (docs/RELEASING.md), for
// the portal's user menu. Signed-in users only: the version tells an
// attacker which fixes a server lacks.
func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":  version.Version,
		"commit":   version.Commit,
		"channel":  version.Channel(version.Version),
		"protocol": version.ProtocolVersion,
	})
}

// handleVersionChanges lists the commits behind the running build, newest
// first, for the portal's version page. Signed-in users only, like
// handleVersion. A build without a change list (scripts/changelog.sh did
// not run) answers with available false.
func (s *Server) handleVersionChanges(w http.ResponseWriter, r *http.Request) {
	l, err := changelog.Get()
	if err != nil {
		s.Log.ErrorContext(r.Context(), "change list in this build is unreadable", "err", err)
	}
	resp := map[string]any{
		"version":   version.Version,
		"commit":    version.Commit,
		"channel":   version.Channel(version.Version),
		"available": l != nil,
		"commits":   []changelog.Commit{},
	}
	if l != nil {
		resp["head"] = l.Head
		resp["generated_at"] = l.GeneratedAt
		resp["commits"] = l.Commits
	}
	writeJSON(w, http.StatusOK, resp)
}
