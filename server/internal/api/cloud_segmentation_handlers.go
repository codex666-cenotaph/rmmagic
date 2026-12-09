package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/cloud"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Segmentation wizard (docs/SEGMENTATION.md): check a cluster's network
// plan and proposed addresses against what the agents report, then apply
// the addresses, the floating IP and the host firewall in one go.

type segmentationReq struct {
	Plan cloud.NetworkPlan `json:"plan"`
	// Private address per member: DMZ for proxies, backend for nodes.
	// Members left out keep their current address.
	Addresses map[uuid.UUID]string `json:"addresses"`
	// Absent: unchanged.
	ProxyVIP      *string   `json:"proxy_vip"`
	HostFirewall  *bool     `json:"host_firewall"`
	FirewallAllow *[]string `json:"firewall_allow"`
	// Apply despite warnings (e.g. an address not on the server yet).
	AcknowledgeWarnings bool `json:"acknowledge_warnings"`
}

type segmentationResp struct {
	Plan  cloud.NetworkPlan `json:"plan"`
	Check cloud.SegCheck    `json:"check"`
	// Set by apply.
	Applied bool   `json:"applied"`
	Error   string `json:"error,omitempty"`
}

// checkSegmentation normalises the request and runs the checks for
// cluster c (in tx).
func checkSegmentation(ctx context.Context, tx pgx.Tx, c store.CloudCluster, req *segmentationReq) (
	[]store.CloudServer, cloud.SegCheck, error) {
	if err := req.Plan.Normalize(); err != nil {
		return nil, cloud.SegCheck{}, errBadRequest{err.Error()}
	}
	members, err := store.ListCloudClusterServers(ctx, tx, c.ID)
	if err != nil {
		return nil, cloud.SegCheck{}, err
	}
	known := map[uuid.UUID]bool{}
	for _, m := range members {
		known[m.ID] = true
	}
	for id := range req.Addresses {
		if !known[id] {
			return nil, cloud.SegCheck{}, errBadRequest{"addresses: " + id.String() + " is not a server of this cluster"}
		}
	}
	// Plan data of servers that left the cluster is dropped.
	for id := range req.Plan.Servers {
		if u, err := uuid.Parse(id); err != nil || !known[u] {
			delete(req.Plan.Servers, id)
		}
	}
	vip := c.ProxyVIP
	if req.ProxyVIP != nil {
		vip = strings.TrimSpace(*req.ProxyVIP)
	}
	var segs []cloud.SegServer
	for _, m := range members {
		addr := m.PrivateAddress
		if a, ok := req.Addresses[m.ID]; ok {
			addr = strings.TrimSpace(a)
		}
		ss := cloud.SegServer{ID: m.ID, Name: m.Name, Role: cloud.RoleNode, Address: addr,
			BackupAddress: req.Plan.Servers[m.ID.String()].BackupAddress}
		if c.IsProxy(m.ID) {
			ss.Role = cloud.RoleProxy
		}
		inv, err := store.GetInventory(ctx, tx, m.DeviceID)
		if err != nil {
			return nil, cloud.SegCheck{}, err
		}
		if len(inv.HW) > 0 {
			var hw store.Hardware
			if json.Unmarshal(inv.HW, &hw) == nil && len(hw.NICs) > 0 {
				ss.NICs = map[string][]string{}
				for _, n := range hw.NICs {
					ss.NICs[n.Name] = append(ss.NICs[n.Name], n.IPs...)
				}
			}
		}
		tenants, err := store.ListCloudTenants(ctx, tx, &m.ID)
		if err != nil {
			return nil, cloud.SegCheck{}, err
		}
		for _, t := range tenants {
			if t.Status != "deprovisioned" {
				ss.Tenants++
			}
		}
		segs = append(segs, ss)
	}
	return members, cloud.CheckSegmentation(req.Plan, segs, vip), nil
}

// handleCheckCloudSegmentation is a dry run of apply.
func (s *Server) handleCheckCloudSegmentation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req segmentationReq
	if !decodeJSON(w, r, &req) {
		return
	}
	var out segmentationResp
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		c, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		_, out.Check, err = checkSegmentation(ctx, tx, c, &req)
		out.Plan = req.Plan
		return err
	})
	if s.writeCloudTxError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

var errSegmentationBlocked = errors.New("segmentation check failed")

// handleApplyCloudSegmentation stores the plan and applies the members'
// addresses, the floating IP and the host firewall. Refused (422) when
// the check finds errors, or warnings that weren't acknowledged.
func (s *Server) handleApplyCloudSegmentation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var req segmentationReq
	if !decodeJSON(w, r, &req) {
		return
	}
	var out segmentationResp
	var tasks []cloud.Task
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		prev, err := store.GetCloudCluster(ctx, tx, id)
		if err != nil {
			return err
		}
		members, check, err := checkSegmentation(ctx, tx, prev, &req)
		if err != nil {
			return err
		}
		out.Plan, out.Check = req.Plan, check
		if check.Errors() {
			out.Error = "fix the errors first"
			return errSegmentationBlocked
		}
		if check.Warnings() && !req.AcknowledgeWarnings {
			out.Error = "review the warnings and confirm"
			return errSegmentationBlocked
		}
		plan, err := json.Marshal(req.Plan)
		if err != nil {
			return err
		}
		if err := store.SetCloudClusterNetworkPlan(ctx, tx, id, plan); err != nil {
			return err
		}
		changed := map[string]string{}
		for _, m := range members {
			a, ok := req.Addresses[m.ID]
			if !ok || strings.TrimSpace(a) == m.PrivateAddress {
				continue
			}
			cs, err := getAuthorizedCloudServer(ctx, tx, auth.PermCloudManage, m.ID)
			if err != nil {
				return err
			}
			if err := setServerCluster(ctx, tx, cs, &id, &a); err != nil {
				return err
			}
			changed[m.Name] = strings.TrimSpace(a)
		}
		// VIP and host firewall go through the cluster update, so VRRP IDs,
		// secrets and proxies are handled as there.
		cr := cloudClusterReq{Name: prev.Name, PublicIP: prev.PublicIP, BaseDomain: prev.BaseDomain,
			ProxyVIP: prev.ProxyVIP, CertStorage: prev.CertStorage, DefaultBackupPolicyID: prev.DefaultBackupPolicyID,
			ACMEEmail: prev.ACMEEmail, ACMECA: prev.ACMECA, Notes: prev.Notes,
			HostFirewall: req.HostFirewall, FirewallAllow: req.FirewallAllow}
		ids := make([]uuid.UUID, 0, len(prev.Proxies))
		for _, px := range prev.Proxies {
			ids = append(ids, px.ServerID)
		}
		cr.ProxyServerIDs = &ids
		if req.ProxyVIP != nil {
			cr.ProxyVIP = *req.ProxyVIP
		}
		if err := cr.validate(ctx, tx); err != nil {
			return err
		}
		if err := s.applyClusterReq(ctx, tx, p.TenantID, id, cr, &prev); err != nil {
			return err
		}
		hf := prev.HostFirewall
		if req.HostFirewall != nil {
			hf = *req.HostFirewall
		}
		if err := recordAudit(ctx, tx, "cloud.cluster.segmentation", "cloud_cluster", id,
			map[string]any{"name": prev.Name, "environment": req.Plan.Environment,
				"dmz": req.Plan.DMZ, "backend": req.Plan.Backend, "backup": req.Plan.Backup,
				"addresses": changed, "proxy_vip": cr.ProxyVIP, "host_firewall": hf,
				"warnings_acknowledged": check.Warnings()}); err != nil {
			return err
		}
		tasks, err = s.reconcileProxiesInTx(ctx, tx, p.TenantID, nil, false, userIDPtr(p))
		out.Applied = err == nil
		return err
	})
	if errors.Is(err, errSegmentationBlocked) {
		writeJSON(w, http.StatusUnprocessableEntity, out)
		return
	}
	if writeClusterError(w, err) || s.writeCloudTxError(w, err) {
		return
	}
	s.deliverCloudTasks(ctx, p.TenantID, tasks)
	writeJSON(w, http.StatusOK, out)
}
