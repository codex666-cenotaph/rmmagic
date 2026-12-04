package cloud

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Cluster proxies: one Caddy per cluster, on the cluster's proxy server,
// terminating TLS for every host name of the cluster's tenants and
// forwarding to <server private address>:<tenant port>. Its config is
// built here in full (one explicit site per known name, no on-demand TLS,
// so nobody can make it request certificates for names we don't serve)
// and pushed by a proxy_sync task when it changes.

// CaddyImage is the proxy image: Caddy with the acme-dns DNS provider
// (caddy.Dockerfile). RMM_CADDY_IMAGE overrides it.
var CaddyImage = envOr("RMM_CADDY_IMAGE", "ghcr.io/codex666-cenotaph/rmmagic/caddy:latest")

// caddyDockerfile builds CaddyImage. CI publishes the image from it, and
// proxy_sync builds it on the proxy server itself when the image can't be
// pulled (not published yet, registry unreachable), so a new cluster's
// proxy comes up without anyone building or pushing an image by hand.
//
//go:embed caddy.Dockerfile
var caddyDockerfile string

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// ProxyRoute is one host name the proxy serves.
type ProxyRoute struct {
	Hostname string
	Upstream string // host:port
	ACMEDNS  *ACMEDNSAccount
}

// tenantRoutable: stacks that exist (or are about to) on their server.
func tenantRoutable(status string) bool {
	switch status {
	case "deprovisioning", "deprovisioned":
		return false
	}
	return true
}

// ClusterRoutes lists what a cluster's proxy serves: every generated host
// name and every verified custom one of the tenants on its servers.
func ClusterRoutes(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	cl store.CloudCluster) ([]ProxyRoute, error) {
	servers, err := store.ListCloudClusterServers(ctx, tx, cl.ID)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]store.CloudServer{}
	for _, s := range servers {
		byID[s.ID] = s
	}
	tenants, err := store.ListCloudTenants(ctx, tx, nil)
	if err != nil {
		return nil, err
	}
	inCluster := map[uuid.UUID]store.CloudTenant{}
	for _, t := range tenants {
		if _, ok := byID[t.ServerID]; ok && tenantRoutable(t.Status) {
			inCluster[t.ID] = t
		}
	}
	domains, err := store.ListAllCloudTenantDomains(ctx, tx)
	if err != nil {
		return nil, err
	}
	var routes []ProxyRoute
	for _, d := range domains {
		t, ok := inCluster[d.CloudTenantID]
		if !ok || d.Status != "verified" {
			continue
		}
		port, ok := t.Ports[d.PortKey]
		if !ok {
			continue
		}
		r := ProxyRoute{Hostname: d.Hostname,
			Upstream: net.JoinHostPort(UpstreamAddress(byID[t.ServerID]), fmt.Sprint(port))}
		if d.Validation == "dns01" && len(d.ACMEDNSSealed) > 0 {
			if box == nil {
				return nil, errors.New("the master key is needed to configure DNS validation")
			}
			a, err := OpenACMEDNS(box, tenantID, d.Hostname, d.ACMEDNSSealed)
			if err != nil {
				return nil, fmt.Errorf("acme-dns account of %s: %w", d.Hostname, err)
			}
			r.ACMEDNS = &a
		}
		routes = append(routes, r)
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].Hostname < routes[j].Hostname })
	return routes, nil
}

// --- Caddy JSON ---

type jsonObj = map[string]any

// BuildCaddyConfig renders a cluster's routes as a Caddy JSON config. The
// output is deterministic (same routes, same bytes), so its hash tells
// whether the proxy runs the current config.
func BuildCaddyConfig(cl store.CloudCluster, routes []ProxyRoute) ([]byte, error) {
	acme := func() jsonObj {
		iss := jsonObj{"module": "acme"}
		if cl.ACMEEmail != "" {
			iss["email"] = cl.ACMEEmail
		}
		if cl.ACMECA != "" {
			iss["ca"] = cl.ACMECA
		}
		return iss
	}
	httpRoutes := []any{}
	var hosts []string
	policies := []any{}
	for _, r := range routes {
		hosts = append(hosts, r.Hostname)
		httpRoutes = append(httpRoutes, jsonObj{
			"match": []any{jsonObj{"host": []string{r.Hostname}}},
			"handle": []any{jsonObj{
				"handler":   "reverse_proxy",
				"upstreams": []any{jsonObj{"dial": r.Upstream}},
				// Large uploads and long-polling editors (Nextcloud,
				// OnlyOffice) stream through unbuffered.
				"flush_interval": -1,
			}},
			"terminal": true,
		})
		if r.ACMEDNS != nil {
			iss := acme()
			iss["challenges"] = jsonObj{"dns": jsonObj{"provider": jsonObj{
				"name":       "acmedns",
				"username":   r.ACMEDNS.Username,
				"password":   r.ACMEDNS.Password,
				"subdomain":  r.ACMEDNS.Subdomain,
				"server_url": r.ACMEDNS.ServerURL,
			}}}
			policies = append(policies, jsonObj{"subjects": []string{r.Hostname}, "issuers": []any{iss}})
		}
	}
	// Everything else: HTTP-01 / TLS-ALPN-01 with the cluster's account.
	policies = append(policies, jsonObj{"issuers": []any{acme()}})

	server := jsonObj{
		"listen": []string{":443"},
		"routes": httpRoutes,
	}
	if len(hosts) == 0 {
		// Nothing to serve yet: keep Caddy up (and ports bound) without
		// trying to manage certificates.
		server["automatic_https"] = jsonObj{"disable": true}
	}
	cfg := jsonObj{
		"admin": jsonObj{"listen": "localhost:2019"},
		"apps": jsonObj{
			"http": jsonObj{"servers": jsonObj{"tenants": server}},
			"tls":  jsonObj{"automation": jsonObj{"policies": policies}},
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// ConfigHash is the short hash a proxy config is recorded by.
func ConfigHash(cfg []byte) string {
	sum := sha256.Sum256(cfg)
	return hex.EncodeToString(sum[:])[:32]
}

// ProxySyncParams are a proxy_sync task's parameters. The config carries
// acme-dns credentials, so it travels as a secret (scrubbed once applied).
func ProxySyncParams(cl store.CloudCluster, cfg []byte, routes []ProxyRoute) map[string]string {
	hosts := make([]string, len(routes))
	for i, r := range routes {
		hosts[i] = r.Hostname
	}
	return map[string]string{
		"CLUSTER_ID":           cl.ID.String(),
		"CONFIG_HASH":          ConfigHash(cfg),
		"CADDY_IMAGE":          CaddyImage,
		"CADDY_DOCKERFILE_B64": base64.StdEncoding.EncodeToString([]byte(caddyDockerfile)),
		"HOSTS":                strings.Join(hosts, " "),
		"SECRET_CONFIG_B64":    base64.StdEncoding.EncodeToString(cfg),
	}
}

// --- reconcile ---

// proxyRetry is how long a sent config that didn't take is left alone
// before it is sent again.
const proxyRetry = 15 * time.Minute

func serverOnline(cs store.CloudServer) bool {
	return cs.DeviceStatus == "active" && cs.DeviceOS == "linux" &&
		cs.DeviceLastSeen != nil && time.Since(*cs.DeviceLastSeen) <= OnlineWindow
}

// SyncGeneratedDomains keeps every tenant's generated host names in step
// with its server's cluster (none outside a cluster).
func SyncGeneratedDomains(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	clusters, err := store.ListCloudClusters(ctx, tx)
	if err != nil {
		return err
	}
	base := map[uuid.UUID]string{}
	for _, c := range clusters {
		base[c.ID] = c.BaseDomain
	}
	servers, err := store.ListCloudServers(ctx, tx)
	if err != nil {
		return err
	}
	srvCluster := map[uuid.UUID]*uuid.UUID{}
	for _, s := range servers {
		srvCluster[s.ID] = s.ClusterID
	}
	tenants, err := store.ListCloudTenants(ctx, tx, nil)
	if err != nil {
		return err
	}
	specs, err := TemplateSpecs(ctx, tx)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		want := map[string]string{}
		if cid := srvCluster[t.ServerID]; cid != nil && tenantRoutable(t.Status) {
			if spec := EffectiveSpec(t, specs); spec != nil {
				want = GeneratedHostnames(t.Name, *spec, base[*cid])
			}
		}
		if _, _, err := store.ReplaceGeneratedCloudDomains(ctx, tx, tenantID, t.ID, want); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileProxies syncs generated host names, then queues a proxy_sync
// for each cluster whose proxy doesn't run the current config (only one
// cluster when clusterID is set; force resends an unchanged config).
// Tasks are returned for delivery after commit.
func ReconcileProxies(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	clusterID *uuid.UUID, force bool, createdBy *uuid.UUID) ([]Task, error) {
	if err := SyncGeneratedDomains(ctx, tx, tenantID); err != nil {
		return nil, err
	}
	clusters, err := store.ListCloudClusters(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, cl := range clusters {
		if clusterID != nil && cl.ID != *clusterID {
			continue
		}
		if cl.ProxyServerID == nil {
			continue
		}
		ps, err := store.GetCloudServer(ctx, tx, *cl.ProxyServerID)
		if err != nil {
			return nil, err
		}
		routes, err := ClusterRoutes(ctx, tx, box, tenantID, cl)
		if err != nil {
			return nil, err
		}
		cfg, err := BuildCaddyConfig(cl, routes)
		if err != nil {
			return nil, err
		}
		hash := ConfigHash(cfg)
		if !force {
			if cl.AppliedHash != nil && *cl.AppliedHash == hash {
				continue
			}
			if cl.SyncHash != nil && *cl.SyncHash == hash && cl.SyncAt != nil && time.Since(*cl.SyncAt) < proxyRetry {
				continue
			}
			if !serverOnline(ps) {
				continue
			}
		}
		pending, err := store.HasPendingCloudTask(ctx, tx, ps.ID, ActionProxySync)
		if err != nil {
			return nil, err
		}
		if pending {
			continue
		}
		t, err := CreateTask(ctx, tx, tenantID, ps, nil, ActionProxySync, ProxySyncParams(cl, cfg, routes), createdBy, 0)
		if err != nil {
			return nil, err
		}
		if err := store.MarkCloudClusterSyncSent(ctx, tx, cl.ID, hash); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// applyProxySync records what a proxy_sync did.
func applyProxySync(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV, out string) (any, error) {
	var p struct {
		ClusterID string `json:"CLUSTER_ID"`
		Hash      string `json:"CONFIG_HASH"`
		Hosts     string `json:"HOSTS"`
	}
	_ = json.Unmarshal(t.Parameters, &p)
	id, err := uuid.Parse(p.ClusterID)
	if err != nil {
		return map[string]any{"ok": false, "error": "task has no cluster"}, nil
	}
	if _, err := store.GetCloudCluster(ctx, tx, id); errors.Is(err, store.ErrNotFound) {
		return map[string]any{"ok": ok}, nil
	} else if err != nil {
		return nil, err
	}
	var version *string
	if v, has := firstValue(kvs, "caddy_version"); has && v != "" {
		version = &v
	}
	var msg *string
	if !ok {
		s := errorSummary(t.Status, out)
		msg = &s
	}
	if err := store.MarkCloudClusterSynced(ctx, tx, id, ok, p.Hash, version, msg); err != nil {
		return nil, err
	}
	if ok {
		if err := store.MarkCloudDomainsActive(ctx, tx, strings.Fields(p.Hosts)); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": ok, "caddy_version": version, "error": errIf(!ok, t.Status, out)}, nil
}

// --- reconfigure ---

// ReconfigureTenants pushes changed access (a new host name, a server
// joining or leaving a cluster) into running stacks: the post-install
// hook runs again with the new URL_*/PUBLIC_* values, without a restart.
// At most one per server per call.
func ReconfigureTenants(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID) ([]Task, error) {
	if box == nil {
		return nil, nil
	}
	tenants, err := store.ListCloudTenants(ctx, tx, nil)
	if err != nil {
		return nil, err
	}
	specs, err := TemplateSpecs(ctx, tx)
	if err != nil {
		return nil, err
	}
	servers := map[uuid.UUID]store.CloudServer{}
	busy := map[uuid.UUID]bool{}
	var out []Task
	for _, t := range tenants {
		if t.Status != "running" || t.ActiveJobID != nil || busy[t.ServerID] {
			continue
		}
		spec := EffectiveSpec(t, specs)
		if spec == nil || strings.TrimSpace(spec.PostInstall) == "" {
			continue
		}
		cs, ok := servers[t.ServerID]
		if !ok {
			if cs, err = store.GetCloudServer(ctx, tx, t.ServerID); err != nil {
				return nil, err
			}
			servers[t.ServerID] = cs
		}
		// Tenants that never were in a cluster keep their direct access.
		if cs.ClusterID == nil && t.AccessHash == nil {
			continue
		}
		access, err := AccessFor(ctx, tx, t, cs, *spec, t.Ports)
		if err != nil {
			return nil, err
		}
		if t.AccessHash != nil && *t.AccessHash == access.Hash() {
			continue
		}
		if !serverOnline(cs) {
			continue
		}
		pending, err := store.HasPendingCloudTask(ctx, tx, cs.ID, ActionReconfigure)
		if err != nil {
			return nil, err
		}
		if pending {
			busy[cs.ID] = true
			continue
		}
		// A savepoint: a tenant whose parameters can't be built (e.g. a
		// missing required input) must not stop the others.
		sp, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		params, _, err := DeployParams(ctx, sp, box, tenantID, Deploy{Tenant: t, Server: cs})
		if err == nil {
			var task Task
			task, err = CreateTask(ctx, sp, tenantID, cs, &t.ID, ActionReconfigure, params, nil, 0)
			if err == nil {
				out = append(out, task)
				busy[cs.ID] = true
			}
		}
		if err != nil {
			_ = sp.Rollback(ctx)
			continue
		}
		if err := sp.Commit(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// recordAccess stores the access a successful deploy configured the stack
// with. A reconfigure records it either way: a failed one shows its error
// in the task list instead of being retried every tick (a redeploy or the
// next change of access tries again).
func recordAccess(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool) error {
	if t.Action == ActionReconfigure && t.Status != "expired" {
		ok = true
	}
	if !ok || t.CloudTenantID == nil {
		return nil
	}
	var p struct {
		Hash string `json:"ACCESS_HASH"`
	}
	if json.Unmarshal(t.Parameters, &p) != nil || p.Hash == "" {
		return nil
	}
	return store.SetCloudTenantAccessHash(ctx, tx, *t.CloudTenantID, p.Hash)
}
