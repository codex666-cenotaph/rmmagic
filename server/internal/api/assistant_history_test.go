package api

import (
	"strings"
	"testing"
	"time"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func TestModelHistory(t *testing.T) {
	msgs := []store.AssistantStoredMessage{
		{Role: "assistant", Content: "orphan greeting"}, // dropped: must start with user
		{Role: "user", Content: "a"},
		{Role: "assistant", Content: "b"},
		{Role: "user", Content: "lost turn"},
		{Role: "user", Content: "c"}, // merged with the previous user message
		{Role: "assistant", Content: ""},
	}
	got := modelHistory(msgs)
	if len(got) != 3 || got[0].Content != "a" || got[2].Content != "lost turn\n\nc" {
		t.Fatalf("unexpected history: %+v", got)
	}
}

func TestModelHistoryLimit(t *testing.T) {
	var msgs []store.AssistantStoredMessage
	for i := 0; i < 100; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, store.AssistantStoredMessage{Role: role, Content: "x"})
	}
	if got := modelHistory(msgs); len(got) > assistantHistoryLimit || got[0].Role != "user" {
		t.Fatalf("history not bounded/aligned: len=%d first=%s", len(got), got[0].Role)
	}
}

func TestConversationTitle(t *testing.T) {
	if got := conversationTitle("  why is   office\ndown?  "); got != "why is office down?" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("é", 80)
	if got := conversationTitle(long); !strings.HasSuffix(got, "…") || len([]rune(got)) != 61 {
		t.Errorf("long title not clipped: %q", got)
	}
}

func TestBuildSystemPrompt(t *testing.T) {
	if got := buildSystemPrompt("   "); got != assistantSystemPrompt {
		t.Error("empty custom prompt must leave the built-in prompt unchanged")
	}
	got := buildSystemPrompt("Antwoord altijd in het Nederlands.")
	if !strings.HasPrefix(got, assistantSystemPrompt) {
		t.Error("built-in instructions must come first")
	}
	if !strings.HasSuffix(got, "Antwoord altijd in het Nederlands.") || !strings.Contains(got, "Organization instructions") {
		t.Errorf("custom instructions not appended: %q", got[len(assistantSystemPrompt):])
	}
}

func TestAwaitingReply(t *testing.T) {
	user := func(at time.Time) []store.AssistantStoredMessage {
		return []store.AssistantStoredMessage{{Role: "user", Content: "q", CreatedAt: at}}
	}
	if awaitingReply(nil) {
		t.Error("empty conversation is not awaiting a reply")
	}
	if !awaitingReply(user(time.Now())) {
		t.Error("a fresh user message is awaiting a reply")
	}
	if awaitingReply(user(processStarted.Add(-time.Second))) {
		t.Error("a message from before this process started died with the old process")
	}
	if awaitingReply(user(time.Now().Add(-assistantBusyWindow - time.Second))) {
		t.Error("a message older than the busy window is not awaiting a reply")
	}
	answered := append(user(time.Now()), store.AssistantStoredMessage{Role: "assistant", Content: "a"})
	if awaitingReply(answered) {
		t.Error("an answered message is not awaiting a reply")
	}
}
