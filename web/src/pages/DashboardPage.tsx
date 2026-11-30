import { ReactNode, useMemo, useState } from "react";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import type { Device, Job, StatsSample } from "../api/client";
import { useAuth } from "../auth";
import { compareVersions, fmtRelative } from "../components/ui";
import {
  AlertsIcon,
  CustomersIcon,
  DevicesIcon,
  ScriptsIcon,
} from "../components/icons";

/* ------------------------------------------------------------------
   Icons (feather / lucide style, inherit currentColor)
   ------------------------------------------------------------------ */
type IcoProps = { size?: number };
function Svg({ size = 16, children }: IcoProps & { children: ReactNode }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.75"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {children}
    </svg>
  );
}
const ServerIco = (p: IcoProps) => (
  <Svg {...p}>
    <rect x="2" y="3" width="20" height="8" rx="2" />
    <rect x="2" y="13" width="20" height="8" rx="2" />
    <path d="M6 7h.01M6 17h.01" />
  </Svg>
);
const MonitorIco = (p: IcoProps) => (
  <Svg {...p}>
    <rect x="2" y="3" width="20" height="14" rx="2" />
    <path d="M8 21h8M12 17v4" />
  </Svg>
);
const ChevronRightIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="m9 18 6-6-6-6" />
  </Svg>
);
const RefreshIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="M21 12a9 9 0 1 1-3-6.7L21 8" />
    <path d="M21 3v5h-5" />
  </Svg>
);
const PlusIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="M12 5v14M5 12h14" />
  </Svg>
);
const CheckCircleIco = (p: IcoProps) => (
  <Svg {...p}>
    <circle cx="12" cy="12" r="10" />
    <path d="m9 12 2 2 4-4" />
  </Svg>
);
const AlertCircleIco = (p: IcoProps) => (
  <Svg {...p}>
    <circle cx="12" cy="12" r="10" />
    <path d="M12 8v4M12 16h.01" />
  </Svg>
);
const ShieldCheckIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="M12 3l8 3v5c0 5-3.4 8.3-8 10-4.6-1.7-8-5-8-10V6l8-3z" />
    <path d="M9 12l2 2 4-4" />
  </Svg>
);
const TerminalIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="m4 17 6-6-6-6M12 19h8" />
  </Svg>
);
const WindowIco = (p: IcoProps) => (
  <Svg {...p}>
    <rect x="3" y="3" width="18" height="18" rx="2" />
    <path d="M3 12h18M12 3v18" />
  </Svg>
);
const LaptopIco = (p: IcoProps) => (
  <Svg {...p}>
    <rect x="4" y="4" width="16" height="11" rx="2" />
    <path d="M2 20h20" />
  </Svg>
);

/* ------------------------------------------------------------------
   Helpers
   ------------------------------------------------------------------ */
const HEALTH_RANK: Record<string, number> = {
  critical: 0,
  warning: 1,
  unknown: 2,
  healthy: 3,
};

const RANGES = {
  "1h": { ms: 3_600_000, buckets: 60 },
  "6h": { ms: 6 * 3_600_000, buckets: 72 },
  "24h": { ms: 24 * 3_600_000, buckets: 96 },
} as const;
type RangeKey = keyof typeof RANGES;

// The stats endpoint returns at most 2000 one-minute samples per device, so the
// chart stops at 24h. Longer ranges need server-side downsampling first.
const MAX_CHART_DEVICES = 25;

function groupCount(values: string[]): { label: string; value: number }[] {
  const map = new Map<string, number>();
  for (const v of values) map.set(v, (map.get(v) ?? 0) + 1);
  return [...map.entries()]
    .map(([label, value]) => ({ label, value }))
    .sort((a, b) => b.value - a.value);
}

const isFailed = (j: Job) =>
  j.status === "failed" || j.status === "timed_out" || j.status === "expired";
const isTerminal = (j: Job) => j.status === "succeeded" || isFailed(j);

function jobTitle(j: Job) {
  return (
    j.script_name ||
    (j.kind === "package_install"
      ? "Install package"
      : j.kind === "package_remove"
        ? "Remove package"
        : j.kind === "agent_upgrade"
          ? "Upgrade agent"
          : j.kind === "cloud_task"
            ? "CloudManager task"
            : "Script run")
  );
}

function fmtDuration(j: Job): string {
  if (!j.started_at || !j.finished_at) return "—";
  const s = Math.max(0, Math.round((Date.parse(j.finished_at) - Date.parse(j.started_at)) / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

function fmtClock(t: number) {
  return new Date(t).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
}

function latestMetrics(samples: StatsSample[] | undefined) {
  const s = samples?.at(-1);
  if (!s) return null;
  const mem = s.mem_total > 0 ? (s.mem_used / s.mem_total) * 100 : null;
  const disk = s.disks.reduce((m, d) => Math.max(m, d.total > 0 ? (d.used / d.total) * 100 : 0), 0);
  return { cpu: s.cpu_pct, mem, disk: s.disks.length ? disk : null };
}

function deviceTone(d: Device): string {
  if (!d.online) return "var(--red)";
  if (d.health === "critical") return "var(--red)";
  if (d.health === "warning") return "var(--amber)";
  if (d.health === "healthy") return "var(--green)";
  return "var(--text-faint)";
}

function linePath(values: (number | null)[], max: number) {
  const n = values.length;
  let d = "";
  let pen = false;
  values.forEach((v, i) => {
    if (v === null) {
      pen = false;
      return;
    }
    const x = n > 1 ? (i / (n - 1)) * 1000 : 0;
    const y = 280 - (Math.min(v, max) / max) * 280;
    d += `${pen ? "L" : "M"}${x.toFixed(1)} ${y.toFixed(1)}`;
    pen = true;
  });
  return d;
}

function niceMax(v: number) {
  if (v <= 4) return 4;
  const step = Math.pow(10, Math.floor(Math.log10(v)));
  return Math.ceil(v / step) * step + (Math.ceil(v / step) * step === v ? step : 0);
}

function Donut({ segments, label }: { segments: { value: number; color: string }[]; label: string }) {
  const total = segments.reduce((s, x) => s + x.value, 0);
  const r = 38;
  const c = 2 * Math.PI * r;
  let offset = 0;
  return (
    <svg width="96" height="96" viewBox="0 0 96 96" role="img" aria-label={label}>
      <circle cx="48" cy="48" r={r} fill="none" strokeWidth="9" style={{ stroke: "var(--track)" }} />
      {total > 0 &&
        segments.map((s, i) => {
          const len = (s.value / total) * c;
          const el = (
            <circle
              key={i}
              cx="48"
              cy="48"
              r={r}
              fill="none"
              strokeWidth="9"
              strokeDasharray={`${Math.max(0, len - (segments.length > 1 ? 1.5 : 0))} ${c}`}
              strokeDashoffset={-offset}
              transform="rotate(-90 48 48)"
              style={{ stroke: s.color }}
            />
          );
          offset += len;
          return el;
        })}
    </svg>
  );
}

/* ------------------------------------------------------------------
   Page
   ------------------------------------------------------------------ */
export function DashboardPage() {
  const { me, can } = useAuth();
  const qc = useQueryClient();
  const canDevices = can("devices.read");
  const canAlerts = can("alerts.read");
  const canScripts = can("scripts.read");
  const canEnroll = can("devices.enroll");

  const [range, setRange] = useState<RangeKey>("24h");
  const [customer, setCustomer] = useState("");
  const [show, setShow] = useState({ cpu: true, mem: true, jobs: true });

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
  const scriptsQ = useQuery({
    queryKey: ["scripts"],
    queryFn: () => api.listScripts(),
    enabled: canScripts,
  });

  const customers = useMemo(() => customersQ.data?.customers ?? [], [customersQ.data]);
  const allActive = useMemo(
    () => (devicesQ.data?.devices ?? []).filter((d) => d.status !== "decommissioned"),
    [devicesQ.data],
  );
  const active = useMemo(
    () => (customer ? allActive.filter((d) => d.customer_id === customer) : allActive),
    [allActive, customer],
  );
  const deviceIds = useMemo(() => new Set(active.map((d) => d.id)), [active]);

  const jobs = useMemo(() => {
    const all = jobsQ.data?.jobs ?? [];
    return customer ? all.filter((j) => deviceIds.has(j.device_id)) : all;
  }, [jobsQ.data, customer, deviceIds]);
  const alerts = useMemo(() => {
    const all = alertsQ.data?.alerts ?? [];
    return customer ? all.filter((a) => a.customer_id === customer) : all;
  }, [alertsQ.data, customer]);

  const online = active.filter((d) => d.online).length;
  const offline = active.length - online;
  const critical = alerts.filter((a) => a.severity === "critical").length;

  /* agent versions */
  const newest = useMemo(
    () =>
      allActive
        .map((d) => d.agent_version)
        .filter((v) => v && v !== "unknown")
        .sort(compareVersions)
        .at(-1) ?? null,
    [allActive],
  );
  const isOutdated = (d: Device) =>
    !!newest && !!d.agent_version && d.agent_version !== "unknown" && compareVersions(d.agent_version, newest) < 0;
  const outdated = active.filter(isOutdated);

  /* worst-first device order, used by the chart, tiles and pills */
  const ranked = useMemo(
    () =>
      [...active].sort((a, b) => {
        if (a.online !== b.online) return a.online ? 1 : -1;
        const ha = HEALTH_RANK[a.health] ?? 3;
        const hb = HEALTH_RANK[b.health] ?? 3;
        if (ha !== hb) return ha - hb;
        return a.hostname.localeCompare(b.hostname);
      }),
    [active],
  );
  const chartDevices = ranked.slice(0, MAX_CHART_DEVICES);

  const rangeCfg = RANGES[range];
  const statsResults = useQueries({
    queries: chartDevices.map((d) => ({
      queryKey: ["device-stats-range", d.id, range],
      queryFn: () => api.getDeviceStats(d.id, new Date(Date.now() - rangeCfg.ms).toISOString()),
      refetchInterval: 60_000,
      staleTime: 30_000,
      enabled: canDevices,
    })),
  });
  const statsKey = statsResults.map((r) => r.dataUpdatedAt).join(",");

  const latest = useMemo(() => {
    const m = new Map<string, ReturnType<typeof latestMetrics>>();
    chartDevices.forEach((d, i) => m.set(d.id, latestMetrics(statsResults[i]?.data?.samples)));
    return m;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [statsKey, chartDevices.map((d) => d.id).join(",")]);

  /* ---- chart series ---- */
  const chart = useMemo(() => {
    const now = Date.now();
    const since = now - rangeCfg.ms;
    const N = rangeCfg.buckets;
    const bucketMs = rangeCfg.ms / N;
    const cpuSum = new Array(N).fill(0);
    const cpuN = new Array(N).fill(0);
    const memSum = new Array(N).fill(0);
    const memN = new Array(N).fill(0);
    const seen: Set<number>[] = Array.from({ length: N }, () => new Set<number>());
    chartDevices.forEach((_, di) => {
      for (const s of statsResults[di]?.data?.samples ?? []) {
        const idx = Math.floor((Date.parse(s.ts) - since) / bucketMs);
        if (idx < 0 || idx >= N) continue;
        cpuSum[idx] += s.cpu_pct;
        cpuN[idx] += 1;
        if (s.mem_total > 0) {
          memSum[idx] += (s.mem_used / s.mem_total) * 100;
          memN[idx] += 1;
        }
        seen[idx].add(di);
      }
    });
    const jobCounts = new Array(N).fill(0);
    const failures: { left: number; job: Job }[] = [];
    for (const j of jobs) {
      const t = Date.parse(j.created_at);
      const idx = Math.floor((t - since) / bucketMs);
      if (idx < 0 || idx >= N) continue;
      jobCounts[idx] += 1;
      if (isFailed(j)) failures.push({ left: ((t - since) / rangeCfg.ms) * 100, job: j });
    }
    const jobMax = niceMax(Math.max(0, ...jobCounts));
    const w = 1000 / N;
    const bars = jobCounts
      .map((k, i) => {
        if (!k) return "";
        const y = 280 - (k / jobMax) * 280;
        return `M${(i * w + w * 0.15).toFixed(1)} ${y.toFixed(1)}h${(w * 0.7).toFixed(2)}V280h-${(w * 0.7).toFixed(2)}Z`;
      })
      .join("");

    // Reporting coverage per bucket: how many devices (that existed then) sent a sample.
    let seenTotal = 0;
    let expectedTotal = 0;
    const coverage = seen.map((set, i) => {
      const end = since + (i + 1) * bucketMs;
      const expected = chartDevices.filter((d) => Date.parse(d.created_at) <= end).length;
      const pending = end > now - 90_000;
      if (!pending) {
        seenTotal += Math.min(set.size, expected);
        expectedTotal += expected;
      }
      if (expected === 0 || (pending && set.size < expected)) return "var(--track)";
      if (set.size >= expected) return "var(--green)";
      if (set.size > 0) return "var(--amber)";
      return "var(--red)";
    });

    const labels = Array.from({ length: 7 }, (_, i) =>
      i === 6 ? "Now" : fmtClock(since + (i / 6) * rangeCfg.ms),
    );
    const hasData = cpuN.some((n) => n > 0);
    return {
      cpu: linePath(cpuSum.map((s, i) => (cpuN[i] ? s / cpuN[i] : null)), 100),
      mem: linePath(memSum.map((s, i) => (memN[i] ? s / memN[i] : null)), 100),
      bars,
      jobMax,
      failures: failures.slice(-30),
      coverage,
      availability: expectedTotal > 0 ? (seenTotal / expectedTotal) * 100 : null,
      labels,
      hasData,
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [statsKey, jobs, range, chartDevices.map((d) => d.id).join(",")]);

  /* ---- summary numbers ---- */
  const now = Date.now();
  const jobs24h = jobs.filter((j) => now - Date.parse(j.created_at) < 86_400_000);
  const failed24 = jobs24h.filter(isFailed).length;
  const latestVals = [...latest.values()].filter((v): v is NonNullable<typeof v> => !!v);
  const avgCpu = latestVals.length ? latestVals.reduce((s, v) => s + v.cpu, 0) / latestVals.length : null;
  const memVals = latestVals.map((v) => v.mem).filter((v): v is number => v !== null);
  const avgMem = memVals.length ? memVals.reduce((s, v) => s + v, 0) / memVals.length : null;
  const lastCheckIn = active
    .map((d) => d.last_seen_at)
    .filter((t): t is string => !!t)
    .sort()
    .at(-1);
  const sites = new Set(active.map((d) => d.site_id)).size;

  const perHour = useMemo(() => {
    const b = new Array(24).fill(0);
    for (const j of jobs) {
      const h = Math.floor((Date.now() - Date.parse(j.created_at)) / 3_600_000);
      if (h >= 0 && h < 24) b[23 - h] += 1;
    }
    return b;
  }, [jobs]);
  const perHourMax = Math.max(1, ...perHour);

  const stalest = [...active]
    .sort((a, b) => (a.last_seen_at ?? "").localeCompare(b.last_seen_at ?? ""))
    .slice(0, 3);

  const channels = (["stable", "beta"] as const).map((c) => ({
    label: c,
    count: active.filter((d) => d.update_channel === c).length,
  }));

  /* ---- needs attention ---- */
  const attention: { key: string; tone: string; title: ReactNode; sub?: string; to: string }[] = [];
  if (canDevices && offline > 0)
    attention.push({
      key: "offline",
      tone: "var(--red)",
      title: `${offline} endpoint${offline > 1 ? "s" : ""} offline`,
      sub: "Not reporting in",
      to: "/devices",
    });
  if (canDevices && outdated.length > 0)
    attention.push({
      key: "outdated",
      tone: "var(--amber)",
      title: `${outdated.length} agent${outdated.length > 1 ? "s" : ""} behind latest`,
      sub: outdated.slice(0, 3).map((d) => d.hostname).join(", "),
      to: "/updates",
    });
  for (const a of alerts.slice(0, 2))
    attention.push({
      key: `alert-${a.id}`,
      tone: a.severity === "critical" ? "var(--red)" : "var(--amber)",
      title: a.message,
      sub: `${a.hostname} · ${fmtRelative(a.fired_at)}`,
      to: "/alerts",
    });
  if (canDevices && !customer) {
    const withDevices = new Set(allActive.map((d) => d.customer_id));
    const empty = customers.filter((c) => !withDevices.has(c.id)).length;
    if (empty > 0)
      attention.push({
        key: "empty-customers",
        tone: "var(--text-faint)",
        title: `${empty} customer${empty > 1 ? "s" : ""} without devices`,
        sub: "Awaiting enrollment",
        to: "/customers",
      });
  }

  /* ---- tiles ---- */
  const tileDevices = ranked.slice(0, 8);
  const topScripts = useMemo(() => {
    const m = new Map<string, { name: string; count: number; lastFailed: boolean; last: number }>();
    for (const j of jobs) {
      if (j.kind !== "script") continue;
      const name = jobTitle(j);
      const t = Date.parse(j.created_at);
      const cur = m.get(name) ?? { name, count: 0, lastFailed: false, last: 0 };
      cur.count += 1;
      if (t >= cur.last) {
        cur.last = t;
        cur.lastFailed = isFailed(j);
      }
      m.set(name, cur);
    }
    return [...m.values()].sort((a, b) => b.count - a.count).slice(0, 6);
  }, [jobs]);
  const customerTiles = useMemo(() => {
    const counts = new Map<string, number>();
    for (const d of allActive) counts.set(d.customer_id, (counts.get(d.customer_id) ?? 0) + 1);
    return [...customers]
      .map((c) => ({ ...c, count: counts.get(c.id) ?? 0 }))
      .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
      .slice(0, 6);
  }, [customers, allActive]);

  /* ---- strips ---- */
  const checkinBuckets = useMemo(() => {
    const defs = [
      { label: "< 2m", max: 120, color: "var(--green)" },
      { label: "2–10m", max: 600, color: "var(--green)" },
      { label: "10–60m", max: 3600, color: "var(--amber)" },
      { label: "1–24h", max: 86_400, color: "var(--amber)" },
      { label: "> 1d", max: Infinity, color: "var(--red)" },
      { label: "Never", max: -1, color: "var(--red)" },
    ];
    const counts = new Array(defs.length).fill(0);
    for (const d of active) {
      if (!d.last_seen_at) {
        counts[5] += 1;
        continue;
      }
      const age = (Date.now() - Date.parse(d.last_seen_at)) / 1000;
      const i = defs.findIndex((b) => b.max >= 0 && age < b.max);
      counts[i === -1 ? 4 : i] += 1;
    }
    return defs.map((d, i) => ({ ...d, count: counts[i] }));
  }, [active]);

  const pipeline = [
    {
      label: "Queued",
      count: jobs24h.filter((j) => j.status === "pending" || j.status === "sent").length,
      color: "var(--accent)",
    },
    { label: "Running", count: jobs24h.filter((j) => j.status === "running").length, color: "var(--accent)" },
    { label: "Succeeded", count: jobs24h.filter((j) => j.status === "succeeded").length, color: "var(--green)" },
    { label: "Failed", count: failed24, color: "var(--red)" },
  ];
  const terminal24 = jobs24h.filter(isTerminal).length;
  const success24 = terminal24 ? (pipeline[2].count / terminal24) * 100 : null;

  /* ---- disk scale ---- */
  const diskPins = chartDevices
    .map((d) => ({ d, used: latest.get(d.id)?.disk ?? null }))
    .filter((p): p is { d: Device; used: number } => p.used !== null)
    .sort((a, b) => b.used - a.used);
  const fullCount = diskPins.filter((p) => p.used >= 90).length;
  const lowCount = diskPins.filter((p) => p.used >= 80).length;
  let lastLabelAt = -100;
  const pinsWithLabels = diskPins.map((p) => {
    const left = 100 - p.used;
    const showLabel = diskPins.length <= 12 && left - lastLabelAt >= 7;
    if (showLabel) lastLabelAt = left;
    return { ...p, left, showLabel };
  });

  /* ---- bottom tables ---- */
  const recent = useMemo(
    () =>
      [...jobs]
        .sort((a, b) => {
          const ta = Date.parse(a.finished_at || a.sent_at || a.created_at);
          const tb = Date.parse(b.finished_at || b.sent_at || b.created_at);
          return tb - ta;
        })
        .slice(0, 6),
    [jobs],
  );
  const terminalAll = jobs.filter(isTerminal);
  const okAll = terminalAll.filter((j) => j.status === "succeeded").length;

  const osColors = ["var(--accent)", "var(--brand)", "var(--green)", "var(--text-faint)"];
  const platforms = groupCount(active.map((d) => d.os || "unknown")).map((o, i) => {
    const devs = active.filter((d) => (d.os || "unknown") === o.label);
    return {
      ...o,
      color: osColors[i % osColors.length],
      online: devs.filter((d) => d.online).length,
      current: devs.filter((d) => !isOutdated(d)).length,
      healthy: devs.filter((d) => d.health === "healthy").length,
    };
  });

  function refresh() {
    void qc.invalidateQueries();
  }

  if (!canDevices && !canAlerts && !canScripts) {
    return (
      <div className="ud">
        <section className="ud-panel" style={{ flex: 1 }}>
          <h1 style={{ margin: "0 0 6px", fontSize: 18 }}>Dashboard</h1>
          <p className="ud-dim" style={{ margin: 0 }}>
            You don't have access to any dashboard data. Contact an administrator for additional
            permissions.
          </p>
        </section>
      </div>
    );
  }

  const osIcon = (os: string) =>
    os === "windows" ? <WindowIco /> : os === "darwin" ? <LaptopIco /> : <TerminalIco />;

  return (
    <div className="ud">
      <h1
        style={{
          position: "absolute",
          width: 1,
          height: 1,
          overflow: "hidden",
          clip: "rect(0 0 0 0)",
          whiteSpace: "nowrap",
        }}
      >
        Dashboard
      </h1>

      {/* =================== Summary column =================== */}
      <div className="ud-side">
        <section className="ud-panel">
          <div className="ud-title">
            <ServerIco size={18} />
            <h2>{me.tenant.name}</h2>
            <button
              type="button"
              className="icon-btn"
              onClick={refresh}
              aria-label="Refresh dashboard"
              title="Refresh"
              style={{ width: 30, height: 30, minHeight: 30 }}
            >
              <RefreshIco size={15} />
            </button>
          </div>

          <div className="ud-counts ud-num">
            {canDevices && (
              <span title="Endpoints">
                <DevicesIcon size={15} />
                {active.length}
              </span>
            )}
            <span title="Customers">
              <CustomersIcon size={15} />
              {customer ? 1 : customers.length}
            </span>
            {canDevices && (
              <span title="Sites with devices">
                <ServerIco size={15} />
                {sites}
              </span>
            )}
            {canAlerts && (
              <span title="Firing alerts">
                <AlertsIcon size={15} />
                {alerts.length}
              </span>
            )}
            {canScripts && (
              <span title="Scripts">
                <ScriptsIcon size={15} />
                {scriptsQ.data?.scripts.length ?? "—"}
              </span>
            )}
          </div>

          {canDevices && (
            <>
              <div className="ud-kv">
                <span>Online</span>
                <span className="ud-num">
                  {online} of {active.length}
                </span>
              </div>
              <div className="ud-kv">
                <span>Latest agent</span>
                <span className="ud-mono">{newest ?? "—"}</span>
              </div>
              <div className="ud-kv">
                <span>Agents</span>
                <span className={outdated.length ? "ud-warn" : undefined}>
                  {outdated.length ? `${outdated.length} of ${active.length} behind` : "Up to date"}
                </span>
              </div>
              <div className="ud-kv">
                <span>Last check-in</span>
                <span>{fmtRelative(lastCheckIn)}</span>
              </div>
              <div className="ud-rule" />
              <div className="ud-kv">
                <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <ShieldCheckIco size={16} />
                  <span style={{ color: "var(--accent-text)" }}>Reporting, {range}</span>
                </span>
                <span
                  className={`ud-num ${
                    chart.availability === null
                      ? ""
                      : chart.availability >= 99.5
                        ? "ud-ok"
                        : chart.availability >= 95
                          ? "ud-warn"
                          : "ud-err"
                  }`}
                >
                  {chart.availability === null ? "—" : `${chart.availability.toFixed(1)}%`}
                </span>
              </div>
              <div className="ud-kv">
                <span>Avg CPU, now</span>
                <span className="ud-num">{avgCpu === null ? "—" : `${avgCpu.toFixed(0)}%`}</span>
              </div>
              <div className="ud-kv">
                <span>Avg memory, now</span>
                <span className="ud-num">{avgMem === null ? "—" : `${avgMem.toFixed(0)}%`}</span>
              </div>
            </>
          )}
          {canScripts && (
            <>
              <div className="ud-kv">
                <span>Jobs, 24h</span>
                <span className="ud-num">
                  {jobs24h.length}
                  {failed24 > 0 && (
                    <>
                      {" · "}
                      <span className="ud-err">{failed24} failed</span>
                    </>
                  )}
                </span>
              </div>
              <div className="ud-minibars" aria-hidden="true">
                {perHour.map((v, i) => (
                  <i
                    key={i}
                    className={v === perHourMax && v > 0 ? "peak" : undefined}
                    style={{ height: `${(v / perHourMax) * 100}%` }}
                  />
                ))}
              </div>
              <div className="ud-kv" style={{ fontSize: 12, padding: 0 }}>
                <span className="ud-dim">Jobs per hour, 24h</span>
                <span className="ud-num">peak {Math.max(...perHour)}</span>
              </div>
            </>
          )}

          {canDevices && stalest.length > 0 && (
            <>
              <div className="ud-dim" style={{ fontSize: 12, margin: "14px 0 6px" }}>
                Oldest check-ins
              </div>
              <div className="ud-pills">
                {stalest.map((d) => (
                  <Link key={d.id} to={`/devices/${d.id}`} className="ud-pill" title={d.hostname}>
                    <span className="ud-mono">{d.hostname}</span>
                    <span className="ud-num" style={{ fontSize: 13.5 }}>
                      {fmtRelative(d.last_seen_at)}
                    </span>
                  </Link>
                ))}
              </div>
            </>
          )}

          {(canScripts || canEnroll) && (
            <div style={{ display: "flex", flexDirection: "column", gap: 8, marginTop: 14 }}>
              {canScripts && (
                <Link to="/scripts" className="ud-obtn">
                  <TerminalIco size={15} /> Run script
                </Link>
              )}
              {canEnroll && (
                <Link to="/enroll" className="ud-obtn">
                  <PlusIco size={15} /> Enroll device
                </Link>
              )}
            </div>
          )}
        </section>

        {canDevices && (
          <section className="ud-panel">
            <div className="ud-panel-head">
              <h2>Update channels</h2>
              <Link to="/updates" className="ud-link">
                Agent updates <ChevronRightIco size={14} />
              </Link>
            </div>
            <div className="ud-cells ud-num" style={{ gridTemplateColumns: "repeat(2, minmax(0, 1fr))" }}>
              {channels.map((c) => (
                <div key={c.label} className={`ud-cell${c.count ? " on" : ""}`}>
                  <span style={{ textTransform: "capitalize" }}>{c.label}</span>
                  <span>{c.count}</span>
                </div>
              ))}
            </div>
          </section>
        )}

        <section className="ud-panel">
          <div className="ud-panel-head">
            <h2>Needs attention</h2>
            <span className="ud-faint ud-num">{attention.length || ""}</span>
          </div>
          {attention.length === 0 ? (
            <div className="ud-att" style={{ color: "var(--ok-fg)" }}>
              <CheckCircleIco size={16} />
              <span>Nothing needs attention</span>
            </div>
          ) : (
            attention.slice(0, 5).map((a) => (
              <Link key={a.key} to={a.to} className="ud-att">
                <span className="ud-dot" style={{ background: a.tone }} />
                <span className="ud-att-body">
                  <span style={{ display: "block" }}>{a.title}</span>
                  {a.sub && <span className="ud-att-sub" style={{ display: "block" }}>{a.sub}</span>}
                </span>
                <span className="ud-chev">
                  <ChevronRightIco size={14} />
                </span>
              </Link>
            ))
          )}
        </section>

        {canAlerts && (
          <section className="ud-panel">
            <Link to="/alerts" className="ud-panel-head" style={{ textDecoration: "none" }}>
              <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                <span style={{ color: "var(--accent-text)", display: "inline-flex" }}>
                  <AlertsIcon size={17} />
                </span>
                <h2>Alerts</h2>
              </span>
              <span className="ud-chev">
                <ChevronRightIco size={15} />
              </span>
            </Link>
            <div className="ud-kv">
              <span>Firing</span>
              <span className="ud-num">{alerts.length}</span>
            </div>
            <div className="ud-kv">
              <span>Critical</span>
              <span className={`ud-num${critical ? " ud-err" : ""}`}>{critical}</span>
            </div>
            <div className="ud-kv">
              <span>Warning</span>
              <span className={`ud-num${alerts.length - critical ? " ud-warn" : ""}`}>
                {alerts.length - critical}
              </span>
            </div>
            <div className="ud-kv">
              <span>Latest fired</span>
              <span>{alerts.length ? fmtRelative(alerts.map((a) => a.fired_at).sort().at(-1)) : "—"}</span>
            </div>
          </section>
        )}
      </div>

      {/* =================== Main column =================== */}
      <div className="ud-main">
        {canDevices && (
          <section className="ud-panel" style={{ padding: "12px 14px 14px" }}>
            <div className="ud-toolbar">
              <label className="ud-select">
                Customer
                <select value={customer} onChange={(e) => setCustomer(e.target.value)} aria-label="Customer">
                  <option value="">All customers</option>
                  {customers.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </select>
              </label>
              <div className="ud-toolbar-right">
                <label className="ud-chk">
                  <input
                    type="checkbox"
                    checked={show.cpu}
                    onChange={() => setShow((s) => ({ ...s, cpu: !s.cpu }))}
                  />
                  <span style={{ width: 12, height: 2, background: "var(--accent)" }} />
                  Avg CPU
                </label>
                <label className="ud-chk">
                  <input
                    type="checkbox"
                    checked={show.mem}
                    onChange={() => setShow((s) => ({ ...s, mem: !s.mem }))}
                  />
                  <span style={{ width: 12, borderTop: "2px dotted var(--amber)" }} />
                  Avg memory
                </label>
                {canScripts && (
                  <label className="ud-chk">
                    <input
                      type="checkbox"
                      checked={show.jobs}
                      onChange={() => setShow((s) => ({ ...s, jobs: !s.jobs }))}
                    />
                    <span style={{ width: 10, height: 8, background: "var(--track)" }} />
                    Jobs
                  </label>
                )}
                <div className="ud-segs" role="group" aria-label="Time range" style={{ marginLeft: 4 }}>
                  {(Object.keys(RANGES) as RangeKey[]).map((r) => (
                    <button key={r} type="button" aria-pressed={range === r} onClick={() => setRange(r)}>
                      {r}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className="ud-chart">
              <div className="ud-axis left" aria-hidden="true">
                <span>100%</span>
                <span>75</span>
                <span>50</span>
                <span>25</span>
                <span>0</span>
              </div>
              <div className="ud-plot">
                <svg
                  viewBox="0 0 1000 280"
                  preserveAspectRatio="none"
                  role="img"
                  aria-label={`Average CPU and memory across ${chartDevices.length} endpoints, and jobs started, over the last ${range}`}
                >
                  {[0, 70, 140, 210, 280].map((y) => (
                    <line
                      key={y}
                      x1="0"
                      x2="1000"
                      y1={y}
                      y2={y}
                      vectorEffect="non-scaling-stroke"
                      style={{ stroke: "var(--border-soft)" }}
                    />
                  ))}
                  {show.jobs && canScripts && <path d={chart.bars} style={{ fill: "var(--track)" }} />}
                  {show.mem && (
                    <path
                      d={chart.mem}
                      fill="none"
                      vectorEffect="non-scaling-stroke"
                      strokeWidth="2"
                      strokeDasharray="2 4"
                      strokeLinecap="round"
                      style={{ stroke: "var(--amber)" }}
                    />
                  )}
                  {show.cpu && (
                    <path
                      d={chart.cpu}
                      fill="none"
                      vectorEffect="non-scaling-stroke"
                      strokeWidth="1.6"
                      strokeLinejoin="round"
                      style={{ stroke: "var(--accent)" }}
                    />
                  )}
                </svg>
                {canScripts &&
                  chart.failures.map((f) => (
                    <Link
                      key={f.job.id}
                      to="/jobs"
                      className="ud-marker"
                      style={{ left: `${f.left}%` }}
                      title={`${jobTitle(f.job)} failed on ${f.job.hostname} · ${fmtRelative(f.job.created_at)}`}
                      aria-label={`${jobTitle(f.job)} failed on ${f.job.hostname}`}
                    />
                  ))}
                {!chart.hasData && (
                  <div className="ud-empty-chart">
                    {statsResults.some((r) => r.isLoading) ? "Loading stats…" : "No stats in this range yet."}
                  </div>
                )}
              </div>
              <div className="ud-axis right" aria-hidden="true">
                {[1, 0.75, 0.5, 0.25, 0].map((f) => (
                  <span key={f}>{canScripts ? Math.round(chart.jobMax * f) : ""}</span>
                ))}
              </div>
            </div>
            <div className="ud-xaxis" aria-hidden="true">
              {chart.labels.map((l, i) => (
                <span key={i}>{l}</span>
              ))}
            </div>
            <div className="ud-avail">
              <span className="ud-dim" style={{ width: 70 }}>
                Reporting
              </span>
              <div className="ud-avail-bar" aria-hidden="true">
                {chart.coverage.map((c, i) => (
                  <i key={i} style={{ background: c }} />
                ))}
              </div>
              <span className="ud-num" style={{ width: 48, textAlign: "right" }}>
                {chart.availability === null ? "—" : `${chart.availability.toFixed(1)}%`}
              </span>
            </div>
            {active.length > MAX_CHART_DEVICES && (
              <div className="ud-faint" style={{ fontSize: 12, marginTop: 8 }}>
                Showing the {MAX_CHART_DEVICES} endpoints that need the most attention, out of {active.length}.
              </div>
            )}
          </section>
        )}

        {/* tiles */}
        <section className="ud-panel ud-tiles-panel">
          {canDevices && (
            <div>
              <h3 style={{ marginBottom: 10 }}>Endpoints</h3>
              <div className="ud-tiles">
                {tileDevices.length === 0 && <span className="ud-faint">No devices enrolled yet.</span>}
                {tileDevices.map((d) => {
                  const m = latest.get(d.id);
                  const detail = m
                    ? ` · CPU ${m.cpu.toFixed(0)}%${m.mem !== null ? ` · Mem ${m.mem.toFixed(0)}%` : ""}`
                    : "";
                  return (
                    <Link
                      key={d.id}
                      to={`/devices/${d.id}`}
                      className="ud-tile"
                      title={`${d.hostname} · ${d.online ? d.health : "offline"}${detail}`}
                    >
                      <span className="ud-tile-ic">
                        {d.os === "windows" ? <MonitorIco /> : <ServerIco />}
                        <span className="ud-tile-st" style={{ background: deviceTone(d) }} />
                      </span>
                      <span className="ud-tile-l ud-mono" style={{ fontSize: 11 }}>
                        {d.hostname}
                      </span>
                    </Link>
                  );
                })}
              </div>
            </div>
          )}
          {canScripts && (
            <div>
              <h3 style={{ marginBottom: 10 }}>Top scripts</h3>
              <div className="ud-tiles">
                {topScripts.length === 0 && <span className="ud-faint">No scripts run yet.</span>}
                {topScripts.map((s) => (
                  <Link
                    key={s.name}
                    to="/scripts"
                    className="ud-tile"
                    title={`${s.name} · ${s.count} run${s.count > 1 ? "s" : ""}${s.lastFailed ? " · last run failed" : ""}`}
                  >
                    <span className="ud-tile-ic" style={{ color: "var(--accent-text)" }}>
                      <ScriptsIcon size={20} />
                      {s.lastFailed && <span className="ud-tile-st" style={{ background: "var(--red)" }} />}
                    </span>
                    <span className="ud-tile-l">{s.name}</span>
                  </Link>
                ))}
              </div>
            </div>
          )}
          <div>
            <h3 style={{ marginBottom: 10 }}>Customers</h3>
            <div className="ud-tiles">
              {customerTiles.length === 0 && <span className="ud-faint">No customers yet.</span>}
              {customerTiles.map((c) => (
                <Link
                  key={c.id}
                  to="/customers"
                  className="ud-tile"
                  title={`${c.name} · ${c.count} device${c.count === 1 ? "" : "s"}`}
                >
                  <span className="ud-tile-ic" style={{ color: c.count ? "var(--accent-text)" : "var(--text-faint)" }}>
                    {c.name.charAt(0).toUpperCase()}
                  </span>
                  <span className="ud-tile-l">{c.name}</span>
                </Link>
              ))}
            </div>
          </div>
        </section>

        {/* strips */}
        <div className="ud-row">
          {canDevices && (
            <section className="ud-panel">
              <div className="ud-panel-head">
                <h3>Last check-in</h3>
                <Link to="/devices" className="ud-chev" aria-label="Open devices">
                  <ChevronRightIco size={16} />
                </Link>
              </div>
              <div className="ud-strip" style={{ gridTemplateColumns: "repeat(6, minmax(0, 1fr))" }}>
                {checkinBuckets.map((b) => (
                  <div key={b.label} className="ud-strip-cell">
                    <div
                      className="ud-strip-bar"
                      style={{
                        background: b.count ? b.color : undefined,
                        justifyContent: "center",
                      }}
                    >
                      {b.count || ""}
                    </div>
                    <span className="ud-strip-label" style={{ textAlign: "center" }}>
                      {b.label}
                    </span>
                  </div>
                ))}
              </div>
            </section>
          )}
          {canScripts && (
            <section className="ud-panel">
              <div className="ud-panel-head">
                <h3>
                  Job pipeline, 24h{" "}
                  <span className="ud-dim" style={{ fontWeight: 400, marginLeft: 6 }}>
                    Success{" "}
                    <span className={success24 === null ? "" : success24 >= 90 ? "ud-ok" : "ud-warn"}>
                      {success24 === null ? "—" : `${success24.toFixed(0)}%`}
                    </span>
                  </span>
                </h3>
                <Link to="/jobs" className="ud-chev" aria-label="Open jobs">
                  <ChevronRightIco size={16} />
                </Link>
              </div>
              <div className="ud-strip" style={{ gridTemplateColumns: "repeat(4, minmax(0, 1fr))" }}>
                {pipeline.map((p) => (
                  <div key={p.label} className="ud-strip-cell">
                    <div
                      className="ud-strip-bar"
                      style={
                        p.count
                          ? { background: p.color, color: p.color === "var(--accent)" ? "var(--accent-fg)" : "#0d1117" }
                          : { color: "var(--text-dim)", fontWeight: 500 }
                      }
                    >
                      {p.label}
                    </div>
                    <span className="ud-strip-label">
                      {p.count}
                      {jobs24h.length > 0 && ` · ${((p.count / jobs24h.length) * 100).toFixed(0)}%`}
                    </span>
                  </div>
                ))}
              </div>
            </section>
          )}
        </div>

        {/* disk headroom */}
        {canDevices && (
          <section className="ud-panel">
            <div className="ud-panel-head">
              <div
                style={{ display: "flex", alignItems: "center", gap: 8 }}
                className={fullCount ? "ud-err" : lowCount ? "ud-warn" : "ud-ok"}
              >
                {fullCount || lowCount ? <AlertCircleIco size={17} /> : <CheckCircleIco size={17} />}
                {diskPins.length === 0
                  ? "No disk data yet"
                  : fullCount
                    ? `${fullCount} endpoint${fullCount > 1 ? "s" : ""} nearly out of disk space`
                    : lowCount
                      ? `${lowCount} endpoint${lowCount > 1 ? "s" : ""} running low on disk space`
                      : "Disk headroom is good"}
              </div>
              <Link to="/devices" className="ud-chev" aria-label="Open devices">
                <ChevronRightIco size={16} />
              </Link>
            </div>
            <div className="ud-scale">
              <div className="ud-scale-track" />
              {pinsWithLabels.map((p) => (
                <Link
                  key={p.d.id}
                  to={`/devices/${p.d.id}`}
                  className="ud-scale-pin"
                  style={{ left: `${p.left}%` }}
                  title={`${p.d.hostname} · fullest disk ${p.used.toFixed(0)}% used`}
                  aria-label={`${p.d.hostname}, fullest disk ${p.used.toFixed(0)}% used`}
                >
                  {p.showLabel && <span className="ud-mono">{p.d.hostname}</span>}
                  <i
                    style={{
                      borderColor: p.used >= 90 ? "var(--red)" : p.used >= 80 ? "var(--amber)" : "var(--green)",
                    }}
                  />
                </Link>
              ))}
            </div>
            <div className="ud-scale-axis" aria-hidden="true">
              {[100, 90, 80, 70, 60, 50, 40, 30, 20, 10, 0].map((v) => (
                <span key={v} style={{ left: `${100 - v}%` }}>
                  {v === 100 ? "100% used" : v === 0 ? "0%" : v}
                </span>
              ))}
            </div>
          </section>
        )}

        {/* bottom tables */}
        <div className="ud-row">
          {canScripts && (
            <section className="ud-panel ud-split" style={{ flexBasis: 440 }}>
              <Donut
                label={`Job results: ${okAll} succeeded, ${terminalAll.length - okAll} failed`}
                segments={[
                  { value: okAll, color: "var(--green)" },
                  { value: terminalAll.length - okAll, color: "var(--red)" },
                ]}
              />
              <div className="ud-table-wrap">
                <table className="ud-table">
                  <thead>
                    <tr>
                      <th>Job</th>
                      <th>Device</th>
                      <th className="r">Duration</th>
                      <th className="r">
                        <Link to="/jobs" className="ud-link" style={{ fontWeight: 600 }}>
                          Result
                        </Link>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {recent.length === 0 && (
                      <tr>
                        <td colSpan={4} className="ud-faint">
                          No jobs dispatched yet.
                        </td>
                      </tr>
                    )}
                    {recent.map((j) => {
                      const failed = isFailed(j);
                      const done = j.status === "succeeded";
                      return (
                        <tr key={j.id}>
                          <td style={{ color: "var(--text)" }}>
                            <span
                              className="ud-dot"
                              style={{
                                background: failed ? "var(--red)" : done ? "var(--green)" : "var(--accent)",
                                marginRight: 8,
                              }}
                            />
                            {jobTitle(j)}
                          </td>
                          <td>
                            <Link to={`/devices/${j.device_id}`} className="ud-mono">
                              {j.hostname}
                            </Link>
                          </td>
                          <td className="r ud-num">{fmtDuration(j)}</td>
                          <td className={`r ${failed ? "ud-err" : done ? "ud-ok" : ""}`}>
                            {failed ? j.status.replace("_", " ") : done ? "Succeeded" : j.status}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </section>
          )}

          {canDevices && (
            <section className="ud-panel ud-split" style={{ flexBasis: 440 }}>
              <Donut
                label={`Platforms: ${platforms.map((p) => `${p.value} ${p.label}`).join(", ")}`}
                segments={platforms.map((p) => ({ value: p.value, color: p.color }))}
              />
              <div className="ud-table-wrap">
                <table className="ud-table">
                  <thead>
                    <tr>
                      <th>Platform</th>
                      <th className="r">Devices</th>
                      <th className="r">Online</th>
                      <th className="r">On latest</th>
                      <th className="r">
                        <Link to="/devices" className="ud-link" style={{ fontWeight: 600 }}>
                          Healthy
                        </Link>
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {platforms.length === 0 && (
                      <tr>
                        <td colSpan={5} className="ud-faint">
                          No devices enrolled yet.
                        </td>
                      </tr>
                    )}
                    {platforms.map((p) => (
                      <tr key={p.label}>
                        <td style={{ color: "var(--text)", textTransform: "capitalize" }}>
                          <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                            <span className="ud-dot" style={{ background: p.color }} />
                            <span style={{ display: "inline-flex", color: "var(--text-dim)" }}>{osIcon(p.label)}</span>
                            {p.label}
                          </span>
                        </td>
                        <td className="r ud-num">{p.value}</td>
                        <td className={`r ud-num${p.online < p.value ? " ud-err" : ""}`}>{p.online}</td>
                        <td className={`r ud-num${p.current < p.value ? " ud-warn" : ""}`}>{p.current}</td>
                        <td className={`r ud-num${p.healthy < p.value ? " ud-warn" : " ud-ok"}`}>{p.healthy}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </section>
          )}
        </div>
      </div>
    </div>
  );
}
