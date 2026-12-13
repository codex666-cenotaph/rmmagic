import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, fmtRelative, fmtTime } from "../components/ui";
import { OSStateBadge, osTitle, RebootButton, UpdateOSButton } from "../components/OSUpdate";
import { JobStatusBadge, jobLabel } from "./JobsPage";

const CLASS_LABEL: Record<api.DeviceClass, string> = {
  "": "unknown",
  server: "server",
  workstation: "workstation",
};

// DeviceOSUpdatesTab is the device page's OS Updates tab: the installed
// build, the newest version available to it, pending updates and the
// recent scan/install runs.
export function DeviceOSUpdatesTab({ device }: { device: api.Device }) {
  const { can } = useAuth();
  const qc = useQueryClient();
  const canInstall = can("osupdates.install");
  const q = useQuery({
    queryKey: ["device-os-updates", device.id],
    queryFn: () => api.getDeviceOSUpdates(device.id),
    refetchInterval: (query) => {
      const s = query.state.data?.status;
      return s && (s.scan_in_flight || s.install_in_flight) ? 5_000 : 30_000;
    },
  });
  const scan = useMutation({
    mutationFn: () => api.scanOSUpdates({ device_ids: [device.id] }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["device-os-updates", device.id] });
      void qc.invalidateQueries({ queryKey: ["os-updates"] });
    },
  });

  if (q.isLoading) return <p>Loading OS update status…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const { status: s, updates, jobs } = q.data!;
  const busy = s.scan_in_flight || s.install_in_flight;
  const scanSkipped = scan.data?.results.find((r) => r.skipped)?.skipped;

  if (!s.supported) {
    return (
      <div className="panel">
        <p className="muted">OS updates are supported on Windows, Linux and macOS; this device runs {device.os}.</p>
      </div>
    );
  }

  return (
    <div style={{ display: "grid", gap: 16 }}>
      <div className="panel">
        <div className="section-header">
          <div>
            <h2>
              {osTitle(s)} <OSStateBadge state={s.state} device={s} />
            </h2>
            <p className="section-desc">
              {s.scanned_at ? `Scanned ${fmtRelative(s.scanned_at)}` : "Not scanned yet"}
              {s.source && ` via ${s.source}`}
              {s.scan_in_flight && " · scan running…"}
              {s.install_in_flight && " · installing updates…"}
              {s.reboot_in_flight && " · restarting…"}
            </p>
          </div>
          <div className="page-actions">
            {canInstall && device.status !== "decommissioned" && (
              <button type="button" disabled={busy || scan.isPending} onClick={() => scan.mutate()}>
                {s.scan_in_flight ? "Scanning…" : "Scan now"}
              </button>
            )}
            {device.status !== "decommissioned" && (
              <>
                <UpdateOSButton device={device} />
                <RebootButton
                  device={device}
                  rebootPending={s.reboot_required}
                  busy={s.reboot_in_flight || s.install_in_flight}
                />
              </>
            )}
          </div>
        </div>
        <ErrorText error={scan.error} />
        {scanSkipped && <p className="muted">Scan not queued: {scanSkipped}</p>}
        {s.error && <p className="error">Last scan failed: {s.error}</p>}

        <dl className="kv-grid">
          <dt>Build</dt>
          <dd className="mono">{s.os_build || "—"}</dd>
          <dt>Latest version available</dt>
          <dd>
            {s.latest_version ? (
              <>
                {s.latest_version}{" "}
                {s.upgrade_available && <span className="badge badge-warn">upgrade available</span>}
              </>
            ) : s.scanned_at ? (
              "on the latest version"
            ) : (
              "—"
            )}
          </dd>
          <dt>Newest build in the fleet</dt>
          <dd className="mono">
            {s.fleet_latest_build || "—"}{" "}
            {s.behind_fleet && <span className="badge badge-warn">behind</span>}
          </dd>
          <dt>Pending updates</dt>
          <dd>
            {s.pending_count} ({s.security_count} security)
          </dd>
          <dt>Restart</dt>
          <dd>
            {s.reboot_in_flight ? (
              <span className="badge badge-warn">restarting…</span>
            ) : s.reboot_required ? (
              <span className="badge badge-warn">restart pending</span>
            ) : (
              "not required"
            )}
            {s.last_reboot_at && <span className="muted"> · last restarted {fmtRelative(s.last_reboot_at)}</span>}
          </dd>
          <dt>Device class</dt>
          <dd>
            {CLASS_LABEL[s.class]}
            {s.class !== s.detected_class && s.detected_class && ` (detected ${s.detected_class}, overridden by tag)`}
          </dd>
          <dt>Last install</dt>
          <dd>
            {s.last_install_at
              ? `${fmtTime(s.last_install_at)} · ${s.last_install_status || "unknown"} · ${s.last_install_count} installed`
              : "never"}
          </dd>
        </dl>
      </div>

      <div className="panel">
        <h2>Pending updates</h2>
        {updates.length === 0 ? (
          <p className="muted">{s.scanned_at ? "No pending updates." : "Run a scan to list pending updates."}</p>
        ) : (
          <table className="data-table">
            <thead>
              <tr>
                <th>Update</th>
                <th>Version</th>
                <th>Category</th>
                <th>Restart</th>
              </tr>
            </thead>
            <tbody>
              {updates.map((u) => (
                <tr key={u.id}>
                  <td>
                    {u.title} {u.security && <span className="badge badge-crit">security</span>}
                    {u.category === "definitions" && <span className="badge">definitions</span>}
                    {u.title !== u.id && <div className="muted mono">{u.id}</div>}
                  </td>
                  <td className="mono">
                    {u.current && u.version ? `${u.current} → ${u.version}` : u.version || "—"}
                  </td>
                  <td>{u.category || "—"}</td>
                  <td>{u.reboot ? "yes" : ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {jobs.length > 0 && (
        <div className="panel">
          <h2>Recent runs</h2>
          <table className="data-table">
            <thead>
              <tr>
                <th>Run</th>
                <th>Status</th>
                <th>Created</th>
                <th>Finished</th>
              </tr>
            </thead>
            <tbody>
              {jobs.map((j) => (
                <tr key={j.id} data-ai-context={`OS update job id ${j.id}`}>
                  <td>{jobLabel(j)}</td>
                  <td>
                    <JobStatusBadge status={j.status} />
                  </td>
                  <td>{fmtTime(j.created_at)}</td>
                  <td>{j.finished_at ? fmtTime(j.finished_at) : "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="muted">
            Output is on the <Link to="/jobs">Jobs</Link> page.
          </p>
        </div>
      )}
    </div>
  );
}
