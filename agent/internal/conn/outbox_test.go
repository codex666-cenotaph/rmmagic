package conn

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	agentexec "github.com/codex666-cenotaph/rmmagic/agent/internal/exec"
	"github.com/codex666-cenotaph/rmmagic/agent/internal/identity"
	"github.com/codex666-cenotaph/rmmagic/shared/cmdsig"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
	rmmpb "github.com/codex666-cenotaph/rmmagic/shared/rmmpb/rmm/v1"
)

// resultSink is a websocket server that collects the command results sent
// to it.
func resultSink(t *testing.T) (*websocket.Conn, chan *rmmpb.CommandResult) {
	t.Helper()
	got := make(chan *rmmpb.CommandResult, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var env rmmpb.Envelope
			if proto.Unmarshal(b, &env) == nil && env.GetCommandResult() != nil {
				got <- env.GetCommandResult()
			}
		}
	}))
	t.Cleanup(srv.Close)
	ws, _, err := websocket.Dial(context.Background(), strings.Replace(srv.URL, "http", "ws", 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close(websocket.StatusNormalClosure, "") })
	return ws, got
}

func recv(t *testing.T, ch chan *rmmpb.CommandResult) *rmmpb.CommandResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no result received")
		return nil
	}
}

// A command that finishes while no connection is live (the server
// restarted mid-run) keeps its result and delivers it on the next
// connection; a redelivered, already-executed command gets it again.
func TestResultSurvivesReconnect(t *testing.T) {
	dir := t.TempDir()
	journal, err := agentexec.NewJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	outbox, _ := agentexec.NewOutbox(dir)
	serverKey := newKey(t)
	a := &Agent{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Journal: journal, Outbox: outbox,
		ID: &identity.Identity{DeviceID: testDevice, CommandKey: hybridsig.EncodePublicKeyText(serverKey.Public())}}
	ctx := context.Background()

	req := &rmmpb.CommandRequest{CommandId: "cmd-1", Kind: rmmpb.CommandKind_COMMAND_KIND_INVENTORY_REFRESH}
	req.Signature, _ = cmdsig.Sign(serverKey, cmdsig.Command, cmdsig.CommandMessage(testDevice, req.CommandId,
		int32(req.Kind), req.Spec, req.GetExpiresAt().AsTime().Unix(), req.TimeoutS))
	a.finishCommand(ctx, &rmmpb.CommandResult{CommandId: req.CommandId, Status: rmmpb.CommandStatus_COMMAND_STATUS_SUCCEEDED,
		Output: []byte("done")})
	if !journal.Contains("cmd-1") || len(outbox.Pending()) != 1 {
		t.Fatalf("result not kept while offline: journal=%v pending=%d", journal.Contains("cmd-1"), len(outbox.Pending()))
	}

	// Reconnect: the stored result goes out first.
	ws, got := resultSink(t)
	a.setLive(ws)
	a.flushOutbox(ctx, ws)
	if r := recv(t, got); r.CommandId != "cmd-1" || string(r.Output) != "done" {
		t.Fatalf("flushed %+v", r)
	}
	if len(outbox.Pending()) != 0 {
		t.Fatal("delivered result still pending")
	}

	// The server never got it after all and redelivers the command: the
	// agent answers from the outbox without running it again.
	a.executeCommand(ctx, req)
	if r := recv(t, got); r.CommandId != "cmd-1" || string(r.Output) != "done" {
		t.Fatalf("redelivery answered with %+v", r)
	}
}
