// PDF building blocks on jsPDF + jspdf-autotable: a header band, KPI
// tiles, bar/line charts, section headings and styled tables. Loaded
// lazily (export.ts / serviceReport.ts import it on demand).

import { jsPDF } from "jspdf";
import { autoTable, type RowInput } from "jspdf-autotable";
import { cellText, niceAxisMax, pctAxisMax, type ColumnType, type ExportTable } from "./export";

export type RGB = [number, number, number];

export const C = {
  ink: [23, 24, 27] as RGB,
  text2: [67, 71, 79] as RGB,
  muted: [104, 108, 117] as RGB,
  border: [225, 227, 232] as RGB,
  soft: [245, 246, 248] as RGB,
  accent: [10, 98, 208] as RGB,
  accentSoft: [231, 240, 251] as RGB,
  brand: [234, 88, 12] as RGB,
  green: [31, 136, 61] as RGB,
  red: [198, 40, 40] as RGB,
  amber: [154, 103, 0] as RGB,
  teal: [46, 196, 182] as RGB,
  purple: [155, 93, 229] as RGB,
  slate: [141, 153, 174] as RGB,
  white: [255, 255, 255] as RGB,
};

export const MARGIN = 40;

// The standard PDF fonts cover WinAnsi only: map common typography and
// drop what they cannot draw, so text never turns into mojibake.
export function pdfText(s: string): string {
  return s
    .replace(/[‘’]/g, "'")
    .replace(/[“”]/g, '"')
    .replace(/…/g, "...")
    .replace(/[–—]/g, "-")
    .replace(/ /g, " ")
    .replace(/[^\u0009\u000a\u000d -~¡-ÿ]/g, "?");
}

export async function newDoc(orientation: "portrait" | "landscape" = "portrait"): Promise<jsPDF> {
  const doc = new jsPDF({ orientation, unit: "pt", format: "a4", compress: true });
  doc.setFont("helvetica", "normal");
  doc.setLineHeightFactor(1.25);
  return doc;
}

export const pageW = (doc: jsPDF) => doc.internal.pageSize.getWidth();
export const pageH = (doc: jsPDF) => doc.internal.pageSize.getHeight();
export const contentW = (doc: jsPDF) => pageW(doc) - MARGIN * 2;

/** Starts a new page when fewer than `need` points are left; returns y. */
export function ensureSpace(doc: jsPDF, y: number, need: number): number {
  if (y + need > pageH(doc) - 50) {
    doc.addPage();
    return MARGIN + 6;
  }
  return y;
}

function setFill(doc: jsPDF, c: RGB) {
  doc.setFillColor(c[0], c[1], c[2]);
}
function setDraw(doc: jsPDF, c: RGB) {
  doc.setDrawColor(c[0], c[1], c[2]);
}
function setText(doc: jsPDF, c: RGB) {
  doc.setTextColor(c[0], c[1], c[2]);
}

/** Compact header for table exports: title, subtitle and a rule. */
export function pdfHeader(doc: jsPDF, title: string, subtitle: string): number {
  setFill(doc, C.accent);
  doc.rect(0, 0, pageW(doc), 6, "F");
  setText(doc, C.ink);
  doc.setFont("helvetica", "bold");
  doc.setFontSize(17);
  doc.text(pdfText(title), MARGIN, MARGIN + 10);
  doc.setFont("helvetica", "normal");
  doc.setFontSize(9.5);
  setText(doc, C.muted);
  if (subtitle) doc.text(pdfText(subtitle), MARGIN, MARGIN + 26);
  setDraw(doc, C.border);
  doc.setLineWidth(0.8);
  doc.line(MARGIN, MARGIN + 36, pageW(doc) - MARGIN, MARGIN + 36);
  return MARGIN + 52;
}

/** Report cover band: eyebrow, big title, subtitle lines and a meta block. */
export function pdfCover(doc: jsPDF, eyebrow: string, title: string, lines: string[], meta: [string, string][]): number {
  const w = pageW(doc);
  const h = 150;
  setFill(doc, C.accent);
  doc.rect(0, 0, w, h, "F");
  // Brand accent stripe.
  setFill(doc, C.brand);
  doc.rect(0, h, w, 4, "F");

  setText(doc, [200, 220, 247]);
  doc.setFont("helvetica", "bold");
  doc.setFontSize(9);
  doc.text(pdfText(eyebrow.toUpperCase()), MARGIN, 44, { charSpace: 1.2 });

  setText(doc, C.white);
  doc.setFontSize(24);
  const titleLines = doc.splitTextToSize(pdfText(title), w - MARGIN * 2 - 170) as string[];
  doc.text(titleLines.slice(0, 2), MARGIN, 74);

  doc.setFont("helvetica", "normal");
  doc.setFontSize(10.5);
  setText(doc, [222, 234, 250]);
  let ly = 74 + titleLines.slice(0, 2).length * 28 - 6;
  for (const l of lines) {
    doc.text(pdfText(l), MARGIN, ly);
    ly += 14;
  }

  // Meta block on the right.
  let my = 44;
  doc.setFontSize(8);
  for (const [k, v] of meta) {
    setText(doc, [200, 220, 247]);
    doc.setFont("helvetica", "bold");
    doc.text(pdfText(k.toUpperCase()), w - MARGIN, my, { align: "right", charSpace: 0.8 });
    setText(doc, C.white);
    doc.setFont("helvetica", "normal");
    doc.setFontSize(10);
    doc.text(pdfText(v), w - MARGIN, my + 13, { align: "right" });
    doc.setFontSize(8);
    my += 32;
  }
  return h + 28;
}

/** Section heading with an accent tick and an optional description. */
export function pdfSection(doc: jsPDF, y: number, title: string, desc?: string): number {
  y = ensureSpace(doc, y, desc ? 90 : 70);
  setFill(doc, C.accent);
  doc.roundedRect(MARGIN, y - 10, 3, 14, 1.5, 1.5, "F");
  setText(doc, C.ink);
  doc.setFont("helvetica", "bold");
  doc.setFontSize(13);
  doc.text(pdfText(title), MARGIN + 10, y + 1);
  y += 10;
  if (desc) {
    doc.setFont("helvetica", "normal");
    doc.setFontSize(9);
    setText(doc, C.muted);
    const lines = doc.splitTextToSize(pdfText(desc), contentW(doc)) as string[];
    doc.text(lines, MARGIN, y + 6);
    y += lines.length * 11.5 + 4;
  }
  return y + 8;
}

export interface Tile {
  label: string;
  value: string;
  sub?: string;
  tone?: "default" | "ok" | "warn" | "error" | "accent";
}

const toneColor = (t: Tile["tone"]): RGB =>
  t === "ok" ? C.green : t === "warn" ? C.amber : t === "error" ? C.red : t === "accent" ? C.accent : C.ink;

/** A row (or rows) of KPI tiles. */
export function pdfTiles(doc: jsPDF, y: number, tiles: Tile[], perRow = 4): number {
  const gap = 10;
  const w = (contentW(doc) - gap * (perRow - 1)) / perRow;
  const h = 62;
  for (let i = 0; i < tiles.length; i += perRow) {
    y = ensureSpace(doc, y, h + 10);
    tiles.slice(i, i + perRow).forEach((t, j) => {
      const x = MARGIN + j * (w + gap);
      setFill(doc, C.soft);
      setDraw(doc, C.border);
      doc.setLineWidth(0.6);
      doc.roundedRect(x, y, w, h, 6, 6, "FD");
      setFill(doc, toneColor(t.tone));
      doc.roundedRect(x, y + 10, 2.5, h - 20, 1.2, 1.2, "F");
      doc.setFont("helvetica", "bold");
      doc.setFontSize(7.5);
      setText(doc, C.muted);
      doc.text(pdfText(t.label.toUpperCase()), x + 11, y + 15, { charSpace: 0.5, maxWidth: w - 16 });
      doc.setFontSize(18);
      setText(doc, toneColor(t.tone));
      doc.text(pdfText(t.value), x + 11, y + 38);
      if (t.sub) {
        doc.setFont("helvetica", "normal");
        doc.setFontSize(7.5);
        setText(doc, C.muted);
        const sub = doc.splitTextToSize(pdfText(t.sub), w - 18) as string[];
        doc.text(sub[0] ?? "", x + 11, y + 52);
      }
    });
    y += h + gap;
  }
  return y + 4;
}

export interface BarSeries {
  label: string;
  color: RGB;
  values: number[];
}

function chartFrame(doc: jsPDF, x: number, y: number, w: number, h: number, title: string, max: number, fmt: (v: number) => string) {
  setFill(doc, C.white);
  setDraw(doc, C.border);
  doc.setLineWidth(0.6);
  doc.roundedRect(x, y, w, h, 6, 6, "FD");
  doc.setFont("helvetica", "bold");
  doc.setFontSize(9);
  setText(doc, C.ink);
  doc.text(pdfText(title), x + 12, y + 17);
  // Plot area.
  const px = x + 36;
  const py = y + 30;
  const pw = w - 48;
  const ph = h - 58;
  doc.setFont("helvetica", "normal");
  doc.setFontSize(6.5);
  setDraw(doc, [236, 238, 241]);
  doc.setLineWidth(0.5);
  for (let i = 0; i <= 4; i++) {
    const gy = py + ph - (ph * i) / 4;
    doc.line(px, gy, px + pw, gy);
    setText(doc, C.muted);
    doc.text(fmt((max * i) / 4), px - 5, gy + 2, { align: "right" });
  }
  return { px, py, pw, ph };
}

function xLabels(doc: jsPDF, labels: string[], px: number, py: number, pw: number, ph: number, n: number) {
  doc.setFontSize(6.5);
  setText(doc, C.muted);
  const step = Math.max(1, Math.ceil(n / 8));
  for (let i = 0; i < n; i += step) {
    const cx = px + (pw * (i + 0.5)) / n;
    doc.text(pdfText(labels[i] ?? ""), cx, py + ph + 10, { align: "center" });
  }
}

function legend(doc: jsPDF, x: number, y: number, items: { label: string; color: RGB }[]) {
  doc.setFontSize(7);
  let lx = x;
  for (const it of items) {
    setFill(doc, it.color);
    doc.roundedRect(lx, y - 5.5, 7, 7, 1.5, 1.5, "F");
    setText(doc, C.text2);
    doc.text(pdfText(it.label), lx + 10, y);
    lx += doc.getTextWidth(pdfText(it.label)) + 22;
  }
}

/** Stacked bar chart (one bar per label). */
export function pdfBarChart(doc: jsPDF, x: number, y: number, w: number, h: number, title: string, labels: string[], series: BarSeries[]) {
  const n = labels.length;
  const totals = labels.map((_, i) => series.reduce((s, se) => s + (se.values[i] || 0), 0));
  const max = niceAxisMax(Math.max(1, ...totals), true);
  const { px, py, pw, ph } = chartFrame(doc, x, y, w, h, title, max, (v) => String(Math.round(v)));
  const slot = pw / Math.max(n, 1);
  const bw = Math.max(1, Math.min(14, slot * 0.68));
  for (let i = 0; i < n; i++) {
    let base = py + ph;
    for (const se of series) {
      const v = se.values[i] || 0;
      if (v <= 0) continue;
      const bh = (ph * v) / max;
      setFill(doc, se.color);
      doc.rect(px + slot * i + (slot - bw) / 2, base - bh, bw, bh, "F");
      base -= bh;
    }
  }
  xLabels(doc, labels, px, py, pw, ph, n);
  legend(doc, x + 12, y + h - 8, series);
}

export interface LineSeries {
  label: string;
  color: RGB;
  values: (number | null)[];
}

/** Line chart for percentages (0–100). */
export function pdfLineChart(doc: jsPDF, x: number, y: number, w: number, h: number, title: string, labels: string[], series: LineSeries[]) {
  const n = labels.length;
  const peak = Math.max(0, ...series.flatMap((s) => s.values.filter((v): v is number => v !== null)));
  const max = pctAxisMax(peak);
  const { px, py, pw, ph } = chartFrame(doc, x, y, w, h, title, max, (v) => `${Math.round(v)}%`);
  for (const se of series) {
    setDraw(doc, se.color);
    doc.setLineWidth(1.4);
    let prev: [number, number] | null = null;
    se.values.forEach((v, i) => {
      if (v === null) {
        prev = null;
        return;
      }
      const cx = px + (pw * (i + 0.5)) / n;
      const cy = py + ph - (ph * Math.min(v, max)) / max;
      if (prev) doc.line(prev[0], prev[1], cx, cy);
      else if (n === 1 || se.values[i + 1] == null) {
        setFill(doc, se.color);
        doc.circle(cx, cy, 1.6, "F");
      }
      prev = [cx, cy];
    });
  }
  xLabels(doc, labels, px, py, pw, ph, n);
  legend(doc, x + 12, y + h - 8, series);
}

export interface TimeSeries {
  label: string;
  color: RGB;
  /** ms timestamps (bucket start) and the bucket's min / avg / max. */
  points: { t: number; min: number; avg: number; max: number }[];
  band?: boolean;
}

/**
 * Time chart for any unit: average lines, optional min-max band, dashed
 * warning / critical lines. Gaps of more than 1.5 buckets break a line.
 */
export function pdfTimeChart(
  doc: jsPDF,
  x: number,
  y: number,
  w: number,
  h: number,
  title: string,
  o: { from: number; to: number; bucketS: number; series: TimeSeries[]; fmt: (v: number) => string; yMax?: number; warning?: number | null; critical?: number | null },
) {
  const peak = Math.max(0, ...o.series.flatMap((s) => s.points.map((p) => (s.band ? p.max : p.avg))), o.warning ?? 0, o.critical ?? 0);
  const max = o.yMax ?? niceAxisMax(Math.max(peak * 1.08, 1e-6), false);
  const { px, py, pw, ph } = chartFrame(doc, x, y, w, h, title, max, o.fmt);
  const span = Math.max(1, o.to - o.from);
  const half = (o.bucketS * 1000) / 2;
  const cx = (t: number) => px + ((Math.min(Math.max(t + half, o.from), o.to) - o.from) / span) * pw;
  const cy = (v: number) => py + ph - (ph * Math.min(Math.max(v, 0), max)) / max;
  const gap = o.bucketS * 1500;
  for (const se of o.series) {
    if (se.band && se.points.length > 1) {
      // Light band: vertical strokes per bucket keep it simple and gap-safe.
      const light: RGB = [Math.round(255 - (255 - se.color[0]) * 0.22), Math.round(255 - (255 - se.color[1]) * 0.22), Math.round(255 - (255 - se.color[2]) * 0.22)];
      setDraw(doc, light);
      doc.setLineWidth(Math.max(0.8, (pw / Math.max(1, span / (o.bucketS * 1000))) * 0.9));
      for (const p of se.points) doc.line(cx(p.t), cy(p.max), cx(p.t), cy(p.min));
    }
    setDraw(doc, se.color);
    doc.setLineWidth(1.3);
    se.points.forEach((p, i) => {
      const prev = se.points[i - 1];
      if (prev && p.t - prev.t <= gap) doc.line(cx(prev.t), cy(prev.avg), cx(p.t), cy(p.avg));
      else if (!se.points[i + 1] || se.points[i + 1].t - p.t > gap) {
        setFill(doc, se.color);
        doc.circle(cx(p.t), cy(p.avg), 1.4, "F");
      }
    });
  }
  for (const [v, c, label] of [
    [o.warning, C.amber, "warning"],
    [o.critical, C.red, "critical"],
  ] as [number | null | undefined, RGB, string][]) {
    if (v == null || v > max) continue;
    setDraw(doc, c);
    doc.setLineWidth(0.8);
    doc.setLineDashPattern([4, 3], 0);
    doc.line(px, cy(v), px + pw, cy(v));
    doc.setLineDashPattern([], 0);
    doc.setFontSize(6.5);
    setText(doc, c);
    doc.text(pdfText(`${label} ${o.fmt(v)}`), px + pw, cy(v) - 2.5, { align: "right" });
  }
  // Date labels.
  doc.setFontSize(6.5);
  setText(doc, C.muted);
  for (let i = 0; i <= 5; i++) {
    const t = o.from + (span * i) / 5;
    const d = new Date(t);
    const label = span <= 2 * 86_400_000 ? d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" }) : d.toLocaleDateString(undefined, { day: "numeric", month: "short" });
    doc.text(pdfText(label), px + (pw * i) / 5, py + ph + 10, { align: i === 0 ? "left" : i === 5 ? "right" : "center" });
  }
  legend(doc, x + 12, y + h - 8, o.series.slice(0, 8));
}

/** A horizontal stacked bar of time per state, with its share labels. */
export function pdfStateBar(doc: jsPDF, x: number, y: number, w: number, h: number, parts: { value: number; color: RGB }[]) {
  const total = parts.reduce((a, p) => a + p.value, 0);
  setFill(doc, C.soft);
  doc.rect(x, y, w, h, "F");
  if (total <= 0) return;
  let at = x;
  for (const p of parts) {
    if (p.value <= 0) continue;
    const pw = (w * p.value) / total;
    setFill(doc, p.color);
    doc.rect(at, y, pw, h, "F");
    at += pw;
  }
}

/** Horizontal bars: label, bar, value — for top-N lists. */
export function pdfBarRows(doc: jsPDF, x: number, y: number, w: number, title: string, rows: { label: string; value: number; color?: RGB }[], fmt = (v: number) => String(v)): number {
  const rowH = 15;
  const h = 30 + Math.max(rows.length, 1) * rowH + 8;
  setFill(doc, C.white);
  setDraw(doc, C.border);
  doc.setLineWidth(0.6);
  doc.roundedRect(x, y, w, h, 6, 6, "FD");
  doc.setFont("helvetica", "bold");
  doc.setFontSize(9);
  setText(doc, C.ink);
  doc.text(pdfText(title), x + 12, y + 17);
  const max = Math.max(1, ...rows.map((r) => r.value));
  const labelW = w * 0.42;
  const barX = x + 12 + labelW;
  const barW = w - labelW - 60;
  doc.setFont("helvetica", "normal");
  doc.setFontSize(7.5);
  if (rows.length === 0) {
    setText(doc, C.muted);
    doc.text("Nothing to show for this period.", x + 12, y + 36);
  }
  rows.forEach((r, i) => {
    const ry = y + 32 + i * rowH;
    setText(doc, C.text2);
    const label = doc.splitTextToSize(pdfText(r.label), labelW - 6) as string[];
    doc.text(label[0] + (label.length > 1 ? "..." : ""), x + 12, ry + 3);
    setFill(doc, C.soft);
    doc.roundedRect(barX, ry - 4, barW, 7, 2, 2, "F");
    setFill(doc, r.color ?? C.accent);
    doc.roundedRect(barX, ry - 4, Math.max(2, (barW * r.value) / max), 7, 2, 2, "F");
    setText(doc, C.ink);
    doc.text(pdfText(fmt(r.value)), x + w - 12, ry + 3, { align: "right" });
  });
  return y + h;
}

/** Key/value rows in two columns (e.g. "Customer since ..."). */
export function pdfFacts(doc: jsPDF, y: number, facts: [string, string][]): number {
  const colW = contentW(doc) / 2;
  doc.setFontSize(9);
  for (let i = 0; i < facts.length; i += 2) {
    y = ensureSpace(doc, y, 16);
    facts.slice(i, i + 2).forEach(([k, v], j) => {
      const x = MARGIN + j * colW;
      doc.setFont("helvetica", "normal");
      setText(doc, C.muted);
      doc.text(pdfText(k), x, y);
      doc.setFont("helvetica", "bold");
      setText(doc, C.ink);
      doc.text(pdfText(v), x + 120, y, { maxWidth: colW - 128 });
    });
    y += 15;
  }
  return y + 6;
}

/** A styled table for an ExportTable; returns the y below it. */
export function pdfTable(
  doc: jsPDF,
  t: ExportTable,
  y: number,
  heading?: string,
  opts?: { maxRows?: number; note?: string; cellColor?: (row: number, col: number) => RGB | undefined },
): number {
  if (heading) {
    // Room for the heading and the first rows, so neither is orphaned.
    y = ensureSpace(doc, y, 80);
    doc.setFont("helvetica", "bold");
    doc.setFontSize(10.5);
    setText(doc, C.ink);
    doc.text(pdfText(heading), MARGIN, y);
    y += 8;
  }
  const rows = opts?.maxRows ? t.rows.slice(0, opts.maxRows) : t.rows;
  const types: ColumnType[] = t.columns.map((c) => c.type ?? "text");
  const body: RowInput[] = rows.map((r) => t.columns.map((_, i) => pdfText(cellText(r[i], types[i]))));
  const columnStyles: Record<string, { halign: "right" }> = {};
  types.forEach((ty, i) => {
    if (ty === "int" || ty === "number" || ty === "pct" || ty === "bytes" || ty === "duration") columnStyles[i] = { halign: "right" };
  });
  // Never start a table with only its header on the page.
  y = ensureSpace(doc, y, 60);
  if (body.length === 0) {
    doc.setFont("helvetica", "normal");
    doc.setFontSize(9);
    setText(doc, C.muted);
    doc.text("Nothing to show for this period.", MARGIN, y + 12);
    return y + 30;
  }
  autoTable(doc, {
    startY: y,
    margin: { left: MARGIN, right: MARGIN, top: MARGIN, bottom: 50 },
    head: [t.columns.map((c) => pdfText(c.header))],
    body,
    theme: "plain",
    styles: {
      font: "helvetica",
      fontSize: 7.8,
      cellPadding: { top: 4, bottom: 4, left: 5, right: 5 },
      textColor: C.ink,
      lineColor: C.border,
      lineWidth: { bottom: 0.5 },
      overflow: "linebreak",
      valign: "middle",
    },
    headStyles: {
      fillColor: C.accent,
      textColor: C.white,
      fontStyle: "bold",
      fontSize: 7.8,
      lineWidth: 0,
    },
    alternateRowStyles: { fillColor: [250, 250, 251] },
    rowPageBreak: "avoid",
    columnStyles,
    didParseCell: (data) => {
      if (data.section !== "body" || !opts?.cellColor) return;
      const c = opts.cellColor(data.row.index, data.column.index);
      if (c) {
        data.cell.styles.textColor = c;
        data.cell.styles.fontStyle = "bold";
      }
    },
  });
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  let end = ((doc as any).lastAutoTable?.finalY as number | undefined) ?? y;
  const more = t.rows.length - rows.length;
  const note = more > 0 ? `${more.toLocaleString()} more row${more === 1 ? "" : "s"} in the Excel and CSV exports.` : opts?.note;
  if (note) {
    doc.setFont("helvetica", "italic");
    doc.setFontSize(7.5);
    setText(doc, C.muted);
    end = ensureSpace(doc, end, 20);
    doc.text(pdfText(note), MARGIN, end + 11);
    end += 12;
  }
  return end + 22;
}

/** Page footers ("Title · page x of n") on every page. */
export function pdfFooters(doc: jsPDF, title: string, generated = new Date()) {
  const n = doc.getNumberOfPages();
  for (let i = 1; i <= n; i++) {
    doc.setPage(i);
    const h = pageH(doc);
    setDraw(doc, C.border);
    doc.setLineWidth(0.5);
    doc.line(MARGIN, h - 32, pageW(doc) - MARGIN, h - 32);
    doc.setFont("helvetica", "normal");
    doc.setFontSize(7.5);
    setText(doc, C.muted);
    doc.text(pdfText(`${title}  |  generated ${generated.toLocaleString()}`), MARGIN, h - 20);
    doc.text(`Page ${i} of ${n}`, pageW(doc) - MARGIN, h - 20, { align: "right" });
  }
}
