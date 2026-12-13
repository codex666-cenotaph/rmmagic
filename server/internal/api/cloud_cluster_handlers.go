package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Clusters group cloud servers behind one public IP and a Caddy reverse
// proxy that serves every tenant on https://<host name> with Let's
// Encrypt certificates. Tenant host names: generated ones under the
// cluster's base domain, and the customers' own (custom domains).

// reconcileProxiesInTx brings generated host names, the proxies' configs
// and the servers' host firewalls up to date (see cloud.ReconcileProxies,
// cloud.ReconcileFirewalls).
func (s *Server) reconcileProxiesInTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID,
	clusterID *uuid.UUID, force bool, by *uuid.UUID) ([]cloud.Task, error) {
	out, err := cloud.ReconcileProxies(ctx, tx, s.Box, tenantID, clusterID, force, by)
	if err != nil {
		return nil, err
	}
	more, err := cloud.ReconcileFirewalls(ctx, tx, tenantID, by)
	if err != nil {
		return nil, err
	}
	return append(out, more...), nil
}

// --- clusters ---

type cloudClusterJSON struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	PublicIP   string    `json:"public_ip"`
	BaseDomain string    `json:"base_domain"`
	// The primary proxy (first of proxies), for clients that show one.
	ProxyServerID   *uuid.UUID `json:"proxy_server_id"`
	ProxyServerName *string    `json:"proxy_server_name"`
	// Proxies in priority order: the first holds the VIP while healthy.
	Proxies []cloudClusterProxyJSON `json:"proxies"`
	// Floating IP the proxies share (keepalived); "" without one.
	ProxyVIP string `json:"proxy_vip"`
	VRRPID   *int   `json:"vrrp_id"`
	// Shared certificate storage; its keys are write-only.
	CertStorage           store.CertStorage `json:"cert_storage"`
	CertStorageKeysSet    bool              `json:"cert_storage_keys_set"`
	DefaultBackupPolicyID *uuid.UUID        `json:"default_backup_policy_id"`
	ACMEEmail             string            `json:"acme_email"`
	ACMECA                string            `json:"acme_ca"`
	Notes                 string            `json:"notes"`
	// Host firewall on the cluster's servers: only the proxies, the VIP
	// and firewall_allow reach tenant ports.
	HostFirewall  bool     `json:"host_firewall"`
	FirewallAllow []string `json:"firewall_allow"`
	// Segmentation wizard's plan (null: none saved).
	NetworkPlan json.RawMessage `json:"network_plan"`
	ServerCount int             `json:"server_count"`
	// in_sync: every proxy runs the current config; pending: a new one is
	// on its way; error: a proxy's last sync failed; no_proxy: none set.
	ProxyStatus string  `json:"proxy_status"`
	ProxyError  *string `json:"proxy_error"`
	// The proxy holding the VIP right now, as the proxies last reported.
	ActiveProxyID *uuid.UUID `json:"active_proxy_id"`
	// Floating IP monitor: since when no proxy holds the VIP (null: one
	// does), the last automatic keepalived restart and how many this outage.
	VIPLostSince    *time.Time `json:"vip_lost_since"`
	VIPRemediatedAt *time.Time `json:"vip_remediated_at"`
	VIPRemediations int        `json:"vip_remediations"`
	AppliedAt       *time.Time `json:"applied_at"`
	SyncAt          *time.Time `json:"sync_at"`
	CaddyVersion    *string    `json:"caddy_version"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type cloudClusterProxyJSON struct {
	ServerID   uuid.UUID `json:"server_id"`
	ServerName string    `json:"server_name"`
	Position   int       `json:"position"`
	Priority   int       `json:"priority"`
	// Same values as the cluster's proxy_status, for this proxy.
	Status       string     `json:"status"`
	Error        *string    `json:"error"`
	AppliedAt    *time.Time `json:"applied_at"`
	SyncAt       *time.Time `json:"sync_at"`
	CaddyVersion *string    `json:"caddy_version"`
	// keepalived's state: MASTER (holds the VIP), BACKUP, FAULT (Caddy
	// unhealthy), STOPPED; null without a VIP or before the first report.
	VRRPState   *string    `json:"vrrp_state"`
	VRRPStateAt *time.Time `json:"vrrp_state_at"`
	// Whether the VIP was on one of its interfaces at the last check (the
	// floating IP monitor's input; null: not checked yet).
	VIPHeld      *bool      `json:"vip_held"`
	VIPCheckedAt *time.Time `json:"vip_checked_at"`
}

func proxyNodeStatus(n store.CloudClusterProxy) string {
	switch {
	case n.ProxyError != nil && (n.SyncHash == nil || n.AppliedHash == nil || *n.SyncHash != *n.AppliedHash):
		return "error"
	case n.AppliedHash != nil && n.SyncHash != nil && *n.AppliedHash == *n.SyncHash:
		return "in_sync"
	}
	return "pending"
}

func toCloudClusterJSON(c store.CloudCluster) cloudClusterJSON {
	out := cloudClusterJSON{
		ID: c.ID, Name: c.Name, PublicIP: c.PublicIP, BaseDomain: c.BaseDomain,
		Proxies: []cloudClusterProxyJSON{}, ProxyVIP: c.ProxyVIP, VRRPID: c.VRRPID,
		CertStorage: c.CertStorage, CertStorageKeysSet: len(c.CertStorageSealed) > 0,
		DefaultBackupPolicyID: c.DefaultBackupPolicyID, ACMEEmail: c.ACMEEmail, ACMECA: c.ACMECA,
		Notes: c.Notes, ServerCount: c.ServerCount, ProxyStatus: "no_proxy",
		HostFirewall: c.HostFirewall, FirewallAllow: nonNilStrs(c.FirewallAllow),
		VIPLostSince: c.VIPLostSince, VIPRemediatedAt: c.VIPRemediatedAt, VIPRemediations: c.VIPRemediations,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
	if p := strings.TrimSpace(string(c.NetworkPlan)); p != "" && p != "{}" && p != "null" {
		out.NetworkPlan = c.NetworkPlan
	} else {
		out.NetworkPlan = json.RawMessage("null")
	}
	rank := map[string]int{"in_sync": 0, "pending": 1, "error": 2}
	for i, n := range c.Proxies {
		st := proxyNodeStatus(n)
		out.Proxies = append(out.Proxies, cloudClusterProxyJSON{
			ServerID: n.ServerID, ServerName: n.ServerName, Position: n.Position,
			Priority: cloud.VRRPPriority(n.Position), Status: st, Error: n.ProxyError,
			AppliedAt: n.AppliedAt, SyncAt: n.SyncAt, CaddyVersion: n.CaddyVersion,
			VRRPState: n.VRRPState, VRRPStateAt: n.VRRPStateAt,
			VIPHeld: n.VIPHeld, VIPCheckedAt: n.VIPCheckedAt,
		})
		if i == 0 {
			id, name := n.ServerID, n.ServerName
			out.ProxyServerID, out.ProxyServerName = &id, &name
			out.ProxyStatus = st
			out.AppliedAt, out.SyncAt, out.CaddyVersion = n.AppliedAt, n.SyncAt, n.CaddyVersion
		} else if rank[st] > rank[out.ProxyStatus] {
			out.ProxyStatus = st
		}
		if st == "error" && out.ProxyError == nil {
			out.ProxyError = n.ProxyError
		}
		if n.VRRPState != nil && *n.VRRPState == "MASTER" && out.ActiveProxyID == nil {
			id := n.ServerID
			out.ActiveProxyID = &id
		}
	}
	return out
}

// maxClusterProxies bounds a cluster's proxies: one active, the rest standby.
const maxClusterProxies = 4

type cloudClusterReq struct {
	Name       string `json:"name"`
	PublicIP   string `json:"public_ip"`
	BaseDomain string `json:"base_domain"`
	// Proxy servers in priority order. proxy_server_id (one proxy) is
	// still accepted when proxy_server_ids is absent.
	ProxyServerIDs *[]uuid.UUID      `json:"proxy_server_ids"`
	ProxyServerID  *uuid.UUID        `json:"proxy_server_id"`
	ProxyVIP       string            `json:"proxy_vip"`
	CertStorage    store.CertStorage `json:"cert_storage"`
	// Write-only; both empty on update keeps the stored keys.
	CertStorageAccessKey  string     `json:"cert_storage_access_key"`
	CertStorageSecretKey  string     `json:"cert_storage_secret_key"`
	DefaultBackupPolicyID *uuid.UUID `json:"default_backup_policy_id"`
	ACMEEmail             string     `json:"acme_email"`
	ACMECA                string     `json:"acme_ca"`
	Notes                 string     `json:"notes"`
	// Absent: unchanged (off for a new cluster).
	HostFirewall  *bool     `json:"host_firewall"`
	FirewallAllow *[]string `json:"firewall_allow"`

	proxies []uuid.UUID
}

func (req *cloudClusterReq) validate(ctx context.Context, tx pgx.Tx) error {
	req.Name = strings.TrimSpace(req.Name)
	req.PublicIP = strings.TrimSpace(req.PublicIP)
	req.ProxyVIP = strings.TrimSpace(req.ProxyVIP)
	req.ACMEEmail = strings.TrimSpace(req.ACMEEmail)
	req.ACMECA = strings.TrimSpace(req.ACMECA)
	req.CertStorage.Endpoint = strings.TrimRight(strings.TrimSpace(req.CertStorage.Endpoint), "/")
	req.CertStorage.Bucket = strings.TrimSpace(req.CertStorage.Bucket)
	req.CertStorage.Prefix = strings.Trim(strings.TrimSpace(req.CertStorage.Prefix), "/")
	req.CertStorage.Region = strings.TrimSpace(req.CertStorage.Region)
	req.CertStorageAccessKey = strings.TrimSpace(req.CertStorageAccessKey)
	req.CertStorageSecretKey = strings.TrimSpace(req.CertStorageSecretKey)
	if req.Name == "" || len(req.Name) > 128 {
		return errBadRequest{"name is required (max 128 characters)"}
	}
	ip := net.ParseIP(req.PublicIP)
	if ip == nil {
		return errBadRequest{"public_ip must be an IPv4 or IPv6 address"}
	}
	req.PublicIP = ip.String()
	base, err := cloud.NormalizeHostname(req.BaseDomain)
	if err != nil {
		return errBadRequest{"base_domain: " + err.Error()}
	}
	req.BaseDomain = base
	if req.ACMEEmail != "" && !cloud.EmailRe.MatchString(req.ACMEEmail) {
		return errBadRequest{"acme_email is not a valid e-mail address"}
	}
	if req.ACMECA != "" && !strings.HasPrefix(req.ACMECA, "https://") {
		return errBadRequest{"acme_ca must be an https:// ACME directory URL (empty: Let's Encrypt)"}
	}
	if len(req.Notes) > 4000 {
		return errBadRequest{"notes too long"}
	}
	if req.ProxyVIP != "" {
		vip := net.ParseIP(req.ProxyVIP)
		if vip == nil || vip.To4() == nil {
			return errBadRequest{"proxy_vip must be an IPv4 address on the proxies' network"}
		}
		req.ProxyVIP = vip.String()
	}
	cs := req.CertStorage
	if cs.Endpoint != "" || cs.Bucket != "" {
		if !cs.Configured() {
			return errBadRequest{"cert_storage needs both an endpoint and a bucket"}
		}
		if !strings.HasPrefix(cs.Endpoint, "https://") && !strings.HasPrefix(cs.Endpoint, "http://") {
			return errBadRequest{"cert_storage endpoint must be an http(s):// URL"}
		}
	} else {
		req.CertStorage = store.CertStorage{}
	}
	if req.FirewallAllow != nil {
		allow, err := cloud.NormalizeFirewallAllow(*req.FirewallAllow)
		if err != nil {
			return errBadRequest{"firewall_allow: " + err.Error()}
		}
		req.FirewallAllow = &allow
	}
	if (req.CertStorageAccessKey == "") != (req.CertStorageSecretKey == "") {
		return errBadRequest{"give both the access key and the secret key of the certificate storage"}
	}

	switch {
	case req.ProxyServerIDs != nil:
		req.proxies = *req.ProxyServerIDs
	case req.ProxyServerID != nil:
		req.proxies = []uuid.UUID{*req.ProxyServerID}
	}
	if len(req.proxies) > maxClusterProxies {
		return errBadRequest{fmt.Sprintf("a cluster has at most %d proxy servers", maxClusterProxies)}
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range req.proxies {
		if seen[id] {
			return errBadRequest{"a proxy server is listed twice"}
		}
		seen[id] = true
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, id)
		if errors.Is(err, store.ErrNotFound) {
			return errBadRequest{"proxy server not found"}
		} else if err != nil {
			return err
		}
		if cs.DeviceOS != "linux" {
			return errBadRequest{"proxy servers must run Linux (" + cs.Name + " doesn't)"}
		}
	}
	if len(req.proxies) > 1 {
		if req.ProxyVIP == "" {
			return errBadRequest{"more than one proxy needs a floating IP (proxy_vip) to fail over"}
		}
		if !req.CertStorage.Configured() {
			return errBadRequest{"more than one proxy needs shared certificate storage (cert_storage), " +
				"so a standby has the certificates when it takes over"}
		}
	}
	return nil
}

// apply stores the request on cluster id (just created or being updated):
// fields, sealed storage keys, VRRP ID and proxies. Servers that are no
// longer proxies get Caddy and keepalived removed.
func (s *Server) applyClusterReq(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID,
	req cloudClusterReq, prev *store.CloudCluster) error {
	in := store.CloudClusterInput{Name: req.Name, PublicIP: req.PublicIP, BaseDomain: req.BaseDomain,
		ProxyVIP: req.ProxyVIP, CertStorage: req.CertStorage, DefaultBackupPolicyID: req.DefaultBackupPolicyID,
		ACMEEmail: req.ACMEEmail, ACMECA: req.ACMECA, Notes: req.Notes}
	if prev != nil {
		in.HostFirewall, in.FirewallAllow = prev.HostFirewall, prev.FirewallAllow
	}
	if req.HostFirewall != nil {
		in.HostFirewall = *req.HostFirewall
	}
	if req.FirewallAllow != nil {
		in.FirewallAllow = *req.FirewallAllow
	}
	if req.ProxyVIP != "" {
		if prev != nil && prev.VRRPID != nil {
			in.VRRPID = prev.VRRPID
		} else {
			vid, err := store.FreeVRRPID(ctx, tx, id)
			if err != nil {
				return err
			}
			if vid == 0 {
				return errCloudConflict{"no free VRRP router ID left (255 clusters with a floating IP)"}
			}
			in.VRRPID = &vid
		}
	}
	switch {
	case !req.CertStorage.Configured():
	case req.CertStorageAccessKey != "":
		if s.Box == nil {
			return errors.New("master key unavailable")
		}
		sealed, err := cloud.SealCertStorageKeys(s.Box, tenantID, id, cloud.CertStorageKeys{
			AccessKey: req.CertStorageAccessKey, SecretKey: req.CertStorageSecretKey})
		if err != nil {
			return err
		}
		in.CertStorageSealed = sealed
	case prev != nil && len(prev.CertStorageSealed) > 0:
		in.CertStorageSealed = prev.CertStorageSealed
	default:
		return errBadRequest{"the certificate storage needs an access key and a secret key"}
	}
	if err := store.UpdateCloudCluster(ctx, tx, id, in); err != nil {
		return err
	}
	removed, err := store.SetCloudClusterProxies(ctx, tx, tenantID, id, req.proxies)
	if err != nil {
		return err
	}
	for _, sid := range removed {
		if err := store.RetireCloudProxy(ctx, tx, tenantID, sid); err != nil {
			return err
		}
	}
	// Proxy servers are members of the cluster they serve.
	for _, sid := range req.proxies {
		if err := joinCluster(ctx, tx, sid, id); err != nil {
			return err
		}
	}
	return nil
}

// writeClusterError maps cluster uniqueness violations to readable 409s.
func writeClusterError(w http.ResponseWriter, err error) bool {
	if err != nil && isUniqueViolation(err) {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "base_domain"):
			writeError(w, http.StatusConflict, "another cluster already uses this base domain")
		case strings.Contains(msg, "prox"):
			writeError(w, http.StatusConflict, "a server can be a proxy of one cluster only")
		default:
			writeError(w, http.StatusConflict, "a cluster with this name already exists")
		}
		return true
	}
	return false
}

func (s *Server) handleListCloudClusters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out := []cloudClusterJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		list, err := store.ListCloudClusters(ctx, tx)
		if err != nil {
			return err
		}
		for _, c := range list {
			out = append(out, toCloudClusterJSON(c))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusters": out, "dns01_available": cloud.ACMEDNS.Enabled()})
}

func (s *Server) handleGetCloudCluster(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var out cloudClusterJSON
	servers := []cloudServerJSON{}
	domains := []cloudClusterDomainJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		c, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		out = toCloudClusterJSON(c)
		set, err := store.GetCloudSettings(ctx, tx)
		if err != nil {
			return err
		}
		list, err := store.ListCloudClusterServers(ctx, tx, id)
		if err != nil {
			return err
		}
		visible := map[uuid.UUID]bool{}
		for _, cs := range list {
			if !cloudServerVisible(ctx, tx, auth.PermCloudRead, cs) {
				continue
			}
			visible[cs.ID] = true
			n, err := store.CountCloudTenants(ctx, tx, cs.ID)
			if err != nil {
				return err
			}
			servers = append(servers, toCloudServerJSON(cs, set, n))
		}
		ds, err := store.ListCloudClusterDomains(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, d := range ds {
			if visible[d.ServerID] {
				domains = append(domains, cloudClusterDomainJSON{
					cloudDomainJSON: toCloudDomainJSON(d.CloudTenantDomain, &c),
					TenantID:        d.CloudTenantID, TenantName: d.TenantName,
					ServerID: d.ServerID, ServerName: d.ServerName,
				})
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cluster": out, "servers": servers, "domains": domains,
		"dns01_available": cloud.ACMEDNS.Enabled()})
}

// cloudClusterDomainJSON is a host name the cluster's proxy serves, with
// the tenant and server it routes to.
type cloudClusterDomainJSON struct {
	cloudDomainJSON
	TenantID   uuid.UUID `json:"tenant_id"`
	TenantName string    `json:"tenant_name"`
	ServerID   uuid.UUID `json:"server_id"`
	ServerName string    `json:"server_name"`
}

// clusterLogActions are the tasks that make up a cluster's history: proxy
// config pushes and tenant stacks being told their new addresses.
var clusterLogActions = []string{cloud.ActionProxySync, cloud.ActionProxyRemove, cloud.ActionReconfigure}

func (s *Server) handleListCloudClusterTasks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	out := []cloudTaskJSON{}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if _, err := store.GetCloudCluster(ctx, tx, id); err != nil {
			return err
		}
		tasks, err := store.ListCloudClusterTasks(ctx, tx, id, clusterLogActions, 200)
		if err != nil {
			return err
		}
		seen := map[uuid.UUID]bool{}
		for _, t := range tasks {
			ok, known := seen[t.ServerID]
			if !known {
				_, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudRead, t.ServerID)
				ok = err == nil
				seen[t.ServerID] = ok
			}
			if ok {
				out = append(out, toCloudTaskJSON(t, false))
			}
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

// --- cluster membership ---

type cloudClusterServerReq struct {
	ServerID uuid.UUID `json:"server_id"`
	// Address the proxy reaches the server's tenant ports at ("" = its
	// public host). Absent keeps the server's current private address.
	PrivateAddress *string `json:"private_address"`
}

// setServerCluster moves a server into a cluster (nil: out of any) and
// optionally sets its private address, keeping its other settings.
func setServerCluster(ctx context.Context, tx pgx.Tx, cs store.CloudServer, clusterID *uuid.UUID, private *string) error {
	addr := cs.PrivateAddress
	if private != nil {
		addr = strings.TrimSpace(*private)
		if addr != "" && !cloud.HostRe.MatchString(addr) && net.ParseIP(addr) == nil {
			return errBadRequest{"private_address must be a hostname or IP address"}
		}
	}
	return store.UpdateCloudServer(ctx, tx, cs.ID, store.CloudServerInput{
		Name: cs.Name, PublicHost: cs.PublicHost, DataRoot: cs.DataRoot, Notes: cs.Notes, Tags: cs.Tags,
		ClusterID: clusterID, PrivateAddress: addr})
}

// handleAddCloudClusterServer puts a server in the cluster, or updates the
// private address of one already in it. A server in another cluster moves
// over, unless it is that cluster's proxy.
func (s *Server) handleAddCloudClusterServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req cloudClusterServerReq
	if !decodeJSON(w, r, &req) {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		c, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, req.ServerID)
		if errors.Is(err, store.ErrNotFound) {
			return errBadRequest{"server not found"}
		} else if err != nil {
			return err
		}
		if cs.DeviceStatus != "active" {
			return errCloudConflict{"the server's RMM device is decommissioned"}
		}
		if cs.ClusterID != nil && *cs.ClusterID != id {
			other, err := store.GetCloudCluster(ctx, tx, *cs.ClusterID)
			if err != nil {
				return err
			}
			if other.IsProxy(cs.ID) {
				return errCloudConflict{cs.Name + " is a proxy of cluster " + other.Name +
					"; take it off that cluster's proxies first"}
			}
		}
		if err := setServerCluster(ctx, tx, cs, &id, req.PrivateAddress); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.cluster.server_add", "cloud_cluster", id,
			map[string]any{"cluster": c.Name, "server": cs.Name, "server_id": cs.ID,
				"from_cluster_id": cs.ClusterID, "private_address": req.PrivateAddress}); err != nil {
			return err
		}
		// Both the old and the new cluster's proxy change.
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRemoveCloudClusterServer takes a server out of the cluster; its
// tenants lose their generated host names. The proxy server stays until
// the cluster gets another proxy.
func (s *Server) handleRemoveCloudClusterServer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	serverID, ok := pathUUID(w, r, "serverId")
	if !ok {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		c, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, serverID)
		if err != nil {
			return err
		}
		if cs.ClusterID == nil || *cs.ClusterID != id {
			return errCloudConflict{cs.Name + " is not in this cluster"}
		}
		if c.IsProxy(cs.ID) {
			return errCloudConflict{cs.Name + " is one of the cluster's proxies; take it off the proxies first"}
		}
		if err := setServerCluster(ctx, tx, cs, nil, nil); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.cluster.server_remove", "cloud_cluster", id,
			map[string]any{"cluster": c.Name, "server": cs.Name, "server_id": cs.ID}); err != nil {
			return err
		}
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCreateCloudCluster(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req cloudClusterReq
	if !decodeJSON(w, r, &req) {
		return
	}
	var id uuid.UUID
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		if err := req.validate(ctx, tx); err != nil {
			return err
		}
		var err error
		if id, err = store.CreateCloudCluster(ctx, tx, p.TenantID, store.CloudClusterInput{
			Name: req.Name, PublicIP: req.PublicIP, BaseDomain: req.BaseDomain}); err != nil {
			return err
		}
		if err := s.applyClusterReq(ctx, tx, p.TenantID, id, req, nil); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.cluster.create", "cloud_cluster", id,
			map[string]any{"name": req.Name, "public_ip": req.PublicIP, "base_domain": req.BaseDomain,
				"proxy_server_ids": req.proxies, "proxy_vip": req.ProxyVIP,
				"cert_storage": req.CertStorage}); err != nil {
			return err
		}
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, &id, false, userIDPtr(p))
		return err
	})
	if writeClusterError(w, err) || s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// joinCluster puts a server in a cluster unless it is in one already.
func joinCluster(ctx context.Context, tx pgx.Tx, serverID, clusterID uuid.UUID) error {
	cs, err := store.GetCloudServer(ctx, tx, serverID)
	if err != nil {
		return err
	}
	if cs.ClusterID != nil {
		return nil
	}
	return store.UpdateCloudServer(ctx, tx, cs.ID, store.CloudServerInput{
		Name: cs.Name, PublicHost: cs.PublicHost, DataRoot: cs.DataRoot, Notes: cs.Notes, Tags: cs.Tags,
		ClusterID: &clusterID, PrivateAddress: cs.PrivateAddress})
}

func (s *Server) handleUpdateCloudCluster(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req cloudClusterReq
	if !decodeJSON(w, r, &req) {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		prev, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := req.validate(ctx, tx); err != nil {
			return err
		}
		if err := s.applyClusterReq(ctx, tx, p.TenantID, id, req, &prev); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.cluster.update", "cloud_cluster", id,
			map[string]any{"name": req.Name, "public_ip": req.PublicIP, "base_domain": req.BaseDomain,
				"proxy_server_ids": req.proxies, "proxy_vip": req.ProxyVIP, "cert_storage": req.CertStorage,
				"cert_storage_keys_changed": req.CertStorageAccessKey != ""}); err != nil {
			return err
		}
		// Every cluster: a server that became a proxy here may have been
		// another cluster's member, and retired proxies get cleaned up.
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		return err
	})
	if writeClusterError(w, err) || s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteCloudCluster(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		c, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		if c.ServerCount > 0 {
			return errCloudConflict{"the cluster still has servers; move them out of it first"}
		}
		for _, n := range c.Proxies {
			if err := store.RetireCloudProxy(ctx, tx, p.TenantID, n.ServerID); err != nil {
				return err
			}
		}
		if err := store.DeleteCloudCluster(ctx, tx, id); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.cluster.delete", "cloud_cluster", id,
			map[string]any{"name": c.Name}); err != nil {
			return err
		}
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSyncCloudCluster pushes the cluster's proxy config now, even when
// the proxy reportedly runs it already (e.g. after rebuilding the server).
func (s *Server) handleSyncCloudCluster(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermCloudManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		c, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(c.Proxies) == 0 {
			return errCloudConflict{"the cluster has no proxy server"}
		}
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, &id, true, userIDPtr(p))
		if err != nil {
			return err
		}
		if len(tasks) == 0 {
			return errCloudConflict{"a proxy sync is already queued for this cluster"}
		}
		return recordAudit(ctx, tx, "cloud.cluster.sync", "cloud_cluster", id, map[string]any{"name": c.Name})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	ids := make([]uuid.UUID, len(tasks))
	for i, t := range tasks {
		ids[i] = t.JobID
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"task_ids": ids})
}

// --- tenant domains ---

type cloudDomainJSON struct {
	ID         uuid.UUID `json:"id"`
	PortKey    string    `json:"port_key"`
	Hostname   string    `json:"hostname"`
	URL        string    `json:"url"`
	Kind       string    `json:"kind"`
	Validation string    `json:"validation"`
	// pending_dns: waiting for the customer's DNS records; verified: in
	// the proxy's config; active: the proxy serves it.
	Status        string                 `json:"status"`
	LastCheckedAt *time.Time             `json:"last_checked_at"`
	LastError     *string                `json:"last_error"`
	VerifiedAt    *time.Time             `json:"verified_at"`
	ActiveAt      *time.Time             `json:"active_at"`
	DNS           []cloud.DNSInstruction `json:"dns"`
	CreatedAt     time.Time              `json:"created_at"`
}

func toCloudDomainJSON(d store.CloudTenantDomain, cl *store.CloudCluster) cloudDomainJSON {
	status := d.Status
	if status == "verified" && d.ActiveAt != nil {
		status = "active"
	}
	dns := []cloud.DNSInstruction{}
	if cl != nil {
		dns = cloud.DomainInstructions(d, *cl)
	}
	return cloudDomainJSON{ID: d.ID, PortKey: d.PortKey, Hostname: d.Hostname, URL: "https://" + d.Hostname,
		Kind: d.Kind, Validation: d.Validation, Status: status, LastCheckedAt: d.LastCheckedAt,
		LastError: d.LastError, VerifiedAt: d.VerifiedAt, ActiveAt: d.ActiveAt, DNS: dns, CreatedAt: d.CreatedAt}
}

// tenantCluster is the cluster of a tenant's server (nil: none).
func tenantCluster(ctx context.Context, tx pgx.Tx, cs store.CloudServer) (*store.CloudCluster, error) {
	if cs.ClusterID == nil {
		return nil, nil
	}
	c, err := store.GetCloudCluster(ctx, tx, *cs.ClusterID)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Server) handleListCloudTenantDomains(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	out := []cloudDomainJSON{}
	var cluster *cloudClusterJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		_, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudRead, id, false)
		if err != nil {
			return err
		}
		cl, err := tenantCluster(ctx, tx, cs)
		if err != nil {
			return err
		}
		if cl != nil {
			j := toCloudClusterJSON(*cl)
			cluster = &j
		}
		list, err := store.ListCloudTenantDomains(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, d := range list {
			out = append(out, toCloudDomainJSON(d, cl))
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"domains": out, "cluster": cluster,
		"dns01_available": cloud.ACMEDNS.Enabled()})
}

type cloudDomainReq struct {
	Hostname   string `json:"hostname"`
	PortKey    string `json:"port_key"`
	Validation string `json:"validation"`
}

func (s *Server) handleCreateCloudTenantDomain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req cloudDomainReq
	if !decodeJSON(w, r, &req) {
		return
	}
	host, err := cloud.NormalizeHostname(req.Hostname)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch req.Validation {
	case "":
		req.Validation = "http01"
	case "http01", "dns01":
	default:
		writeError(w, http.StatusBadRequest, "validation must be http01 or dns01")
		return
	}
	// Register with acme-dns before the transaction: it's a network call.
	var acct *cloud.ACMEDNSAccount
	if req.Validation == "dns01" {
		if !cloud.ACMEDNS.Enabled() {
			writeError(w, http.StatusConflict, cloud.ErrACMEDNSDisabled.Error())
			return
		}
		a, err := cloud.ACMEDNS.Register(ctx)
		if err != nil {
			s.Log.Warn("acme-dns registration failed", "error", err)
			writeError(w, http.StatusBadGateway, "could not register the name for DNS validation: "+err.Error())
			return
		}
		acct = &a
	}
	var out cloudDomainJSON
	var tasks []cloud.Task
	err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, false)
		if err != nil {
			return err
		}
		cl, err := tenantCluster(ctx, tx, cs)
		if err != nil {
			return err
		}
		if cl == nil {
			return errCloudConflict{"the tenant's server is not in a cluster; custom domains are served by a cluster's proxy"}
		}
		if strings.HasSuffix(host, "."+cl.BaseDomain) || host == cl.BaseDomain {
			return errBadRequest{"names under " + cl.BaseDomain + " are generated by the cluster"}
		}
		specs, err := cloud.TemplateSpecs(ctx, tx)
		if err != nil {
			return err
		}
		spec := cloud.EffectiveSpec(t, specs)
		if spec == nil {
			return errCloudConflict{"the tenant has no template"}
		}
		if req.PortKey == "" {
			if pp, ok := spec.PrimaryPort(); ok {
				req.PortKey = pp.Key
			}
		}
		public := false
		for _, port := range spec.Ports {
			if port.Key == req.PortKey && port.Public {
				public = true
			}
		}
		if !public {
			return errBadRequest{"port_key must be one of the template's public ports"}
		}
		in := store.NewCloudTenantDomain{CloudTenantID: t.ID, PortKey: req.PortKey, Hostname: host,
			Kind: "custom", Validation: req.Validation, Status: "pending_dns"}
		if acct != nil {
			if s.Box == nil {
				return errors.New("master key unavailable")
			}
			sealed, err := cloud.SealACMEDNS(s.Box, p.TenantID, host, *acct)
			if err != nil {
				return err
			}
			in.ACMEDNSSealed = sealed
			in.ACMEDNSTarget = &acct.FullDomain
		}
		did, err := store.CreateCloudTenantDomain(ctx, tx, p.TenantID, in)
		if errors.Is(err, store.ErrHostnameTaken) {
			return errCloudConflict{host + " is already in use"}
		}
		if err != nil {
			return err
		}
		d, err := store.GetCloudTenantDomain(ctx, tx, did)
		if err != nil {
			return err
		}
		// Check right away: the records may be in place already (briefly:
		// the worker keeps checking).
		lookupCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		verr := cloud.VerifyDomain(lookupCtx, net.DefaultResolver, d, cl.PublicIP)
		cancel()
		if verr == nil {
			if err := store.RecordCloudDomainCheck(ctx, tx, did, true, nil); err != nil {
				return err
			}
			if tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, &cl.ID, false, userIDPtr(p)); err != nil {
				return err
			}
			if d, err = store.GetCloudTenantDomain(ctx, tx, did); err != nil {
				return err
			}
		}
		out = toCloudDomainJSON(d, cl)
		return recordAudit(ctx, tx, "cloud.tenant.domain.create", "cloud_tenant", t.ID,
			map[string]any{"hostname": host, "port_key": req.PortKey, "validation": req.Validation})
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusCreated, out)
}

// handleVerifyCloudTenantDomain checks a custom name's DNS now.
func (s *Server) handleVerifyCloudTenantDomain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	did, ok := pathUUID(w, r, "domainId")
	if !ok {
		return
	}
	// Load, then resolve outside the transaction (DNS can be slow).
	var d store.CloudTenantDomain
	var cl *store.CloudCluster
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		_, cs, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, false)
		if err != nil {
			return err
		}
		if d, err = store.GetCloudTenantDomain(ctx, tx, did); err != nil {
			return err
		}
		if d.CloudTenantID != id {
			return store.ErrNotFound
		}
		cl, err = tenantCluster(ctx, tx, cs)
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	if cl == nil {
		writeError(w, http.StatusConflict, "the tenant's server is not in a cluster")
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	verr := cloud.VerifyDomain(lookupCtx, net.DefaultResolver, d, cl.PublicIP)
	cancel()
	var tasks []cloud.Task
	err = s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var msg *string
		if verr != nil {
			m := verr.Error()
			msg = &m
		}
		if d.Kind == "custom" {
			if err := store.RecordCloudDomainCheck(ctx, tx, d.ID, verr == nil, msg); err != nil {
				return err
			}
		}
		var err error
		if verr == nil {
			if tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, &cl.ID, false, userIDPtr(p)); err != nil {
				return err
			}
		}
		d, err = store.GetCloudTenantDomain(ctx, tx, d.ID)
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, toCloudDomainJSON(d, cl))
}

func (s *Server) handleDeleteCloudTenantDomain(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	did, ok := pathUUID(w, r, "domainId")
	if !ok {
		return
	}
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		t, _, err := getAuthorizedCloudTenant(ctx, tx, auth.PermCloudManage, id, false)
		if err != nil {
			return err
		}
		d, err := store.GetCloudTenantDomain(ctx, tx, did)
		if err != nil {
			return err
		}
		if d.CloudTenantID != t.ID {
			return store.ErrNotFound
		}
		if d.Kind != "custom" {
			return errCloudConflict{"generated host names follow the tenant's cluster and can't be removed"}
		}
		if err := store.DeleteCloudTenantDomain(ctx, tx, d.ID); err != nil {
			return err
		}
		if err := recordAudit(ctx, tx, "cloud.tenant.domain.delete", "cloud_tenant", t.ID,
			map[string]any{"hostname": d.Hostname}); err != nil {
			return err
		}
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func nonNilStrs(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
