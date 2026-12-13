// The service report: KPIs and tables derived from GET /reports/service,
// shared by the on-screen preview and the PDF, Excel and CSV exports so
// every format tells the same story.

import type { ServiceReport, ReportDevice, OSUpdateState } from "../api/client";
import {
  downloadCSVZip,
  downloadXLSX,
  fmtDay,
  fmtDuration,
  safeFileName,
  summarySheet,
  toDate,
  type Cell,
  type ColumnType,
  type ExportTable,
} from "./export";

export const RULE_LABELS: Record<string, string> = {
  cpu_pct: "High CPU",
  mem_pct: "High memory",
  disk_pct: "Disk space",
  offline: "Device offline",
  service_down: "Service down",
  docker: "Container",
  kubernetes: "Kubernetes",
  hardware: "Hardware",
  cloud_vip: "Cloud VIP",
};

export const ruleLabel = (r: string) => RULE_LABELS[r] ?? r.replace(/_/g, " ");

export const PATCH_LABELS: Record<OSUpdateState, string> = {
  up_to_date: "Up to date",
  updates_available: "Updates available",
  security_updates: "Security updates",
  reboot_required: "Restart pending",
  error: "Scan error",
  not_scanned: "Not scanned",
  unsupported: "Not supported",
};

export const OS_LABELS: Record<string, string> = { windows: "Windows", linux: "Linux", darwin: "macOS" };

const KIND_LABELS: Record<string, string> = {
  script: "Script",
  package_install: "Software install",
  package_remove: "Software removal",
  agent_upgrade: "Agent upgrade",
  os_update: "OS update",
  cloud_task: "Cloud task",
};

const STATUS_LABELS: Record<string, string> = {
  succeeded: "Succeeded",
  failed: "Failed",
  timed_out: "Timed out",
  expired: "Expired",
  pending: "Queued",
  sent: "Sent",
  running: "Running",
};

export const isFailed = (s: string) => s === "failed" || s === "timed_out" || s === "expired";

const nf = new Intl.NumberFormat();
const pct = (v: number | null) => (v === null ? "—" : `${v >= 99.95 ? "100" : v.toFixed(1)}%`);

export function osLabel(d: ReportDevice): string {
  if (d.os_name) return d.os_version ? `${d.os_name} ${d.os_version}` : d.os_name;
  return OS_LABELS[d.os] ?? d.os;
}

const displayDate = (d: Date) => d.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });

export interface Ranked {
  label: string;
  value: number;
}

export interface ReportSummary {
  title: string;
  scopeName: string;
  fleet: boolean;
  from: Date;
  /** Last instant covered (the API's `to` is exclusive). */
  until: Date;
  periodLabel: string;
  generatedAt: Date;
  days: number;

  devices: number;
  active: number;
  decommissioned: number;
  newDevices: number;
  servers: number;
  workstations: number;
  online: number;
  healthCritical: number;
  healthWarning: number;
  sites: number;
  uptimeAvg: number | null;
  cpuAvg: number | null;
  memAvg: number | null;
  disksOver85: number;

  alerts: number;
  alertsCritical: number;
  alertsOpen: number;
  alertsAcked: number;
  mttrS: number | null;

  jobs: number;
  jobsSucceeded: number;
  jobsFailed: number;
  successRate: number | null;
  scheduledJobs: number;
  automationRuns: number;

  patchManaged: number;
  patchScanned: number;
  patchUpToDate: number;
  patchCompliance: number | null;
  securityDevices: number;
  securityUpdates: number;
  pendingUpdates: number;
  rebootPending: number;
  patchInstalls: number;
  patchInstallsFailed: number;
  reboots: number;

  deployments: number;
  deploymentsFailed: number;

  alertsByType: Ranked[];
  noisyDevices: Ranked[];
  osMix: Ranked[];
  patchMix: { state: OSUpdateState; value: number }[];
  automations: { name: string; kind: string; runs: number; failed: number; devices: number; last: Date }[];

  dayLabels: string[];
  narrative: string[];
}

function rank(m: Map<string, number>, n: number): Ranked[] {
  return [...m.entries()]
    .map(([label, value]) => ({ label, value }))
    .sort((a, b) => b.value - a.value || a.label.localeCompare(b.label))
    .slice(0, n);
}

export function summarize(r: ServiceReport): ReportSummary {
  const from = new Date(r.from);
  const until = new Date(new Date(r.to).getTime() - 1);
  const fleet = r.customer === null;
  const scopeName = r.customer?.name ?? "All customers";
  const days = Math.max(1, Math.round((new Date(r.to).getTime() - from.getTime()) / 86_400_000));

  const devs = r.devices;
  const active = devs.filter((d) => d.status === "active");
  const withUptime = devs.filter((d) => d.uptime_pct !== null);
  const avg = (xs: number[]) => (xs.length ? xs.reduce((a, b) => a + b, 0) / xs.length : null);

  // Alerts
  const resolved = r.alerts.filter((a) => a.resolved_at && new Date(a.resolved_at) <= until);
  const alertsByType = new Map<string, number>();
  const noisy = new Map<string, number>();
  for (const a of r.alerts) {
    alertsByType.set(ruleLabel(a.rule_type), (alertsByType.get(ruleLabel(a.rule_type)) ?? 0) + 1);
    noisy.set(a.hostname, (noisy.get(a.hostname) ?? 0) + 1);
  }

  // Jobs
  const finished = r.jobs.filter((j) => j.status === "succeeded" || isFailed(j.status));
  const succeeded = r.jobs.filter((j) => j.status === "succeeded").length;
  const failed = r.jobs.filter((j) => isFailed(j.status)).length;
  const autos = new Map<string, { name: string; kind: string; runs: number; failed: number; devices: Set<string>; last: Date }>();
  for (const j of r.jobs) {
    if (j.kind !== "script") continue;
    const a = autos.get(j.name) ?? { name: j.name, kind: j.kind, runs: 0, failed: 0, devices: new Set<string>(), last: new Date(0) };
    a.runs++;
    if (isFailed(j.status)) a.failed++;
    a.devices.add(j.device_id);
    const t = new Date(j.created_at);
    if (t > a.last) a.last = t;
    autos.set(j.name, a);
  }
  const installs = r.jobs.filter((j) => j.kind === "os_update" && j.name === "OS update install");
  const pkgJobs = r.jobs.filter((j) => j.kind === "package_install" || j.kind === "package_remove");

  // Patching (current state of the devices still managed)
  const managed = active.filter((d) => d.patch.state !== "unsupported");
  const scanned = managed.filter((d) => d.patch.scanned_at !== null);
  const upToDate = scanned.filter((d) => d.patch.state === "up_to_date");
  const patchMix = new Map<OSUpdateState, number>();
  for (const d of managed) patchMix.set(d.patch.state, (patchMix.get(d.patch.state) ?? 0) + 1);

  const osMix = new Map<string, number>();
  for (const d of active) {
    const k = d.os_name || OS_LABELS[d.os] || d.os;
    osMix.set(k, (osMix.get(k) ?? 0) + 1);
  }

  const s: ReportSummary = {
    title: fleet ? "Service report — all customers" : `Service report — ${scopeName}`,
    scopeName,
    fleet,
    from,
    until,
    periodLabel: `${displayDate(from)} – ${displayDate(until)}`,
    generatedAt: new Date(r.generated_at),
    days,

    devices: devs.length,
    active: active.length,
    decommissioned: devs.length - active.length,
    newDevices: devs.filter((d) => new Date(d.enrolled_at) >= from).length,
    servers: active.filter((d) => d.class === "server").length,
    workstations: active.filter((d) => d.class === "workstation").length,
    online: active.filter((d) => d.online).length,
    healthCritical: active.filter((d) => d.health === "critical").length,
    healthWarning: active.filter((d) => d.health === "warning").length,
    sites: r.sites.length,
    uptimeAvg: avg(withUptime.map((d) => d.uptime_pct as number)),
    cpuAvg: avg(devs.filter((d) => d.cpu_avg !== null).map((d) => d.cpu_avg as number)),
    memAvg: avg(devs.filter((d) => d.mem_avg !== null).map((d) => d.mem_avg as number)),
    disksOver85: active.filter((d) => (d.disk_pct ?? 0) >= 85).length,

    alerts: r.alerts.length,
    alertsCritical: r.alerts.filter((a) => a.severity === "critical").length,
    alertsOpen: r.alerts.filter((a) => a.status === "firing").length,
    alertsAcked: r.alerts.filter((a) => a.acked_at).length,
    mttrS: avg(resolved.map((a) => a.duration_s)),

    jobs: r.jobs.length,
    jobsSucceeded: succeeded,
    jobsFailed: failed,
    successRate: finished.length ? (succeeded / finished.length) * 100 : null,
    scheduledJobs: r.jobs.filter((j) => j.scheduled).length,
    automationRuns: r.jobs.filter((j) => j.kind === "script").length,

    patchManaged: managed.length,
    patchScanned: scanned.length,
    patchUpToDate: upToDate.length,
    patchCompliance: scanned.length ? (upToDate.length / scanned.length) * 100 : null,
    securityDevices: managed.filter((d) => d.patch.security > 0).length,
    securityUpdates: managed.reduce((n, d) => n + d.patch.security, 0),
    pendingUpdates: managed.reduce((n, d) => n + d.patch.pending, 0),
    rebootPending: managed.filter((d) => d.patch.reboot_required).length,
    patchInstalls: installs.filter((j) => j.status === "succeeded").length,
    patchInstallsFailed: installs.filter((j) => isFailed(j.status)).length,
    reboots: r.jobs.filter((j) => j.kind === "os_update" && j.name === "Reboot" && j.status === "succeeded").length,

    deployments: pkgJobs.filter((j) => j.status === "succeeded").length,
    deploymentsFailed: pkgJobs.filter((j) => isFailed(j.status)).length,

    alertsByType: rank(alertsByType, 8),
    noisyDevices: rank(noisy, 8),
    osMix: rank(osMix, 8),
    patchMix: (Object.keys(PATCH_LABELS) as OSUpdateState[])
      .map((state) => ({ state, value: patchMix.get(state) ?? 0 }))
      .filter((x) => x.value > 0),
    automations: [...autos.values()]
      .map((a) => ({ name: a.name, kind: a.kind, runs: a.runs, failed: a.failed, devices: a.devices.size, last: a.last }))
      .sort((a, b) => b.runs - a.runs || a.name.localeCompare(b.name)),

    dayLabels: r.daily.map((d) => {
      const [, m, dd] = d.day.split("-");
      return `${Number(dd)}/${Number(m)}`;
    }),
    narrative: [],
  };
  s.narrative = narrative(s);
  return s;
}

function plural(n: number, one: string, many = `${one}s`) {
  return `${nf.format(n)} ${n === 1 ? one : many}`;
}

/** A few plain sentences for the executive summary. */
function narrative(s: ReportSummary): string[] {
  const out: string[] = [];
  out.push(
    `Between ${displayDate(s.from)} and ${displayDate(s.until)}, ${plural(s.active, "device")}` +
      (s.sites ? ` across ${plural(s.sites, "site")}` : "") +
      ` ${s.active === 1 ? "was" : "were"} monitored and managed` +
      (s.uptimeAvg !== null ? `, with an average monitored uptime of ${pct(s.uptimeAvg)}.` : ".") +
      (s.newDevices ? ` ${plural(s.newDevices, "device")} ${s.newDevices === 1 ? "was" : "were"} enrolled in the period.` : ""),
  );
  if (s.alerts === 0) out.push("No monitoring alerts were raised in the period.");
  else
    out.push(
      `${plural(s.alerts, "alert")} ${s.alerts === 1 ? "was" : "were"} raised (${nf.format(s.alertsCritical)} critical)` +
        (s.mttrS !== null ? `; resolved alerts were cleared in ${fmtDuration(s.mttrS)} on average` : "") +
        (s.alertsOpen ? `, and ${plural(s.alertsOpen, "alert")} ${s.alertsOpen === 1 ? "is" : "are"} still open.` : "."),
    );
  if (s.jobs > 0)
    out.push(
      `${plural(s.jobs, "maintenance task")} ran on the endpoints` +
        (s.successRate !== null ? ` with a ${pct(s.successRate)} success rate` : "") +
        (s.patchInstalls ? `, including ${plural(s.patchInstalls, "OS update installation")}` : "") +
        (s.deployments ? ` and ${plural(s.deployments, "software deployment")}` : "") +
        ".",
    );
  if (s.patchScanned > 0)
    out.push(
      `${pct(s.patchCompliance)} of scanned devices are fully patched.` +
        (s.securityDevices ? ` ${plural(s.securityDevices, "device")} ${s.securityDevices === 1 ? "has" : "have"} security updates pending.` : " No security updates are pending.") +
        (s.rebootPending ? ` ${plural(s.rebootPending, "device")} ${s.rebootPending === 1 ? "needs" : "need"} a restart to finish updating.` : ""),
    );
  return out;
}

// ---- tables ----

export function reportTables(r: ServiceReport, s: ReportSummary): Record<string, ExportTable> {
  const fleet = s.fleet;
  const d = (iso: string | null) => toDate(iso);
  const custCol = (name: string): Cell[] => (fleet ? [name] : []);
  const custHead = fleet ? [{ header: "Customer" }] : [];

  const devices: ExportTable = {
    name: "Devices",
    title: "Asset inventory",
    columns: [
      { header: "Hostname" },
      ...custHead,
      { header: "Site" },
      { header: "Type" },
      { header: "Operating system" },
      { header: "Agent" },
      { header: "Status" },
      { header: "Health" },
      { header: "Vendor" },
      { header: "Model" },
      { header: "Serial" },
      { header: "CPU" },
      { header: "Cores", type: "int" },
      { header: "Memory", type: "bytes" },
      { header: "Storage", type: "bytes" },
      { header: "Apps", type: "int" },
      { header: "Enrolled", type: "day" },
      { header: "Last seen", type: "date" },
    ],
    rows: r.devices.map((x) => [
      x.hostname,
      ...custCol(x.customer_name),
      x.site_name,
      x.class ? x.class[0].toUpperCase() + x.class.slice(1) : "",
      osLabel(x),
      x.agent_version,
      x.status === "active" ? (x.online ? "Online" : "Offline") : "Decommissioned",
      x.health === "unknown" ? "" : x.health[0].toUpperCase() + x.health.slice(1),
      x.vendor,
      x.model,
      x.serial,
      x.cpu_model,
      x.cpu_cores || null,
      x.mem_total || null,
      x.disk_total || null,
      x.apps || null,
      d(x.enrolled_at),
      d(x.last_seen_at),
    ]),
  };

  const performance: ExportTable = {
    name: "Availability",
    title: "Availability and performance",
    columns: [
      { header: "Hostname" },
      ...custHead,
      { header: "Site" },
      { header: "Uptime", type: "pct" },
      { header: "CPU avg", type: "pct" },
      { header: "CPU peak", type: "pct" },
      { header: "Memory avg", type: "pct" },
      { header: "Memory peak", type: "pct" },
      { header: "Disk used", type: "pct" },
      { header: "Alerts", type: "int" },
      { header: "Critical", type: "int" },
      { header: "Tasks", type: "int" },
      { header: "Failed", type: "int" },
    ],
    rows: r.devices.map((x) => [
      x.hostname,
      ...custCol(x.customer_name),
      x.site_name,
      x.uptime_pct,
      x.cpu_avg,
      x.cpu_max,
      x.mem_avg,
      x.mem_max,
      x.disk_pct,
      x.alerts,
      x.critical_alerts,
      x.jobs,
      x.jobs_failed,
    ]),
  };

  const patch: ExportTable = {
    name: "Patch status",
    title: "Patch status",
    columns: [
      { header: "Hostname" },
      ...custHead,
      { header: "Operating system" },
      { header: "State" },
      { header: "Pending", type: "int" },
      { header: "Security", type: "int" },
      { header: "Restart needed", type: "bool" },
      { header: "Upgrade available" },
      { header: "Last scan", type: "date" },
      { header: "Last install", type: "date" },
      { header: "Result" },
      { header: "Installed", type: "int" },
    ],
    rows: r.devices
      .filter((x) => x.status === "active")
      .map((x) => [
        x.hostname,
        ...custCol(x.customer_name),
        osLabel(x),
        PATCH_LABELS[x.patch.state] ?? x.patch.state,
        x.patch.pending,
        x.patch.security,
        x.patch.reboot_required,
        x.patch.upgrade_available ? x.patch.latest_version || "Yes" : "",
        d(x.patch.scanned_at),
        d(x.patch.last_install_at),
        x.patch.last_install_status,
        x.patch.last_install_at ? x.patch.last_install_count : null,
      ]),
  };

  const alerts: ExportTable = {
    name: "Alerts",
    title: "Alert history",
    columns: [
      { header: "Raised", type: "date" },
      { header: "Resolved", type: "date" },
      { header: "Device" },
      { header: "Type" },
      { header: "Severity" },
      { header: "Message", width: 50 },
      { header: "Status" },
      { header: "Duration", type: "duration" },
      { header: "Acknowledged by" },
    ],
    rows: r.alerts.map((a) => [
      d(a.fired_at),
      d(a.resolved_at),
      a.hostname,
      ruleLabel(a.rule_type),
      a.severity === "critical" ? "Critical" : "Warning",
      a.message,
      a.status === "firing" ? "Open" : "Resolved",
      a.duration_s,
      a.acked_by,
    ]),
  };

  const jobs: ExportTable = {
    name: "Tasks",
    title: "Maintenance and automation tasks",
    columns: [
      { header: "Created", type: "date" },
      { header: "Device" },
      { header: "Task" },
      { header: "Kind" },
      { header: "Status" },
      { header: "Trigger" },
      { header: "Exit code", type: "int" },
      { header: "Duration", type: "duration" },
    ],
    rows: r.jobs.map((j) => {
      const st = toDate(j.started_at);
      const fin = toDate(j.finished_at);
      return [
        d(j.created_at),
        j.hostname,
        j.name,
        KIND_LABELS[j.kind] ?? j.kind,
        STATUS_LABELS[j.status] ?? j.status,
        j.scheduled ? "Scheduled" : "Manual / policy",
        j.exit_code,
        st && fin ? (fin.getTime() - st.getTime()) / 1000 : null,
      ];
    }),
  };

  const automations: ExportTable = {
    name: "Automation summary",
    title: "Automation summary",
    columns: [
      { header: "Script" },
      { header: "Runs", type: "int" },
      { header: "Succeeded", type: "pct" },
      { header: "Failed", type: "int" },
      { header: "Devices", type: "int" },
      { header: "Last run", type: "date" },
    ],
    rows: s.automations.map((a) => [a.name, a.runs, a.runs ? ((a.runs - a.failed) / a.runs) * 100 : null, a.failed, a.devices, a.last]),
  };

  const deployments: ExportTable = {
    name: "Deployments",
    title: "Software deployments",
    columns: [
      { header: "Created", type: "date" },
      { header: "Device" },
      { header: "Change" },
      { header: "Status" },
    ],
    rows: r.jobs
      .filter((j) => j.kind === "package_install" || j.kind === "package_remove" || j.kind === "agent_upgrade")
      .map((j) => [d(j.created_at), j.hostname, j.name, STATUS_LABELS[j.status] ?? j.status]),
  };

  const daily: ExportTable = {
    name: "Daily trend",
    title: "Daily trend",
    columns: [
      { header: "Day", type: "day" },
      { header: "Alerts", type: "int" },
      { header: "Critical", type: "int" },
      { header: "Tasks", type: "int" },
      { header: "Failed tasks", type: "int" },
      { header: "CPU avg", type: "pct" },
      { header: "Memory avg", type: "pct" },
      { header: "Devices reporting", type: "int" },
    ],
    rows: r.daily.map((x) => [
      new Date(`${x.day}T00:00:00`),
      x.alerts,
      x.critical,
      x.jobs,
      x.jobs_failed,
      x.cpu_avg,
      x.mem_avg,
      x.reporting,
    ]),
  };

  const software: ExportTable = {
    name: "Software",
    title: "Installed applications",
    columns: [{ header: "Application" }, { header: "Vendor" }, { header: "Devices", type: "int" }, { header: "Versions", width: 40 }],
    rows: r.software.map((x) => [x.name, x.vendor, x.devices, x.versions.join(", ")]),
  };

  const sites: ExportTable = {
    name: "Sites",
    title: "Sites",
    columns: [{ header: "Site" }, ...custHead, { header: "Timezone" }, { header: "Devices", type: "int" }],
    rows: r.sites.map((x) => [x.name, ...custCol(x.customer_name), x.timezone, x.devices]),
  };

  const tables: Record<string, ExportTable> = { devices, performance, patch, alerts, jobs, automations, deployments, daily, software, sites };
  if (r.activity) {
    tables.activity = {
      name: "Change log",
      title: "Change log",
      columns: [{ header: "Time", type: "date" }, { header: "By" }, { header: "Action" }, { header: "On" }, { header: "Target" }, { header: "Via" }],
      rows: r.activity.map((a) => [d(a.at), a.actor, a.action, a.target_type, a.target, a.via]),
    };
  }
  return tables;
}

export function summaryPairs(s: ReportSummary): [string, Cell, ColumnType?][] {
  const n = (v: number | null) => v;
  return [
    ["# Scope", null],
    ["Customer", s.scopeName],
    ["Period", s.periodLabel],
    ["Days", s.days, "int"],
    ["Generated", s.generatedAt],
    ["# Estate", null],
    ["Sites", s.sites, "int"],
    ["Devices managed", s.active, "int"],
    ["Servers", s.servers, "int"],
    ["Workstations", s.workstations, "int"],
    ["Enrolled in period", s.newDevices, "int"],
    ["Decommissioned", s.decommissioned, "int"],
    ["Online now", s.online, "int"],
    ["Health: critical", s.healthCritical, "int"],
    ["Health: warning", s.healthWarning, "int"],
    ["# Availability & performance", null],
    ["Average monitored uptime", n(s.uptimeAvg), "pct"],
    ["Average CPU", n(s.cpuAvg), "pct"],
    ["Average memory", n(s.memAvg), "pct"],
    ["Devices with a disk ≥ 85% full", s.disksOver85, "int"],
    ["# Alerts", null],
    ["Alerts raised", s.alerts, "int"],
    ["Critical alerts", s.alertsCritical, "int"],
    ["Still open", s.alertsOpen, "int"],
    ["Acknowledged", s.alertsAcked, "int"],
    ["Mean time to resolve", s.mttrS === null ? "" : fmtDuration(s.mttrS)],
    ["# Maintenance & automation", null],
    ["Tasks run", s.jobs, "int"],
    ["Succeeded", s.jobsSucceeded, "int"],
    ["Failed", s.jobsFailed, "int"],
    ["Success rate", n(s.successRate), "pct"],
    ["Scheduled tasks", s.scheduledJobs, "int"],
    ["Software deployments", s.deployments, "int"],
    ["Failed deployments", s.deploymentsFailed, "int"],
    ["# Patch management", null],
    ["Devices under patch management", s.patchManaged, "int"],
    ["Patch compliance (scanned devices up to date)", n(s.patchCompliance), "pct"],
    ["Devices with security updates", s.securityDevices, "int"],
    ["Security updates pending", s.securityUpdates, "int"],
    ["Updates pending", s.pendingUpdates, "int"],
    ["Restart pending", s.rebootPending, "int"],
    ["OS update installs in period", s.patchInstalls, "int"],
    ["Failed OS update installs", s.patchInstallsFailed, "int"],
    ["Reboots in period", s.reboots, "int"],
  ];
}

function baseName(s: ReportSummary) {
  return safeFileName(`Service report ${s.scopeName} ${fmtDay(s.from)} to ${fmtDay(s.until)}`);
}

function orderedTables(t: Record<string, ExportTable>): ExportTable[] {
  return [t.devices, t.performance, t.patch, t.alerts, t.jobs, t.automations, t.deployments, t.daily, t.software, t.sites, t.activity].filter(
    (x): x is ExportTable => !!x,
  );
}

export function exportReportXLSX(r: ServiceReport, s: ReportSummary) {
  const summary = summarySheet("Summary", s.title, `${s.periodLabel} · generated ${s.generatedAt.toLocaleString()}`, summaryPairs(s));
  downloadXLSX([summary, ...orderedTables(reportTables(r, s))], baseName(s), { title: s.title, generatedAt: s.generatedAt });
}

export function exportReportCSV(r: ServiceReport, s: ReportSummary) {
  const summary: ExportTable = {
    name: "Summary",
    columns: [{ header: "Metric" }, { header: "Value" }],
    rows: summaryPairs(s)
      .filter(([k]) => !k.startsWith("# "))
      .map(([k, v]) => [k, v]),
  };
  downloadCSVZip([summary, ...orderedTables(reportTables(r, s))], baseName(s));
}

export async function exportReportPDF(r: ServiceReport, s: ReportSummary) {
  const { buildServiceReportPDF } = await import("./serviceReportPdf");
  const doc = await buildServiceReportPDF(r, s, reportTables(r, s));
  doc.save(`${baseName(s)}.pdf`);
}
