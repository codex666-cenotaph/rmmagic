package runner

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/collector/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/collector/internal/redfish"
	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/hardware"
)

type fakeServer struct {
	mu      sync.Mutex
	targets []hardware.Target
	posted  [][]hardware.Snapshot
}

func (f *fakeServer) Targets(context.Context) ([]hardware.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hardware.Target(nil), f.targets...), nil
}

func (f *fakeServer) PostSnapshots(_ context.Context, s []hardware.Snapshot) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, s)
	return nil
}

func TestRunner(t *testing.T) {
	var requests atomic.Int32
	var mu sync.Mutex
	var gotPassword string
	bmc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method == "POST" {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotPassword = string(b)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer bmc.Close()
	addr := strings.TrimPrefix(bmc.URL, "https://")
	fp := redfish.FingerprintOf(bmc.Certificate().Raw)

	id, err := identity.New("https://rmm.example")
	if err != nil {
		t.Fatal(err)
	}
	id.CollectorID, id.TenantID = "c-1", "tenant-1"
	sealed, _ := credbox.Seal(id.BoxPub, credbox.PurposeBMCPassword, hardware.PasswordAD("tenant-1", "c-1", "t1"), []byte("pw-from-server"))

	srv := &fakeServer{targets: []hardware.Target{
		{ID: "t1", Name: "ilo-new", Address: addr, PollIntervalS: 60},
	}}
	r := &Runner{Server: srv, ID: id, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.PollDue(ctx, now)
	if len(srv.posted) != 1 || len(srv.posted[0]) != 1 {
		t.Fatalf("posted: %+v", srv.posted)
	}
	s := srv.posted[0][0]
	if s.TargetID != "t1" || s.ObservedFingerprint != fp || !strings.Contains(s.Error, "not pinned") {
		t.Fatalf("unpinned snapshot: %+v", s)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d HTTP requests sent to an unpinned BMC", n)
	}
	// Not due again before its interval.
	r.PollDue(ctx, now.Add(30*time.Second))
	if len(srv.posted) != 1 {
		t.Fatalf("polled before the interval: %d uploads", len(srv.posted))
	}

	// Pinned with credentials: the opened password reaches the BMC login.
	srv.targets = []hardware.Target{{ID: "t1", Name: "ilo-new", Address: addr, PollIntervalS: 60,
		TLSFingerprint: fp, Username: "rmm-monitor", PasswordBox: base64.StdEncoding.EncodeToString(sealed)}}
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	r.PollDue(ctx, now.Add(61*time.Second))
	s = srv.posted[1][0]
	if !strings.Contains(s.Error, "login refused") || s.ObservedFingerprint != fp {
		t.Fatalf("pinned snapshot: %+v", s)
	}
	mu.Lock()
	if !strings.Contains(gotPassword, "pw-from-server") {
		t.Fatalf("login body = %q", gotPassword)
	}
	mu.Unlock()

	// Removed on the server: no more polls.
	srv.targets = nil
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	r.PollDue(ctx, now.Add(time.Hour))
	if len(srv.posted) != 2 {
		t.Fatalf("removed target still polled")
	}
}
