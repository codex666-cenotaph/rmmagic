package api

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
)

func TestJudgeScriptRun(t *testing.T) {
	m := &packs.Monitor{ID: "q", Source: packs.SourceScript, IntervalS: 60, TimeoutS: 20,
		Values: []packs.ValueSpec{{Name: "depth", Type: packs.ValueNumber}}}
	zero, two := 0, 2
	for _, c := range []struct {
		name      string
		timedOut  bool
		truncated bool
		exit      *int
		agentErr  string
		stdout    string
		wantErr   string
	}{
		{"ok", false, false, &zero, "", `{"values":{"depth":3}}` + "\n", ""},
		{"timeout", true, false, nil, "", "", "timed out after 20s"},
		{"exec failure", false, false, nil, "exec: \"powershell\": not found", "", "could not run"},
		{"no exit", false, false, nil, "", "{}", "no exit code"},
		{"exit", false, false, &two, "", `{"values":{"depth":3}}`, "exit code 2"},
		{"truncated", false, true, &zero, "", `{"values":{"depth":3}}`, "larger than"},
		{"not json", false, false, &zero, "", "depth=3", "not the monitor JSON"},
		{"undeclared", false, false, &zero, "", `{"values":{"other":3}}`, "undeclared"},
		{"wrong type", false, false, &zero, "", `{"values":{"depth":"3"}}`, "must be a number"},
		{"instances", false, false, &zero, "", `{"instances":[{"name":"a","values":{"depth":1}}]}`, "no instances"},
	} {
		errMsg, out := judgeScriptRun(m, c.timedOut, c.truncated, c.exit, c.agentErr, []byte(c.stdout))
		if c.wantErr == "" {
			if errMsg != "" || len(out) == 0 {
				t.Errorf("%s: err=%q out=%s", c.name, errMsg, out)
			}
			continue
		}
		if !strings.Contains(errMsg, c.wantErr) || out != nil {
			t.Errorf("%s: err=%q out=%s, want %q", c.name, errMsg, out, c.wantErr)
		}
	}
}

func TestCollectedAtAndCleanText(t *testing.T) {
	now := time.Now()
	// The agent held the result 10 minutes (its clock is an hour off).
	sent := now.Add(time.Hour)
	if got := collectedAt(now, sent, sent.Add(-10*time.Minute)); now.Sub(got) != 10*time.Minute {
		t.Fatalf("held: %s", now.Sub(got))
	}
	if got := collectedAt(now, sent, sent.Add(time.Minute)); !got.Equal(now) {
		t.Fatal("finished after sent: must not be in the future")
	}
	if got := collectedAt(now, sent, sent.Add(-72*time.Hour)); now.Sub(got) != maxResultAge {
		t.Fatal("clamp")
	}
	if got := collectedAt(now, time.Time{}, sent); !got.Equal(now) {
		t.Fatal("no sent_at")
	}
	s := cleanText("a\x00b\xffc"+strings.Repeat("é", 10), 9)
	if strings.Contains(s, "\x00") || !utf8.ValidString(s) || len(s) > 9 {
		t.Fatalf("clean: %q", s)
	}
}
