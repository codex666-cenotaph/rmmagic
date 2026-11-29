package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/api/agentupgrade"
	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// agentUpgradeActionID keys the blast-radius confirmation for agent upgrades
// (the confirm token is bound to an action ID, normally a script's).
var agentUpgradeActionID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("rmmagic.agent_upgrade"))

const (
	agentUpgradeTimeoutS = 600
	agentUpgradeExpiry   = 7 * 24 * time.Hour
)

type agentUpgradeReq struct {
	DeviceIDs    []uuid.UUID `json:"device_ids"`
	ConfirmToken string      `json:"confirm_token"`
}

type agentUpgradeResult struct {
	DeviceID uuid.UUID  `json:"device_id"`
	Hostname string     `json:"hostname"`
	JobID    *uuid.UUID `json:"job_id,omitempty"`
	Version  string     `json:"version,omitempty"`
	Skipped  string     `json:"skipped,omitempty"`
}

// handleAgentUpgrade replaces agents that can't take signed updates (built
// before trusted update keys were embedded: they refuse every offer) with
// the newest release for their platform and channel, once, through a
// built-in script job — the one channel every agent version supports.
//
// The job carries the release's sha256 from the catalog, so the device
// checks the download against a value it received over its authenticated
// connection.
func (s *Server) handleAgentUpgrade(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)

	var req agentUpgradeReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.DeviceIDs) == 0 {
		writeError(w, http.StatusBadRequest, "device_ids is required")
		return
	}
	target := store.JobTarget{DeviceIDs: req.DeviceIDs}
	expiresAt := time.Now().Add(agentUpgradeExpiry)

	var jobs []createdJob
	var results []agentUpgradeResult
	confirmed := true
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := resolveAuthorizedTarget(ctx, tx, target, auth.PermAgentUpdate)
		if err != nil {
			return err
		}
		if len(devices) == 0 {
			return errNoTargetDevices
		}
		if !s.requireBlastRadiusAck(w, p.TenantID, agentUpgradeActionID, target, len(devices), req.ConfirmToken) {
			confirmed = false
			return nil
		}
		for _, d := range devices {
			dev, err := store.GetDevice(ctx, tx, d.ID)
			if err != nil {
				return err
			}
			res := agentUpgradeResult{DeviceID: dev.ID, Hostname: dev.Hostname}
			lang, body, ok := agentupgrade.Script(dev.OS)
			if !ok {
				res.Skipped = "remote upgrade isn't supported on " + dev.OS
				results = append(results, res)
				continue
			}
			channel := dev.UpdateChannel
			if !validChannels[channel] {
				channel = "stable"
			}
			rel, err := store.LatestDownloadableRelease(ctx, tx, channel, dev.OS, dev.Arch)
			if errors.Is(err, store.ErrNotFound) {
				res.Skipped = "no " + channel + " release registered for " + dev.OS + "/" + dev.Arch
				results = append(results, res)
				continue
			}
			if err != nil {
				return err
			}
			params, err := json.Marshal(map[string]string{
				"SHA256":        rel.SHA256,
				"VERSION":       rel.Version,
				"DOWNLOAD_PATH": publicReleasePath(rel, channel),
			})
			if err != nil {
				return err
			}
			jobID, commandID, err := store.CreateAgentUpgradeJob(ctx, tx,
				p.TenantID, dev.ID, &p.UserID, agentUpgradeTimeoutS, expiresAt, params, body, lang)
			if err != nil {
				return err
			}
			jobs = append(jobs, createdJob{JobID: jobID, DeviceID: dev.ID, CommandID: commandID})
			res.JobID = &jobID
			res.Version = rel.Version
			results = append(results, res)
		}
		return recordAudit(ctx, tx, "agent.upgrade", "device", uuid.Nil,
			map[string]any{"device_ids": req.DeviceIDs, "device_count": len(devices), "jobs": len(jobs)})
	})
	if errors.Is(err, errNoTargetDevices) {
		writeError(w, http.StatusBadRequest, errNoTargetDevices.Error())
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if !confirmed {
		return
	}

	s.deliverJobs(ctx, p.TenantID, jobs)
	writeJSON(w, http.StatusCreated, map[string]any{
		"results": results,
		"queued":  len(jobs),
	})
}

// publicReleasePath is the unauthenticated installer download for exactly
// this release (see handlePublicReleaseDownload).
func publicReleasePath(rel store.AgentRelease, channel string) string {
	file := "rmmagent-" + rel.OS + "-" + rel.Arch
	if rel.OS == "windows" {
		file += ".exe"
	}
	q := url.Values{"channel": {channel}, "version": {rel.Version}}
	return "/releases/latest/" + file + "?" + q.Encode()
}
