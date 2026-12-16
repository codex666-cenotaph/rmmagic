// Report controls shared by the service reports, data exports and pack
// reports: period and customer pickers, export buttons and table previews.

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { ErrorText } from "./ui";
import { DownloadIcon } from "./icons";
import { cellText, type ExportTable } from "../reports/export";
import { PERIOD_PRESETS, type PeriodPreset } from "../reports/period";


export function PeriodPicker({
  preset,
  setPreset,
  custom,
  setCustom,
}: {
  preset: PeriodPreset;
  setPreset: (p: PeriodPreset) => void;
  custom: { from: string; to: string };
  setCustom: (c: { from: string; to: string }) => void;
}) {
  return (
    <>
      <label>
        Period
        <select value={preset} onChange={(e) => setPreset(e.target.value as PeriodPreset)}>
          {PERIOD_PRESETS.map((p) => (
            <option key={p.id} value={p.id}>
              {p.label}
            </option>
          ))}
        </select>
      </label>
      {preset === "custom" && (
        <>
          <label>
            From
            <input type="date" value={custom.from} max={custom.to} onChange={(e) => setCustom({ ...custom, from: e.target.value })} />
          </label>
          <label>
            To
            <input type="date" value={custom.to} min={custom.from} onChange={(e) => setCustom({ ...custom, to: e.target.value })} />
          </label>
        </>
      )}
    </>
  );
}

export function CustomerPicker({
  value,
  onChange,
  allowAll = true,
  allLabel = "All customers",
}: {
  value: string;
  onChange: (v: string) => void;
  allowAll?: boolean;
  allLabel?: string;
}) {
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers });
  const list = customers.data?.customers ?? [];
  return (
    <label>
      Customer
      <select value={value} onChange={(e) => onChange(e.target.value)} disabled={customers.isLoading}>
        {allowAll && <option value="">{allLabel}</option>}
        {!allowAll && !value && <option value="">Choose a customer…</option>}
        {list.map((c) => (
          <option key={c.id} value={c.id}>
            {c.name}
          </option>
        ))}
      </select>
    </label>
  );
}

export type Format = "pdf" | "xlsx" | "csv";

export function ExportButtons({ onExport, disabled, csvLabel = "CSV" }: { onExport: (f: Format) => Promise<void> | void; disabled?: boolean; csvLabel?: string }) {
  const [busy, setBusy] = useState<Format | null>(null);
  const [error, setError] = useState<unknown>(null);
  const run = async (f: Format) => {
    setBusy(f);
    setError(null);
    try {
      // Let the button show its busy state before the (synchronous) build.
      await new Promise((r) => setTimeout(r, 30));
      await onExport(f);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(null);
    }
  };
  const btn = (f: Format, label: string, primary = false) => (
    <button type="button" className={primary ? "primary export-btn" : "export-btn"} disabled={disabled || busy !== null} onClick={() => void run(f)}>
      <DownloadIcon size={15} />
      {busy === f ? "Preparing…" : label}
    </button>
  );
  return (
    <div className="export-buttons">
      {btn("pdf", "PDF", true)}
      {btn("xlsx", "Excel")}
      {btn("csv", csvLabel)}
      <ErrorText error={error} />
    </div>
  );
}

/** First rows of an export table, as the export will show them. */
export function PreviewTable({ table, rows = 10, expandable = true }: { table: ExportTable; rows?: number; expandable?: boolean }) {
  const [all, setAll] = useState(false);
  const limit = all ? 500 : rows;
  const shown = table.rows.slice(0, limit);
  if (table.rows.length === 0) return <p className="muted report-empty">Nothing to show for this period.</p>;
  const numeric = (t?: string) => t === "int" || t === "number" || t === "pct" || t === "bytes" || t === "duration";
  return (
    <div className="report-table-wrap">
      <table className="data report-table">
        <thead>
          <tr>
            {table.columns.map((c) => (
              <th key={c.header} className={numeric(c.type) ? "num" : undefined}>
                {c.header}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {shown.map((r, i) => (
            <tr key={i}>
              {table.columns.map((c, j) => (
                <td key={j} className={numeric(c.type) ? "num" : undefined}>
                  {cellText(r[j], c.type) || <span className="muted">—</span>}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {table.rows.length > rows && expandable && (
        <div className="report-table-more">
          <span className="muted">
            Showing {shown.length.toLocaleString()} of {table.rows.length.toLocaleString()} rows
            {all && table.rows.length > limit ? " (the exports have them all)" : ""}.
          </span>
          <button type="button" className="link" onClick={() => setAll(!all)}>
            {all ? "Show fewer" : "Show more"}
          </button>
        </div>
      )}
    </div>
  );
}

