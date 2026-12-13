package cloud

import (
	"context"
	"crypto/rand"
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

// CaddyImage is the proxy image: Caddy with the acme-dns DNS provider and
// S3 certificate storage, plus keepalived for the cluster's floating IP
// (caddy.Dockerfile). RMM_CADDY_IMAGE overrides it.
var CaddyImage = envOr("RMM_CADDY_IMAGE", defaultCaddyImage)

const defaultCaddyImage = "ghcr.io/codex666-cenotaph/rmmagic/caddy:latest"

// caddyDockerfile builds CaddyImage. CI publishes the image from it, and
// proxy_sync builds it on the proxy server itself when the image can't be
// pulled (not published yet, registry unreachable), so a new cluster's
// proxy comes up without anyone building or pushing an image by hand.
//
//go:embed caddy.Dockerfile
var caddyDockerfile string

// CaddyBuildID identifies caddy.Dockerfile's content. Images built from it
// carry it as the label rmmagic.build (CI and proxy_sync's local build), so
// a proxy server can tell an image that predates the current Dockerfile
// (e.g. one without keepalived) and build the current one instead.
func CaddyBuildID() string {
	sum := sha256.Sum256([]byte(caddyDockerfile))
	return hex.EncodeToString(sum[:])[:12]
}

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
//
// With storage, every proxy of the cluster keeps certificates, ACME
// accounts, locks and HTTP-01 challenge tokens in the same S3 bucket: one
// proxy obtains a certificate, the others load it, and whichever proxy
// holds the VIP answers the challenge of an order another one placed.
func BuildCaddyConfig(cl store.CloudCluster, routes []ProxyRoute, storage *CertStorageKeys) ([]byte, error) {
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
	if storage != nil && cl.CertStorage.Configured() {
		cfg["storage"] = caddyS3Storage(cl, *storage)
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// caddyS3Storage is the certmagic-s3 storage module's config (see
// caddy.Dockerfile for the plugin and its version).
func caddyS3Storage(cl store.CloudCluster, k CertStorageKeys) jsonObj {
	cs := cl.CertStorage
	prefix := cs.Prefix
	if prefix == "" {
		prefix = "caddy/" + cl.ID.String()
	}
	st := jsonObj{
		"module":     "s3",
		"endpoint":   cs.Endpoint,
		"bucket":     cs.Bucket,
		"access_key": k.AccessKey,
		"secret_key": k.SecretKey,
		"prefix":     prefix,
		// MinIO, Synology and most self-hosted S3 want path-style URLs.
		"use_path_style": true,
	}
	// The S3 SDK needs a region even where the server ignores it.
	st["region"] = cs.Region
	if cs.Region == "" {
		st["region"] = "us-east-1"
	}
	return st
}

// --- shared certificate storage keys ---

// CertStorageKeys are the credentials of a cluster's certificate storage:
// the cluster's own, never a backup destination's (proxy servers face the
// internet; a key that can reach backups doesn't belong there).
type CertStorageKeys struct {
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}

func certStorageAD(tenantID, clusterID uuid.UUID) []byte {
	return []byte("cloud-cluster-cert-storage:" + tenantID.String() + ":" + clusterID.String())
}

func SealCertStorageKeys(box *secrets.Box, tenantID, clusterID uuid.UUID, k CertStorageKeys) ([]byte, error) {
	raw, err := json.Marshal(k)
	if err != nil {
		return nil, err
	}
	return box.Seal(raw, certStorageAD(tenantID, clusterID))
}

func OpenCertStorageKeys(box *secrets.Box, tenantID, clusterID uuid.UUID, sealed []byte) (CertStorageKeys, error) {
	var k CertStorageKeys
	raw, err := box.Open(sealed, certStorageAD(tenantID, clusterID))
	if err != nil {
		return k, err
	}
	err = json.Unmarshal(raw, &k)
	return k, err
}

// --- keepalived (floating IP) ---

// VRRPPriority is a proxy's keepalived priority by its position: the
// primary wins, standbys follow in order.
func VRRPPriority(position int) int {
	p := 200 - 10*position
	if p < 10 {
		p = 10
	}
	return p
}

// VRRPPeer is one proxy as keepalived sees it: its address on the VIP's
// network (UpstreamAddress).
type VRRPPeer struct {
	ServerID uuid.UUID
	Address  string
}

// KeepalivedConfig is the keepalived config for the proxy self at
// position in the cluster ("" when the cluster has no VIP). proxy_sync
// fills in the interface (__IFACE__): the one the server reaches the VIP's
// network on.
//
// keepalived holds the VIP on the highest-priority proxy whose Caddy
// answers on its admin endpoint; a proxy whose Caddy stops answering
// gives the VIP up (FAULT) within a few seconds. Adverts carry the
// cluster's random secret and go unicast to the other proxies when every
// proxy's address is an IP (multicast otherwise), so a host on the same
// segment can't join the election by guessing the cluster's id. VRRP
// PASS authentication is cleartext: it keeps honest misconfigurations
// apart, the network (a DMZ VLAN, the host firewall) keeps others out.
func KeepalivedConfig(cl store.CloudCluster, position int, self VRRPPeer, peers []VRRPPeer, secret string) string {
	if cl.ProxyVIP == "" || cl.VRRPID == nil || secret == "" {
		return ""
	}
	unicast := ""
	if src := net.ParseIP(self.Address); src != nil {
		var ips []string
		all := true
		for _, p := range peers {
			if p.ServerID == self.ServerID {
				continue
			}
			ip := net.ParseIP(p.Address)
			if ip == nil {
				all = false
				break
			}
			ips = append(ips, ip.String())
		}
		if all {
			sort.Strings(ips)
			var b strings.Builder
			fmt.Fprintf(&b, "\tunicast_src_ip %s\n\tunicast_peer {\n", src.String())
			for _, ip := range ips {
				fmt.Fprintf(&b, "\t\t%s\n", ip)
			}
			b.WriteString("\t}\n")
			unicast = b.String()
		}
	}
	return fmt.Sprintf(`# Managed by RMMagic (cluster %s). Changes are overwritten.
global_defs {
	router_id rmm_%d_%d
	enable_script_security
	script_user root
}

vrrp_script chk_proxy {
	script "/usr/bin/wget -q -T 2 -O /dev/null http://127.0.0.1:2019/config/"
	interval 2
	timeout 3
	fall 2
	rise 2
}

vrrp_instance rmm_%d {
	state BACKUP
	interface __IFACE__
	virtual_router_id %d
	priority %d
	advert_int 1
%s	authentication {
		auth_type PASS
		auth_pass %s
	}
	virtual_ipaddress {
		%s/32 dev __IFACE__
	}
	track_script {
		chk_proxy
	}
	# args TYPE NAME STATE PRIORITY become $0..$3; inline, as a script file
	# in a non-root-owned directory is refused by script security
	notify "/bin/sh -c 'echo $2 >/etc/keepalived/state'"
}
`, strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, cl.Name), *cl.VRRPID, position, *cl.VRRPID, *cl.VRRPID, VRRPPriority(position),
		unicast, secret, cl.ProxyVIP)
}

// --- VRRP secret ---

const vrrpSecretChars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// NewVRRPSecret is a random VRRP PASS secret (keepalived uses at most 8
// characters).
func NewVRRPSecret() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = vrrpSecretChars[int(b[i])%len(vrrpSecretChars)]
	}
	return string(b), nil
}

func vrrpSecretAD(tenantID, clusterID uuid.UUID) []byte {
	return []byte("cloud-cluster-vrrp:" + tenantID.String() + ":" + clusterID.String())
}

// ClusterVRRPSecret is the cluster's VRRP secret, created (and sealed)
// the first time a cluster with a VIP needs one. "" without a VIP.
func ClusterVRRPSecret(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID, cl *store.CloudCluster) (string, error) {
	if cl.ProxyVIP == "" || cl.VRRPID == nil {
		return "", nil
	}
	if box == nil {
		return "", errors.New("the master key is needed to configure the floating IP")
	}
	if len(cl.VRRPSecretSealed) > 0 {
		raw, err := box.Open(cl.VRRPSecretSealed, vrrpSecretAD(tenantID, cl.ID))
		if err != nil {
			return "", fmt.Errorf("VRRP secret of cluster %s: %w", cl.Name, err)
		}
		return string(raw), nil
	}
	sec, err := NewVRRPSecret()
	if err != nil {
		return "", err
	}
	sealed, err := box.Seal([]byte(sec), vrrpSecretAD(tenantID, cl.ID))
	if err != nil {
		return "", err
	}
	if err := store.SetCloudClusterVRRPSecret(ctx, tx, cl.ID, sealed); err != nil {
		return "", err
	}
	cl.VRRPSecretSealed = sealed
	return sec, nil
}

// ConfigHash is the short hash a proxy config is recorded by.
func ConfigHash(cfg []byte) string {
	sum := sha256.Sum256(cfg)
	return hex.EncodeToString(sum[:])[:32]
}

// ProxyNodeHash is what a proxy's state is recorded by: its Caddy config
// and its keepalived config together.
func ProxyNodeHash(cfg []byte, keepalived string) string {
	return ConfigHash(append(append([]byte{}, cfg...), keepalived...))
}

// ProxySyncParams are the proxy_sync parameters for one proxy, with its
// keepalived config kc ("": no VIP).
// The Caddy config carries acme-dns and storage credentials, so it travels
// as a secret (scrubbed once applied).
func ProxySyncParams(cl store.CloudCluster, cfg []byte, routes []ProxyRoute, kc string) map[string]string {
	hosts := make([]string, len(routes))
	for i, r := range routes {
		hosts[i] = r.Hostname
	}
	p := map[string]string{
		"CLUSTER_ID":           cl.ID.String(),
		"CONFIG_HASH":          ProxyNodeHash(cfg, kc),
		"CADDY_IMAGE":          CaddyImage,
		"CADDY_DOCKERFILE_B64": base64.StdEncoding.EncodeToString([]byte(caddyDockerfile)),
		"HOSTS":                strings.Join(hosts, " "),
		"SECRET_CONFIG_B64":    base64.StdEncoding.EncodeToString(cfg),
		"VIP":                  cl.ProxyVIP,
		// holds the VRRP secret: redacted and scrubbed like other secrets
		"SECRET_VRRP_CONF_B64": base64.StdEncoding.EncodeToString([]byte(kc)),
	}
	// Only the image built from our Dockerfile has to match it; an image
	// the operator chose (RMM_CADDY_IMAGE) is used as it is.
	if CaddyImage == defaultCaddyImage {
		p["CADDY_BUILD_ID"] = CaddyBuildID()
	}
	return p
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
	return reconcileProxies(ctx, tx, box, tenantID, clusterID, force, false, createdBy)
}

// reconcileProxies is ReconcileProxies; restartVRRP sends every online
// proxy of the cluster a sync that restarts keepalived (the floating IP
// monitor's remediation), whether or not its config changed.
func reconcileProxies(ctx context.Context, tx pgx.Tx, box *secrets.Box, tenantID uuid.UUID,
	clusterID *uuid.UUID, force, restartVRRP bool, createdBy *uuid.UUID) ([]Task, error) {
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
		if len(cl.Proxies) == 0 {
			continue
		}
		routes, err := ClusterRoutes(ctx, tx, box, tenantID, cl)
		if err != nil {
			return nil, err
		}
		var keys *CertStorageKeys
		if cl.CertStorage.Configured() && len(cl.CertStorageSealed) > 0 {
			if box == nil {
				return nil, errors.New("the master key is needed to configure the certificate storage")
			}
			k, err := OpenCertStorageKeys(box, tenantID, cl.ID, cl.CertStorageSealed)
			if err != nil {
				return nil, fmt.Errorf("certificate storage keys of cluster %s: %w", cl.Name, err)
			}
			keys = &k
		}
		cfg, err := BuildCaddyConfig(cl, routes, keys)
		if err != nil {
			return nil, err
		}
		secret, err := ClusterVRRPSecret(ctx, tx, box, tenantID, &cl)
		if err != nil {
			return nil, err
		}
		nodes := map[uuid.UUID]store.CloudServer{}
		var peers []VRRPPeer
		for _, node := range cl.Proxies {
			ps, err := store.GetCloudServer(ctx, tx, node.ServerID)
			if err != nil {
				return nil, err
			}
			nodes[ps.ID] = ps
			peers = append(peers, VRRPPeer{ServerID: ps.ID, Address: UpstreamAddress(ps)})
		}
		for _, node := range cl.Proxies {
			ps := nodes[node.ServerID]
			kc := KeepalivedConfig(cl, node.Position, VRRPPeer{ServerID: ps.ID, Address: UpstreamAddress(ps)}, peers, secret)
			hash := ProxyNodeHash(cfg, kc)
			if restartVRRP && !serverOnline(ps) {
				continue
			}
			if !force && !restartVRRP {
				if node.AppliedHash != nil && *node.AppliedHash == hash {
					continue
				}
				if node.SyncHash != nil && *node.SyncHash == hash && node.SyncAt != nil && time.Since(*node.SyncAt) < proxyRetry {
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
			params := ProxySyncParams(cl, cfg, routes, kc)
			if restartVRRP {
				params["VRRP_RESTART"] = "1"
			}
			t, err := CreateTask(ctx, tx, tenantID, ps, nil, ActionProxySync, params, createdBy, 0)
			if err != nil {
				return nil, err
			}
			if err := store.MarkCloudProxySyncSent(ctx, tx, cl.ID, ps.ID, hash); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
	}
	more, err := retireProxies(ctx, tx, tenantID, createdBy)
	if err != nil {
		return nil, err
	}
	return append(out, more...), nil
}

// retireProxies removes Caddy and keepalived from servers that lost the
// proxy role, once they are online (retried after proxyRetry).
func retireProxies(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, createdBy *uuid.UUID) ([]Task, error) {
	list, err := store.ListCloudProxyRetirements(ctx, tx)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, r := range list {
		if r.SentAt != nil && time.Since(*r.SentAt) < proxyRetry {
			continue
		}
		cs, err := store.GetCloudServer(ctx, tx, r.ServerID)
		if err != nil {
			return nil, err
		}
		if !serverOnline(cs) {
			continue
		}
		pending, err := store.HasPendingCloudTask(ctx, tx, cs.ID, ActionProxyRemove)
		if err != nil {
			return nil, err
		}
		if pending {
			continue
		}
		t, err := CreateTask(ctx, tx, tenantID, cs, nil, ActionProxyRemove, map[string]string{}, createdBy, 0)
		if err != nil {
			return nil, err
		}
		if err := store.MarkCloudProxyRetirementSent(ctx, tx, cs.ID); err != nil {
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
	var vrrp *string
	if v, has := firstValue(kvs, "vrrp_state"); has && v != "" {
		vrrp = &v
	}
	if ok {
		if err := recordVIPHeld(ctx, tx, t.ServerID, kvs); err != nil {
			return nil, err
		}
	}
	if err := store.MarkCloudProxySynced(ctx, tx, id, t.ServerID, ok, p.Hash, version, vrrp, msg); err != nil {
		return nil, err
	}
	if ok {
		if err := store.MarkCloudDomainsActive(ctx, tx, strings.Fields(p.Hosts)); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": ok, "caddy_version": version, "vrrp_state": vrrp,
		"error": errIf(!ok, t.Status, out)}, nil
}

// applyProxyRemove records a former proxy's cleanup. Should the server
// have become a proxy again meanwhile, its cluster resends the config the
// cleanup just removed.
func applyProxyRemove(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, out string) (any, error) {
	var msg *string
	if !ok {
		s := errorSummary(t.Status, out)
		msg = &s
	}
	if err := store.FinishCloudProxyRetirement(ctx, tx, t.ServerID, ok, msg); err != nil {
		return nil, err
	}
	if ok {
		if p, err := store.GetCloudProxyOf(ctx, tx, t.ServerID); err == nil {
			if err := store.ResetCloudClusterSync(ctx, tx, p.ClusterID); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	return map[string]any{"ok": ok, "error": errIf(!ok, t.Status, out)}, nil
}

// --- reconfigure ---

// ReconfigureTenants pushes changed access (a new host name, a server
// joining or leaving a cluster, a changed link or customer setting) into
// running stacks: the post-install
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
		// Nothing to push into a stack with no post-install hook, unless
		// it publishes its ports on the bind address.
		if spec == nil || (strings.TrimSpace(spec.PostInstall) == "" && !strings.Contains(spec.Compose, "BIND_ADDR") &&
			len(spec.Uses) == 0 && !strings.Contains(spec.Compose, "CUSTOMER_")) {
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
		access, err := AccessFor(ctx, tx, box, t, cs, *spec, t.Ports)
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
