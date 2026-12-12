import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { compareVersions, ErrorText, fmtRelative, fmtTime, Modal, PageHeader } from "../components/ui";
import { BarRows, Donut, StatCard } from "../components/charts";
import { OS_LABEL, OSStateBadge, osTitle } from "../components/OSUpdate";
import { JobStatusBadge, jobLabel } from "./JobsPage";
import { scheduleText } from "./OSUpdatePoliciesPage";

// OS update states in the donut, best to worst, in the app's status
// colours. Unsupported devices are left out; never-scanned devices and
// failed scans share the neutral "no data" slice (the errors are listed
// under Needs attention).
// filter is the OS Updates page filter (?filter=) for the same devices.
const OS_SLICES: { label: string; color: string; states: api.OSUpdateState[]; filter: string }[] = [
  { label: "Up to date", color: "var(--green)", states: ["up_to_date"], filter: "up_to_date" },
  { label: "Updates available", color: "var(--warn)", states: ["updates_available"], filter: "updates_available" },
  { label: "Restart pending", color: "var(--brand)", states: ["reboot_required"], filter: "reboot_required" },
  { label: "Security updates", color: "var(--red)", states: ["security_updates"], filter: "security_updates" },
  { label: "No scan data", color: "var(--text-faint)", states: ["not_scanned", "error"], filter: "no_data" },
];

type AgentRow = {
  id: string;
  hostname: string;
  customer: string;
  platform: string;
  version: string;
  target: string;
  online: boolean;
};

// DeviceList is what a clicked card, slice or bar shows: the devices it
// counts, and where to act on them.
type DeviceList = { title: string; description: string; link: { to: string; label: string } } & (
  | { kind: "os"; rows: api.DeviceOSStatus[] }
  | { kind: "agent"; rows: AgentRow[] }
);

type Attention = {
  key: string;
  deviceId: string;
  hostname: string;
  reason: string;
  tone: "crit" | "warn";
  detail: string;
};

// UpdatesOverviewPage is the Updates section's landing page: the state of
// OS updates and agent updates across the fleet on one screen, with what
// needs attention and what's coming up.
export function UpdatesOverviewPage() {
  const { can } = useAuth();
  const nf = new Intl.NumberFormat();

  const [list, setList] = useState<DeviceList | null>(null);
  const os = useQuery({ queryKey: ["os-updates"], queryFn: api.listOSUpdates, refetchInterval: 30_000 });
  const policies = useQuery({ queryKey: ["os-update-policies"], queryFn: api.listOSUpdatePolicies });
  const rollout = useQuery({ queryKey: ["agent-rollout"], queryFn: api.getAgentRollout, refetchInterval: 15_000 });
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices });
  const releases = useQuery({ queryKey: ["agent-releases"], queryFn: () => api.listReleases() });
  const agentUpdates = useQuery({
    queryKey: ["device-updates"],
    queryFn: api.listDeviceUpdates,
    refetchInterval: 15_000,
  });
  const jobs = useQuery({
    queryKey: ["jobs"],
    queryFn: () => api.listJobs(),
    enabled: can("scripts.read"),
    refetchInterval: 15_000,
  });

  const osDevices = useMemo(() => os.data?.devices ?? [], [os.data]);
  const managed = osDevices.filter((d) => d.supported);
  const count = (...states: api.OSUpdateState[]) => managed.filter((d) => states.includes(d.state)).length;
  const scanned = managed.length - count("not_scanned");
  const upToDate = count("up_to_date");
  const pctUpToDate = scanned > 0 ? Math.round((upToDate / scanned) * 100) : 0;
  const upgrades = managed.filter((d) => d.upgrade_available).length;
  const pendingUpdates = managed.reduce((n, d) => n + d.pending_count, 0);

  const outdated = rollout.data?.outdated ?? [];
  const agentsCurrent = rollout.data?.up_to_date ?? 0;
  const latestAgent = useMemo(() => {
    const vs = (releases.data?.releases ?? []).filter((r) => r.channel === "stable").map((r) => r.version);
    return vs.sort((a, b) => compareVersions(b, a))[0] ?? "";
  }, [releases.data]);

  // Agent versions in use (active devices), newest first.
  const agentVersions = useMemo(() => {
    const m = new Map<string, number>();
    for (const d of devices.data?.devices ?? []) {
      if (d.status !== "active") continue;
      const v = d.agent_version || "unknown";
      m.set(v, (m.get(v) ?? 0) + 1);
    }
    return [...m.entries()]
      .sort((a, b) => compareVersions(b[0], a[0]))
      .map(([version, n]) => ({
        version,
        label: version === latestAgent ? `${version} (latest)` : version,
        value: n,
        color: version === latestAgent ? "var(--green)" : "var(--warn)",
      }));
  }, [devices.data, latestAgent]);

  // OS versions in the fleet, most devices first.
  const osVersions = useMemo(
    () =>
      [...(os.data?.os_versions ?? [])]
        .sort((a, b) => b.devices - a.devices)
        .slice(0, 8)
        .map((v) => ({
          label: `${v.os_name} ${v.os_version}`.trim(),
          value: v.devices,
          color: v.behind > 0 ? "var(--warn)" : "var(--accent)",
        })),
    [os.data],
  );

  const attention = useMemo(() => {
    const out: Attention[] = [];
    for (const d of osDevices) {
      if (d.state === "security_updates") {
        out.push({
          key: `${d.device_id}-sec`, deviceId: d.device_id, hostname: d.hostname, tone: "crit",
          reason: "security updates",
          detail: `${d.security_count} security update${d.security_count === 1 ? "" : "s"} pending`,
        });
      } else if (d.state === "reboot_required") {
        out.push({
          key: `${d.device_id}-reboot`, deviceId: d.device_id, hostname: d.hostname, tone: "warn",
          reason: "restart pending", detail: "restart to finish installing updates",
        });
      } else if (d.state === "error") {
        out.push({
          key: `${d.device_id}-err`, deviceId: d.device_id, hostname: d.hostname, tone: "warn",
          reason: "scan error", detail: d.error.length > 80 ? d.error.slice(0, 80) + "…" : d.error,
        });
      }
    }
    const host = new Map((devices.data?.devices ?? []).map((d) => [d.id, d.hostname]));
    for (const u of agentUpdates.data?.updates ?? []) {
      if (u.phase !== "failed" && u.phase !== "rolled_back") continue;
      out.push({
        key: `${u.device_id}-agent`, deviceId: u.device_id, hostname: host.get(u.device_id) ?? u.device_id,
        tone: "crit", reason: "agent update failed", detail: `update to ${u.version} ${u.phase.replace("_", " ")}`,
      });
    }
    return out.sort((a, b) => (a.tone === b.tone ? a.hostname.localeCompare(b.hostname) : a.tone === "crit" ? -1 : 1));
  }, [osDevices, agentUpdates.data, devices.data]);

  const windows = useMemo(
    () =>
      (policies.data?.policies ?? [])
        .filter((p) => p.enabled && p.next_window_at)
        .sort((a, b) => (a.window_open === b.window_open ? a.next_window_at!.localeCompare(b.next_window_at!) : a.window_open ? -1 : 1))
        .slice(0, 6),
    [policies.data],
  );

  const activity = useMemo(
    () =>
      (jobs.data?.jobs ?? [])
        .filter((j) => j.kind === "os_update" || j.kind === "agent_upgrade")
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
        .slice(0, 8),
    [jobs.data],
  );

  // Opening lists: the devices behind each card, slice and bar.
  const byHost = (a: { hostname: string }, b: { hostname: string }) => a.hostname.localeCompare(b.hostname);
  const openOS = (title: string, description: string, pred: (d: api.DeviceOSStatus) => boolean, query: string) =>
    setList({
      kind: "os",
      title,
      description,
      rows: managed.filter(pred).sort(byHost),
      link: { to: `/os-updates?${query}`, label: "Open in OS Updates" },
    });
  const customerOf = useMemo(() => {
    const m = new Map<string, string>();
    for (const d of devices.data?.devices ?? []) m.set(d.id, d.customer_name);
    return m;
  }, [devices.data]);
  const openOutdatedAgents = () =>
    setList({
      kind: "agent",
      title: "Outdated agents",
      description: "Agents behind the newest release for their platform.",
      rows: outdated
        .map((d) => ({
          id: d.device_id,
          hostname: d.hostname,
          customer: customerOf.get(d.device_id) ?? "",
          platform: d.platform,
          version: d.agent_version || "unknown",
          target: d.target_version,
          online: d.online,
        }))
        .sort(byHost),
      link: { to: "/updates", label: "Open Agent Updates" },
    });
  const openAgentVersion = (version: string) => {
    const target = new Map(outdated.map((d) => [d.device_id, d.target_version]));
    setList({
      kind: "agent",
      title: `Agent ${version}`,
      description:
        version === latestAgent ? "Devices running the latest agent release." : "Devices running this agent release.",
      rows: (devices.data?.devices ?? [])
        .filter((d) => d.status === "active" && (d.agent_version || "unknown") === version)
        .map((d) => ({
          id: d.id,
          hostname: d.hostname,
          customer: d.customer_name,
          platform: d.os,
          version,
          target: target.get(d.id) ?? "",
          online: d.online,
        }))
        .sort(byHost),
      link: { to: "/updates", label: "Open Agent Updates" },
    });
  };

  const ro = rollout.data?.rollout;
  const rolloutActive = ro && (ro.status === "running" || ro.status === "paused");

  return (
    <div>
      <PageHeader
        title="Updates"
        description="Operating system and agent updates across all devices: what is up to date, what needs attention and what is scheduled."
        actions={
          <>
            <Link to="/os-update-automation" className="btn">
              Schedules
            </Link>
            <Link to="/updates" className="btn">
              Agent updates
            </Link>
            <Link to="/os-updates" className="btn primary">
              OS updates
            </Link>
          </>
        }
      />
      <ErrorText error={os.error ?? rollout.error} />
      {list && <DeviceListDialog list={list} onClose={() => setList(null)} />}

      <div className="stat-grid">
        <StatCard
          label="OS up to date"
          value={scanned > 0 ? `${pctUpToDate}%` : "—"}
          sub={`${nf.format(upToDate)} of ${nf.format(scanned)} scanned devices`}
          tone={scanned === 0 ? "default" : pctUpToDate === 100 ? "ok" : "accent"}
          actionLabel="Show the devices that are up to date"
          onClick={() =>
            openOS("OS up to date", "Devices with no OS updates pending.", (d) => d.state === "up_to_date", "filter=up_to_date")
          }
        />
        <StatCard
          label="Security updates"
          value={nf.format(count("security_updates"))}
          sub={count("security_updates") > 0 ? "devices with security updates pending" : "no security updates pending"}
          tone={count("security_updates") > 0 ? "error" : "ok"}
          actionLabel="Show the devices with security updates pending"
          onClick={() =>
            openOS(
              "Security updates",
              "Devices with security updates pending.",
              (d) => d.state === "security_updates",
              "filter=security_updates",
            )
          }
        />
        <StatCard
          label="Restart pending"
          value={nf.format(managed.filter((d) => d.reboot_required).length)}
          sub="to finish installing updates"
          tone={managed.some((d) => d.reboot_required) ? "warn" : "ok"}
          actionLabel="Show the devices waiting for a restart"
          onClick={() =>
            openOS(
              "Restart pending",
              "Devices that need a restart to finish installing updates.",
              (d) => d.reboot_required,
              "filter=reboot_required",
            )
          }
        />
        <StatCard
          label="Pending OS updates"
          value={nf.format(pendingUpdates)}
          sub={`${nf.format(upgrades)} feature / major upgrade${upgrades === 1 ? "" : "s"} available`}
          tone={pendingUpdates > 0 ? "warn" : "ok"}
          actionLabel="Show the devices with OS updates or upgrades pending"
          onClick={() =>
            openOS(
              "Pending OS updates",
              "Devices with OS updates or a feature / major upgrade available.",
              (d) => d.pending_count > 0 || d.upgrade_available,
              "filter=pending",
            )
          }
        />
        <StatCard
          label="Outdated agents"
          value={nf.format(outdated.length)}
          sub={latestAgent ? `${nf.format(agentsCurrent)} on the latest (${latestAgent})` : `${nf.format(agentsCurrent)} up to date`}
          tone={outdated.length > 0 ? "warn" : "ok"}
          actionLabel="Show the outdated agents"
          onClick={openOutdatedAgents}
        />
      </div>

      <div className="chart-grid">
        <div className="panel">
          <div className="panel-head">
            <h2>OS update status</h2>
            <Link to="/os-updates" className="panel-link">
              All devices →
            </Link>
          </div>
          {managed.length === 0 ? (
            <p className="muted">No Windows, Linux or macOS devices yet.</p>
          ) : (
            <Donut
              size={150}
              thickness={18}
              centerLabel="devices"
              segments={OS_SLICES.map((s) => ({ label: s.label, color: s.color, value: count(...s.states) }))}
              onSegmentClick={(seg) => {
                const slice = OS_SLICES.find((s) => s.label === seg.label)!;
                openOS(slice.label, `Devices whose OS update status is “${slice.label.toLowerCase()}”.`,
                  (d) => slice.states.includes(d.state), `filter=${slice.filter}`);
              }}
            />
          )}
          {osDevices.length > managed.length && (
            <p className="panel-foot">
              {osDevices.length - managed.length} device{osDevices.length - managed.length === 1 ? "" : "s"} on an
              unsupported OS not shown.
            </p>
          )}
        </div>

        <div className="panel">
          <div className="panel-head">
            <h2>Agent versions</h2>
            <Link to="/updates" className="panel-link">
              Agent updates →
            </Link>
          </div>
          <BarRows
            items={agentVersions}
            emptyText="No active devices."
            onItemClick={(it) => {
              const v = agentVersions.find((a) => a.label === it.label);
              if (v) openAgentVersion(v.version);
            }}
          />
          <p className="panel-foot">
            {rolloutActive ? (
              <>
                Rolling update {ro!.status}: {ro!.updated_count} updated, {outdated.length} to go.
                {ro!.status === "paused" && ro!.paused_reason ? ` ${ro!.paused_reason}` : ""}
              </>
            ) : outdated.length > 0 ? (
              `${outdated.length} agent${outdated.length === 1 ? "" : "s"} behind the newest release for their platform. Start a rolling update on the Agent Updates page.`
            ) : (
              "Every agent runs the newest release for its platform."
            )}
          </p>
        </div>

        <div className="panel">
          <div className="panel-head">
            <h2>Operating systems</h2>
            <Link to="/os-updates" className="panel-link">
              Builds →
            </Link>
          </div>
          <BarRows
            items={osVersions}
            emptyText="No scan results yet."
            onItemClick={(it) =>
              openOS(
                it.label,
                "Devices on this operating system version.",
                (d) => `${d.os_name} ${d.os_version}`.trim() === it.label,
                `q=${encodeURIComponent(it.label)}`,
              )
            }
          />
          {(os.data?.os_versions ?? []).some((v) => v.behind > 0) && (
            <p className="panel-foot">Amber: some devices on that version are behind the newest build in the fleet.</p>
          )}
        </div>
      </div>

      <div className="chart-grid">
        <div className="panel">
          <div className="panel-head">
            <h2>Needs attention</h2>
            {attention.length > 0 && <span className="muted">{attention.length}</span>}
          </div>
          {attention.length === 0 ? (
            <p className="muted">Nothing needs attention.</p>
          ) : (
            <ul className="update-attention">
              {attention.slice(0, 8).map((a) => (
                <li key={a.key}>
                  <span className={`badge ${a.tone === "crit" ? "badge-crit" : "badge-warn"}`}>{a.reason}</span>
                  <Link to={`/devices/${a.deviceId}`}>{a.hostname}</Link>
                  <span className="muted">{a.detail}</span>
                </li>
              ))}
            </ul>
          )}
          {attention.length > 8 && (
            <p className="panel-foot">
              And {attention.length - 8} more. <Link to="/os-updates">See all devices</Link>
            </p>
          )}
        </div>

        <div className="panel">
          <div className="panel-head">
            <h2>Upcoming update windows</h2>
            <Link to="/os-update-automation" className="panel-link">
              Schedules →
            </Link>
          </div>
          {windows.length === 0 ? (
            <p className="muted">
              No scheduled OS updates.{" "}
              {can("osupdates.manage") && <Link to="/os-update-automation">Create a maintenance window</Link>}
            </p>
          ) : (
            <ul className="update-windows">
              {windows.map((p) => (
                <li key={p.id}>
                  <div>
                    <strong>{p.name}</strong>
                    <div className="muted">{scheduleText(p)}</div>
                  </div>
                  {p.window_open ? (
                    <span className="badge badge-warn">running now</span>
                  ) : (
                    <span className="muted" title={fmtTime(p.next_window_at)}>
                      {relativeFuture(p.next_window_at!)}
                    </span>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>

      {can("scripts.read") && (
        <div className="panel" style={{ marginTop: 14 }}>
          <div className="panel-head">
            <h2>Recent update activity</h2>
            <Link to="/jobs" className="panel-link">
              All jobs →
            </Link>
          </div>
          {activity.length === 0 ? (
            <p className="muted">No update jobs yet.</p>
          ) : (
            <table className="data-table">
              <thead>
                <tr>
                  <th>Device</th>
                  <th>Run</th>
                  <th>Status</th>
                  <th>Started</th>
                </tr>
              </thead>
              <tbody>
                {activity.map((j) => (
                  <tr key={j.id} data-ai-context={`job id ${j.id} on device ${j.hostname} (device id ${j.device_id})`}>
                    <td>
                      <Link to={`/devices/${j.device_id}`}>{j.hostname}</Link>
                    </td>
                    <td>{jobLabel(j)}</td>
                    <td>
                      <JobStatusBadge status={j.status} />
                    </td>
                    <td className="muted">{fmtRelative(j.created_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}

      <p className="muted" style={{ marginTop: 14 }}>
        Devices are scanned for OS updates every 12 hours.{" "}
        {managed.length > 0 &&
          `Platforms: ${Object.entries(
            managed.reduce<Record<string, number>>((m, d) => ({ ...m, [d.os]: (m[d.os] ?? 0) + 1 }), {}),
          )
            .map(([o, n]) => `${n} ${OS_LABEL[o] ?? o}`)
            .join(", ")}.`}
      </p>
    </div>
  );
}

/** "in 3 h", "in 2 days": time until a future moment. */
function relativeFuture(iso: string): string {
  const ms = new Date(iso).getTime() - Date.now();
  if (ms <= 0) return "now";
  const min = Math.round(ms / 60_000);
  if (min < 60) return `in ${min} min`;
  const h = Math.round(min / 60);
  if (h < 48) return `in ${h} h`;
  return `in ${Math.round(h / 24)} days`;
}

function DeviceListDialog({ list, onClose }: { list: DeviceList; onClose: () => void }) {
  const n = list.rows.length;
  return (
    <Modal title={`${list.title} · ${n} device${n === 1 ? "" : "s"}`} onClose={onClose}>
      <p className="muted" style={{ marginTop: 0 }}>
        {list.description}
      </p>
      {n === 0 ? (
        <p className="muted">No devices.</p>
      ) : (
        <div className="device-list-scroll">
          <table className="data-table">
            {list.kind === "os" ? (
              <>
                <thead>
                  <tr>
                    <th>Device</th>
                    <th>Operating system</th>
                    <th>Status</th>
                    <th>Pending</th>
                  </tr>
                </thead>
                <tbody>
                  {list.rows.map((d) => (
                    <tr key={d.device_id} data-ai-context={`device ${d.hostname} (device id ${d.device_id})`}>
                      <td>
                        <Link to={`/devices/${d.device_id}`}>{d.hostname}</Link>
                        <div className="muted">{d.customer_name}</div>
                      </td>
                      <td>
                        {osTitle(d)}
                        {d.os_build && <div className="muted mono">{d.os_build}</div>}
                      </td>
                      <td>
                        <OSStateBadge state={d.state} device={d} />
                        {d.upgrade_available && d.latest_version && (
                          <div className="muted">upgrade to {d.latest_version}</div>
                        )}
                      </td>
                      <td>
                        {d.pending_count}
                        {d.security_count > 0 && <span className="muted"> ({d.security_count} security)</span>}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </>
            ) : (
              <>
                <thead>
                  <tr>
                    <th>Device</th>
                    <th>Platform</th>
                    <th>Agent</th>
                    <th>Newest</th>
                  </tr>
                </thead>
                <tbody>
                  {list.rows.map((d) => (
                    <tr key={d.id} data-ai-context={`device ${d.hostname} (device id ${d.id})`}>
                      <td>
                        <Link to={`/devices/${d.id}`}>{d.hostname}</Link>
                        <div className="muted">
                          {d.customer}
                          {!d.online && " · offline"}
                        </div>
                      </td>
                      <td>{d.platform}</td>
                      <td className="mono">{d.version}</td>
                      <td className="mono">{d.target || <span className="muted">current</span>}</td>
                    </tr>
                  ))}
                </tbody>
              </>
            )}
          </table>
        </div>
      )}
      <div className="form-actions">
        <Link to={list.link.to} className="btn primary">
          {list.link.label} →
        </Link>
        <button type="button" onClick={onClose}>
          Close
        </button>
      </div>
    </Modal>
  );
}
