package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Streaming progress for the assistant chat.
//
// A chat turn can take minutes (several model calls plus tool runs). When
// the client sends "Accept: application/x-ndjson", the handler answers with
// a stream of newline-delimited JSON events instead of one JSON body, so
// the UI can show what the assistant is doing while it works:
//
//	{"type":"conversation","conversation_id":"…"}  first, for stored conversations
//	{"type":"step","step":2}                       model call #2 started
//	{"type":"tool_start","name":"list_jobs","input":{...}}
//	{"type":"tool_end","name":"list_jobs","is_error":false}
//	{"type":"ping"}                                keep-alive (every 15s)
//	{"type":"done","reply":"...","tool_calls":[...]}   final, success
//	{"type":"error","status":502,"error":"..."}        final, failure
//
// Exactly one done or error event ends the stream. Errors detected before
// the turn starts (not configured, bad request) are still sent as normal
// HTTP error responses. Without the Accept header the endpoint behaves as
// before and returns a single JSON object.

const assistantStreamType = "application/x-ndjson"

// assistantPingInterval keeps proxies from treating a quiet stream as idle.
const assistantPingInterval = 15 * time.Second

func wantsAssistantStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), assistantStreamType)
}

// assistantEvent is one line of the progress stream.
type assistantEvent struct {
	Type      string              `json:"type"`
	Step      int                 `json:"step,omitempty"`
	Name      string              `json:"name,omitempty"`
	Input     json.RawMessage     `json:"input,omitempty"`
	IsError   *bool               `json:"is_error,omitempty"`
	Reply     string              `json:"reply,omitempty"`
	ToolCalls []assistantToolCall `json:"tool_calls,omitempty"`
	Status    int                 `json:"status,omitempty"`
	Error     string              `json:"error,omitempty"`
	// ConversationID is set on the conversation, done and error events of
	// stored conversations. The conversation event comes first, so a client
	// whose stream drops mid-turn still knows where the reply will be saved.
	ConversationID *uuid.UUID `json:"conversation_id,omitempty"`
}

// assistantStream writes events to the response, flushing each one. It is
// safe for concurrent use (the keep-alive ticker runs in its own goroutine).
type assistantStream struct {
	mu   sync.Mutex
	w    http.ResponseWriter
	rc   *http.ResponseController
	enc  *json.Encoder
	stop chan struct{}
	wg   sync.WaitGroup
}

func startAssistantStream(w http.ResponseWriter) *assistantStream {
	h := w.Header()
	h.Set("Content-Type", assistantStreamType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // tell nginx not to buffer
	w.WriteHeader(http.StatusOK)

	st := &assistantStream{w: w, rc: http.NewResponseController(w), enc: json.NewEncoder(w), stop: make(chan struct{})}
	_ = st.rc.Flush()
	st.wg.Add(1)
	go func() {
		defer st.wg.Done()
		t := time.NewTicker(assistantPingInterval)
		defer t.Stop()
		for {
			select {
			case <-st.stop:
				return
			case <-t.C:
				st.send(assistantEvent{Type: "ping"})
			}
		}
	}()
	return st
}

func (st *assistantStream) send(ev assistantEvent) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.enc.Encode(ev) == nil { // Encode appends the newline
		_ = st.rc.Flush()
	}
}

// close stops the keep-alive; call it before sending the final event.
func (st *assistantStream) close() {
	select {
	case <-st.stop:
	default:
		close(st.stop)
	}
	st.wg.Wait()
}

// --- progress reporting through the context ---

type progressKey struct{}

// progressFunc receives progress events during a chat turn.
type progressFunc func(assistantEvent)

func withProgress(ctx context.Context, f progressFunc) context.Context {
	return context.WithValue(ctx, progressKey{}, f)
}

// reportProgress sends ev to the turn's progress listener, if any.
func reportProgress(ctx context.Context, ev assistantEvent) {
	if f, ok := ctx.Value(progressKey{}).(progressFunc); ok && f != nil {
		f(ev)
	}
}

func boolPtr(b bool) *bool { return &b }
