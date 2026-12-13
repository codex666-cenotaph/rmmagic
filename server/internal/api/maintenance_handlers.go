package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/worker"
)

// Maintenance settings (Settings → Maintenance): how many agent versions
// the global release catalog keeps per channel, and after how many days
// offline a device is decommissioned.

type maintenanceJSON struct {
	KeepAgentVersions int  `json:"keep_agent_versions"`
	MaxKeepVersions   int  `json:"max_keep_versions"`
	AgentReleases     int  `json:"agent_releases"`
	AgentVersions     int  `json:"agent_versions"`
	CanEditReleases   bool `json:"can_edit_releases"`

	DecommissionOfflineDays int `json:"decommission_offline_days"`
	MinOfflineDays          int `json:"min_offline_days"`
	MaxOfflineDays          int `json:"max_offline_days"`
	// Active devices that would be decommissioned at the current setting.
	OfflineDevicesPastLimit int `json:"offline_devices_past_limit"`
}

func (s *Server) loadMaintenance(ctx context.Context, p *auth.Principal) (maintenanceJSON, error) {
	out := maintenanceJSON{
		MaxKeepVersions: store.MaxKeepAgentVersions,
		MinOfflineDays:  store.MinDecommissionOfflineDays,
		MaxOfflineDays:  store.MaxDecommissionOfflineDays,
		CanEditReleases: p.HasTenantWide(auth.PermAgentUpdate),
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		var err error
		if out.KeepAgentVersions, err = store.GetKeepAgentVersions(ctx, tx); err != nil {
			return err
		}
		if out.AgentReleases, out.AgentVersions, err = store.AgentReleaseCounts(ctx, tx); err != nil {
			return err
		}
		if out.DecommissionOfflineDays, err = store.GetDecommissionOfflineDays(ctx, tx); err != nil {
			return err
		}
		if out.DecommissionOfflineDays > 0 {
			stale, err := store.ListStaleDevices(ctx, tx,
				time.Now().AddDate(0, 0, -out.DecommissionOfflineDays), 10000)
			if err != nil {
				return err
			}
			out.OfflineDevicesPastLimit = len(stale)
		}
		return nil
	})
	return out, err
}

func (s *Server) handleGetMaintenance(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	out, err := s.loadMaintenance(ctx, p)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleUpdateMaintenance(w http.ResponseWriter, r *http.Request) {
	if !requireTenantWide(w, r, auth.PermTenantManage) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var req struct {
		KeepAgentVersions       *int `json:"keep_agent_versions"`
		DecommissionOfflineDays *int `json:"decommission_offline_days"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.KeepAgentVersions == nil && req.DecommissionOfflineDays == nil {
		writeError(w, http.StatusBadRequest, "nothing to update")
		return
	}
	if k := req.KeepAgentVersions; k != nil {
		// The catalog is shared by every tenant: only users who may manage
		// agent releases change how much of it is kept.
		if !p.HasTenantWide(auth.PermAgentUpdate) {
			writeError(w, http.StatusForbidden, "changing kept agent versions needs the agent update permission")
			return
		}
		if *k < 0 || *k > store.MaxKeepAgentVersions {
			writeError(w, http.StatusBadRequest,
				fmt.Sprintf("keep_agent_versions must be 0 (keep all) or between 1 and %d", store.MaxKeepAgentVersions))
			return
		}
	}
	if d := req.DecommissionOfflineDays; d != nil && *d != 0 &&
		(*d < store.MinDecommissionOfflineDays || *d > store.MaxDecommissionOfflineDays) {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("decommission_offline_days must be 0 (off) or between %d and %d",
				store.MinDecommissionOfflineDays, store.MaxDecommissionOfflineDays))
		return
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		details := map[string]any{}
		if k := req.KeepAgentVersions; k != nil {
			if err := store.SaveKeepAgentVersions(ctx, tx, *k); err != nil {
				return err
			}
			details["keep_agent_versions"] = *k
		}
		if d := req.DecommissionOfflineDays; d != nil {
			if err := store.SaveDecommissionOfflineDays(ctx, tx, p.TenantID, *d); err != nil {
				return err
			}
			details["decommission_offline_days"] = *d
		}
		return recordAudit(ctx, tx, "settings.maintenance.update", "tenant", p.TenantID, details)
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// Trim the catalog now rather than at the worker's next pass.
	if req.KeepAgentVersions != nil {
		if err := worker.PruneAgentReleases(ctx, s.Store, s.Blobs, s.Log); err != nil {
			s.Log.Error("prune agent releases after settings change failed", "error", err)
		}
	}
	out, err := s.loadMaintenance(ctx, p)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
