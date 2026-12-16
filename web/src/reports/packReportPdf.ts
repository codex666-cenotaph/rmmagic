// PDF of a pack report: a cover, then each section as the preview shows
// it (KPI tiles, charts, tables), on the shared PDF building blocks.

import type { jsPDF } from "jspdf";
import type * as api from "../api/client";
import { fmtDuration, type ExportTable } from "./export";
import {
  C,
  MARGIN,
  contentW,
  ensureSpace,
  newDoc,
  pdfBarRows,
  pdfCover,
  pdfFooters,
  pdfLineChart,
  pdfSection,
  pdfStateBar,
  pdfTable,
  pdfText,
  pdfTiles,
  pdfTimeChart,
  type RGB,
  type Tile,
} from "./pdf";
import { STATE_TEXT, pctText, periodLabel, scopeLabel, sectionTables, valueFormatter, valueLabel } from "./packReport";

const STATE_RGB: Record<string, RGB> = { healthy: C.green, warning: C.amber, critical: C.red, unknown: C.slate };
const SERIES: RGB[] = [C.accent, C.brand, C.teal, C.purple, [241, 91, 181], [6, 214, 160], C.amber, C.slate];
const nf = new Intl.NumberFormat();

const availTone = (p: number | null): Tile["tone"] => (p === null ? "default" : p >= 99.9 ? "ok" : p >= 99 ? "warn" : "error");

function stateLegend(doc: jsPDF, y: number): number {
  let x = MARGIN;
  doc.setFontSize(7.5);
  for (const k of ["healthy", "warning", "critical", "unknown"]) {
    const c = STATE_RGB[k];
    doc.setFillColor(c[0], c[1], c[2]);
    doc.rect(x, y - 6, 7, 7, "F");
    doc.setTextColor(C.text2[0], C.text2[1], C.text2[2]);
    doc.text(STATE_TEXT[k], x + 10, y);
    x += doc.getTextWidth(STATE_TEXT[k]) + 24;
  }
  return y + 10;
}

function stateParts(s: api.StateSeconds) {
  return (["healthy", "warning", "critical", "unknown"] as const).map((k) => ({ value: s[k], color: STATE_RGB[k] }));
}

export async function buildPackReportPDF(r: api.PackReportResult): Promise<jsPDF> {
  const doc = await newDoc("portrait");
  let y = pdfCover(doc, `Monitoring report · ${r.pack_name}`, r.report.name, [scopeLabel(r), periodLabel(r)], [
    ["Devices", nf.format(r.devices)],
    ["Generated", new Date(r.generated_at).toLocaleDateString()],
    ["Pack", `${r.pack_id} ${r.pack_version}`],
  ]);
  if (r.report.description) {
    doc.setFont("helvetica", "normal");
    doc.setFontSize(9.5);
    doc.setTextColor(C.text2[0], C.text2[1], C.text2[2]);
    const lines = doc.splitTextToSize(pdfText(r.report.description), contentW(doc)) as string[];
    doc.text(lines, MARGIN, y);
    y += lines.length * 12 + 10;
  }
  const from = new Date(r.from).getTime();
  const to = Math.min(new Date(r.to).getTime(), new Date(r.generated_at).getTime());

  r.sections.forEach((sec, i) => {
    const [table, extra] = sectionTables(sec, i) as [ExportTable, ExportTable | undefined];
    y = pdfSection(doc, y, sec.title, sec.rule_name && sec.type !== "timeseries" ? `Rule: ${sec.rule_name}` : undefined);
    if (sec.empty && sec.type !== "availability") {
      doc.setFontSize(9);
      doc.setTextColor(C.muted[0], C.muted[1], C.muted[2]);
      doc.text(pdfText(sec.note || "No data for this period."), MARGIN, y + 4);
      y += 24;
      return;
    }
    switch (sec.type) {
      case "state_summary": {
        y = stateLegend(doc, y + 4);
        for (const row of sec.states ?? []) {
          y = ensureSpace(doc, y, 26);
          doc.setFontSize(8.5);
          doc.setTextColor(C.ink[0], C.ink[1], C.ink[2]);
          doc.text(pdfText(row.rule_name), MARGIN, y + 7);
          pdfStateBar(doc, MARGIN + 150, y, contentW(doc) - 210, 9, stateParts(row.seconds));
          doc.text(pctText(row.healthy_pct, 1), MARGIN + contentW(doc), y + 7, { align: "right" });
          y += 18;
        }
        y = pdfTable(doc, table, y + 6);
        break;
      }
      case "availability": {
        const a = sec.availability!;
        y = pdfTiles(doc, y, [
          { label: "Availability", value: pctText(a.pct), sub: "healthy share of monitored time", tone: availTone(a.pct) },
          { label: "Down time", value: fmtDuration(a.seconds.warning + a.seconds.critical) || "0s", sub: "warning or critical", tone: a.seconds.critical ? "error" : "default" },
          { label: "Incidents", value: nf.format(a.incidents), sub: "changes into a bad state" },
          { label: "Devices", value: nf.format(a.devices.length), sub: a.unmonitored_devices ? `${a.unmonitored_devices} without data` : "monitored", tone: "accent" },
        ]);
        y = ensureSpace(doc, y, 170);
        pdfLineChart(
          doc,
          MARGIN,
          y,
          contentW(doc),
          160,
          "Availability per day",
          a.daily.map((d) => new Date(d.day + "T00:00:00Z").toLocaleDateString(undefined, { day: "numeric", month: "short" })),
          [{ label: "Availability %", color: C.green, values: a.daily.map((d) => d.pct) }],
        );
        y += 172;
        y = pdfTable(doc, table, y, "Per device", { maxRows: 200 });
        if (extra && a.daily.length <= 62) y = pdfTable(doc, extra, y, "Per day");
        break;
      }
      case "top_instances": {
        const fmt = sec.by === "value" ? valueFormatter(sec.unit, sec.format, sec.decimals) : (v: number) => fmtDuration(v);
        const rows = (sec.instances ?? []).map((x) => ({
          label: `${x.hostname} · ${x.instance}`,
          value: sec.by === "value" ? (x.value ?? 0) : x.bad_s,
          color: sec.by === "value" ? C.accent : (x.seconds?.critical ?? 0) > 0 ? C.red : C.amber,
        }));
        y = ensureSpace(doc, y, 40 + rows.length * 15);
        y = pdfBarRows(doc, MARGIN, y, contentW(doc), sec.by === "value" ? `By ${sec.stat ?? "max"} ${valueLabel(sec.value)}` : "Time in warning or critical", rows, fmt) + 14;
        y = pdfTable(doc, table, y);
        break;
      }
      case "timeseries": {
        const s = sec.series!;
        const fmt = valueFormatter(sec.unit, sec.format, sec.decimals);
        const single = s.series.length === 1;
        y = ensureSpace(doc, y, 210);
        pdfTimeChart(doc, MARGIN, y, contentW(doc), 200, sec.rule_name ? `${sec.title} (thresholds of ${sec.rule_name})` : sec.title, {
          from,
          to,
          bucketS: s.bucket_s,
          fmt,
          yMax: sec.unit === "%" ? 100 : undefined,
          warning: s.thresholds?.warning,
          critical: s.thresholds?.critical,
          series: s.series.map((se, j) => ({
            label: se.label || se.hostname,
            color: SERIES[j % SERIES.length],
            band: single,
            points: se.points.map((p) => ({ t: new Date(p.t).getTime(), min: p.min, avg: p.avg, max: p.max })),
          })),
        });
        y += 212;
        if (s.total_series > s.series.length) {
          doc.setFontSize(7.5);
          doc.setTextColor(C.muted[0], C.muted[1], C.muted[2]);
          doc.text(pdfText(`The ${s.series.length} series with the highest maximum of ${s.total_series} are shown.`), MARGIN, y);
          y += 14;
        }
        break;
      }
      case "alerts": {
        const a = sec.alerts!;
        y = pdfTiles(doc, y, [
          { label: "Alerts", value: nf.format(a.total), sub: `${nf.format(a.open)} still open`, tone: a.open ? "warn" : "default" },
          { label: "Critical", value: nf.format(a.critical), sub: `${nf.format(a.warning)} warning`, tone: a.critical ? "error" : "ok" },
          { label: "Mean time to acknowledge", value: a.mean_ack_s === null ? "-" : fmtDuration(a.mean_ack_s), sub: `${nf.format(a.acknowledged)} acknowledged` },
          { label: "Mean time to resolve", value: a.mean_resolve_s === null ? "-" : fmtDuration(a.mean_resolve_s), sub: a.median_resolve_s === null ? "" : `median ${fmtDuration(a.median_resolve_s)}` },
        ]);
        y = pdfTable(doc, table, y, undefined, { maxRows: 300 });
        break;
      }
      case "current_state": {
        const cur = sec.current ?? [];
        y = pdfTable(doc, table, y, undefined, {
          maxRows: 300,
          cellColor: (row, col) => (col === 3 ? STATE_RGB[cur[row]?.state] : undefined),
        });
        break;
      }
    }
    if (sec.truncated && sec.type !== "timeseries") {
      doc.setFontSize(7.5);
      doc.setTextColor(C.muted[0], C.muted[1], C.muted[2]);
      y = ensureSpace(doc, y, 14);
      doc.text(pdfText(sec.note || "Only the first rows are shown."), MARGIN, y - 8);
    }
  });
  pdfFooters(doc, `${r.pack_name}: ${r.report.name} · ${r.scope.name}`);
  return doc;
}
