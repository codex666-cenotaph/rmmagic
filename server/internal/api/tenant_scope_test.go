package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
)

// tenantWidePrefixes are the API paths of resources that belong to the
// whole tenant rather than to a customer or site: scripts, monitoring
// packs and their assignments, notification channels, the app catalog and its rules, settings,
// the agent release catalog and rollouts, OS update policies, and the
// tenant-wide CloudManager configuration. A change to one of them reaches
// every customer's devices, so a role held only at a customer or site must
// not be enough to make it.
var tenantWidePrefixes = []string{
	"/api/v1/scripts",
	"/api/v1/packs",
	"/api/v1/pack-assignments",
	"/api/v1/channels",
	"/api/v1/app-packages",
	"/api/v1/deployment-rules",
	"/api/v1/settings/",
	"/api/v1/assistant/settings",
	"/api/v1/agent-releases",
	"/api/v1/agent-rollout",
	"/api/v1/os-update-policies",
	"/api/v1/cloud/settings",
	"/api/v1/cloud/templates",
	"/api/v1/cloud/backup/",
	"/api/v1/cloud/clusters",
}

// scopedWriteExceptions are writes under tenantWidePrefixes that act on
// customer- or site-owned things and are authorized against those: each
// needs a reason. Anything else under the prefixes must refuse a scoped
// principal.
var scopedWriteExceptions = map[string]string{
	"POST /api/v1/scripts/{id}/dispatch":                    "runs a script on target devices; resolveAuthorizedTarget checks each device's site",
	"POST /api/v1/agent-releases/{id}/rollout":              "upgrades target devices; resolveAuthorizedTarget checks each device's site",
	"POST /api/v1/cloud/clusters/{id}/servers":              "moves a server the caller may manage into a cluster; getAuthorizedCloudServer checks its site",
	"DELETE /api/v1/cloud/clusters/{id}/servers/{serverId}": "moves a server out of a cluster; getAuthorizedCloudServer checks its site",
	"POST /api/v1/cloud/clusters/{id}/segmentation":         "applies firewall rules on the cluster's servers; getAuthorizedCloudServer checks each",
	"POST /api/v1/cloud/clusters/{id}/segmentation/check":   "read-only check (cloud.read)",
	"POST /api/v1/cloud/backup/destinations/{id}/test":      "tests a destination from a server the caller may manage; getAuthorizedCloudServer checks its site",
}

// TestTenantWideWritesRefuseScopedPrincipals guards RMM-02: dispatch admits
// a request when the route's permission is held at ANY scope (and the
// assistant bridge skips dispatch), so every handler that changes a
// tenant-wide resource must check the permission at tenant scope itself.
//
// The principal here holds every permission, but only at one customer. The
// server has no store: a handler that skips the check reaches the database
// and panics, which the test reports.
func TestTenantWideWritesRefuseScopedPrincipals(t *testing.T) {
	s := &Server{}
	customerAdmin := &auth.Principal{
		TenantID: uuid.New(), UserID: uuid.New(),
		Grants: []auth.Grant{{
			Scope:       auth.Scope{Type: auth.ScopeCustomer, ID: uuid.New()},
			Permissions: auth.All(),
		}},
	}

	checked := 0
	for _, rt := range s.Routes() {
		key := rt.Method + " " + rt.Pattern
		if rt.Method == http.MethodGet || rt.Public || rt.Perm == PermSelf || !hasTenantWidePrefix(rt.Pattern) {
			continue
		}
		if _, ok := scopedWriteExceptions[key]; ok {
			continue
		}
		checked++
		t.Run(key, func(t *testing.T) {
			status, panicked := callAs(s, rt, customerAdmin)
			if panicked != nil {
				t.Fatalf("a customer-scoped principal reached the store (no tenant-scope check before it): %v", panicked)
			}
			if status != http.StatusForbidden && status != http.StatusNotFound {
				t.Fatalf("a customer-scoped principal got %d; want 403 or 404", status)
			}
		})
	}
	for key := range scopedWriteExceptions {
		if !routeExists(s, key) {
			t.Errorf("scopedWriteExceptions lists %s, which is not a route", key)
		}
	}
	if checked == 0 {
		t.Fatal("no tenant-wide write routes found")
	}
}

// TestTenantWideWritesAdmitTenantPrincipal is the other side: the check
// must not refuse a tenant-scope grant. With no store the handler then
// fails further on (a panic at the database or a 400 on the empty body);
// what matters is that it does not answer 403.
func TestTenantWideWritesAdmitTenantPrincipal(t *testing.T) {
	s := &Server{}
	tenantAdmin := &auth.Principal{
		TenantID: uuid.New(), UserID: uuid.New(),
		Grants: []auth.Grant{{Scope: auth.TenantScope(), Permissions: auth.All()}},
	}
	for _, rt := range s.Routes() {
		key := rt.Method + " " + rt.Pattern
		if rt.Method == http.MethodGet || rt.Public || rt.Perm == PermSelf || !hasTenantWidePrefix(rt.Pattern) {
			continue
		}
		if _, ok := scopedWriteExceptions[key]; ok {
			continue
		}
		t.Run(key, func(t *testing.T) {
			if status, _ := callAs(s, rt, tenantAdmin); status == http.StatusForbidden {
				t.Fatalf("a tenant-scope principal holding every permission got 403")
			}
		})
	}
}

func hasTenantWidePrefix(pattern string) bool {
	for _, p := range tenantWidePrefixes {
		if strings.HasPrefix(pattern, p) {
			return true
		}
	}
	return false
}

func routeExists(s *Server, key string) bool {
	for _, rt := range s.Routes() {
		if rt.Method+" "+rt.Pattern == key {
			return true
		}
	}
	return false
}

// callAs runs the route's handler (as the assistant bridge does: no
// dispatch) with p on the context and an empty JSON body. It returns the
// status, or the recovered panic when the handler got as far as the
// (absent) store.
func callAs(s *Server, rt Route, p *auth.Principal) (status int, panicked any) {
	mux := http.NewServeMux()
	mux.Handle(rt.Method+" "+rt.Pattern, rt.Handler)
	path := rt.Pattern
	for strings.Contains(path, "{") {
		i := strings.Index(path, "{")
		j := strings.Index(path[i:], "}") + i
		val := uuid.NewString()
		if strings.Contains(path[i:j], "version") {
			val = "1"
		}
		path = path[:i] + val + path[j+1:]
	}
	req := httptest.NewRequest(rt.Method, path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = fmt.Sprint(r)
			}
		}()
		mux.ServeHTTP(rec, req)
	}()
	return rec.Code, panicked
}
