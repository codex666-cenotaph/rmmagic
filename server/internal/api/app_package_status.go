package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/winget"
)

// packageDeviceStatus is one device's deployment state for a package.
//
// State:
//   - installed: inventory shows the app (detection matches);
//   - installing: an install job is queued, sent or running;
//   - failed: the newest install job failed, timed out or expired;
//   - pending: in scope, no install yet (the next reconcile creates one);
//   - succeeded: the install job succeeded but inventory doesn't show the
//     app yet.
type packageDeviceStatus struct {
	DeviceID     uuid.UUID  `json:"device_id"`
	Hostname     string     `json:"hostname"`
	CustomerID   uuid.UUID  `json:"customer_id"`
	CustomerName string     `json:"customer_name"`
	SiteName     string     `json:"site_name"`
	Online       bool       `json:"online"`
	Rules        []string   `json:"rules"`
	State        string     `json:"state"`
	JobID        *uuid.UUID `json:"job_id"`
	JobStatus    string     `json:"job_status"`
	JobAt        *time.Time `json:"job_at"`
	ExitCode     *int       `json:"exit_code"`
	Error        string     `json:"error"`
}

type packageStatusResp struct {
	Devices []packageDeviceStatus `json:"devices"`
	Summary map[string]int        `json:"summary"`
}

// handleAppPackageStatus reports, for every device an enabled deployment
// rule of the package targets, whether the app is installed and how the
// newest install attempt went. It applies the reconciler's own scope,
// OS, tag and hostname matching and detection.
func (s *Server) handleAppPackageStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	resp := packageStatusResp{Devices: []packageDeviceStatus{}, Summary: map[string]int{}}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		pkg, err := store.GetAppPackage(ctx, tx, id)
		if err != nil {
			return err
		}
		install, _ := store.ParseAppInstall(pkg.Install)
		var det store.AppDetection
		_ = json.Unmarshal(pkg.Detection, &det)
		if len(det.Names) == 0 && install.Method == store.InstallPackages {
			det = store.AppDetection{Method: store.DetectPackageName, Names: install.Packages}
		}

		rules, err := store.ListDeploymentRules(ctx, tx)
		if err != nil {
			return err
		}
		byDevice := map[uuid.UUID]*packageDeviceStatus{}
		var order []uuid.UUID
		for _, rule := range rules {
			if rule.PackageID != pkg.ID || !rule.Enabled {
				continue
			}
			var f store.DeploymentFilters
			_ = json.Unmarshal(rule.Filters, &f)
			var hostRe *regexp.Regexp
			if f.HostnameRegex != "" {
				if hostRe, err = regexp.Compile(f.HostnameRegex); err != nil {
					continue
				}
			}
			devs, err := store.DevicesInScope(ctx, tx, rule.ScopeType, rule.ScopeID)
			if err != nil {
				return err
			}
			for _, d := range devs {
				if !store.DeviceMatchesRule(d, pkg.OS, f, hostRe) {
					continue
				}
				if st, ok := byDevice[d.ID]; ok {
					st.Rules = append(st.Rules, rule.Name)
					continue
				}
				byDevice[d.ID] = &packageDeviceStatus{
					DeviceID: d.ID, Hostname: d.Hostname,
					CustomerID: d.CustomerID, CustomerName: d.CustomerName, SiteName: d.SiteName,
					Online: d.LastSeenAt != nil && time.Since(*d.LastSeenAt) < onlineWindow,
					Rules:  []string{rule.Name},
				}
				order = append(order, d.ID)
			}
		}

		var pkgs []string
		var scriptID *uuid.UUID
		var match map[string]string
		if install.RunsScript() {
			scriptID = install.ScriptID
			if id := install.Parameters[winget.ParamPackageID]; install.Method == store.InstallWinget && id != "" {
				match = map[string]string{winget.ParamPackageID: id}
			}
		} else {
			pkgs = install.Packages
		}
		jobs, err := store.LatestPackageInstallJobs(ctx, tx, pkgs, scriptID, match)
		if err != nil {
			return err
		}

		for _, devID := range order {
			st := byDevice[devID]
			installed, err := store.DeviceHasApp(ctx, tx, devID, det)
			if err != nil {
				return err
			}
			if j, ok := jobs[devID]; ok {
				jid := j.JobID
				st.JobID, st.JobStatus, st.ExitCode = &jid, j.Status, j.ExitCode
				at := j.CreatedAt
				if j.FinishedAt != nil {
					at = *j.FinishedAt
				}
				st.JobAt = &at
				if !installed {
					st.Error = j.Output
				}
			}
			switch {
			case installed:
				st.State = "installed"
			case st.JobStatus == "pending" || st.JobStatus == "sent" || st.JobStatus == "running":
				st.State = "installing"
			case st.JobStatus == "failed" || st.JobStatus == "timed_out" || st.JobStatus == "expired":
				st.State = "failed"
			case st.JobStatus == "succeeded":
				st.State = "succeeded"
			default:
				st.State = "pending"
			}
			resp.Summary[st.State]++
			resp.Devices = append(resp.Devices, *st)
		}
		sort.SliceStable(resp.Devices, func(a, b int) bool {
			return resp.Devices[a].Hostname < resp.Devices[b].Hostname
		})
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
