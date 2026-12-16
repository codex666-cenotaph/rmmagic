import { ReactNode, useEffect, useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { alertTypeLabel } from "../components/packLabels";
import type { Alert, Device, FleetMetric, FleetRange, Job } from "../api/client";
import { useAuth } from "../auth";
import { compareVersions, fmtRelative, Pagination, usePageSize } from "../components/ui";
import { AlertsIcon, CustomersIcon, DevicesIcon, ScriptsIcon } from "../components/icons";

/* ==================================================================
   Fleet dashboard

   Built for fleets of thousands of endpoints across hundreds of
   customers. Nothing here lists "the first N" of anything: every number
   covers the whole (scoped) fleet, every list is ranked worst-first and
   searchable/paged, and per-device telemetry comes pre-aggregated from
   /dashboard/fleet rather than one stats request per device.
   ================================================================== */

/* ---------------- icons (lucide style, inherit currentColor) ------- */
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
const ChevronRightIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="m9 18 6-6-6-6" />
  </Svg>
);
const ChevronDownIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="m6 9 6 6 6-6" />
  </Svg>
);
const RefreshIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="M21 12a9 9 0 1 1-3-6.7L21 8" />
    <path d="M21 3v5h-5" />
  </Svg>
);
const CheckCircleIco = (p: IcoProps) => (
  <Svg {...p}>
    <circle cx="12" cy="12" r="10" />
    <path d="m9 12 2 2 4-4" />
  </Svg>
);
const XIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="M18 6 6 18M6 6l12 12" />
  </Svg>
);
const SearchIco = (p: IcoProps) => (
  <Svg {...p}>
    <circle cx="11" cy="11" r="7" />
    <path d="m21 21-4.3-4.3" />
  </Svg>
);
const ShieldIco = (p: IcoProps) => (
  <Svg {...p}>
    <path d="M12 3l8 3v5c0 5-3.4 8.3-8 10-4.6-1.7-8-5-8-10V6l8-3z" />
  </Svg>
);

/* ---------------- constants & helpers ------------------------------ */
const RANGES: FleetRange[] = ["1h", "6h", "24h"];
const HOUR = 3_600_000;
const DAY = 24 * HOUR;
const HOT = 90; // % at/above which CPU, memory or disk is "critical"
const WARM = 80;

const nf = new Intl.NumberFormat();
const fmtN = (n: number) => nf.format(n);
const pct = (n: number, d: number) => (d > 0 ? (n / d) * 100 : null);
const fmtPct = (v: number | null, digits = 0) => (v === null ? "—" : `${v.toFixed(digits)}%`);
const plural = (n: number, one: string, many = `${one}s`) => `${fmtN(n)} ${n === 1 ? one : many}`;

const isFailedStatus = (s: Job["status"]) => s === "failed" || s === "timed_out" || s === "expired";

function jobTitle(j: Job) {
  return (
    j.script_name ||
    ({
      package_install: "Install package",
      package_remove: "Remove package",
      agent_upgrade: "Upgrade agent",
      os_update: "OS update",
      cloud_task: "CloudManager task",
    } as Record<string, string>)[j.kind] ||
    "Script run"
  );
}

function fmtClock(t: number) {
  return new Date(t).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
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
  const up = Math.ceil(v / step) * step;
  return up === v ? up + step : up;
}

/* ---------------- per-device classification ------------------------ */
type Issue =
  | "critical"
  | "offline_long"
  | "never"
  | "disk_full"
  | "repeat_failures"
  | "offline_recent"
  | "cpu_hot"
  | "mem_hot"
  | "warning"
  | "pending_reboot"
  | "disk_low"
  | "outdated";

const ISSUES: Record<
  Issue,
  { title: (n: number) => string; sub: string; tone: string; weight: number; devicesFilter?: string }
> = {
  critical: {
    title: (n) => `${plural(n, "endpoint")} failing health checks`,
    sub: "Critical health-check result",
    tone: "var(--red)",
    weight: 100,
    devicesFilter: "critical",
  },
  offline_long: {
    title: (n) => `${plural(n, "endpoint")} offline over 24h`,
    sub: "Likely powered off, re-imaged or retired",
    tone: "var(--red)",
    weight: 60,
    devicesFilter: "stale",
  },
  never: {
    title: (n) => `${plural(n, "endpoint")} never checked in`,
    sub: "Enrolled but the agent never connected",
    tone: "var(--red)",
    weight: 55,
    devicesFilter: "never",
  },
  disk_full: {
    title: (n) => `${plural(n, "endpoint")} with a disk ≥ ${HOT}% full`,
    sub: "Fullest volume, latest sample",
    tone: "var(--red)",
    weight: 50,
  },
  repeat_failures: {
    title: (n) => `${plural(n, "endpoint")} with repeated job failures`,
    sub: "2 or more failed jobs in 24h",
    tone: "var(--red)",
    weight: 40,
  },
  offline_recent: {
    title: (n) => `${plural(n, "endpoint")} dropped offline`,
    sub: "Offline for less than 24h",
    tone: "var(--amber)",
    weight: 35,
    devicesFilter: "offline",
  },
  cpu_hot: {
    title: (n) => `${plural(n, "endpoint")} with CPU ≥ ${HOT}%`,
    sub: "Latest sample",
    tone: "var(--amber)",
    weight: 25,
  },
  mem_hot: {
    title: (n) => `${plural(n, "endpoint")} with memory ≥ ${HOT}%`,
    sub: "Latest sample",
    tone: "var(--amber)",
    weight: 20,
  },
  warning: {
    title: (n) => `${plural(n, "endpoint")} with health warnings`,
    sub: "Warning health-check result",
    tone: "var(--amber)",
    weight: 15,
    devicesFilter: "warning",
  },
  pending_reboot: {
    title: (n) => `${plural(n, "endpoint")} waiting for a reboot`,
    sub: "Only health warning is a pending reboot",
    tone: "var(--amber)",
    weight: 10,
    devicesFilter: "warning",
  },
  disk_low: {
    title: (n) => `${plural(n, "endpoint")} with a disk ${WARM}–${HOT}% full`,
    sub: "Fullest volume, latest sample",
    tone: "var(--amber)",
    weight: 10,
  },
  outdated: {
    title: (n) => `${plural(n, "agent")} behind latest`,
    sub: "Schedule an agent update",
    tone: "var(--amber)",
    weight: 5,
    devicesFilter: "outdated",
  },
};

interface Row {
  d: Device;
  m: FleetMetric | undefined;
  failed: number;
  outdated: boolean;
  issues: Issue[];
  score: number;
}

function classify(d: Device, m: FleetMetric | undefined, failed: number, outdated: boolean, now: number): Row {
  const issues: Issue[] = [];
  const seen = d.last_seen_at ? Date.parse(d.last_seen_at) : null;
  if (d.health === "critical") issues.push("critical");
  // Offline is normal for a device that is allowed to be offline
  // (workstations: no offline rule); it keeps its last known health and
  // its "not seen for weeks" rule alerts when it stays away too long.
  if (!d.online && !d.away) {
    if (seen === null) issues.push("never");
    else if (now - seen > DAY) issues.push("offline_long");
    else issues.push("offline_recent");
  }
  if (m?.disk != null) {
    if (m.disk >= HOT) issues.push("disk_full");
    else if (m.disk >= WARM) issues.push("disk_low");
  }
  if (failed >= 2) issues.push("repeat_failures");
  // Live load only means something for devices that are reporting now.
  if (d.online && m) {
    if (m.cpu >= HOT) issues.push("cpu_hot");
    if (m.mem != null && m.mem >= HOT) issues.push("mem_hot");
  }
  if (d.health === "warning") issues.push(d.health_reason === "pending_reboot" ? "pending_reboot" : "warning");
  if (outdated) issues.push("outdated");
  const score = issues.reduce((s, i) => s + ISSUES[i].weight, 0);
  return { d, m, failed, outdated, issues, score };
}

/* ---------------- small presentational pieces ---------------------- */
function Meter({ parts, label }: { parts: { value: number; color: string }[]; label?: string }) {
  const total = parts.reduce((s, p) => s + p.value, 0);
  return (
    <div className="fd-meter" role={label ? "img" : undefined} aria-label={label}>
      {total > 0 &&
        parts.map((p, i) =>
          p.value > 0 ? <i key={i} style={{ width: `${(p.value / total) * 100}%`, background: p.color }} /> : null,
        )}
    </div>
  );
}

function Kpi({
  label,
  value,
  sub,
  tone,
  to,
  children,
}: {
  label: string;
  value: ReactNode;
  sub?: ReactNode;
  tone?: "ok" | "warn" | "err";
  to?: string;
  children?: ReactNode;
}) {
  const body = (
    <>
      <span className="fd-kpi-label">{label}</span>
      <span className={`fd-kpi-value ud-num${tone ? ` ud-${tone}` : ""}`}>{value}</span>
      {children}
      {sub && <span className="fd-kpi-sub">{sub}</span>}
    </>
  );
  return to ? (
    <Link to={to} className="fd-kpi ud-panel">
      {body}
    </Link>
  ) : (
    <div className="fd-kpi ud-panel">{body}</div>
  );
}

function Histogram({
  bins,
}: {
  bins: { label: string; count: number; color: string; title?: string }[];
}) {
  const max = Math.max(1, ...bins.map((b) => b.count));
  return (
    <div className="fd-hist" style={{ gridTemplateColumns: `repeat(${bins.length}, minmax(0, 1fr))` }}>
      {bins.map((b) => (
        <div key={b.label} className="fd-hist-col" title={b.title ?? `${b.label}: ${fmtN(b.count)}`}>
          <span className="fd-hist-n ud-num">{b.count ? fmtN(b.count) : ""}</span>
          <div className="fd-hist-track">
            <i
              style={{
                height: b.count ? `${Math.max(4, (b.count / max) * 100)}%` : 0,
                background: b.color,
              }}
            />
          </div>
          <span className="fd-hist-l">{b.label}</span>
        </div>
      ))}
    </div>
  );
}

function SortTh({
  k,
  sort,
  setSort,
  children,
  right = true,
}: {
  k: string;
  sort: { key: string; dir: 1 | -1 };
  setSort: (s: { key: string; dir: 1 | -1 }) => void;
  children: ReactNode;
  right?: boolean;
}) {
  const active = sort.key === k;
  return (
    <th
      className={right ? "r" : undefined}
      aria-sort={active ? (sort.dir === 1 ? "ascending" : "descending") : "none"}
    >
      <button
        type="button"
        className={`fd-sort${active ? " on" : ""}`}
        onClick={() => setSort({ key: k, dir: active ? (sort.dir === 1 ? -1 : 1) : -1 })}
      >
        {children}
        <span aria-hidden="true">{active ? (sort.dir === 1 ? "▲" : "▼") : ""}</span>
      </button>
    </th>
  );
}

/* ---------------- endpoints needing attention --------------------- */
// A person reads a page of rows, not a wall of thousands of squares: this
// is a filtered, worst-first, paged table. The "Needs attention" list
// drives its filter.
const SHORT: Record<Issue, string> = {
  critical: "Critical",
  offline_long: "Offline > 24h",
  never: "Never seen",
  disk_full: `Disk ≥ ${HOT}%`,
  repeat_failures: "Job failures",
  offline_recent: "Offline",
  cpu_hot: `CPU ≥ ${HOT}%`,
  mem_hot: `Mem ≥ ${HOT}%`,
  warning: "Warning",
  pending_reboot: "Pending reboot",
  disk_low: `Disk ${WARM}–${HOT}%`,
  outdated: "Agent behind",
};
export type EndpointFilter = Issue | "issues" | "all";

function EndpointTable({
  rows,
  buckets,
  filter,
  setFilter,
  customerId,
}: {
  rows: Row[];
  buckets: { key: Issue; rows: Row[] }[];
  filter: EndpointFilter;
  setFilter: (f: EndpointFilter) => void;
  customerId: string;
}) {
  const [q, setQ] = useState("");
  const [sort, setSort] = useState<{ key: string; dir: 1 | -1 }>({ key: "score", dir: -1 });
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("dashboard.endpoints");
  useEffect(() => setPage(0), [filter, q, sort, pageSize]);

  const withIssues = useMemo(() => rows.filter((r) => r.score > 0), [rows]);
  const list = useMemo(() => {
    const base =
      filter === "all" ? rows : filter === "issues" ? withIssues : (buckets.find((b) => b.key === filter)?.rows ?? []);
    const needle = q.trim().toLowerCase();
    const hits = needle
      ? base.filter((r) => `${r.d.hostname} ${r.d.customer_name} ${r.d.site_name}`.toLowerCase().includes(needle))
      : base;
    const val = (r: Row): number | string => {
      switch (sort.key) {
        case "host":
          return r.d.hostname.toLowerCase();
        case "customer":
          return `${r.d.customer_name} ${r.d.site_name}`.toLowerCase();
        case "cpu":
          return r.m?.cpu ?? -1;
        case "mem":
          return r.m?.mem ?? -1;
        case "disk":
          return r.m?.disk ?? -1;
        case "seen":
          return r.d.last_seen_at ? Date.parse(r.d.last_seen_at) : 0;
      }
      return r.score;
    };
    return [...hits].sort((a, b) => {
      const x = val(a);
      const y = val(b);
      const c = typeof x === "string" ? x.localeCompare(String(y)) : x - (y as number);
      return c * sort.dir || a.d.hostname.localeCompare(b.d.hostname);
    });
  }, [rows, withIssues, buckets, filter, q, sort]);

  const shown = list.slice(page * pageSize, (page + 1) * pageSize);
  const drill = filter !== "all" && filter !== "issues" ? ISSUES[filter].devicesFilter : undefined;
  const chip = (key: EndpointFilter, label: string, n: number, tone?: string) => (
    <button
      key={key}
      type="button"
      className={`fd-legend-item${filter === key ? " on" : ""}`}
      aria-pressed={filter === key}
      onClick={() => setFilter(key)}
    >
      {tone && <i style={{ background: tone }} />}
      {label}
      <span className="ud-num ud-dim">{fmtN(n)}</span>
    </button>
  );
  const metric = (v: number | null | undefined) => (
    <span className={`ud-num${v == null ? " ud-faint" : v >= HOT ? " ud-err" : v >= WARM ? " ud-warn" : ""}`}>
      {v == null ? "—" : `${v.toFixed(0)}%`}
    </span>
  );

  return (
    <section className="ud-panel" id="fd-endpoints">
      <div className="ud-panel-head">
        <h2>
          Endpoints{" "}
          <span className="ud-faint" style={{ fontWeight: 400 }}>
            {filter === "all" ? "all, worst first" : filter === "issues" ? "with any issue, worst first" : SHORT[filter]}
          </span>
        </h2>
        <div className="fd-head-tools">
          <label className="fd-search">
            <SearchIco size={14} />
            <input
              type="search"
              placeholder="Search hostname, customer, site…"
              aria-label="Search endpoints"
              value={q}
              onChange={(e) => setQ(e.target.value)}
            />
          </label>
          <Link
            to={`/devices?${new URLSearchParams({ ...(drill ? { state: drill } : {}), ...(customerId ? { customer: customerId } : {}), ...(q ? { q } : {}) })}`}
            className="ud-link"
          >
            Open in Devices <ChevronRightIco size={14} />
          </Link>
        </div>
      </div>
      <div className="fd-legend">
        {chip("issues", "Any issue", withIssues.length)}
        {buckets.map((b) => chip(b.key, SHORT[b.key], b.rows.length, ISSUES[b.key].tone))}
        {chip("all", "All endpoints", rows.length)}
      </div>
      <div className="ud-table-wrap">
        <table className="ud-table">
          <thead>
            <tr>
              <SortTh k="host" sort={sort} setSort={setSort} right={false}>Endpoint</SortTh>
              <SortTh k="customer" sort={sort} setSort={setSort} right={false}>Customer / site</SortTh>
              <SortTh k="score" sort={sort} setSort={setSort} right={false}>Issues</SortTh>
              <SortTh k="cpu" sort={sort} setSort={setSort}>CPU</SortTh>
              <SortTh k="mem" sort={sort} setSort={setSort}>Mem</SortTh>
              <SortTh k="disk" sort={sort} setSort={setSort}>Disk</SortTh>
              <SortTh k="seen" sort={sort} setSort={setSort}>Last seen</SortTh>
            </tr>
          </thead>
          <tbody>
            {shown.length === 0 && (
              <tr>
                <td colSpan={7} className="ud-faint">
                  {rows.length === 0
                    ? "No endpoints enrolled yet."
                    : q
                      ? `No endpoints match “${q}”.`
                      : "No endpoints in this group."}
                </td>
              </tr>
            )}
            {shown.map((r) => (
              <tr key={r.d.id} data-ai-context={`device ${r.d.hostname} (device id ${r.d.id})`}>
                <td>
                  <Link to={`/devices/${r.d.id}`} className="ud-mono" style={{ color: "var(--text)" }}>
                    <span
                      className="ud-dot"
                      style={{
                        marginRight: 8,
                        background: !r.d.online
                          ? "var(--fd-offline)"
                          : r.d.health === "critical"
                            ? "var(--red)"
                            : r.d.health === "warning"
                              ? "var(--amber)"
                              : "var(--green)",
                      }}
                    />
                    {r.d.hostname}
                  </Link>
                </td>
                <td className="fd-ellipsis">
                  {r.d.customer_name} <span className="ud-faint">/ {r.d.site_name}</span>
                </td>
                <td>
                  <span className="fd-tags">
                    {r.issues.length === 0 && <span className="ud-faint">—</span>}
                    {r.issues.slice(0, 3).map((i) => (
                      <span
                        key={i}
                        className="fd-tag"
                        style={{ color: ISSUES[i].tone, borderColor: ISSUES[i].tone }}
                        data-ai-issue={
                          ISSUES[i].tone === "var(--red)" ? "failure" : ISSUES[i].tone === "var(--amber)" ? "warning" : undefined
                        }
                        title={ISSUES[i].title(1)}
                      >
                        {SHORT[i]}
                      </span>
                    ))}
                    {r.issues.length > 3 && (
                      <span className="ud-faint" title={r.issues.slice(3).map((i) => SHORT[i]).join(", ")}>
                        +{r.issues.length - 3}
                      </span>
                    )}
                  </span>
                </td>
                <td className="r">{metric(r.d.online ? r.m?.cpu : null)}</td>
                <td className="r">{metric(r.d.online ? r.m?.mem : null)}</td>
                <td className="r">{metric(r.m?.disk)}</td>
                <td className={`r${r.d.online ? " ud-dim" : " ud-err"}`}>
                  {r.d.online ? "now" : fmtRelative(r.d.last_seen_at)}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <Pagination
        page={page}
        pageSize={pageSize}
        total={list.length}
        onPage={setPage}
        onPageSize={setPageSize}
        noun="endpoints"
      />
    </section>
  );
}

/* ---------------- group (customer / site) table ------------------- */
interface Group {
  id: string;
  name: string;
  devices: number;
  online: number;
  critical: number;
  warning: number;
  alerts: number;
  critAlerts: number;
  diskFull: number;
  outdated: number;
  failedJobs: number;
  lastSeen: string | null;
  score: number;
}


function GroupTable({
  groups,
  kind,
  onPick,
  hasJobs,
}: {
  groups: Group[];
  kind: "customer" | "site";
  onPick?: (id: string) => void;
  hasJobs: boolean;
}) {
  const [q, setQ] = useState("");
  const [sort, setSort] = useState<{ key: string; dir: 1 | -1 }>({ key: "score", dir: -1 });
  const [page, setPage] = useState(0);
  const [hideEmpty, setHideEmpty] = useState(true);
  const [pageSize, setPageSize] = usePageSize(`dashboard.${kind}s`);

  const filtered = useMemo(() => {
    const needle = q.trim().toLowerCase();
    const list = groups.filter((g) => (!hideEmpty || g.devices > 0) && (!needle || g.name.toLowerCase().includes(needle)));
    const k = sort.key as keyof Group;
    return list.sort((a, b) => {
      const av = k === "online" ? (a.devices ? a.online / a.devices : 2) : a[k];
      const bv = k === "online" ? (b.devices ? b.online / b.devices : 2) : b[k];
      const c =
        typeof av === "string" || typeof bv === "string"
          ? String(av ?? "").localeCompare(String(bv ?? ""))
          : (Number(av) || 0) - (Number(bv) || 0);
      return c * sort.dir || b.devices - a.devices || a.name.localeCompare(b.name);
    });
  }, [groups, q, sort, hideEmpty]);

  const pages = Math.max(1, Math.ceil(filtered.length / pageSize));
  const cur = Math.min(page, pages - 1);
  const shown = filtered.slice(cur * pageSize, cur * pageSize + pageSize);
  const empty = groups.filter((g) => g.devices === 0).length;
  // Risk bars share one scale (the riskiest group), so a large customer
  // with many problems reads as riskier than a tiny one with one.
  const maxScore = Math.max(1, ...groups.map((g) => g.score));
  const noun = kind === "customer" ? "customer" : "site";
  const setSortP = (s: { key: string; dir: 1 | -1 }) => {
    setSort(s);
    setPage(0);
  };

  return (
    <section className="ud-panel">
      <div className="ud-panel-head">
        <h2>{kind === "customer" ? "Customers" : "Sites"} by risk</h2>
        <div className="fd-head-tools">
          {empty > 0 && (
            <label className="ud-chk">
              <input type="checkbox" checked={!hideEmpty} onChange={() => setHideEmpty(!hideEmpty)} />
              Show {plural(empty, `empty ${noun}`)}
            </label>
          )}
          <label className="fd-search">
            <SearchIco size={14} />
            <input
              type="search"
              placeholder={`Search ${noun}s…`}
              aria-label={`Search ${noun}s`}
              value={q}
              onChange={(e) => {
                setQ(e.target.value);
                setPage(0);
              }}
            />
          </label>
          {kind === "customer" && (
            <Link to="/customers" className="ud-link">
              Manage <ChevronRightIco size={14} />
            </Link>
          )}
        </div>
      </div>
      <div className="ud-table-wrap">
        <table className="ud-table fd-group-table">
          <thead>
            <tr>
              <SortTh k="name" sort={sort} setSort={setSortP} right={false}>
                {kind === "customer" ? "Customer" : "Site"}
              </SortTh>
              <SortTh k="devices" sort={sort} setSort={setSortP}>Endpoints</SortTh>
              <SortTh k="online" sort={sort} setSort={setSortP}>Online</SortTh>
              <SortTh k="critical" sort={sort} setSort={setSortP}>Critical</SortTh>
              <SortTh k="warning" sort={sort} setSort={setSortP}>Warning</SortTh>
              <SortTh k="alerts" sort={sort} setSort={setSortP}>Alerts</SortTh>
              <SortTh k="diskFull" sort={sort} setSort={setSortP}>Disk ≥{HOT}%</SortTh>
              <SortTh k="outdated" sort={sort} setSort={setSortP}>Agents behind</SortTh>
              {hasJobs && <SortTh k="failedJobs" sort={sort} setSort={setSortP}>Failed jobs</SortTh>}
              <SortTh k="score" sort={sort} setSort={setSortP}>Risk</SortTh>
            </tr>
          </thead>
          <tbody>
            {shown.length === 0 && (
              <tr>
                <td colSpan={hasJobs ? 10 : 9} className="ud-faint">
                  {q ? `No ${noun}s match “${q}”.` : `No ${noun}s with endpoints yet.`}
                </td>
              </tr>
            )}
            {shown.map((g) => {
              const onPct = pct(g.online, g.devices);
              return (
                <tr
                  key={g.id}
                  className={onPick ? "fd-click" : undefined}
                  onClick={onPick ? () => onPick(g.id) : undefined}
                >
                  <td style={{ color: "var(--text)" }}>
                    {onPick ? (
                      <button
                        type="button"
                        className="fd-rowbtn"
                        onClick={(e) => {
                          e.stopPropagation();
                          onPick(g.id);
                        }}
                        title={`Scope the dashboard to ${g.name}`}
                      >
                        {g.name}
                      </button>
                    ) : (
                      g.name
                    )}
                  </td>
                  <td className="r ud-num">{fmtN(g.devices)}</td>
                  <td className="r">
                    {g.devices ? (
                      <span className="fd-online">
                        <Meter
                          parts={[
                            { value: g.online, color: "var(--green)" },
                            { value: g.devices - g.online, color: "var(--red)" },
                          ]}
                        />
                        <span className={`ud-num${g.online < g.devices ? " ud-warn" : ""}`}>{fmtPct(onPct)}</span>
                      </span>
                    ) : (
                      <span className="ud-faint">—</span>
                    )}
                  </td>
                  <td className={`r ud-num${g.critical ? " ud-err" : " ud-faint"}`}>{g.critical || "·"}</td>
                  <td className={`r ud-num${g.warning ? " ud-warn" : " ud-faint"}`}>{g.warning || "·"}</td>
                  <td className={`r ud-num${g.critAlerts ? " ud-err" : g.alerts ? " ud-warn" : " ud-faint"}`}>
                    {g.alerts || "·"}
                  </td>
                  <td className={`r ud-num${g.diskFull ? " ud-err" : " ud-faint"}`}>{g.diskFull || "·"}</td>
                  <td className={`r ud-num${g.outdated ? " ud-warn" : " ud-faint"}`}>{g.outdated || "·"}</td>
                  {hasJobs && (
                    <td className={`r ud-num${g.failedJobs ? " ud-err" : " ud-faint"}`}>{g.failedJobs || "·"}</td>
                  )}
                  <td className="r">
                    <span className="fd-risk" title={`Risk score ${g.score}`}>
                      <i
                        style={{
                          width: `${g.score ? Math.max(4, (g.score / maxScore) * 100) : 0}%`,
                          background: g.score >= maxScore * 0.5 ? "var(--red)" : "var(--amber)",
                        }}
                      />
                    </span>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <Pagination
        page={cur}
        pageSize={pageSize}
        total={filtered.length}
        onPage={setPage}
        onPageSize={(n) => {
          setPageSize(n);
          setPage(0);
        }}
        noun={`${noun}s`}
      />
    </section>
  );
}

/* ================================================================== */
export function DashboardPage() {
  const { me, can } = useAuth();
  const qc = useQueryClient();
  const canDevices = can("devices.read");
  const canAlerts = can("alerts.read");
  const canScripts = can("scripts.read");

  const [range, setRange] = useState<FleetRange>("24h");
  const [customer, setCustomer] = useState("");
  const [customerText, setCustomerText] = useState("");
  const [show, setShow] = useState({ cpu: true, mem: true, jobs: true });
  const [endpointFilter, setEndpointFilter] = useState<EndpointFilter>("issues");
  const [scriptPage, setScriptPage] = useState(0);
  const [scriptPageSize, setScriptPageSize] = usePageSize("dashboard.scripts");

  const devicesQ = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    refetchInterval: 30_000,
    enabled: canDevices,
  });
  const fleetQ = useQuery({
    queryKey: ["dashboard-fleet", range, customer],
    queryFn: () => api.getFleetSummary(range, customer || undefined),
    refetchInterval: 30_000,
    staleTime: 15_000,
    enabled: canDevices,
    placeholderData: (prev) => prev,
  });
  const alertsQ = useQuery({
    queryKey: ["alerts", "firing", "dashboard"],
    queryFn: () => api.listAlerts({ status: "firing", limit: 1000 }),
    refetchInterval: 30_000,
    enabled: canAlerts,
  });
  const customersQ = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    refetchInterval: 120_000,
  });
  // Users who can see jobs but not devices still get a recent-jobs list.
  const jobsQ = useQuery({
    queryKey: ["jobs"],
    queryFn: () => api.listJobs(),
    refetchInterval: 30_000,
    enabled: canScripts && !canDevices,
  });

  const fleet = fleetQ.data;
  const fleetJobs = canScripts ? (fleet?.jobs ?? null) : null;
  const customers = useMemo(() => customersQ.data?.customers ?? [], [customersQ.data]);
  const customerName = customers.find((c) => c.id === customer)?.name;

  const allActive = useMemo(
    () => (devicesQ.data?.devices ?? []).filter((d) => d.status !== "decommissioned"),
    [devicesQ.data],
  );
  const active = useMemo(
    () => (customer ? allActive.filter((d) => d.customer_id === customer) : allActive),
    [allActive, customer],
  );
  const alerts = useMemo(() => {
    const all = alertsQ.data?.alerts ?? [];
    return customer ? all.filter((a) => a.customer_id === customer) : all;
  }, [alertsQ.data, customer]);

  const newest = useMemo(
    () =>
      allActive
        .map((d) => d.agent_version)
        .filter((v) => v && v !== "unknown")
        .sort(compareVersions)
        .at(-1) ?? null,
    [allActive],
  );

  /* ---- one classified row per endpoint ---- */
  const rows = useMemo(() => {
    const now = Date.now();
    const metrics = new Map((fleet?.metrics ?? []).map((m) => [m.device_id, m]));
    const fails = new Map((fleetJobs?.devices ?? []).map((d) => [d.device_id, d.failed]));
    return active.map((d) => {
      const outdated =
        !!newest && !!d.agent_version && d.agent_version !== "unknown" && compareVersions(d.agent_version, newest) < 0;
      return classify(d, metrics.get(d.id), fails.get(d.id) ?? 0, outdated, now);
    });
  }, [active, fleet, fleetJobs, newest]);

  const issueBuckets = useMemo(() => {
    const m = new Map<Issue, Row[]>();
    for (const r of rows) for (const i of r.issues) m.set(i, [...(m.get(i) ?? []), r]);
    return (Object.keys(ISSUES) as Issue[])
      .filter((k) => m.has(k))
      .map((k) => ({ key: k, rows: m.get(k)!.sort((a, b) => b.score - a.score) }));
  }, [rows]);
  const issueCount = (k: Issue) => issueBuckets.find((b) => b.key === k)?.rows.length ?? 0;

  /* ---- headline numbers ---- */
  const total = rows.length;
  const online = rows.filter((r) => r.d.online).length;
  // Workstations that are off: not counted as offline endpoints.
  const away = rows.filter((r) => !r.d.online && r.d.away).length;
  const offline = total - online - away;
  const expected = total - away;
  const critical = issueCount("critical");
  // Health warnings, pending reboots included, so the health counts add up.
  const warning = issueCount("warning") + issueCount("pending_reboot");
  const healthy = rows.filter((r) => r.d.health === "healthy").length;
  const outdated = issueCount("outdated");
  const critAlerts = alerts.filter((a) => a.severity === "critical").length;
  const atRisk = rows.filter((r) => r.score >= 50).length;
  const withMetrics = rows.filter((r) => r.m && r.d.online);

  const byStatus = fleetJobs?.by_status ?? {};
  const failed24 = (byStatus.failed ?? 0) + (byStatus.timed_out ?? 0) + (byStatus.expired ?? 0);
  const ok24 = byStatus.succeeded ?? 0;
  const success24 = pct(ok24, ok24 + failed24);
  const queued24 = (byStatus.pending ?? 0) + (byStatus.sent ?? 0);
  const running24 = byStatus.running ?? 0;

  /* ---- trend chart ---- */
  const chart = useMemo(() => {
    if (!fleet) return null;
    const N = fleet.buckets;
    const since = Date.parse(fleet.since);
    const bucketMs = fleet.bucket_seconds * 1000;
    const cpu: (number | null)[] = new Array(N).fill(null);
    const mem: (number | null)[] = new Array(N).fill(null);
    const reporting = new Array(N).fill(0);
    for (const b of fleet.series) {
      cpu[b.i] = b.cpu;
      mem[b.i] = b.mem;
      reporting[b.i] = b.reporting;
    }
    const created = active.map((d) => Date.parse(d.created_at)).sort((a, b) => a - b);
    const now = Date.parse(fleet.generated_at);
    let seenTotal = 0;
    let expectedTotal = 0;
    const coverage = reporting.map((n, i) => {
      const end = since + (i + 1) * bucketMs;
      // devices that existed by the end of the bucket
      let lo = 0;
      let hi = created.length;
      while (lo < hi) {
        const mid = (lo + hi) >> 1;
        if (created[mid] <= end) lo = mid + 1;
        else hi = mid;
      }
      const expected = lo;
      const pending = end > now;
      const ratio = expected ? Math.min(1, n / expected) : null;
      if (!pending && expected) {
        seenTotal += Math.min(n, expected);
        expectedTotal += expected;
      }
      return { ratio, pending, n, expected, t: since + i * bucketMs };
    });
    const counts = fleetJobs?.range_counts ?? [];
    const jobMax = niceMax(Math.max(0, ...counts));
    const w = 1000 / N;
    const bars = counts
      .map((k, i) => {
        if (!k) return "";
        const y = 280 - (k / jobMax) * 280;
        return `M${(i * w + w * 0.15).toFixed(1)} ${y.toFixed(1)}h${(w * 0.7).toFixed(2)}V280h-${(w * 0.7).toFixed(2)}Z`;
      })
      .join("");
    const span = N * bucketMs;
    const failures = (fleetJobs?.failures ?? [])
      .map((f) => ({ f, left: ((Date.parse(f.created_at) - since) / span) * 100 }))
      .filter((x) => x.left >= 0 && x.left <= 100);
    return {
      cpu: linePath(cpu, 100),
      mem: linePath(mem, 100),
      bars,
      jobMax,
      failures,
      coverage,
      availability: expectedTotal ? (seenTotal / expectedTotal) * 100 : null,
      labels: Array.from({ length: 7 }, (_, i) => (i === 6 ? "Now" : fmtClock(since + (i / 6) * span))),
      hasData: fleet.series.length > 0,
      peakCpu: Math.max(0, ...cpu.map((v) => v ?? 0)),
    };
  }, [fleet, fleetJobs, active]);

  /* ---- distributions ---- */
  const checkin = useMemo(() => {
    const defs = [
      { label: "< 2m", max: 120, color: "var(--green)" },
      { label: "2–15m", max: 900, color: "var(--green)" },
      { label: "15–60m", max: 3600, color: "var(--amber)" },
      { label: "1–24h", max: 86_400, color: "var(--amber)" },
      { label: "1–7d", max: 7 * 86_400, color: "var(--red)" },
      { label: "> 7d", max: Infinity, color: "var(--red)" },
      { label: "Never", max: -1, color: "var(--red)" },
    ];
    const counts = new Array(defs.length).fill(0);
    const now = Date.now();
    for (const d of active) {
      if (!d.last_seen_at) {
        counts[defs.length - 1] += 1;
        continue;
      }
      const age = (now - Date.parse(d.last_seen_at)) / 1000;
      const i = defs.findIndex((b) => b.max >= 0 && age < b.max);
      counts[i === -1 ? defs.length - 2 : i] += 1;
    }
    return defs.map((d, i) => ({ ...d, count: counts[i] }));
  }, [active]);

  const usageBins = (pick: (m: FleetMetric) => number | null) => {
    const defs = [
      { label: "<50", lo: 0, color: "var(--green)" },
      { label: "50–70", lo: 50, color: "var(--green)" },
      { label: "70–80", lo: 70, color: "var(--green)" },
      { label: "80–90", lo: 80, color: "var(--amber)" },
      { label: "90–95", lo: 90, color: "var(--red)" },
      { label: "95+", lo: 95, color: "var(--red)" },
    ];
    const counts = new Array(defs.length).fill(0);
    let none = 0;
    for (const r of rows) {
      const v = r.m ? pick(r.m) : null;
      if (v === null) {
        none += 1;
        continue;
      }
      let i = defs.length - 1;
      while (i > 0 && v < defs[i].lo) i--;
      counts[i] += 1;
    }
    return {
      bins: defs.map((d, i) => ({ label: d.label, color: d.color, count: counts[i], title: `${d.label}% used: ${fmtN(counts[i])}` })),
      none,
    };
  };
  const disk = useMemo(() => usageBins((m) => m.disk), [rows]); // eslint-disable-line react-hooks/exhaustive-deps

  const versions = useMemo(() => {
    const m = new Map<string, number>();
    for (const d of active) {
      const v = d.agent_version || "unknown";
      m.set(v, (m.get(v) ?? 0) + 1);
    }
    const list = [...m.entries()]
      .map(([v, n]) => ({ v, n }))
      .sort((a, b) => (a.v === "unknown" ? 1 : b.v === "unknown" ? -1 : compareVersions(b.v, a.v)));
    return { top: list.slice(0, 5), rest: list.slice(5).reduce((s, x) => s + x.n, 0) };
  }, [active]);

  const platforms = useMemo(() => {
    const m = new Map<string, { n: number; online: number }>();
    for (const d of active) {
      const k = d.os || "unknown";
      const cur = m.get(k) ?? { n: 0, online: 0 };
      cur.n += 1;
      if (d.online) cur.online += 1;
      m.set(k, cur);
    }
    return [...m.entries()].map(([os, v]) => ({ os, ...v })).sort((a, b) => b.n - a.n);
  }, [active]);

  /* ---- customer (or, when scoped, site) breakdown ---- */
  const groups = useMemo(() => {
    const bySite = !!customer;
    const g = new Map<string, Group>();
    const ensure = (id: string, name: string) => {
      let cur = g.get(id);
      if (!cur) {
        cur = {
          id, name, devices: 0, online: 0, critical: 0, warning: 0, alerts: 0, critAlerts: 0,
          diskFull: 0, outdated: 0, failedJobs: 0, lastSeen: null, score: 0,
        };
        g.set(id, cur);
      }
      return cur;
    };
    if (!bySite) for (const c of customers) ensure(c.id, c.name);
    const siteOf = new Map<string, string>();
    for (const r of rows) {
      const { d } = r;
      siteOf.set(d.id, d.site_id);
      const x = bySite ? ensure(d.site_id, d.site_name) : ensure(d.customer_id, d.customer_name);
      x.devices += 1;
      if (d.online) x.online += 1;
      if (d.health === "critical") x.critical += 1;
      if (d.health === "warning") x.warning += 1;
      if (r.m?.disk != null && r.m.disk >= HOT) x.diskFull += 1;
      if (r.outdated) x.outdated += 1;
      x.failedJobs += r.failed;
      x.score += r.score;
      if (d.last_seen_at && (!x.lastSeen || d.last_seen_at > x.lastSeen)) x.lastSeen = d.last_seen_at;
    }
    for (const a of alerts as Alert[]) {
      const id = bySite ? (siteOf.get(a.device_id) ?? a.site_id) : a.customer_id;
      const x = g.get(id);
      if (!x) continue;
      x.alerts += 1;
      if (a.severity === "critical") {
        x.critAlerts += 1;
        x.score += 50;
      } else x.score += 10;
    }
    return [...g.values()];
  }, [rows, customers, alerts, customer]);

  /* ---- scripts ---- */
  const scripts = fleetJobs?.scripts ?? [];
  const shownScripts = scripts.slice(scriptPage * scriptPageSize, (scriptPage + 1) * scriptPageSize);

  /* ---- customer picker (searchable; a <select> of 1000 names is unusable) ---- */
  function pickCustomer(id: string) {
    setCustomer(id);
    setCustomerText(customers.find((c) => c.id === id)?.name ?? "");
    setEndpointFilter("issues");
    window.scrollTo({ top: 0, behavior: "smooth" });
  }
  function onCustomerText(v: string) {
    setCustomerText(v);
    const hit = customers.find((c) => c.name.toLowerCase() === v.trim().toLowerCase());
    if (hit) {
      setCustomer(hit.id);
      setEndpointFilter("issues");
    } else if (!v.trim()) setCustomer("");
  }

  if (!canDevices && !canAlerts && !canScripts) {
    return (
      <div className="fd">
        <section className="ud-panel">
          <h1 style={{ margin: "0 0 6px", fontSize: 18 }}>Dashboard</h1>
          <p className="ud-dim" style={{ margin: 0 }}>
            You don't have access to any dashboard data. Contact an administrator for additional permissions.
          </p>
        </section>
      </div>
    );
  }

  const coverageTone =
    chart?.availability == null ? "" : chart.availability >= 99 ? "ok" : chart.availability >= 95 ? "warn" : "err";

  return (
    <div className="fd">
      {/* =================== header =================== */}
      <header className="fd-header ud-panel">
        <div className="fd-header-title">
          <ServerIco size={18} />
          <h1>{customerName ?? me.tenant.name}</h1>
          {customer && (
            <span className="fd-scope-chip">
              Customer view
              <button type="button" aria-label="Back to all customers" onClick={() => onCustomerText("")}>
                <XIco size={12} />
              </button>
            </span>
          )}
        </div>
        <div className="fd-header-tools">
          {canDevices && (
            <label className="fd-search" title="Scope the dashboard to one customer">
              <CustomersIcon size={14} />
              <input
                list="fd-customer-list"
                placeholder={`All ${fmtN(customers.length)} customers`}
                aria-label="Customer"
                value={customerText}
                onChange={(e) => onCustomerText(e.target.value)}
              />
              <datalist id="fd-customer-list">
                {customers.map((c) => (
                  <option key={c.id} value={c.name} />
                ))}
              </datalist>
            </label>
          )}
          {canDevices && (
            <div className="ud-segs" role="group" aria-label="Time range">
              {RANGES.map((r) => (
                <button key={r} type="button" aria-pressed={range === r} onClick={() => setRange(r)}>
                  {r}
                </button>
              ))}
            </div>
          )}
          <span className="ud-faint" style={{ fontSize: 12 }}>
            {fleet ? `Updated ${fmtRelative(fleet.generated_at)}` : ""}
          </span>
          <button
            type="button"
            className="icon-btn"
            onClick={() => void qc.invalidateQueries()}
            aria-label="Refresh dashboard"
            title="Refresh"
            style={{ width: 30, height: 30, minHeight: 30 }}
          >
            <RefreshIco size={15} />
          </button>
        </div>
      </header>

      {/* =================== KPI strip =================== */}
      <div className="fd-kpis">
        {canDevices && (
          <Kpi
            label="Endpoints online"
            value={expected ? fmtPct(pct(online, expected), 1) : "—"}
            tone={!expected ? undefined : online === expected ? "ok" : pct(online, expected)! >= 95 ? "warn" : "err"}
            sub={`${fmtN(online)} of ${fmtN(expected)} · ${fmtN(offline)} offline${away ? ` · ${fmtN(away)} workstations off` : ""}`}
            to={`/devices${customer ? `?customer=${customer}` : ""}`}
          >
            <Meter
              label={`${online} online, ${offline} offline, ${away} workstations off`}
              parts={[
                { value: online, color: "var(--green)" },
                { value: offline, color: "var(--red)" },
                { value: away, color: "var(--track)" },
              ]}
            />
          </Kpi>
        )}
        {canDevices && (
          <Kpi
            label="Health checks"
            value={critical ? fmtN(critical) : warning ? fmtN(warning) : fmtN(healthy)}
            tone={critical ? "err" : warning ? "warn" : healthy ? "ok" : undefined}
            sub={
              critical
                ? `critical · ${fmtN(warning)} warning`
                : warning
                  ? "warning · none critical"
                  : `healthy · ${fmtN(total - healthy)} without checks`
            }
            to={`/devices?state=critical${customer ? `&customer=${customer}` : ""}`}
          >
            <Meter
              parts={[
                { value: critical, color: "var(--red)" },
                { value: warning, color: "var(--amber)" },
                { value: healthy, color: "var(--green)" },
                { value: total - critical - warning - healthy, color: "var(--track)" },
              ]}
            />
          </Kpi>
        )}
        {canAlerts && (
          <Kpi
            label="Firing alerts"
            value={fmtN(alerts.length)}
            tone={critAlerts ? "err" : alerts.length ? "warn" : "ok"}
            sub={alerts.length ? `${fmtN(critAlerts)} critical · latest ${fmtRelative(alerts.map((a) => a.fired_at).sort().at(-1))}` : "All quiet"}
            to="/alerts"
          />
        )}
        {canDevices && (
          <Kpi
            label="At risk"
            value={fmtN(atRisk)}
            tone={atRisk ? "err" : "ok"}
            sub={atRisk ? `endpoints with a serious issue · ${fmtPct(pct(atRisk, total), 1)}` : "No endpoint has a serious issue"}
          />
        )}
        {canDevices && (
          <Kpi
            label="Agents on latest"
            value={total ? fmtPct(pct(total - outdated, total)) : "—"}
            tone={outdated ? "warn" : "ok"}
            sub={newest ? `${newest} · ${fmtN(outdated)} behind` : "No version reported"}
            to="/updates"
          />
        )}
        {canDevices && canScripts && (
          <Kpi
            label="Job success, 24h"
            value={fmtPct(success24, success24 !== null && success24 < 99.5 ? 1 : 0)}
            tone={success24 === null ? undefined : success24 >= 98 ? "ok" : success24 >= 90 ? "warn" : "err"}
            sub={
              fleetJobs
                ? `${fmtN(failed24)} failed · ${fmtN(fleetJobs.total)} run${fleetJobs.truncated ? "+" : ""}${queued24 + running24 ? ` · ${fmtN(queued24 + running24)} in flight` : ""}`
                : "—"
            }
            to="/jobs"
          >
            {fleetJobs && (
              <div className="ud-minibars" aria-hidden="true" style={{ height: 18, margin: "2px 0 0" }}>
                {fleetJobs.hourly.map((v, i) => {
                  const max = Math.max(1, ...fleetJobs.hourly);
                  return <i key={i} style={{ height: `${(v / max) * 100}%` }} />;
                })}
              </div>
            )}
          </Kpi>
        )}
      </div>

      {canDevices && (
        <div className="fd-row fd-row-main">
          {/* =================== trend =================== */}
          <section className="ud-panel fd-trend">
            <div className="ud-toolbar">
              <h2 style={{ margin: 0, fontSize: 14 }}>
                Fleet trend{" "}
                <span className="ud-faint" style={{ fontWeight: 400 }}>
                  all {fmtN(total)} endpoints, last {range}
                </span>
              </h2>
              <div className="ud-toolbar-right">
                <label className="ud-chk">
                  <input type="checkbox" checked={show.cpu} onChange={() => setShow((s) => ({ ...s, cpu: !s.cpu }))} />
                  <span style={{ width: 12, height: 2, background: "var(--accent)" }} />
                  Avg CPU
                </label>
                <label className="ud-chk">
                  <input type="checkbox" checked={show.mem} onChange={() => setShow((s) => ({ ...s, mem: !s.mem }))} />
                  <span style={{ width: 12, borderTop: "2px dotted var(--amber)" }} />
                  Avg memory
                </label>
                {canScripts && (
                  <label className="ud-chk">
                    <input type="checkbox" checked={show.jobs} onChange={() => setShow((s) => ({ ...s, jobs: !s.jobs }))} />
                    <span style={{ width: 10, height: 8, background: "var(--track)" }} />
                    Jobs
                  </label>
                )}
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
                  aria-label={`Average CPU and memory across ${total} endpoints, and jobs started, over the last ${range}`}
                >
                  {[0, 70, 140, 210, 280].map((y) => (
                    <line key={y} x1="0" x2="1000" y1={y} y2={y} vectorEffect="non-scaling-stroke" style={{ stroke: "var(--border-soft)" }} />
                  ))}
                  {chart && show.jobs && canScripts && <path d={chart.bars} style={{ fill: "var(--track)" }} />}
                  {chart && show.mem && (
                    <path d={chart.mem} fill="none" vectorEffect="non-scaling-stroke" strokeWidth="2" strokeDasharray="2 4" strokeLinecap="round" style={{ stroke: "var(--amber)" }} />
                  )}
                  {chart && show.cpu && (
                    <path d={chart.cpu} fill="none" vectorEffect="non-scaling-stroke" strokeWidth="1.6" strokeLinejoin="round" style={{ stroke: "var(--accent)" }} />
                  )}
                </svg>
                {chart &&
                  canScripts &&
                  chart.failures.map(({ f, left }) => (
                    <Link
                      key={f.id}
                      to="/jobs"
                      className="ud-marker"
                      style={{ left: `${left}%` }}
                      title={`${f.name} failed on ${f.hostname} · ${fmtRelative(f.created_at)}`}
                      aria-label={`${f.name} failed on ${f.hostname}`}
                    />
                  ))}
                {!chart?.hasData && (
                  <div className="ud-empty-chart">
                    {fleetQ.isLoading ? "Loading fleet stats…" : fleetQ.error ? "Couldn't load fleet stats." : "No stats in this range yet."}
                  </div>
                )}
              </div>
              <div className="ud-axis right" aria-hidden="true">
                {[1, 0.75, 0.5, 0.25, 0].map((f) => (
                  <span key={f}>{canScripts && chart ? Math.round(chart.jobMax * f) : ""}</span>
                ))}
              </div>
            </div>
            <div className="ud-xaxis" aria-hidden="true">
              {(chart?.labels ?? []).map((l, i) => (
                <span key={i}>{l}</span>
              ))}
            </div>
            <div className="ud-avail">
              <span className="ud-dim" style={{ width: 70, display: "inline-flex", alignItems: "center", gap: 6 }}>
                <ShieldIco size={13} /> Reporting
              </span>
              <div className="ud-avail-bar">
                {(chart?.coverage ?? []).map((c, i) => (
                  <i
                    key={i}
                    title={`${fmtClock(c.t)} · ${fmtN(c.n)} of ${fmtN(c.expected)} endpoints reported`}
                    style={{
                      background:
                        c.ratio === null || c.pending
                          ? "var(--track)"
                          : c.ratio >= 0.99
                            ? "var(--green)"
                            : c.ratio >= 0.9
                              ? "var(--amber)"
                              : "var(--red)",
                    }}
                  />
                ))}
              </div>
              <span className={`ud-num${coverageTone ? ` ud-${coverageTone}` : ""}`} style={{ width: 48, textAlign: "right" }}>
                {fmtPct(chart?.availability ?? null, 1)}
              </span>
            </div>
            <div className="fd-trend-foot ud-dim">
              <span>
                Now: CPU{" "}
                <b className="ud-num">
                  {fmtPct(withMetrics.length ? withMetrics.reduce((s, r) => s + r.m!.cpu, 0) / withMetrics.length : null)}
                </b>
              </span>
              <span>
                Memory{" "}
                <b className="ud-num">
                  {(() => {
                    const v = withMetrics.filter((r) => r.m!.mem != null);
                    return fmtPct(v.length ? v.reduce((s, r) => s + r.m!.mem!, 0) / v.length : null);
                  })()}
                </b>
              </span>
              <span>
                Peak avg CPU <b className="ud-num">{chart?.hasData ? fmtPct(chart.peakCpu) : "—"}</b>
              </span>
              <span>
                Hot now{" "}
                <b className={`ud-num${issueCount("cpu_hot") + issueCount("mem_hot") ? " ud-warn" : ""}`}>
                  {fmtN(rows.filter((r) => r.issues.includes("cpu_hot") || r.issues.includes("mem_hot")).length)}
                </b>
              </span>
            </div>
          </section>

          {/* =================== needs attention =================== */}
          <section className="ud-panel fd-attention">
            <div className="ud-panel-head">
              <h2>Needs attention</h2>
              <span className="ud-faint ud-num">{issueBuckets.length ? plural(rows.filter((r) => r.score > 0).length, "endpoint") : ""}</span>
            </div>
            {canAlerts && critAlerts > 0 && (
              <Link to="/alerts" className="ud-att">
                <span className="ud-dot" style={{ background: "var(--red)" }} />
                <span className="ud-att-body">
                  <span style={{ display: "block" }}>{plural(critAlerts, "critical alert")} firing</span>
                  <span className="ud-att-sub" style={{ display: "block" }}>
                    {[...new Set(alerts.filter((a) => a.severity === "critical").map((a) => a.hostname))].slice(0, 3).join(", ")}
                  </span>
                </span>
                <span className="ud-chev">
                  <ChevronRightIco size={14} />
                </span>
              </Link>
            )}
            {issueBuckets.length === 0 && critAlerts === 0 ? (
              <div className="ud-att" style={{ color: "var(--ok-fg)" }}>
                <CheckCircleIco size={16} />
                <span>{total ? "Nothing needs attention" : "No endpoints enrolled yet"}</span>
              </div>
            ) : (
              issueBuckets.map(({ key, rows: list }) => {
                const meta = ISSUES[key];
                const on = endpointFilter === key;
                return (
                  <button
                    key={key}
                    type="button"
                    className={`ud-att fd-issue-btn${on ? " on" : ""}`}
                    aria-pressed={on}
                    onClick={() => {
                      setEndpointFilter(on ? "issues" : key);
                      document.getElementById("fd-endpoints")?.scrollIntoView({ behavior: "smooth", block: "start" });
                    }}
                    title="Show these endpoints"
                  >
                    <span className="ud-dot" style={{ background: meta.tone }} />
                    <span className="ud-att-body">
                      <span style={{ display: "block" }}>{meta.title(list.length)}</span>
                      <span className="ud-att-sub" style={{ display: "block" }}>
                        {meta.sub}
                        {!customer && ` · ${plural(new Set(list.map((r) => r.d.customer_id)).size, "customer")}`}
                      </span>
                    </span>
                    <span className="ud-chev">
                      <ChevronDownIco size={14} />
                    </span>
                  </button>
                );
              })
            )}
          </section>
        </div>
      )}

      {/* =================== endpoints =================== */}
      {canDevices && (
        <EndpointTable
          rows={rows}
          buckets={issueBuckets}
          filter={endpointFilter}
          setFilter={setEndpointFilter}
          customerId={customer}
        />
      )}

      {/* =================== customers / sites =================== */}
      {canDevices && (
        <GroupTable
          key={customer || "all"}
          groups={groups}
          kind={customer ? "site" : "customer"}
          onPick={customer ? undefined : pickCustomer}
          hasJobs={!!fleetJobs}
        />
      )}

      {/* =================== scripts + failures =================== */}
      {canDevices && fleetJobs && (
        <div className="fd-row">
          <section className="ud-panel" style={{ flex: "3 1 520px" }}>
            <div className="ud-panel-head">
              <h2>
                Script reliability, 24h{" "}
                <span className="ud-faint" style={{ fontWeight: 400 }}>
                  most failures first
                </span>
              </h2>
              <Link to="/scripts" className="ud-link">
                Scripts <ChevronRightIco size={14} />
              </Link>
            </div>
            <div className="ud-table-wrap">
              <table className="ud-table">
                <thead>
                  <tr>
                    <th>Script</th>
                    <th className="r">Runs</th>
                    <th className="r">Endpoints</th>
                    <th className="r">Failed</th>
                    <th className="r" style={{ width: 140 }}>Success</th>
                    <th className="r">Last failure</th>
                  </tr>
                </thead>
                <tbody>
                  {scripts.length === 0 && (
                    <tr>
                      <td colSpan={6} className="ud-faint">
                        No jobs in the last 24 hours.
                      </td>
                    </tr>
                  )}
                  {shownScripts.map((s) => {
                    const done = s.succeeded + s.failed;
                    const rate = pct(s.succeeded, done);
                    return (
                      <tr key={`${s.kind}:${s.name}`}>
                        <td style={{ color: "var(--text)" }}>
                          <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                            <span style={{ color: "var(--accent-text)", display: "inline-flex" }}>
                              <ScriptsIcon size={14} />
                            </span>
                            {s.name}
                          </span>
                        </td>
                        <td className="r ud-num">{fmtN(s.runs)}</td>
                        <td className="r ud-num">{fmtN(s.devices)}</td>
                        <td className={`r ud-num${s.failed ? " ud-err" : " ud-faint"}`}>
                          {s.failed ? `${fmtN(s.failed)}${s.failed_devices !== s.failed ? ` on ${fmtN(s.failed_devices)}` : ""}` : "·"}
                        </td>
                        <td className="r">
                          <span className="fd-online">
                            <Meter
                              parts={[
                                { value: s.succeeded, color: "var(--green)" },
                                { value: s.failed, color: "var(--red)" },
                                { value: s.runs - done, color: "var(--accent)" },
                              ]}
                            />
                            <span className={`ud-num${rate !== null && rate < 90 ? " ud-err" : rate !== null && rate < 99 ? " ud-warn" : ""}`}>
                              {fmtPct(rate)}
                            </span>
                          </span>
                        </td>
                        <td className="r ud-dim">{s.last_failed_at ? fmtRelative(s.last_failed_at) : "—"}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
            <Pagination
              page={scriptPage}
              pageSize={scriptPageSize}
              total={scripts.length}
              onPage={setScriptPage}
              onPageSize={(n) => {
                setScriptPageSize(n);
                setScriptPage(0);
              }}
              noun="scripts"
            />
          </section>

          <section className="ud-panel" style={{ flex: "2 1 360px" }}>
            <div className="ud-panel-head">
              <h2>Latest failures</h2>
              <Link to="/jobs" className="ud-link">
                Jobs <ChevronRightIco size={14} />
              </Link>
            </div>
            <div className="fd-pipeline ud-num">
              {[
                { label: "Queued", n: queued24, c: "var(--accent)" },
                { label: "Running", n: running24, c: "var(--accent)" },
                { label: "Succeeded", n: ok24, c: "var(--green)" },
                { label: "Failed", n: failed24, c: "var(--red)" },
              ].map((p) => (
                <span key={p.label}>
                  <i style={{ background: p.n ? p.c : "var(--track)" }} />
                  {p.label} <b>{fmtN(p.n)}</b>
                </span>
              ))}
            </div>
            <div className="ud-table-wrap">
              <table className="ud-table">
                <tbody>
                  {fleetJobs.failures.length === 0 && (
                    <tr>
                      <td className="ud-faint" style={{ color: "var(--ok-fg)" }}>
                        No failed jobs in the last 24 hours.
                      </td>
                    </tr>
                  )}
                  {fleetJobs.failures.slice(0, 10).map((f) => (
                    <tr key={f.id} data-ai-context={`job ${f.name} (job id ${f.id}) on device ${f.hostname} (device id ${f.device_id})`}>
                      <td style={{ color: "var(--text)" }}>
                        <span className="ud-dot" style={{ background: "var(--red)", marginRight: 8 }} />
                        {f.name}
                      </td>
                      <td>
                        <Link to={`/devices/${f.device_id}`} className="ud-mono">
                          {f.hostname}
                        </Link>
                      </td>
                      <td className="r ud-err">
                        <span data-ai-issue="failure">{f.status.replace("_", " ")}</span>
                      </td>
                      <td className="r ud-dim">{fmtRelative(f.created_at)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        </div>
      )}

      {/* =================== distributions =================== */}
      {canDevices && (
        <div className="fd-row">
          <section className="ud-panel">
            <div className="ud-panel-head">
              <h3>Last check-in</h3>
              <Link to={`/devices?state=offline${customer ? `&customer=${customer}` : ""}`} className="ud-chev" aria-label="Open offline devices">
                <ChevronRightIco size={16} />
              </Link>
            </div>
            <Histogram bins={checkin} />
          </section>
          <section className="ud-panel">
            <div className="ud-panel-head">
              <h3>Disk usage, fullest volume</h3>
              <span className="ud-faint" style={{ fontSize: 12 }}>
                {disk.none ? `${fmtN(disk.none)} without data` : ""}
              </span>
            </div>
            <Histogram bins={disk.bins} />
          </section>
          <section className="ud-panel">
            <div className="ud-panel-head">
              <h3>Agent versions</h3>
              <Link to="/updates" className="ud-chev" aria-label="Open agent updates">
                <ChevronRightIco size={16} />
              </Link>
            </div>
            <div className="fd-bars">
              {versions.top.map((v) => (
                <div key={v.v} className="fd-bar-row">
                  <span className="ud-mono">{v.v}</span>
                  <span className="fd-bar">
                    <i
                      style={{
                        width: `${(v.n / Math.max(1, total)) * 100}%`,
                        background: v.v === newest ? "var(--green)" : v.v === "unknown" ? "var(--track)" : "var(--amber)",
                      }}
                    />
                  </span>
                  <span className="ud-num">{fmtN(v.n)}</span>
                </div>
              ))}
              {versions.rest > 0 && <div className="ud-faint" style={{ fontSize: 12 }}>+{fmtN(versions.rest)} on older versions</div>}
            </div>
            <div className="ud-rule" />
            <div className="fd-platforms">
              {platforms.map((p) => (
                <span key={p.os} title={`${p.online} of ${p.n} online`}>
                  <DevicesIcon size={13} />
                  <span style={{ textTransform: "capitalize" }}>{p.os}</span>
                  <b className="ud-num">{fmtN(p.n)}</b>
                </span>
              ))}
            </div>
          </section>
        </div>
      )}

      {/* =================== jobs-only fallback =================== */}
      {!canDevices && canScripts && (
        <section className="ud-panel">
          <div className="ud-panel-head">
            <h2>Recent jobs</h2>
            <Link to="/jobs" className="ud-link">
              Jobs <ChevronRightIco size={14} />
            </Link>
          </div>
          <div className="ud-table-wrap">
            <table className="ud-table">
              <tbody>
                {(jobsQ.data?.jobs ?? []).slice(0, 15).map((j) => (
                  <tr key={j.id} data-ai-context={`job ${jobTitle(j)} (job id ${j.id}) on device ${j.hostname} (device id ${j.device_id})`}>
                    <td style={{ color: "var(--text)" }}>{jobTitle(j)}</td>
                    <td className="ud-mono">{j.hostname}</td>
                    <td className={`r ${isFailedStatus(j.status) ? "ud-err" : j.status === "succeeded" ? "ud-ok" : ""}`}>
                      <span data-ai-issue={isFailedStatus(j.status) ? "failure" : undefined}>
                        {j.status.replace("_", " ")}
                      </span>
                    </td>
                    <td className="r ud-dim">{fmtRelative(j.created_at)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      {!canDevices && canAlerts && (
        <section className="ud-panel">
          <div className="ud-panel-head">
            <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
              <AlertsIcon size={16} />
              <h2>Firing alerts</h2>
            </span>
            <Link to="/alerts" className="ud-link">
              Alerts <ChevronRightIco size={14} />
            </Link>
          </div>
          {alerts.slice(0, 10).map((a) => (
            <Link key={a.id} to="/alerts" className="ud-att">
              <span className="ud-dot" style={{ background: a.severity === "critical" ? "var(--red)" : "var(--amber)" }} />
              <span className="ud-att-body">
                <span style={{ display: "block" }}>{a.message}</span>
                <span className="ud-att-sub" style={{ display: "block" }}>
                  {a.hostname} · {alertTypeLabel(a)} · {fmtRelative(a.fired_at)}
                </span>
              </span>
            </Link>
          ))}
          {alerts.length === 0 && <div className="ud-faint">No alerts firing.</div>}
        </section>
      )}
    </div>
  );
}
