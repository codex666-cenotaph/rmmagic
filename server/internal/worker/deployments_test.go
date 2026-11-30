package worker

import (
	"testing"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestDetectionMatches(t *testing.T) {
	have := []string{"screenconnect client (4b2e9c1f0a7d3e65)", "dnscache", "nginx"}
	cases := []struct {
		det  store.AppDetection
		want bool
	}{
		{store.AppDetection{Method: store.DetectServiceContains, Names: []string{"ScreenConnect Client"}}, true},
		{store.AppDetection{Method: store.DetectPackageContains, Names: []string{"screenconnect", "nginx"}}, true},
		{store.AppDetection{Method: store.DetectPackageContains, Names: []string{"screenconnect", "teamviewer"}}, false},
		{store.AppDetection{Method: store.DetectPackageName, Names: []string{"NGINX"}}, true},
		{store.AppDetection{Method: store.DetectPackageName, Names: []string{"screenconnect"}}, false}, // exact only
	}
	for i, c := range cases {
		if got := detectionMatches(have, c.det); got != c.want {
			t.Errorf("case %d: got %v want %v", i, got, c.want)
		}
	}
}
