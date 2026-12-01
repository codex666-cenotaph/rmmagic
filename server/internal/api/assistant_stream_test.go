package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssistantStreamWritesNDJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	st := startAssistantStream(rec)
	ctx := withProgress(context.Background(), st.send)

	reportProgress(ctx, assistantEvent{Type: "step", Step: 1})
	reportProgress(ctx, assistantEvent{Type: "tool_start", Name: "list_devices", Input: json.RawMessage(`{}`)})
	reportProgress(ctx, assistantEvent{Type: "tool_end", Name: "list_devices", IsError: boolPtr(false)})
	st.close()
	st.send(assistantEvent{Type: "done", Reply: "hi"})

	if ct := rec.Header().Get("Content-Type"); ct != assistantStreamType {
		t.Errorf("content-type = %q", ct)
	}
	if !rec.Flushed {
		t.Error("stream was never flushed")
	}
	var types []string
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		var ev assistantEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad line %q: %v", sc.Text(), err)
		}
		types = append(types, ev.Type)
	}
	want := "step,tool_start,tool_end,done"
	if got := strings.Join(types, ","); got != want {
		t.Errorf("events = %s, want %s", got, want)
	}
	if !strings.Contains(rec.Body.String(), `"is_error":false`) {
		t.Errorf("tool_end should carry is_error=false: %s", rec.Body.String())
	}
}

func TestReportProgressWithoutListenerIsNoop(t *testing.T) {
	reportProgress(context.Background(), assistantEvent{Type: "step"}) // must not panic
}

func TestWantsAssistantStream(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/chat", nil)
	if wantsAssistantStream(r) {
		t.Error("plain request should not stream")
	}
	r.Header.Set("Accept", "application/x-ndjson")
	if !wantsAssistantStream(r) {
		t.Error("ndjson Accept should stream")
	}
}
