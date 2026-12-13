package api

import (
	"net/http"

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
