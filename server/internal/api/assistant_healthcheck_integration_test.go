package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
)

// testAssistantHealthCheckFlow: the assistant can turn a cleared script into
// a health check; it can't for an uncleared one; a schedule it set up stops
// firing while its script loses clearance and resumes when re-approved; a
// person saving the schedule takes it over.
func testAssistantHealthCheckFlow(t *testing.T, srv *Server, appStore, priv *store.Store,
	alpha *client, me obj, siteID string) {
	t.Helper()
	tenantID := uuid.MustParse(me["tenant"].(map[string]any)["id"].(string))
	userID := uuid.MustParse(me["user"].(map[string]any)["id"].(string))
	ctx := context.WithValue(context.Background(), ctxIP, "192.0.2.10")
	p, err := srv.principalForUser(ctx, tenantID, userID)
	if err != nil {
		t.Fatal(err)
	}
	assistant := func(name string, args map[string]any) (int, string) {
		t.Helper()
		method, path, body, err := findTool(t, name).build(args)
		if err != nil {
			t.Fatalf("%s build: %v", name, err)
		}
		status, resp := srv.executeInternal(ctx, p, method, path, body)
		return status, string(resp)
	}
	wk := worker.New(appStore, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	// fire backdates the schedule and runs one worker tick; returns how
	// many jobs the schedule has produced in total.
	fire := func(scheduleID string) int {
		t.Helper()
		if err := priv.System(context.Background(), func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(),
				"UPDATE schedules SET next_run_at = now() - interval '1 minute' WHERE id = $1", scheduleID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		wk.Tick(context.Background())
		n := 0
		for _, j := range alpha.get(t, "/api/v1/jobs?limit=1000", 200)["jobs"].([]any) {
			if j.(map[string]any)["schedule_id"] == scheduleID {
				n++
			}
		}
		return n
	}

	scriptID := alpha.post(t, "/api/v1/scripts", obj{
		"name": "OnlyOffice reachable", "language": "bash", "body": "echo HEALTH=healthy",
	}, 201)["id"].(string)
	hc := map[string]any{
		"script_id": scriptID, "name": "OnlyOffice reachable", "cron": "*/5 * * * *",
		"target": map[string]any{"site_id": siteID}, "check_type": "output",
	}

	if status, resp := assistant("create_schedule", hc); status != http.StatusForbidden {
		t.Fatalf("health check on uncleared script: HTTP %d %s, want 403", status, resp)
	}
	alpha.req(t, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance", obj{"cleared": true}, 200)
	status, resp := assistant("create_schedule", hc)
	if status != http.StatusCreated {
		t.Fatalf("create health check: HTTP %d %s", status, resp)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(resp), &created)
	sched := alpha.get(t, "/api/v1/schedules/"+created.ID, 200)
	if sched["check_type"] != "output" || sched["requires_ai_clearance"] != true || sched["paused_not_cleared"] != false {
		t.Fatalf("health check fields: %v", sched)
	}
	fired := fire(created.ID)
	if fired == 0 {
		t.Fatal("cleared AI health check did not fire")
	}

	// The assistant edits the script → clearance revoked → schedule paused.
	if status, resp := assistant("update_script", map[string]any{
		"script_id": scriptID, "name": "OnlyOffice reachable", "language": "bash", "body": "echo HEALTH=critical",
	}); status != http.StatusOK {
		t.Fatalf("update_script: HTTP %d %s", status, resp)
	}
	if s := alpha.get(t, "/api/v1/schedules/"+created.ID, 200); s["paused_not_cleared"] != true {
		t.Fatalf("schedule should report paused_not_cleared: %v", s)
	}
	if n := fire(created.ID); n != fired {
		t.Fatalf("paused schedule fired anyway: %d jobs, had %d", n, fired)
	}

	// Re-approval resumes it.
	alpha.req(t, "PUT", "/api/v1/scripts/"+scriptID+"/ai-clearance", obj{"cleared": true}, 200)
	if n := fire(created.ID); n <= fired {
		t.Fatalf("re-approved schedule did not resume (jobs %d, before %d)", n, fired)
	}

	// The assistant can't swap the script of an existing schedule.
	other := alpha.post(t, "/api/v1/scripts", obj{"name": "other", "language": "bash", "body": "echo x"}, 201)["id"].(string)
	alpha.req(t, "PUT", "/api/v1/scripts/"+other+"/ai-clearance", obj{"cleared": true}, 200)
	swap := map[string]any{"schedule_id": created.ID}
	for k, v := range hc {
		swap[k] = v
	}
	swap["script_id"] = other
	if status, _ := assistant("update_schedule", swap); status != http.StatusBadRequest {
		t.Fatalf("script swap: HTTP %d, want 400", status)
	}

	// A person saving the schedule takes it over.
	alpha.req(t, "PUT", "/api/v1/schedules/"+created.ID, obj{
		"script_id": scriptID, "name": "OnlyOffice reachable", "cron": "*/5 * * * *",
		"target": obj{"site_id": siteID}, "check_type": "output",
	}, 200)
	if s := alpha.get(t, "/api/v1/schedules/"+created.ID, 200); s["requires_ai_clearance"] != false {
		t.Fatalf("human save should clear requires_ai_clearance: %v", s)
	}
}
