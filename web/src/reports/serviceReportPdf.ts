// The service report as a designed, client-ready PDF (A4 portrait):
// cover band, executive summary with KPI tiles and charts, then one
// section per service area with its detail tables.

import type { jsPDF } from "jspdf";
import type { ServiceReport } from "../api/client";
import { fmtDuration, type ExportTable } from "./export";
import {
  C,
  MARGIN,
  contentW,
  ensureSpace,
  newDoc,
  pdfBarChart,
  pdfBarRows,
  pdfCover,
  pdfFacts,
  pdfFooters,
  pdfLineChart,
  pdfSection,
  pdfTable,
  pdfText,
  pdfTiles,
  type RGB,
  type Tile,
} from "./pdf";
import { PATCH_LABELS, isFailed, type ReportSummary } from "./serviceReport";

const nf = new Intl.NumberFormat();
const pct = (v: number | null) => (v === null ? "-" : `${v >= 99.95 ? "100" : v.toFixed(1)}%`);

const PATCH_COLORS: Record<string, RGB> = {
  up_to_date: C.green,
  updates_available: C.accent,
  security_updates: C.red,
  reboot_required: C.amber,
  error: C.brand,
  not_scanned: C.slate,
  unsupported: C.slate,
};

function paragraph(doc: jsPDF, y: number, lines: string[]): number {
  doc.setFont("helvetica", "normal");
  doc.setFontSize(9.5);
  doc.setTextColor(C.text2[0], C.text2[1], C.text2[2]);
  for (const l of lines) {
    const wrapped = doc.splitTextToSize(pdfText(l), contentW(doc)) as string[];
    y = ensureSpace(doc, y, wrapped.length * 12 + 6);
    doc.text(wrapped, MARGIN, y);
    y += wrapped.length * 12.5 + 5;
  }
  return y + 4;
}

/** Two equal panels side by side; returns the x positions and width. */
function halves(doc: jsPDF) {
  const gap = 12;
  const w = (contentW(doc) - gap) / 2;
  return { w, left: MARGIN, right: MARGIN + w + gap };
}

/** Subset of a table's columns, by header. */
function pick(t: ExportTable, headers: string[], extra?: Partial<ExportTable>): ExportTable {
  const idx = headers.map((h) => t.columns.findIndex((c) => c.header === h)).filter((i) => i >= 0);
  return { ...t, columns: idx.map((i) => t.columns[i]), rows: t.rows.map((r) => idx.map((i) => r[i])), ...extra };
}

export async function buildServiceReportPDF(r: ServiceReport, s: ReportSummary, t: Record<string, ExportTable>): Promise<jsPDF> {
  const doc = await newDoc("portrait");
  const fleet = s.fleet;

  // ---- cover + executive summary ----
  let y = pdfCover(
    doc,
    "Managed service report",
    s.scopeName,
    [s.periodLabel, `${nf.format(s.active)} devices · ${nf.format(s.sites)} site${s.sites === 1 ? "" : "s"}`],
    [
      ["Period", `${s.days} days`],
      ["Generated", s.generatedAt.toLocaleDateString()],
      ...(r.customer ? ([["Customer since", new Date(r.customer.created_at).toLocaleDateString()]] as [string, string][]) : []),
    ],
  );

  y = pdfSection(doc, y, "Executive summary");
  y = paragraph(doc, y, s.narrative);

  const tiles: Tile[] = [
    { label: "Devices managed", value: nf.format(s.active), sub: `${nf.format(s.servers)} servers, ${nf.format(s.workstations)} workstations`, tone: "accent" },
    {
      label: "Monitored uptime",
      value: pct(s.uptimeAvg),
      sub: "average across devices",
      tone: s.uptimeAvg === null ? "default" : s.uptimeAvg >= 99 ? "ok" : s.uptimeAvg >= 95 ? "warn" : "error",
    },
    {
      label: "Patch compliance",
      value: pct(s.patchCompliance),
      sub: `${nf.format(s.patchUpToDate)} of ${nf.format(s.patchScanned)} scanned up to date`,
      tone: s.patchCompliance === null ? "default" : s.patchCompliance >= 90 ? "ok" : s.patchCompliance >= 70 ? "warn" : "error",
    },
    {
      label: "Task success rate",
      value: pct(s.successRate),
      sub: `${nf.format(s.jobs)} tasks run`,
      tone: s.successRate === null ? "default" : s.successRate >= 95 ? "ok" : s.successRate >= 85 ? "warn" : "error",
    },
    { label: "Alerts raised", value: nf.format(s.alerts), sub: `${nf.format(s.alertsOpen)} still open`, tone: s.alertsOpen ? "warn" : "default" },
    { label: "Critical alerts", value: nf.format(s.alertsCritical), sub: "in the period", tone: s.alertsCritical ? "error" : "ok" },
    { label: "Mean time to resolve", value: s.mttrS === null ? "-" : fmtDuration(s.mttrS), sub: "resolved alerts" },
    {
      label: "Security updates",
      value: nf.format(s.securityUpdates),
      sub: `pending on ${nf.format(s.securityDevices)} device${s.securityDevices === 1 ? "" : "s"}`,
      tone: s.securityUpdates ? "error" : "ok",
    },
  ];
  y = pdfTiles(doc, y, tiles, 4);

  // Trend charts.
  const labels = s.dayLabels;
  const h = halves(doc);
  y = ensureSpace(doc, y, 170);
  pdfBarChart(doc, h.left, y, h.w, 160, "Alerts per day", labels, [
    { label: "Critical", color: C.red, values: r.daily.map((d) => d.critical) },
    { label: "Warning", color: C.amber, values: r.daily.map((d) => d.alerts - d.critical) },
  ]);
  pdfBarChart(doc, h.right, y, h.w, 160, "Tasks per day", labels, [
    { label: "Succeeded / other", color: C.accent, values: r.daily.map((d) => d.jobs - d.jobs_failed) },
    { label: "Failed", color: C.red, values: r.daily.map((d) => d.jobs_failed) },
  ]);
  y += 172;
  y = ensureSpace(doc, y, 170);
  pdfLineChart(doc, MARGIN, y, contentW(doc), 160, "Average load per day", labels, [
    { label: "CPU", color: C.accent, values: r.daily.map((d) => d.cpu_avg) },
    { label: "Memory", color: C.brand, values: r.daily.map((d) => d.mem_avg) },
  ]);
  y += 172;

  // ---- estate ----
  y = pdfSection(doc, y, "Estate overview", "What is under management, where it runs and how healthy it is now.");
  y = pdfFacts(doc, y, [
    ["Sites", nf.format(s.sites)],
    ["Devices managed", nf.format(s.active)],
    ["Servers", nf.format(s.servers)],
    ["Workstations", nf.format(s.workstations)],
    ["Enrolled in period", nf.format(s.newDevices)],
    ["Decommissioned", nf.format(s.decommissioned)],
    ["Online now", nf.format(s.online)],
    ["Health warnings / critical", `${nf.format(s.healthWarning)} / ${nf.format(s.healthCritical)}`],
  ]);
  y = ensureSpace(doc, y, 180);
  const osEnd = pdfBarRows(doc, h.left, y, h.w, "Operating systems", s.osMix.map((o) => ({ label: o.label, value: o.value })));
  const patchEnd = pdfBarRows(
    doc,
    h.right,
    y,
    h.w,
    "Patch state",
    s.patchMix.map((p) => ({ label: PATCH_LABELS[p.state], value: p.value, color: PATCH_COLORS[p.state] })),
  );
  y = Math.max(osEnd, patchEnd) + 22;
  if (t.sites.rows.length > 0) y = pdfTable(doc, t.sites, y, "Sites");

  // ---- availability ----
  y = pdfSection(
    doc,
    y,
    "Availability and performance",
    `Uptime is the share of minutes each agent reported in${r.load_since !== r.from ? ` (from ${new Date(r.load_since).toLocaleDateString()})` : ""}; load figures are averages and peaks over the period.`,
  );
  const perf = pick(t.performance, ["Hostname", ...(fleet ? ["Customer"] : []), "Uptime", "CPU avg", "CPU peak", "Memory avg", "Memory peak", "Disk used", "Alerts", "Tasks"]);
  const upCol = perf.columns.findIndex((c) => c.header === "Uptime");
  const diskCol = perf.columns.findIndex((c) => c.header === "Disk used");
  y = pdfTable(doc, perf, y, undefined, {
    maxRows: 250,
    cellColor: (row, col) => {
      const v = perf.rows[row][col];
      if (typeof v !== "number") return undefined;
      if (col === upCol) return v < 95 ? C.red : v < 99 ? C.amber : undefined;
      if (col === diskCol) return v >= 90 ? C.red : v >= 85 ? C.amber : undefined;
      return undefined;
    },
  });

  // ---- patching ----
  y = pdfSection(
    doc,
    y,
    "Patch management",
    "Current OS update state of every managed device, with the OS updates and restarts carried out in the period.",
  );
  y = pdfTiles(
    doc,
    y,
    [
      { label: "Compliance", value: pct(s.patchCompliance), tone: s.patchCompliance !== null && s.patchCompliance >= 90 ? "ok" : "warn" },
      { label: "Update installs", value: nf.format(s.patchInstalls), sub: s.patchInstallsFailed ? `${nf.format(s.patchInstallsFailed)} failed` : "none failed", tone: s.patchInstallsFailed ? "warn" : "ok" },
      { label: "Restarts done", value: nf.format(s.reboots), sub: `${nf.format(s.rebootPending)} pending`, tone: s.rebootPending ? "warn" : "default" },
      { label: "Updates pending", value: nf.format(s.pendingUpdates), sub: `${nf.format(s.securityUpdates)} security`, tone: s.securityUpdates ? "error" : "default" },
    ],
    4,
  );
  const patch = pick(t.patch, ["Hostname", ...(fleet ? ["Customer"] : []), "Operating system", "State", "Pending", "Security", "Restart needed", "Last scan", "Last install"]);
  const stateCol = patch.columns.findIndex((c) => c.header === "State");
  y = pdfTable(doc, patch, y, undefined, {
    maxRows: 250,
    cellColor: (row, col) => {
      if (col !== stateCol) return undefined;
      const label = patch.rows[row][col];
      const state = (Object.keys(PATCH_LABELS) as (keyof typeof PATCH_LABELS)[]).find((k) => PATCH_LABELS[k] === label);
      return state && state !== "not_scanned" && state !== "unsupported" ? PATCH_COLORS[state] : undefined;
    },
  });

  // ---- alerts ----
  y = pdfSection(doc, y, "Monitoring and alerts", "Alerts raised by monitoring packs in the period, and what they were about.");
  y = ensureSpace(doc, y, 180);
  const typesEnd = pdfBarRows(doc, h.left, y, h.w, "Alerts by type", s.alertsByType, (v) => nf.format(v));
  const noisyEnd = pdfBarRows(doc, h.right, y, h.w, "Devices with the most alerts", s.noisyDevices.map((d) => ({ ...d, color: C.brand })), (v) => nf.format(v));
  y = Math.max(typesEnd, noisyEnd) + 22;
  const alerts = pick(t.alerts, ["Raised", "Device", "Type", "Severity", "Message", "Status", "Duration"]);
  const sevCol = alerts.columns.findIndex((c) => c.header === "Severity");
  const statusCol = alerts.columns.findIndex((c) => c.header === "Status");
  y = pdfTable(doc, alerts, y, "Alert log", {
    maxRows: 200,
    note: r.alerts_truncated ? "The period had more alerts than a report holds; the oldest are left out." : undefined,
    cellColor: (row, col) => {
      const v = alerts.rows[row][col];
      if (col === sevCol) return v === "Critical" ? C.red : C.amber;
      if (col === statusCol && v === "Open") return C.red;
      return undefined;
    },
  });

  const packRows = (r.pack_health ?? []).flatMap((p) =>
    p.rules.filter((ru) => ru.devices > 0).map((ru) => [p.pack_name, ru.rule_name, ru.devices, ru.healthy_pct, ru.seconds.warning, ru.seconds.critical, ru.incidents]),
  );
  if (packRows.length > 0) {
    y = pdfTable(
      doc,
      {
        name: "Pack health",
        columns: [
          { header: "Pack" },
          { header: "Rule" },
          { header: "Devices", type: "int" },
          { header: "Healthy", type: "pct" },
          { header: "Warning", type: "duration" },
          { header: "Critical", type: "duration" },
          { header: "Incidents", type: "int" },
        ],
        rows: packRows,
      },
      y,
      "Health per monitoring pack",
    );
  }

  // ---- automation ----
  y = pdfSection(
    doc,
    y,
    "Maintenance and automation",
    `${nf.format(s.jobs)} tasks ran on the endpoints: ${nf.format(s.automationRuns)} script runs, ${nf.format(s.scheduledJobs)} of all tasks on a schedule.`,
  );
  const autos = t.automations;
  const failCol = autos.columns.findIndex((c) => c.header === "Failed");
  y = pdfTable(doc, autos, y, "Scripts and checks", {
    maxRows: 40,
    cellColor: (row, col) => (col === failCol && (autos.rows[row][col] as number) > 0 ? C.red : undefined),
  });
  const failures: ExportTable = {
    ...pick(t.jobs, ["Created", "Device", "Task", "Kind", "Status"]),
    rows: [],
  };
  const jobsIdx = ["Created", "Device", "Task", "Kind", "Status"].map((hd) => t.jobs.columns.findIndex((c) => c.header === hd));
  r.jobs.forEach((j, i) => {
    if (isFailed(j.status)) failures.rows.push(jobsIdx.map((k) => t.jobs.rows[i][k]));
  });
  if (failures.rows.length > 0) y = pdfTable(doc, failures, y, "Failed tasks", { maxRows: 40 });
  if (t.deployments.rows.length > 0) {
    y = pdfTable(doc, t.deployments, y, "Software deployments and agent upgrades", { maxRows: 100 });
  }

  // ---- inventory ----
  y = pdfSection(doc, y, "Asset inventory", "Hardware and identity of every device in the report.");
  const inv = pick(t.devices, ["Hostname", ...(fleet ? ["Customer"] : []), "Site", "Type", "Operating system", "Model", "Serial", "Memory", "Storage", "Status"]);
  y = pdfTable(doc, inv, y, undefined, { maxRows: 300 });

  if (t.software.rows.length > 0) {
    y = pdfSection(doc, y, "Installed applications", "The most widespread applications (system components left out).");
    y = pdfTable(doc, pick(t.software, ["Application", "Vendor", "Devices"]), y, undefined, { maxRows: 40 });
  }

  // ---- change log ----
  if (t.activity) {
    y = pdfSection(doc, y, "Change log", "Changes made to this customer, its sites and devices in the period (from the audit log).");
    y = pdfTable(doc, pick(t.activity, ["Time", "By", "Action", "Target"]), y, undefined, {
      maxRows: 150,
      note: r.activity_truncated ? "Older entries are left out." : undefined,
    });
  }
  void y;

  pdfFooters(doc, `${s.scopeName} - service report ${s.periodLabel}`, s.generatedAt);
  return doc;
}
