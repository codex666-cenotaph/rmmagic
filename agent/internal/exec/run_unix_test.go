//go:build !windows

package exec_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentexec "github.com/codex666-cenotaph/rmmagic/agent/internal/exec"
)

// A timeout kills the whole process group: a background child the script
// started does not survive it, and Run returns promptly.
func TestRunTimeoutKillsProcessGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	body := "(sleep 3; touch " + marker + ") &\nsleep 30\n"
	start := time.Now()
	r := agentexec.Run(context.Background(), agentexec.Options{
		Spec: agentexec.ScriptSpec{Language: "bash", Body: body}, Timeout: time.Second})
	if !errors.Is(r.Err, context.DeadlineExceeded) {
		t.Fatalf("want timeout, got err=%v exit=%d", r.Err, r.ExitCode)
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Fatalf("Run took %s after the timeout", d)
	}
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a child of the script survived the timeout")
	}
}

// Output past the cap is dropped while it is produced; stdout and stderr
// are separate when asked.
func TestRunCapAndSeparate(t *testing.T) {
	r := agentexec.Run(context.Background(), agentexec.Options{
		Spec:      agentexec.ScriptSpec{Language: "bash", Body: "head -c 200000 /dev/zero | tr '\\0' x; echo oops >&2"},
		Timeout:   10 * time.Second,
		OutputCap: 1000,
		Separate:  true,
	})
	if r.Err != nil || r.ExitCode != 0 {
		t.Fatalf("err=%v exit=%d", r.Err, r.ExitCode)
	}
	if len(r.Output) != 1000 || !r.Truncated || strings.Contains(string(r.Output), "oops") {
		t.Fatalf("stdout: %d bytes, truncated=%v", len(r.Output), r.Truncated)
	}
	if strings.TrimSpace(string(r.Stderr)) != "oops" {
		t.Fatalf("stderr: %q", r.Stderr)
	}
}
