// Pack reports (docs/PACKS.md "Reports"): value formatting, the export
// tables of each section type, and the PDF / Excel / CSV exports. The
// PDF builder is packReportPdf.ts, loaded on demand like the service
// report's.

import type * as api from "../api/client";
import {
  downloadCSVZip,
  downloadXLSX,
  fmtBytesShort,
  fmtDay,
  fmtDuration,
  safeFileName,
  summarySheet,
  toDate,
  type Cell,
  type ColumnType,
  type ExportTable,
} from "./export";

export const STATE_TEXT: Record<string, string> = {
  healthy: "Healthy",
  warning: "Warning",
  critical: "Critical",
  unknown: "Unknown",
  none: "Not monitored",
};

/** Formats a monitor value with its unit (%, bytes, durations, others spaced). */
export function valueFormatter(unit?: string, format?: string, decimals?: number): (v: number) => string {
  if (format === "duration") return (v) => fmtDuration(v) || "0s";
  if (unit === "B") return (v) => (v ? fmtBytesShort(v) : "0 B");
  const num = (v: number) =>
    decimals !== undefined ? v.toFixed(decimals) : Number.isInteger(v) ? String(v) : v.toFixed(Math.abs(v) < 10 ? 1 : 0);
  if (unit === "%") return (v) => `${num(v)}%`;
  return (v) => (unit ? `${num(v)} ${unit}` : num(v));
}

/** "usage_pct" -> "usage", "restart_count" -> "restart count": value names for people. */
export const valueLabel = (name?: string) => (name ?? "").replace(/_pct$/, "").replace(/_s$/, "").replace(/_/g, " ");

/** A bucket size in words: "1 hour", "3 hours", "1 day". */
export function bucketLabel(s: number): string {
  if (s % 86400 === 0) return s === 86400 ? "day" : `${s / 86400} days`;
  if (s % 3600 === 0) return s === 3600 ? "hour" : `${s / 3600} hours`;
  return fmtDuration(s);
}

export const pctText = (v: number | null | undefined, digits = 2) =>
  v === null || v === undefined ? "—" : `${v >= 99.995 && v < 100 ? (99.99).toFixed(digits) : v.toFixed(digits)}%`;

export function periodLabel(r: api.PackReportResult): string {
  const from = new Date(r.from);
  // `to` is exclusive: show the last day included.
  const until = new Date(new Date(r.to).getTime() - 1);
  const f = (d: Date) => d.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
  return `${f(from)} – ${f(until)}`;
}

export function scopeLabel(r: api.PackReportResult): string {
  switch (r.scope.type) {
    case "tenant":
      return "All devices";
    case "customer":
      return `Customer ${r.scope.name}`;
    case "site":
      return `Site ${r.scope.name}`;
    default:
      return `Device ${r.scope.name}`;
  }
}

const secCols = (prefix = ""): { header: string; type: ColumnType }[] => [
  { header: `${prefix}Healthy`, type: "duration" },
  { header: `${prefix}Warning`, type: "duration" },
  { header: `${prefix}Critical`, type: "duration" },
  { header: `${prefix}Unknown`, type: "duration" },
];
const secCells = (s?: api.StateSeconds): Cell[] => (s ? [s.healthy, s.warning, s.critical, s.unknown] : [null, null, null, null]);

/** The export tables of one section (a timeseries gives its data points). */
export function sectionTables(sec: api.ReportSectionResult, i: number): ExportTable[] {
  const name = `${i + 1} ${sec.title}`.slice(0, 31);
  const fmtV = (v: number | undefined | null) => (v === undefined || v === null ? null : v);
  switch (sec.type) {
    case "state_summary":
      return [
        {
          name,
          title: sec.title,
          columns: [{ header: "Rule" }, { header: "Devices", type: "int" }, { header: "Healthy %", type: "pct" }, ...secCols(), { header: "Incidents", type: "int" }],
          rows: (sec.states ?? []).map((r) => [r.rule_name, r.devices, r.healthy_pct, ...secCells(r.seconds), r.incidents]),
        },
      ];
    case "availability": {
      const a = sec.availability!;
      return [
        {
          name,
          title: `${sec.title}: per device`,
          columns: [{ header: "Device" }, { header: "Availability", type: "pct" }, { header: "Down (warning + critical)", type: "duration" }, { header: "Incidents", type: "int" }, ...secCols()],
          rows: a.devices.map((d) => [d.hostname, d.pct, d.down_s, d.incidents, ...secCells(d.seconds)]),
        },
        {
          name: `${name.slice(0, 24)} daily`,
          title: `${sec.title}: per day`,
          columns: [{ header: "Day", type: "text" }, { header: "Availability", type: "pct" }, ...secCols()],
          rows: a.daily.map((d) => [d.day, d.pct, ...secCells(d.seconds)]),
        },
      ];
    }
    case "top_instances": {
      const label = sec.instance_label || "Instance";
      if (sec.by === "value") {
        const unit = sec.format === "duration" ? "" : sec.unit ? ` (${sec.unit})` : "";
        return [
          {
            name,
            title: sec.title,
            columns: [{ header: "Device" }, { header: label }, { header: `${sec.stat ?? "max"}${unit}`, type: "number" }, { header: `Min${unit}`, type: "number" }, { header: `Avg${unit}`, type: "number" }, { header: `Max${unit}`, type: "number" }, { header: `Last${unit}`, type: "number" }],
            rows: (sec.instances ?? []).map((r) => [r.hostname, r.instance, fmtV(r.value), fmtV(r.min), fmtV(r.avg), fmtV(r.max), fmtV(r.last)]),
          },
        ];
      }
      return [
        {
          name,
          title: sec.title,
          columns: [{ header: "Device" }, { header: label }, { header: "Time bad", type: "duration" }, { header: "Incidents", type: "int" }, { header: "State now" }, ...secCols()],
          rows: (sec.instances ?? []).map((r) => [r.hostname, r.instance, r.bad_s, r.incidents, STATE_TEXT[r.state ?? ""] ?? "", ...secCells(r.seconds)]),
        },
      ];
    }
    case "timeseries": {
      const s = sec.series!;
      const unit = sec.format === "duration" ? " (s)" : sec.unit ? ` (${sec.unit})` : "";
      const rows: Cell[][] = [];
      for (const se of s.series) for (const p of se.points) rows.push([toDate(p.t), se.hostname, se.instance, p.min, p.avg, p.max]);
      return [
        {
          name,
          title: sec.title,
          columns: [{ header: "Bucket start", type: "date" }, { header: "Device" }, { header: sec.instance_label || "Instance" }, { header: `Min${unit}`, type: "number" }, { header: `Avg${unit}`, type: "number" }, { header: `Max${unit}`, type: "number" }],
          rows,
        },
      ];
    }
    case "alerts": {
      const a = sec.alerts!;
      return [
        {
          name,
          title: sec.title,
          columns: [
            { header: "Fired", type: "date" },
            { header: "Device" },
            { header: "Rule" },
            { header: "Instance" },
            { header: "Severity" },
            { header: "Status" },
            { header: "Message" },
            { header: "Time to acknowledge", type: "duration" },
            { header: "Time to resolve", type: "duration" },
          ],
          rows: a.rows.map((r) => [toDate(r.fired_at), r.hostname, r.rule_name, r.instance, r.severity, r.status, r.message, r.ack_s, r.resolve_s]),
        },
      ];
    }
    case "current_state":
      return [
        {
          name,
          title: sec.title,
          columns: [{ header: "Device" }, { header: "Rule" }, { header: sec.instance_label || "Instance" }, { header: "State" }, { header: "Message" }, { header: "Since", type: "date" }],
          rows: (sec.current ?? []).map((r) => [r.hostname, r.rule_name, r.instance, STATE_TEXT[r.state] ?? r.state, r.message, toDate(r.since)]),
        },
      ];
  }
  return [];
}

export function reportTables(r: api.PackReportResult): ExportTable[] {
  return r.sections.flatMap((s, i) => sectionTables(s, i));
}

export function baseName(r: api.PackReportResult) {
  const until = new Date(new Date(r.to).getTime() - 1);
  return safeFileName(`${r.pack_name} ${r.report.name} ${r.scope.name} ${fmtDay(new Date(r.from))} to ${fmtDay(until)}`);
}

export function exportPackReportCSV(r: api.PackReportResult) {
  downloadCSVZip(reportTables(r), baseName(r));
}

export function exportPackReportXLSX(r: api.PackReportResult) {
  const summary = summarySheet("Summary", `${r.pack_name}: ${r.report.name}`, `${scopeLabel(r)} · ${periodLabel(r)}`, [
    ["Pack", `${r.pack_name} ${r.pack_version}`],
    ["Report", r.report.name],
    ["Scope", scopeLabel(r)],
    ["Devices", r.devices, "int"],
    ["From", toDate(r.from), "date"],
    ["To (exclusive)", toDate(r.to), "date"],
    ["History kept (days)", r.history_days, "int"],
  ]);
  downloadXLSX([summary, ...reportTables(r)], baseName(r), { title: r.report.name, generatedAt: new Date(r.generated_at) });
}

export async function exportPackReportPDF(r: api.PackReportResult) {
  const { buildPackReportPDF } = await import("./packReportPdf");
  const doc = await buildPackReportPDF(r);
  doc.save(`${baseName(r)}.pdf`);
}
