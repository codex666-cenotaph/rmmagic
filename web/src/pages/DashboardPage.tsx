import { ReactNode, useMemo } from "react";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import type { Device } from "../api/client";
import { useAuth } from "../auth";
import { compareVersions, fmtRelative } from "../components/ui";

/* ---- Small inline icons (feather / lucide style) ---- */
type IcoProps = { size?: number };
function Ico({ size = 16, d, fill }: IcoProps & { d: string; fill?: boolean }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill={fill ? "currentColor" : "none"}
      stroke="currentColor"
      strokeWidth="1.75"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d={d} />
    </svg>
  );
}
const ServerIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 16}
    height={p.size ?? 16}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <rect x="2" y="3" width="20" height="8" rx="2" />
    <rect x="2" y="13" width="20" height="8" rx="2" />
    <path d="M6 7h.01M6 17h.01" />
  </svg>
);
const MonitorIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 16}
    height={p.size ?? 16}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <rect x="2" y="3" width="20" height="14" rx="2" />
    <path d="M8 21h8M12 17v4" />
  </svg>
);
const CheckIco = (p: IcoProps) => <Ico size={p.size} d="M20 6 9 17l-5-5" />;
const XIco = (p: IcoProps) => <Ico size={p.size} d="M18 6 6 18M6 6l12 12" />;
const ArrowUpIco = (p: IcoProps) => <Ico size={p.size} d="M12 19V5M5 12l7-7 7 7" />;
const ChevronRightIco = (p: IcoProps) => <Ico size={p.size} d="m9 18 6-6-6-6" />;
const RefreshIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 15}
    height={p.size ?? 15}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.9"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <path d="M21 12a9 9 0 1 1-3-6.7L21 8" />
    <path d="M21 3v5h-5" />
  </svg>
);
const PlusIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 15}
    height={p.size ?? 15}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="2.4"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <path d="M12 5v14M5 12h14" />
  </svg>
);
const ArrowUpCircleIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 16}
    height={p.size ?? 16}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <circle cx="12" cy="12" r="10" />
    <path d="m16 12-4-4-4 4M12 16V8" />
  </svg>
);
const CpuIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 16}
    height={p.size ?? 16}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <rect x="6" y="6" width="12" height="12" rx="2" />
    <path d="M9 2v2M15 2v2M9 20v2M15 20v2M2 9h2M2 15h2M20 9h2M20 15h2" />
  </svg>
);
const BuildingIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 16}
    height={p.size ?? 16}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <path d="M3 21h18M5 21V5a2 2 0 0 1 2-2h6a2 2 0 0 1 2 2v16M15 21V9h2a2 2 0 0 1 2 2v10" />
    <path d="M9 7h2M9 11h2M9 15h2" />
  </svg>
);
const ShieldCheckIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 20}
    height={p.size ?? 20}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <path d="M12 3l8 3v5c0 5-3.4 8.3-8 10-4.6-1.7-8-5-8-10V6l8-3z" />
    <path d="M9 12l2 2 4-4" />
  </svg>
);
const BellIco = (p: IcoProps) => (
  <svg
    width={p.size ?? 20}
    height={p.size ?? 20}
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth="1.75"
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
  >
    <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
    <path d="M13.7 21a2 2 0 0 1-3.4 0" />
  </svg>
);

/* ---- helpers ---- */
function meterColor(pct: number | null): string {
  if (pct === null) return "var(--text-faint)";
  if (pct >= 90) return "var(--red)";
  if (pct >= 70) return "var(--amber)";
  return "var(--green)";
}

function sparkPath(values: number[], w: number, h: number, pad = 3) {
  if (values.length === 0) return { line: "", area: "" };
  const max = Math.max(1, ...values);
  const n = values.length;
  const step = n > 1 ? (w - pad * 2) / (n - 1) : 0;
  const pts = values.map((v, i) => {
    const x = pad + i * step;
    const y = h - pad - (v / max) * (h - pad * 2);
    return [x, y] as const;
  });
  if (n === 1) {
    pts.push([w - pad, pts[0][1]]);
  }
  const line = pts.map(([x, y], i) => `${i ? "L" : "M"}${x.toFixed(1)},${y.toFixed(1)}`).join(" ");
  const area = `${line} L${(w - pad).toFixed(1)},${h - pad} L${pad},${h - pad} Z`;
  return { line, area };
}

function groupCount(values: string[]): { label: string; value: number }[] {
  const map = new Map<string, number>();
  for (const v of values) map.set(v, (map.get(v) ?? 0) + 1);
  return [...map.entries()]
    .map(([label, value]) => ({ label, value }))
    .sort((a, b) => b.value - a.value);
}

const HEALTH_RANK: Record<string, number> = {
  critical: 0,
  warning: 1,
  unknown: 2,
  healthy: 3,
};

export function DashboardPage() {
  const { me, can } = useAuth();
  const qc = useQueryClient();
  const canDevices = can("devices.read");
  const canAlerts = can("alerts.read");
  const canScripts = can("scripts.read");
  const canEnroll = can("devices.enroll");

  const devicesQ = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    refetchInterval: 15_000,
    enabled: canDevices,
  });
  const alertsQ = useQuery({
    queryKey: ["alerts", "firing", "dashboard"],
    queryFn: () => api.listAlerts({ status: "firing", limit: 100 }),
    refetchInterval: 15_000,
    enabled: canAlerts,
  });
  const jobsQ = useQuery({
    queryKey: ["jobs"],
    queryFn: () => api.listJobs(),
    refetchInterval: 20_000,
    enabled: canScripts,
  });
  const customersQ = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    refetchInterval: 60_000,
  });

  const devices = useMemo(() => devicesQ.data?.devices ?? [], [devicesQ.data]);
  const active = useMemo(
    () => devices.filter((d) => d.status !== "decommissioned"),
    [devices],
  );
  const online = active.filter((d) => d.online).length;
  const offline = active.length - online;

  const byOS = useMemo(() => groupCount(active.map((d) => d.os || "unknown")), [active]);
  const byCustomer = useMemo(
    () => groupCount(active.map((d) => d.customer_name || "unknown")),
    [active],
  );
  const customers = customersQ.data?.customers ?? [];

  const versions = useMemo(() => {
    const counts = groupCount(active.map((d) => d.agent_version || "unknown"));
    const newest =
      counts.length > 0
        ? counts
            .map((c) => c.label)
            .filter((v) => v !== "unknown")
            .sort(compareVersions)
            .at(-1) ?? null
        : null;
    return { counts, newest };
  }, [active]);

  const isOutdated = (d: Device) =>
    !!versions.newest &&
    !!d.agent_version &&
    d.agent_version !== "unknown" &&
    compareVersions(d.agent_version, versions.newest) < 0;
  const outdated = active.filter(isOutdated).length;

  const alerts = alertsQ.data?.alerts ?? [];
  const critical = alerts.filter((a) => a.severity === "critical").length;

  const jobs = jobsQ.data?.jobs ?? [];
  const now = Date.now();
  const jobs24h = jobs.filter(
    (j) => now - new Date(j.created_at).getTime() < 86_400_000,
  );
  const ok24 = jobs24h.filter((j) => j.status === "succeeded").length;
  const failed24 = jobs24h.filter(
    (j) => j.status === "failed" || j.status === "timed_out",
  ).length;

  const terminal = jobs.filter(
    (j) =>
      j.status === "succeeded" ||
      j.status === "failed" ||
      j.status === "timed_out" ||
      j.status === "expired",
  );
  const succeeded = jobs.filter((j) => j.status === "succeeded").length;
  const failedTotal = terminal.length - succeeded;
  const successRate = terminal.length > 0 ? (succeeded / terminal.length) * 100 : null;

  // 7-day job volume for the sparkline.
  const sparkValues = useMemo(() => {
    const buckets = new Array(7).fill(0);
    for (const j of jobs) {
      const days = Math.floor((now - new Date(j.created_at).getTime()) / 86_400_000);
      if (days >= 0 && days < 7) buckets[6 - days] += 1;
    }
    return buckets;
  }, [jobs, now]);

  const feed = useMemo(
    () =>
      [...jobs]
        .sort((a, b) => {
          const ta = new Date(a.finished_at || a.sent_at || a.created_at).getTime();
          const tb = new Date(b.finished_at || b.sent_at || b.created_at).getTime();
          return tb - ta;
        })
        .slice(0, 4),
    [jobs],
  );

  // Endpoint health rows — worst-first, capped, with live stats.
  const rows = useMemo(
    () =>
      [...active]
        .sort((a, b) => {
          const ha = HEALTH_RANK[a.health] ?? 3;
          const hb = HEALTH_RANK[b.health] ?? 3;
          if (ha !== hb) return ha - hb;
          if (a.online !== b.online) return a.online ? 1 : -1;
          return a.hostname.localeCompare(b.hostname);
        })
        .slice(0, 6),
    [active],
  );

  const statsResults = useQueries({
    queries: rows.map((d) => ({
      queryKey: ["device-stats-dash", d.id],
      queryFn: () => api.getDeviceStats(d.id),
      refetchInterval: 30_000,
      enabled: canDevices,
      staleTime: 20_000,
    })),
  });

  // Availability score.
  const availability = active.length > 0 ? (online / active.length) * 100 : 100;
  const state: "ok" | "warn" | "err" =
    critical > 0 ? "err" : offline > 0 || alerts.length > 0 || outdated > 0 ? "warn" : "ok";
  const stateColor = state === "err" ? "var(--red)" : state === "warn" ? "var(--amber)" : "var(--green)";
  const stateLabel =
    state === "err"
      ? "Incidents active"
      : state === "warn"
        ? "Minor issues detected"
        : "All systems operational";

  // Needs-attention items.
  const attention: {
    key: string;
    tone: "warn" | "err" | "neutral";
    icon: ReactNode;
    title: string;
    sub: string;
    to?: string;
  }[] = [];
  if (canDevices && outdated > 0) {
    const names = active
      .filter(isOutdated)
      .map((d) => d.hostname)
      .slice(0, 3)
      .join(" · ");
    attention.push({
      key: "outdated",
      tone: "warn",
      icon: <ArrowUpCircleIco />,
      title: `${outdated} agent${outdated > 1 ? "s" : ""} behind latest`,
      sub: names,
      to: "/updates",
    });
  }
  for (const a of alerts.slice(0, 2)) {
    attention.push({
      key: `alert-${a.id}`,
      tone: a.severity === "critical" ? "err" : "warn",
      icon: <CpuIco />,
      title: a.message,
      sub: `${a.hostname} · ${fmtRelative(a.fired_at)}`,
      to: "/alerts",
    });
  }
  if (canDevices) {
    const withDevices = new Set(byCustomer.map((c) => c.label));
    const emptyCustomers = customers.filter((c) => !withDevices.has(c.name)).length;
    if (emptyCustomers > 0) {
      attention.push({
        key: "empty-customers",
        tone: "neutral",
        icon: <BuildingIco />,
        title: `${emptyCustomers} customer${emptyCustomers > 1 ? "s have" : " has"} no devices`,
        sub: "Awaiting enrollment",
        to: "/customers",
      });
    }
  }
  if (canDevices && offline > 0) {
    attention.push({
      key: "offline",
      tone: "warn",
      icon: <MonitorIco />,
      title: `${offline} endpoint${offline > 1 ? "s" : ""} offline`,
      sub: "Not reporting in",
      to: "/devices",
    });
  }
  const attentionTop = attention.slice(0, 5);

  const spark = sparkPath(sparkValues, 184, 52);

  const osColors = ["var(--accent)", "var(--accent-2)", "var(--blue)", "var(--text-faint)"];

  function refresh() {
    void qc.invalidateQueries();
  }

  if (!canDevices && !canAlerts && !canScripts) {
    return (
      <div className="dashboard">
        <div className="page-head">
          <h1>Dashboard</h1>
        </div>
        <p className="muted">
          You don't have access to any dashboard data. Contact an administrator
          for additional permissions.
        </p>
      </div>
    );
  }

  return (
    <div className="dashboard">
      {/* page header */}
      <div className="dash-head">
        <div>
          <h1>Dashboard</h1>
          <div className="dash-sub">
            <span className="live-dot" style={{ background: stateColor, boxShadow: `0 0 0 3px ${stateColor}22` }} />
            Fleet overview · {me.tenant.name}
          </div>
        </div>
        <div className="dash-head-actions">
          <button type="button" className="btn-ghost" onClick={refresh}>
            <RefreshIco /> Refresh
          </button>
          {canEnroll && (
            <Link to="/enroll" className="btn-accent">
              <PlusIco /> Enroll device
            </Link>
          )}
        </div>
      </div>

      {/* command band */}
      <section className="cmd-band">
        <div className="cmd-hero">
          <div className="cmd-hero-status">
            <span className="ring" style={{ background: stateColor }} />
            <span className="label" style={{ color: stateColor }}>
              {stateLabel}
            </span>
          </div>
          <div className="cmd-hero-value">
            <span className="num">{availability.toFixed(1)}</span>
            <span className="unit">%</span>
          </div>
          <div className="cmd-hero-note">
            Fleet availability · {online} of {active.length} reporting
          </div>
        </div>

        <div className="cmd-metrics">
          {canDevices && (
            <div className="cmd-metric">
              <div className="cmd-metric-label">Endpoints</div>
              <div className="cmd-metric-value">{active.length}</div>
              <div className="cmd-metric-note">
                {offline > 0 ? `${offline} offline` : "all reporting"}
              </div>
            </div>
          )}
          {canAlerts && (
            <div className="cmd-metric">
              <div className="cmd-metric-label">Firing alerts</div>
              <div
                className="cmd-metric-value"
                style={{ color: alerts.length > 0 ? (critical > 0 ? "var(--red)" : "var(--amber)") : undefined }}
              >
                {alerts.length}
              </div>
              <div className="cmd-metric-note">
                {alerts.length === 0 ? "none active" : `${critical} critical`}
              </div>
            </div>
          )}
          {canScripts && (
            <div className="cmd-metric">
              <div className="cmd-metric-label">Jobs · 24h</div>
              <div className="cmd-metric-value">{jobs24h.length}</div>
              <div className="cmd-metric-note">
                {ok24} ok
                {failed24 > 0 && (
                  <>
                    {" · "}
                    <span style={{ color: "var(--red)" }}>{failed24} failed</span>
                  </>
                )}
              </div>
            </div>
          )}
          {canDevices && (
            <div className="cmd-metric">
              <div className="cmd-metric-label">Outdated</div>
              <div className="cmd-metric-value" style={{ color: outdated > 0 ? "var(--amber)" : undefined }}>
                {outdated}
              </div>
              <div className="cmd-metric-note">
                {outdated > 0 ? "agents behind" : "all current"}
              </div>
            </div>
          )}
        </div>

        {canScripts && (
          <div className="cmd-spark">
            <div className="cmd-spark-head">
              <span className="k">Jobs · 7d</span>
              <span className="v" style={{ color: "var(--text-dim)" }}>
                {successRate === null ? "—" : `${successRate.toFixed(0)}% ok`}
              </span>
            </div>
            <svg width="184" height="52" viewBox="0 0 184 52" fill="none" style={{ display: "block" }}>
              <defs>
                <linearGradient id="rmmspark" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0" stopColor="var(--accent)" stopOpacity="0.28" />
                  <stop offset="1" stopColor="var(--accent)" stopOpacity="0" />
                </linearGradient>
              </defs>
              {spark.area && <path d={spark.area} fill="url(#rmmspark)" />}
              {spark.line && (
                <path
                  d={spark.line}
                  stroke="var(--accent)"
                  strokeWidth="2"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  strokeDasharray="620"
                  style={{ animation: "drawLine 1.3s ease-out both .3s" }}
                />
              )}
            </svg>
          </div>
        )}
      </section>

      {/* two-column body */}
      <div className="dash-cols">
        {/* LEFT */}
        <div className="dash-col">
          {canDevices && (
            <section className="dpanel">
              <div className="dpanel-head">
                <div className="dpanel-title">
                  <h2>Endpoint health</h2>
                  <span className="count-chip">{active.length}</span>
                </div>
                <Link to="/devices" className="dpanel-link">
                  View all
                </Link>
              </div>
              <div className="ehealth-scroll">
                <div className="ehealth-cols">
                  <span>Device</span>
                  <span>CPU</span>
                  <span>Memory</span>
                  <span>Disk</span>
                  <span>Agent</span>
                  <span style={{ textAlign: "right" }}>Status</span>
                </div>
                {rows.length === 0 && (
                  <div style={{ padding: "22px 18px", color: "var(--text-dim)", fontSize: 13 }}>
                    No devices enrolled yet.
                  </div>
                )}
                {rows.map((d, i) => {
                  const sample = statsResults[i]?.data?.samples?.at(-1);
                  const cpu = sample ? Math.round(sample.cpu_pct) : null;
                  const mem =
                    sample && sample.mem_total > 0
                      ? Math.round((sample.mem_used / sample.mem_total) * 100)
                      : null;
                  const disk = sample
                    ? sample.disks.reduce((m, dk) => {
                        const p = dk.total > 0 ? (dk.used / dk.total) * 100 : 0;
                        return Math.max(m, p);
                      }, 0)
                    : null;
                  const diskPct = disk === null ? null : Math.round(disk);
                  const behind = isOutdated(d);
                  return (
                    <Link key={d.id} to={`/devices/${d.id}`} className="ehealth-row">
                      <div className="ehealth-dev">
                        {d.os === "windows" ? <MonitorIco /> : <ServerIco />}
                        <div style={{ minWidth: 0 }}>
                          <div className="ehealth-name">{d.hostname}</div>
                          <div className="ehealth-meta">
                            {d.os || "unknown"} · {d.customer_name}
                          </div>
                        </div>
                      </div>
                      <Meter pct={cpu} />
                      <Meter pct={mem} />
                      <Meter pct={diskPct} />
                      <div
                        className="ehealth-agent"
                        style={{ color: behind ? "var(--amber)" : "var(--green)" }}
                      >
                        {behind ? <ArrowUpIco size={13} /> : <CheckIco size={13} />}{" "}
                        {behind ? "behind" : "latest"}
                      </div>
                      <div style={{ textAlign: "right" }}>
                        <span className={`pill ${d.online ? "ok" : "off"}`}>
                          <span className="dot" />
                          {d.online ? "Online" : "Offline"}
                        </span>
                      </div>
                    </Link>
                  );
                })}
              </div>
            </section>
          )}

          {canScripts && (
            <section className="dpanel">
              <div className="dpanel-head">
                <h2>Job activity</h2>
                <Link to="/jobs" className="dpanel-link">
                  View all
                </Link>
              </div>
              <div className="job-summary">
                <div className="job-rate">
                  <div className="pct">
                    <span className="n">{successRate === null ? "—" : `${successRate.toFixed(0)}%`}</span>
                    <span className="l">success</span>
                  </div>
                  <div className="sub">last {terminal.length} jobs</div>
                </div>
                <div style={{ flex: 1 }}>
                  <div className="split-bar">
                    <span
                      style={{
                        width: `${terminal.length ? (succeeded / terminal.length) * 100 : 0}%`,
                        background: "var(--green)",
                      }}
                    />
                    <span
                      style={{
                        width: `${terminal.length ? (failedTotal / terminal.length) * 100 : 0}%`,
                        background: "var(--red)",
                      }}
                    />
                  </div>
                  <div className="split-legend">
                    <span>
                      <span className="swatch" style={{ background: "var(--green)" }} />
                      Succeeded <span className="num">{succeeded}</span>
                    </span>
                    <span>
                      <span className="swatch" style={{ background: "var(--red)" }} />
                      Failed <span className="num">{failedTotal}</span>
                    </span>
                  </div>
                </div>
              </div>
              {feed.length === 0 ? (
                <div style={{ padding: "18px", color: "var(--text-dim)", fontSize: 13 }}>
                  No jobs dispatched yet.
                </div>
              ) : (
                feed.map((j) => {
                  const failedJob = j.status === "failed" || j.status === "timed_out" || j.status === "expired";
                  const running = j.status === "running" || j.status === "sent" || j.status === "pending";
                  const cls = failedJob ? "err" : running ? "run" : "ok";
                  const t = j.finished_at || j.sent_at || j.created_at;
                  const title =
                    j.script_name ||
                    (j.kind === "package_install"
                      ? "Install package"
                      : j.kind === "package_remove"
                        ? "Remove package"
                        : j.kind === "agent_upgrade"
                          ? "Upgrade agent"
                          : "Script run");
                  return (
                    <div className="feed-row" key={j.id}>
                      <span className={`feed-icon ${cls}`}>
                        {failedJob ? <XIco /> : running ? <RefreshIco size={14} /> : <CheckIco />}
                      </span>
                      <div className="feed-body">
                        <div className="feed-title">{title}</div>
                        <div className="feed-meta">
                          {j.hostname}
                          {failedJob ? ` · ${j.status}` : ""}
                        </div>
                      </div>
                      <span className="feed-time">{fmtRelative(t)}</span>
                    </div>
                  );
                })
              )}
            </section>
          )}
        </div>

        {/* RIGHT */}
        <div className="dash-col">
          <section className="dpanel">
            <div className="dpanel-head">
              <div className="dpanel-title">
                <h2>Needs attention</h2>
                {attentionTop.length > 0 && (
                  <span className="count-chip warn">{attentionTop.length}</span>
                )}
              </div>
            </div>
            {attentionTop.length === 0 ? (
              <div style={{ padding: "16px 18px" }}>
                <div className="dash-empty">
                  <div className="dash-empty-icon">
                    <ShieldCheckIco />
                  </div>
                  <div>
                    <div className="dash-empty-title">Nothing needs attention</div>
                    <div className="dash-empty-sub">Your fleet is healthy and up to date.</div>
                  </div>
                </div>
              </div>
            ) : (
              attentionTop.map((a) =>
                a.to ? (
                  <Link key={a.key} to={a.to} className="att-row">
                    <span className={`att-icon ${a.tone}`}>{a.icon}</span>
                    <div className="att-body">
                      <div className="att-title">{a.title}</div>
                      {a.sub && <div className="att-sub">{a.sub}</div>}
                    </div>
                    <span className="att-chev">
                      <ChevronRightIco />
                    </span>
                  </Link>
                ) : (
                  <div key={a.key} className="att-row">
                    <span className={`att-icon ${a.tone}`}>{a.icon}</span>
                    <div className="att-body">
                      <div className="att-title">{a.title}</div>
                      {a.sub && <div className="att-sub">{a.sub}</div>}
                    </div>
                  </div>
                ),
              )
            )}
          </section>

          {canDevices && (
            <section className="dpanel pad">
              <div className="dpanel-head">
                <h2>Fleet composition</h2>
              </div>
              <div className="compo-label">Operating system</div>
              {byOS.length === 0 ? (
                <p className="muted" style={{ margin: 0, fontSize: 13 }}>
                  No devices enrolled yet.
                </p>
              ) : (
                <>
                  <div className="split-bar" style={{ height: 9, marginBottom: 11 }}>
                    {byOS.map((o, i) => (
                      <span
                        key={o.label}
                        style={{
                          width: `${(o.value / active.length) * 100}%`,
                          background: osColors[i % osColors.length],
                          borderLeft: i > 0 ? "2px solid var(--surface)" : "none",
                        }}
                      />
                    ))}
                  </div>
                  <div className="compo-legend">
                    {byOS.map((o, i) => (
                      <span key={o.label}>
                        <span className="swatch" style={{ background: osColors[i % osColors.length] }} />
                        {o.label} <span className="num">{o.value}</span>
                      </span>
                    ))}
                  </div>
                </>
              )}

              <div className="compo-rule" />
              <div className="compo-label">Agent version</div>
              {versions.counts.length === 0 ? (
                <p className="muted" style={{ margin: 0, fontSize: 13 }}>
                  No devices enrolled yet.
                </p>
              ) : (
                <div className="ver-list">
                  {versions.counts.slice(0, 5).map((v) => {
                    const latest = v.label === versions.newest;
                    return (
                      <div className="ver-row" key={v.label}>
                        <span
                          className="ver-dot"
                          style={{ background: latest ? "var(--green)" : "var(--amber)" }}
                        />
                        <span className="ver-name">
                          {v.label}
                          {latest && <span className="tag"> latest</span>}
                        </span>
                        <span className="ver-count">{v.value}</span>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>
          )}

          {canAlerts && (
            <section className="dpanel pad">
              <div className="dpanel-head">
                <h2>Recent alerts</h2>
                <Link to="/alerts" className="dpanel-link">
                  View all
                </Link>
              </div>
              {alerts.length === 0 ? (
                <div className="dash-empty">
                  <div className="dash-empty-icon">
                    <ShieldCheckIco />
                  </div>
                  <div>
                    <div className="dash-empty-title">No firing alerts</div>
                    <div className="dash-empty-sub">All endpoints healthy across every policy.</div>
                  </div>
                </div>
              ) : (
                <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
                  {alerts.slice(0, 4).map((a) => (
                    <Link
                      key={a.id}
                      to="/alerts"
                      className="att-row"
                      style={{ paddingLeft: 2, paddingRight: 2 }}
                    >
                      <span className={`att-icon ${a.severity === "critical" ? "err" : "warn"}`}>
                        <BellIco size={16} />
                      </span>
                      <div className="att-body">
                        <div className="att-title">{a.message}</div>
                        <div className="att-sub">
                          {a.hostname} · {fmtRelative(a.fired_at)}
                        </div>
                      </div>
                    </Link>
                  ))}
                </div>
              )}
            </section>
          )}
        </div>
      </div>
    </div>
  );
}

function Meter({ pct }: { pct: number | null }) {
  return (
    <div>
      <div className="ehealth-num" style={{ color: pct !== null && pct >= 70 ? meterColor(pct) : undefined }}>
        {pct === null ? "—" : `${pct}%`}
      </div>
      <div className="meter">
        <div
          className="meter-fill"
          style={{ width: `${pct ?? 0}%`, background: meterColor(pct) }}
        />
      </div>
    </div>
  );
}
