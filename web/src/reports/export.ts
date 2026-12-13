// Table exports: one table model, written out as CSV, Excel (.xlsx) or
// PDF. The XLSX writer is a small SpreadsheetML generator (inline strings,
// a fixed style sheet) zipped with fflate, so exports need no spreadsheet
// library. jsPDF is loaded only when a PDF is made.

import { strToU8, zipSync, type Zippable } from "fflate";

export type Cell = string | number | Date | boolean | null | undefined;

export type ColumnType =
  | "text"
  | "int"
  | "number" // one decimal
  | "pct" // a value already in percent (12.5 → "12.5%")
  | "date" // date and time
  | "day" // date only
  | "bytes"
  | "bool"
  | "duration"; // seconds

export interface Column {
  header: string;
  type?: ColumnType;
  /** Width in characters (Excel) — guessed from the content when unset. */
  width?: number;
}

export interface ExportTable {
  /** Sheet / file name. */
  name: string;
  /** Heading in PDFs and above the table in Excel. */
  title?: string;
  columns: Column[];
  rows: Cell[][];
}

export interface ExportMeta {
  title: string;
  subtitle?: string;
  generatedAt?: Date;
}

// ---- formatting shared by CSV, PDF and the previews ----

const pad = (n: number) => String(n).padStart(2, "0");

export function fmtDay(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export function fmtDateTime(d: Date): string {
  return `${fmtDay(d)} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function fmtDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return "";
  if (seconds < 60) return `${Math.round(seconds)}s`;
  const m = Math.round(seconds / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ${m % 60}m`;
  return `${Math.floor(h / 24)}d ${h % 24}h`;
}

export function fmtBytesShort(n: number): string {
  if (!n) return "";
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
}

/** A cell as display text (CSV, PDF). */
export function cellText(v: Cell, type: ColumnType = "text"): string {
  if (v === null || v === undefined || v === "") return "";
  if (v instanceof Date) return type === "day" ? fmtDay(v) : fmtDateTime(v);
  if (typeof v === "boolean") return v ? "Yes" : "No";
  if (typeof v === "number") {
    if (!Number.isFinite(v)) return "";
    switch (type) {
      case "pct":
        return `${v.toFixed(1)}%`;
      case "number":
        return v.toFixed(1);
      case "int":
        return String(Math.round(v));
      case "bytes":
        return fmtBytesShort(v);
      case "duration":
        return fmtDuration(v);
    }
    return String(v);
  }
  return v;
}

/** Parses an API timestamp; null/"" stay null. */
export function toDate(iso: string | null | undefined): Date | null {
  if (!iso) return null;
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? null : d;
}

export function safeFileName(s: string): string {
  return s.replace(/[\\/:*?"<>|\u0000-\u001f]+/g, "-").replace(/\s+/g, " ").trim().slice(0, 120) || "export";
}

/**
 * Axis maximum for a chart with four gridlines: a round step (integer
 * when the values are counts) times four, at or above peak.
 */
export function niceAxisMax(peak: number, integer: boolean): number {
  const raw = Math.max(peak, 1e-9) / 4;
  const p = Math.pow(10, Math.floor(Math.log10(raw)));
  let step = 10 * p;
  for (const m of [1, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) {
    const st = m * p;
    if (integer && !Number.isInteger(Math.round(st * 1e9) / 1e9)) continue;
    if (st >= raw) {
      step = st;
      break;
    }
  }
  if (integer) step = Math.max(1, Math.round(step));
  return step * 4;
}

/** Axis maximum for percentages: 100 once past half, else a round step. */
export const pctAxisMax = (peak: number) => (peak > 50 ? 100 : niceAxisMax(Math.max(peak * 1.1, 8), false));

// ---- download ----

export function downloadBlob(data: BlobPart, fileName: string, mime: string) {
  const blob = new Blob([data], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = fileName;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

// ---- CSV ----

// Cells a spreadsheet would run as a formula are prefixed with a quote
// (CSV injection): exported data includes hostnames, messages and other
// text that agents and users control.
function csvSafe(s: string): string {
  return /^[=+\-@\t\r]/.test(s) ? `'${s}` : s;
}

function csvField(s: string): string {
  return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
}

/** RFC 4180 CSV with a UTF-8 BOM, so Excel reads accents correctly. */
export function toCSV(t: ExportTable): string {
  const lines = [t.columns.map((c) => csvField(c.header)).join(",")];
  for (const row of t.rows) {
    lines.push(
      t.columns
        .map((c, i) => {
          const v = row[i];
          // Numbers stay raw (no units) so they sort and sum as numbers.
          if (typeof v === "number" && Number.isFinite(v) && c.type === "duration") {
            // h:mm:ss, which spreadsheets read as a duration.
            const t = Math.max(0, Math.round(v));
            return `${Math.floor(t / 3600)}:${pad(Math.floor((t % 3600) / 60))}:${pad(t % 60)}`;
          }
          if (typeof v === "number" && Number.isFinite(v)) {
            return c.type === "number" || c.type === "pct" ? v.toFixed(2).replace(/\.?0+$/, "") : String(v);
          }
          return csvField(csvSafe(cellText(v, c.type)));
        })
        .join(","),
    );
  }
  return "﻿" + lines.join("\r\n") + "\r\n";
}

export function downloadCSV(t: ExportTable, fileName = t.name) {
  downloadBlob(toCSV(t), `${safeFileName(fileName)}.csv`, "text/csv;charset=utf-8");
}

/** Several tables as CSV files in one zip. */
export function downloadCSVZip(tables: ExportTable[], fileName: string) {
  const files: Zippable = {};
  for (const t of tables) files[`${safeFileName(t.name)}.csv`] = strToU8(toCSV(t));
  downloadBlob(zipSync(files, { level: 6 }) as Uint8Array<ArrayBuffer>, `${safeFileName(fileName)}.zip`, "application/zip");
}

// ---- XLSX ----

const XML_HEAD = '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n';

function xmlEscape(s: string): string {
  return s
    // Characters XML 1.0 does not allow.
    .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f￾￿]/g, "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");
}

function colName(i: number): string {
  let s = "";
  let n = i + 1;
  while (n > 0) {
    const m = (n - 1) % 26;
    s = String.fromCharCode(65 + m) + s;
    n = Math.floor((n - 1) / 26);
  }
  return s;
}

// Style indexes into STYLES' cellXfs.
const ST = {
  text: 0,
  header: 1,
  date: 2,
  pct: 3,
  int: 4,
  title: 5,
  number: 6,
  subtitle: 7,
  wrap: 8,
  day: 9,
  label: 10,
  duration: 11,
} as const;

const STYLES =
  XML_HEAD +
  `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<numFmts count="5">
<numFmt numFmtId="164" formatCode="yyyy-mm-dd hh:mm"/>
<numFmt numFmtId="165" formatCode="0.0&quot;%&quot;"/>
<numFmt numFmtId="166" formatCode="0.0"/>
<numFmt numFmtId="167" formatCode="yyyy-mm-dd"/>
<numFmt numFmtId="168" formatCode="[h]:mm:ss"/>
</numFmts>
<fonts count="5">
<font><sz val="10"/><name val="Calibri"/><family val="2"/></font>
<font><b/><sz val="10"/><color rgb="FFFFFFFF"/><name val="Calibri"/><family val="2"/></font>
<font><b/><sz val="15"/><color rgb="FF17181B"/><name val="Calibri"/><family val="2"/></font>
<font><sz val="10"/><color rgb="FF686C75"/><name val="Calibri"/><family val="2"/></font>
<font><b/><sz val="10"/><name val="Calibri"/><family val="2"/></font>
</fonts>
<fills count="3">
<fill><patternFill patternType="none"/></fill>
<fill><patternFill patternType="gray125"/></fill>
<fill><patternFill patternType="solid"><fgColor rgb="FF0A62D0"/><bgColor indexed="64"/></patternFill></fill>
</fills>
<borders count="2">
<border><left/><right/><top/><bottom/><diagonal/></border>
<border><left/><right/><top/><bottom style="thin"><color rgb="FFE1E3E8"/></bottom><diagonal/></border>
</borders>
<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
<cellXfs count="12">
<xf numFmtId="0" fontId="0" fillId="0" borderId="1" xfId="0" applyBorder="1"/>
<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment vertical="center"/></xf>
<xf numFmtId="164" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1"/>
<xf numFmtId="165" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1"/>
<xf numFmtId="1" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1"/>
<xf numFmtId="0" fontId="2" fillId="0" borderId="0" xfId="0" applyFont="1"/>
<xf numFmtId="166" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1"/>
<xf numFmtId="0" fontId="3" fillId="0" borderId="0" xfId="0" applyFont="1"/>
<xf numFmtId="0" fontId="0" fillId="0" borderId="1" xfId="0" applyBorder="1" applyAlignment="1"><alignment wrapText="1" vertical="top"/></xf>
<xf numFmtId="167" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1"/>
<xf numFmtId="0" fontId="4" fillId="0" borderId="1" xfId="0" applyFont="1" applyBorder="1"/>
<xf numFmtId="168" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyBorder="1"/>
</cellXfs>
<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>
</styleSheet>`;

/** A date as an Excel serial in the viewer's local time. */
function excelDate(d: Date): number {
  return (d.getTime() - d.getTimezoneOffset() * 60_000) / 86_400_000 + 25569;
}

function cellXML(ref: string, v: Cell, type: ColumnType | undefined, style?: number): string {
  if (v === null || v === undefined || v === "") return "";
  if (v instanceof Date) {
    const s = style ?? (type === "day" ? ST.day : ST.date);
    return `<c r="${ref}" s="${s}"><v>${excelDate(v)}</v></c>`;
  }
  if (typeof v === "boolean") return `<c r="${ref}" s="${style ?? ST.text}" t="b"><v>${v ? 1 : 0}</v></c>`;
  if (typeof v === "number") {
    if (!Number.isFinite(v)) return "";
    // Durations are seconds; Excel stores them as fractions of a day.
    if (type === "duration" && style === undefined) return `<c r="${ref}" s="${ST.duration}"><v>${v / 86400}</v></c>`;
    let s = style;
    if (s === undefined) {
      s = type === "pct" ? ST.pct : type === "int" || type === "bytes" ? ST.int : type === "number" ? ST.number : ST.text;
    }
    return `<c r="${ref}" s="${s}"><v>${v}</v></c>`;
  }
  const s = style ?? (v.length > 60 ? ST.wrap : ST.text);
  return `<c r="${ref}" s="${s}" t="inlineStr"><is><t xml:space="preserve">${xmlEscape(v.slice(0, 32_000))}</t></is></c>`;
}

function guessWidth(t: ExportTable, i: number): number {
  const c = t.columns[i];
  if (c.width) return c.width;
  switch (c.type) {
    case "date":
      return 17;
    case "day":
      return 12;
    case "pct":
    case "number":
    case "int":
    case "bytes":
    case "duration":
      return Math.max(10, Math.min(16, c.header.length + 2));
    case "bool":
      return Math.max(8, c.header.length + 2);
  }
  let w = c.header.length + 2;
  for (let r = 0; r < Math.min(t.rows.length, 300); r++) {
    const v = t.rows[r][i];
    if (typeof v === "string") w = Math.max(w, Math.min(v.length + 2, 60));
  }
  return Math.min(Math.max(w, 8), 60);
}

function sheetXML(t: ExportTable, meta?: ExportMeta): string {
  const rows: string[] = [];
  let r = 1;
  // Optional title block above the table.
  const title = t.title ?? meta?.title;
  if (title) {
    rows.push(`<row r="${r}" ht="22" customHeight="1">${cellXML(`A${r}`, title, "text", ST.title)}</row>`);
    r++;
    if (meta?.subtitle) {
      rows.push(`<row r="${r}">${cellXML(`A${r}`, meta.subtitle, "text", ST.subtitle)}</row>`);
      r++;
    }
    r++; // blank line
  }
  const headerRow = r;
  rows.push(
    `<row r="${r}" ht="20" customHeight="1">` +
      t.columns.map((c, i) => cellXML(`${colName(i)}${r}`, c.header, "text", ST.header)).join("") +
      `</row>`,
  );
  r++;
  for (const row of t.rows) {
    rows.push(`<row r="${r}">` + t.columns.map((c, i) => cellXML(`${colName(i)}${r}`, row[i], c.type)).join("") + `</row>`);
    r++;
  }
  const lastCol = colName(Math.max(t.columns.length - 1, 0));
  const cols = t.columns.map((_, i) => `<col min="${i + 1}" max="${i + 1}" width="${guessWidth(t, i)}" customWidth="1"/>`).join("");
  const filter = t.rows.length > 0 ? `<autoFilter ref="A${headerRow}:${lastCol}${headerRow + t.rows.length}"/>` : "";
  return (
    XML_HEAD +
    `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
    `<sheetViews><sheetView workbookViewId="0"><pane ySplit="${headerRow}" topLeftCell="A${headerRow + 1}" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>` +
    `<sheetFormatPr defaultRowHeight="15"/>` +
    (cols ? `<cols>${cols}</cols>` : "") +
    `<sheetData>${rows.join("")}</sheetData>` +
    filter +
    `<pageMargins left="0.5" right="0.5" top="0.6" bottom="0.6" header="0.3" footer="0.3"/>` +
    `<pageSetup orientation="landscape" fitToWidth="1" fitToHeight="0"/>` +
    `</worksheet>`
  );
}

/** Key/value summary sheet: a label column and a value column. */
export function summarySheet(name: string, title: string, subtitle: string, pairs: [string, Cell, ColumnType?][]): ExportTable & { kv: true; subtitle: string; pairs: [string, Cell, ColumnType?][] } {
  return {
    name,
    title,
    kv: true,
    subtitle,
    pairs,
    columns: [{ header: "Metric", width: 34 }, { header: "Value", width: 26 }],
    rows: pairs.map(([k, v, t]) => [k, typeof v === "number" ? cellText(v, t) : v]),
  };
}

function kvSheetXML(title: string, subtitle: string, pairs: [string, Cell, ColumnType?][]): string {
  const rows: string[] = [];
  rows.push(`<row r="1" ht="22" customHeight="1">${cellXML("A1", title, "text", ST.title)}</row>`);
  rows.push(`<row r="2">${cellXML("A2", subtitle, "text", ST.subtitle)}</row>`);
  let r = 4;
  for (const [k, v, t] of pairs) {
    if (k.startsWith("# ")) {
      // Section heading.
      rows.push(`<row r="${r}" ht="20" customHeight="1">${cellXML(`A${r}`, k.slice(2), "text", ST.header)}${cellXML(`B${r}`, " ", "text", ST.header)}</row>`);
    } else {
      rows.push(`<row r="${r}">${cellXML(`A${r}`, k, "text", ST.label)}${cellXML(`B${r}`, v, t)}</row>`);
    }
    r++;
  }
  return (
    XML_HEAD +
    `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
    `<sheetViews><sheetView workbookViewId="0" showGridLines="0"/></sheetViews>` +
    `<sheetFormatPr defaultRowHeight="15"/>` +
    `<cols><col min="1" max="1" width="38" customWidth="1"/><col min="2" max="2" width="30" customWidth="1"/></cols>` +
    `<sheetData>${rows.join("")}</sheetData>` +
    `<pageMargins left="0.5" right="0.5" top="0.6" bottom="0.6" header="0.3" footer="0.3"/>` +
    `</worksheet>`
  );
}

function sheetName(s: string, used: Set<string>): string {
  let base = s.replace(/[\\/?*[\]:]/g, " ").trim().slice(0, 31) || "Sheet";
  let name = base;
  for (let i = 2; used.has(name.toLowerCase()); i++) {
    const suffix = ` (${i})`;
    name = base.slice(0, 31 - suffix.length) + suffix;
  }
  used.add(name.toLowerCase());
  return name;
}

type AnyTable = ExportTable & { kv?: true; subtitle?: string; pairs?: [string, Cell, ColumnType?][] };

/** An .xlsx workbook, one sheet per table. */
export function toXLSX(tables: AnyTable[], meta?: ExportMeta): Uint8Array {
  const used = new Set<string>();
  const names = tables.map((t) => sheetName(t.name, used));
  const files: Zippable = {
    "[Content_Types].xml": strToU8(
      XML_HEAD +
        `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
        `<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
        `<Default Extension="xml" ContentType="application/xml"/>` +
        `<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
        `<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
        `<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
        tables
          .map(
            (_, i) =>
              `<Override PartName="/xl/worksheets/sheet${i + 1}.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`,
          )
          .join("") +
        `</Types>`,
    ),
    "_rels/.rels": strToU8(
      XML_HEAD +
        `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
        `<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
        `<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
        `</Relationships>`,
    ),
    "docProps/core.xml": strToU8(
      XML_HEAD +
        `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
        `<dc:title>${xmlEscape(meta?.title ?? "Export")}</dc:title>` +
        `<dc:creator>rmmagic</dc:creator>` +
        `<dcterms:created xsi:type="dcterms:W3CDTF">${(meta?.generatedAt ?? new Date()).toISOString().replace(/\.\d+Z$/, "Z")}</dcterms:created>` +
        `</cp:coreProperties>`,
    ),
    "xl/workbook.xml": strToU8(
      XML_HEAD +
        `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
        `<bookViews><workbookView/></bookViews><sheets>` +
        names.map((n, i) => `<sheet name="${xmlEscape(n)}" sheetId="${i + 1}" r:id="rId${i + 1}"/>`).join("") +
        `</sheets></workbook>`,
    ),
    "xl/_rels/workbook.xml.rels": strToU8(
      XML_HEAD +
        `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
        tables
          .map(
            (_, i) =>
              `<Relationship Id="rId${i + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet${i + 1}.xml"/>`,
          )
          .join("") +
        `<Relationship Id="rId${tables.length + 1}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
        `</Relationships>`,
    ),
    "xl/styles.xml": strToU8(STYLES),
  };
  tables.forEach((t, i) => {
    files[`xl/worksheets/sheet${i + 1}.xml`] = strToU8(
      t.kv && t.pairs ? kvSheetXML(t.title ?? t.name, t.subtitle ?? "", t.pairs) : sheetXML(t, tables.length === 1 ? meta : undefined),
    );
  });
  return zipSync(files, { level: 6 });
}

export function downloadXLSX(tables: AnyTable[], fileName: string, meta?: ExportMeta) {
  downloadBlob(
    toXLSX(tables, meta) as Uint8Array<ArrayBuffer>,
    `${safeFileName(fileName)}.xlsx`,
    "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
  );
}

// ---- PDF (plain tables) ----

export const PDF_MAX_ROWS = 5000;

/** A landscape PDF with one titled table per input table. */
export async function downloadTablePDF(tables: ExportTable[], fileName: string, meta: ExportMeta) {
  const { newDoc, pdfTable, pdfHeader, pdfFooters } = await import("./pdf");
  const doc = await newDoc("landscape");
  let y = pdfHeader(doc, meta.title, meta.subtitle ?? "");
  // Very long tables stay in Excel/CSV: a PDF of tens of thousands of
  // rows is neither readable nor quick to make.
  for (const t of tables) {
    y = pdfTable(doc, t, y, tables.length > 1 ? (t.title ?? t.name) : undefined, { maxRows: PDF_MAX_ROWS });
  }
  pdfFooters(doc, meta.title);
  doc.save(`${safeFileName(fileName)}.pdf`);
}
