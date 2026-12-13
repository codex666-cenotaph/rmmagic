import { useMemo, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, PageHeader } from "../components/ui";
import { BarRows, StatCard } from "../components/charts";
import { DownloadIcon } from "../components/icons";
import {
  PDF_MAX_ROWS,
  cellText,
  downloadCSV,
  downloadTablePDF,
  downloadXLSX,
  fmtDay,
  fmtDuration,
  niceAxisMax,
  pctAxisMax,
  toDate,
  type ExportTable,
} from "../reports/export";
import { PERIOD_PRESETS, defaultCustomRange, periodError, resolvePeriod, type PeriodPreset } from "../reports/period";
import {
  PATCH_LABELS,
  exportReportCSV,
  exportReportPDF,
  exportReportXLSX,
  reportTables,
  summarize,
  type ReportSummary,
} from "../reports/serviceReport";

type Tab = "service" | "exports";

export function ReportsPage() {
  const [params, setParams] = useSearchParams();
  const tab: Tab = params.get("tab") === "exports" ? "exports" : "service";
  const setTab = (t: Tab) => {
    const next = new URLSearchParams(params);
    if (t === "service") next.delete("tab");
    else next.set("tab", t);
    setParams(next, { replace: true });
  };
  return (
    <div className="reports-page">
      <PageHeader
        title="Reports"
        description="Service reports that show a customer's full scope and history, and exports of your data — as PDF, Excel or CSV."
      />
      <div className="tabs" role="tablist" aria-label="Report type">
        {(
          [
            ["service", "Service reports"],
            ["exports", "Data exports"],
          ] as [Tab, string][]
        ).map(([t, label]) => (
          <button key={t} type="button" role="tab" aria-selected={tab === t} className={tab === t ? "tab active" : "tab"} onClick={() => setTab(t)}>
            {label}
          </button>
        ))}
      </div>
      {tab === "service" ? <ServiceReports /> : <DataExports />}
    </div>
  );
}

// ---------------------------------------------------------------------
// Shared controls

function PeriodPicker({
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

function CustomerPicker({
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

type Format = "pdf" | "xlsx" | "csv";

function ExportButtons({ onExport, disabled, csvLabel = "CSV" }: { onExport: (f: Format) => Promise<void> | void; disabled?: boolean; csvLabel?: string }) {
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
function PreviewTable({ table, rows = 10, expandable = true }: { table: ExportTable; rows?: number; expandable?: boolean }) {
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

// ---------------------------------------------------------------------
// Service reports

interface ReportRequest {
  customer: string;
  from: string;
  to: string;
}

function ServiceReports() {
  const [params] = useSearchParams();
  const [customer, setCustomer] = useState(params.get("customer") ?? "");
  const [preset, setPreset] = useState<PeriodPreset>("last_month");
  const [custom, setCustom] = useState(defaultCustomRange);
  const [request, setRequest] = useState<ReportRequest | null>(null);

  const period = resolvePeriod(preset, custom.from, custom.to);
  const perr = periodError(period);

  const report = useQuery({
    queryKey: ["service-report", request],
    queryFn: () => api.getServiceReport({ customer: request!.customer || undefined, from: request!.from, to: request!.to }),
    enabled: request !== null,
    staleTime: 60_000,
  });
  const summary = useMemo(() => (report.data ? summarize(report.data) : null), [report.data]);
  const tables = useMemo(() => (report.data && summary ? reportTables(report.data, summary) : null), [report.data, summary]);

  return (
    <div className="service-reports">
      <form
        className="card report-controls"
        onSubmit={(e) => {
          e.preventDefault();
          if (period && !perr) setRequest({ customer, from: period.from.toISOString(), to: period.to.toISOString() });
        }}
      >
        <div className="inline-form">
          <CustomerPicker value={customer} onChange={setCustomer} allLabel="All customers (whole fleet)" />
          <PeriodPicker preset={preset} setPreset={setPreset} custom={custom} setCustom={setCustom} />
          <button type="submit" className="primary" disabled={!!perr || report.isFetching}>
            {report.isFetching ? "Building report…" : "Generate report"}
          </button>
        </div>
        {perr && preset === "custom" && <p className="error">{perr}</p>}
        <p className="muted report-hint">
          Covers inventory, availability, alerts, maintenance tasks, patching, software and changes for the period. Preview it here, then
          download it as a client-ready PDF, an Excel workbook (one sheet per section) or CSV files.
        </p>
      </form>

      {report.error && <ErrorText error={report.error} />}
      {!request && <ReportIntro />}
      {report.isFetching && !report.data && <p className="muted">Building report…</p>}
      {report.data && summary && tables && (
        <>
          <div className="report-toolbar">
            <div>
              <strong>{summary.title}</strong>
              <span className="muted"> · {summary.periodLabel}</span>
            </div>
            <ExportButtons
              csvLabel="CSV (zip)"
              onExport={async (f) => {
                if (f === "pdf") await exportReportPDF(report.data!, summary);
                else if (f === "xlsx") exportReportXLSX(report.data!, summary);
                else exportReportCSV(report.data!, summary);
              }}
            />
          </div>
          {(report.data.alerts_truncated || report.data.jobs_truncated) && (
            <p className="warn-text">
              This period holds more {report.data.alerts_truncated ? "alerts" : "tasks"} than one report can carry; the oldest are left out.
              Choose a shorter period for the full history.
            </p>
          )}
          <ReportPreview r={report.data} s={summary} t={tables} />
        </>
      )}
    </div>
  );
}

function ReportIntro() {
  const items: [string, string][] = [
    ["Executive summary", "Headline KPIs, a written summary and daily trends of alerts, tasks and load."],
    ["Estate overview", "Sites, servers and workstations, operating systems and current health."],
    ["Availability and performance", "Monitored uptime, CPU, memory and disk per device."],
    ["Patch management", "Compliance, pending and security updates, installs and restarts done."],
    ["Monitoring and alerts", "Every alert in the period, by type and device, with time to resolve."],
    ["Maintenance and automation", "Scripts, checks, deployments and failures."],
    ["Asset inventory", "Hardware, serial numbers, installed applications."],
    ["Change log", "Who changed what for the customer (with audit access)."],
  ];
  return (
    <div className="report-intro">
      {items.map(([title, desc]) => (
        <div key={title} className="report-intro-item">
          <strong>{title}</strong>
          <span className="muted">{desc}</span>
        </div>
      ))}
    </div>
  );
}

const nf = new Intl.NumberFormat();
const pct = (v: number | null) => (v === null ? "—" : `${v >= 99.95 ? "100" : v.toFixed(1)}%`);

function Section({ title, desc, children }: { title: string; desc?: ReactNode; children: ReactNode }) {
  return (
    <section className="report-section">
      <h2>{title}</h2>
      {desc && <p className="report-section-desc">{desc}</p>}
      {children}
    </section>
  );
}

const PATCH_COLORS: Record<string, string> = {
  up_to_date: "var(--green)",
  updates_available: "var(--accent)",
  security_updates: "var(--red)",
  reboot_required: "var(--amber)",
  error: "var(--brand)",
  not_scanned: "var(--text-faint)",
  unsupported: "var(--text-faint)",
};

function ReportPreview({ r, s, t }: { r: api.ServiceReport; s: ReportSummary; t: Record<string, ExportTable> }) {
  return (
    <article className="report-doc">
      <header className="report-cover">
        <div>
          <div className="report-eyebrow">Managed service report</div>
          <h1>{s.scopeName}</h1>
          <div className="report-cover-sub">
            {s.periodLabel} · {nf.format(s.active)} devices · {nf.format(s.sites)} site{s.sites === 1 ? "" : "s"}
          </div>
        </div>
        <dl className="report-cover-meta">
          <div>
            <dt>Period</dt>
            <dd>{s.days} days</dd>
          </div>
          <div>
            <dt>Generated</dt>
            <dd>{s.generatedAt.toLocaleString()}</dd>
          </div>
          {r.customer && (
            <div>
              <dt>Customer since</dt>
              <dd>{new Date(r.customer.created_at).toLocaleDateString()}</dd>
            </div>
          )}
        </dl>
      </header>

      <Section title="Executive summary">
        <div className="report-narrative">
          {s.narrative.map((p, i) => (
            <p key={i}>{p}</p>
          ))}
        </div>
        <div className="stat-grid report-kpis">
          <StatCard label="Devices managed" value={nf.format(s.active)} sub={`${nf.format(s.servers)} servers · ${nf.format(s.workstations)} workstations`} tone="accent" />
          <StatCard
            label="Monitored uptime"
            value={pct(s.uptimeAvg)}
            sub="average across devices"
            tone={s.uptimeAvg === null ? "default" : s.uptimeAvg >= 99 ? "ok" : s.uptimeAvg >= 95 ? "warn" : "error"}
          />
          <StatCard
            label="Patch compliance"
            value={pct(s.patchCompliance)}
            sub={`${nf.format(s.patchUpToDate)} of ${nf.format(s.patchScanned)} scanned up to date`}
            tone={s.patchCompliance === null ? "default" : s.patchCompliance >= 90 ? "ok" : s.patchCompliance >= 70 ? "warn" : "error"}
          />
          <StatCard
            label="Task success rate"
            value={pct(s.successRate)}
            sub={`${nf.format(s.jobs)} tasks run`}
            tone={s.successRate === null ? "default" : s.successRate >= 95 ? "ok" : s.successRate >= 85 ? "warn" : "error"}
          />
          <StatCard label="Alerts raised" value={nf.format(s.alerts)} sub={`${nf.format(s.alertsOpen)} still open`} tone={s.alertsOpen ? "warn" : "default"} />
          <StatCard label="Critical alerts" value={nf.format(s.alertsCritical)} sub="in the period" tone={s.alertsCritical ? "error" : "ok"} />
          <StatCard label="Mean time to resolve" value={s.mttrS === null ? "—" : fmtDuration(s.mttrS)} sub="resolved alerts" />
          <StatCard
            label="Security updates"
            value={nf.format(s.securityUpdates)}
            sub={`pending on ${nf.format(s.securityDevices)} device${s.securityDevices === 1 ? "" : "s"}`}
            tone={s.securityUpdates ? "error" : "ok"}
          />
        </div>
        <div className="report-charts">
          <ChartCard title="Alerts per day">
            <StackedBars
              labels={s.dayLabels}
              series={[
                { label: "Critical", color: "var(--red)", values: r.daily.map((d) => d.critical) },
                { label: "Warning", color: "var(--amber)", values: r.daily.map((d) => d.alerts - d.critical) },
              ]}
            />
          </ChartCard>
          <ChartCard title="Tasks per day">
            <StackedBars
              labels={s.dayLabels}
              series={[
                { label: "Succeeded / other", color: "var(--accent)", values: r.daily.map((d) => d.jobs - d.jobs_failed) },
                { label: "Failed", color: "var(--red)", values: r.daily.map((d) => d.jobs_failed) },
              ]}
            />
          </ChartCard>
          <ChartCard title="Average load per day" wide>
            <Lines
              wide
              labels={s.dayLabels}
              series={[
                { label: "CPU", color: "var(--accent)", values: r.daily.map((d) => d.cpu_avg) },
                { label: "Memory", color: "var(--brand)", values: r.daily.map((d) => d.mem_avg) },
              ]}
            />
          </ChartCard>
        </div>
      </Section>

      <Section title="Estate overview" desc="What is under management, where it runs and how healthy it is now.">
        <dl className="report-facts">
          {(
            [
              ["Sites", nf.format(s.sites)],
              ["Devices managed", nf.format(s.active)],
              ["Servers", nf.format(s.servers)],
              ["Workstations", nf.format(s.workstations)],
              ["Enrolled in period", nf.format(s.newDevices)],
              ["Decommissioned", nf.format(s.decommissioned)],
              ["Online now", nf.format(s.online)],
              ["Health warnings / critical", `${nf.format(s.healthWarning)} / ${nf.format(s.healthCritical)}`],
            ] as [string, string][]
          ).map(([k, v]) => (
            <div key={k}>
              <dt>{k}</dt>
              <dd>{v}</dd>
            </div>
          ))}
        </dl>
        <div className="report-two">
          <ChartCard title="Operating systems">
            <BarRows items={s.osMix} emptyText="No devices." />
          </ChartCard>
          <ChartCard title="Patch state">
            <BarRows
              items={s.patchMix.map((p) => ({ label: PATCH_LABELS[p.state], value: p.value, color: PATCH_COLORS[p.state] }))}
              emptyText="No managed devices."
            />
          </ChartCard>
        </div>
        <PreviewTable table={t.sites} />
      </Section>

      <Section
        title="Availability and performance"
        desc={
          <>
            Uptime is the share of minutes each agent reported in
            {r.load_since !== r.from ? ` (from ${new Date(r.load_since).toLocaleDateString()}, the most recent 93 days)` : ""}; load figures are
            averages and peaks over the period.
          </>
        }
      >
        <PreviewTable table={t.performance} />
      </Section>

      <Section title="Patch management" desc="Current OS update state of every managed device, with the installs and restarts carried out in the period.">
        <div className="stat-grid report-kpis">
          <StatCard label="OS update installs" value={nf.format(s.patchInstalls)} sub={s.patchInstallsFailed ? `${nf.format(s.patchInstallsFailed)} failed` : "none failed"} tone={s.patchInstallsFailed ? "warn" : "ok"} />
          <StatCard label="Restarts done" value={nf.format(s.reboots)} sub={`${nf.format(s.rebootPending)} pending`} tone={s.rebootPending ? "warn" : "default"} />
          <StatCard label="Updates pending" value={nf.format(s.pendingUpdates)} sub={`${nf.format(s.securityUpdates)} security`} tone={s.securityUpdates ? "error" : "default"} />
          <StatCard label="Disks ≥ 85% full" value={nf.format(s.disksOver85)} sub="at the end of the period" tone={s.disksOver85 ? "warn" : "ok"} />
        </div>
        <PreviewTable table={t.patch} />
      </Section>

      <Section title="Monitoring and alerts" desc="Alerts raised by monitoring policies in the period, and what they were about.">
        <div className="report-two">
          <ChartCard title="Alerts by type">
            <BarRows items={s.alertsByType} emptyText="No alerts in the period." />
          </ChartCard>
          <ChartCard title="Devices with the most alerts">
            <BarRows items={s.noisyDevices.map((d) => ({ ...d, color: "var(--brand)" }))} emptyText="No alerts in the period." />
          </ChartCard>
        </div>
        <PreviewTable table={t.alerts} />
      </Section>

      <Section
        title="Maintenance and automation"
        desc={`${nf.format(s.jobs)} tasks ran on the endpoints: ${nf.format(s.automationRuns)} script runs; ${nf.format(s.scheduledJobs)} of all tasks ran on a schedule.`}
      >
        <h3>Scripts and checks</h3>
        <PreviewTable table={t.automations} />
        <h3>Software deployments and agent upgrades</h3>
        <PreviewTable table={t.deployments} rows={5} />
        <h3>All tasks</h3>
        <PreviewTable table={t.jobs} rows={5} />
      </Section>

      <Section title="Asset inventory" desc="Hardware and identity of every device in the report.">
        <PreviewTable table={t.devices} />
        <h3>Installed applications</h3>
        <PreviewTable table={t.software} rows={8} />
      </Section>

      {t.activity && (
        <Section title="Change log" desc="Changes made to this customer, its sites and devices in the period (from the audit log).">
          <PreviewTable table={t.activity} rows={8} />
        </Section>
      )}
    </article>
  );
}

function ChartCard({ title, children, wide }: { title: string; children: ReactNode; wide?: boolean }) {
  return (
    <div className={wide ? "report-chart wide" : "report-chart"}>
      <div className="report-chart-title">{title}</div>
      {children}
    </div>
  );
}

type Dims = { w: number; h: number; l: number; r: number; t: number; b: number };
const CH_NARROW: Dims = { w: 560, h: 170, l: 34, r: 8, t: 8, b: 22 };
// Wide charts get a wider canvas rather than a stretched one, so text
// stays the same size.
const CH_WIDE: Dims = { ...CH_NARROW, w: 1140 };

function Axes({ max, labels, fmt, CH }: { max: number; labels: string[]; fmt: (v: number) => string; CH: Dims }) {
  const pw = CH.w - CH.l - CH.r;
  const ph = CH.h - CH.t - CH.b;
  const step = Math.max(1, Math.ceil(labels.length / 8));
  return (
    <g className="report-axes">
      {[0, 1, 2, 3, 4].map((i) => {
        const y = CH.t + ph - (ph * i) / 4;
        return (
          <g key={i}>
            <line x1={CH.l} x2={CH.w - CH.r} y1={y} y2={y} />
            <text x={CH.l - 5} y={y + 3} textAnchor="end">
              {fmt((max * i) / 4)}
            </text>
          </g>
        );
      })}
      {labels.map((l, i) =>
        i % step === 0 ? (
          <text key={i} x={CH.l + (pw * (i + 0.5)) / labels.length} y={CH.h - 6} textAnchor="middle">
            {l}
          </text>
        ) : null,
      )}
    </g>
  );
}

function Legend({ items }: { items: { label: string; color: string }[] }) {
  return (
    <div className="report-legend">
      {items.map((i) => (
        <span key={i.label}>
          <i style={{ background: i.color }} />
          {i.label}
        </span>
      ))}
    </div>
  );
}

function StackedBars({ labels, series, wide }: { labels: string[]; series: { label: string; color: string; values: number[] }[]; wide?: boolean }) {
  const CH = wide ? CH_WIDE : CH_NARROW;
  const n = labels.length;
  const totals = labels.map((_, i) => series.reduce((a, s) => a + (s.values[i] || 0), 0));
  const max = niceAxisMax(Math.max(1, ...totals), true);
  const pw = CH.w - CH.l - CH.r;
  const ph = CH.h - CH.t - CH.b;
  const slot = pw / Math.max(n, 1);
  const bw = Math.max(1, Math.min(18, slot * 0.68));
  return (
    <>
      <svg viewBox={`0 0 ${CH.w} ${CH.h}`} className="report-svg" role="img" aria-label="Bar chart">
        <Axes CH={CH} max={max} labels={labels} fmt={(v) => String(Math.round(v))} />
        {labels.map((l, i) => {
          let base = CH.t + ph;
          return (
            <g key={i}>
              <title>{`${l}: ${series.map((s) => `${s.label} ${s.values[i] || 0}`).join(", ")}`}</title>
              {series.map((s) => {
                const v = s.values[i] || 0;
                if (v <= 0) return null;
                const h = (ph * v) / max;
                base -= h;
                return <rect key={s.label} x={CH.l + slot * i + (slot - bw) / 2} y={base} width={bw} height={h} fill={s.color} rx={1.5} />;
              })}
            </g>
          );
        })}
      </svg>
      <Legend items={series} />
    </>
  );
}

function Lines({ labels, series, wide }: { labels: string[]; series: { label: string; color: string; values: (number | null)[] }[]; wide?: boolean }) {
  const CH = wide ? CH_WIDE : CH_NARROW;
  const n = labels.length;
  const peak = Math.max(0, ...series.flatMap((s) => s.values.filter((v): v is number => v !== null)));
  const max = pctAxisMax(peak);
  const pw = CH.w - CH.l - CH.r;
  const ph = CH.h - CH.t - CH.b;
  const x = (i: number) => CH.l + (pw * (i + 0.5)) / Math.max(n, 1);
  const y = (v: number) => CH.t + ph - (ph * Math.min(v, max)) / max;
  const hasData = series.some((s) => s.values.some((v) => v !== null));
  return (
    <>
      <svg viewBox={`0 0 ${CH.w} ${CH.h}`} className="report-svg" role="img" aria-label="Line chart">
        <Axes CH={CH} max={max} labels={labels} fmt={(v) => `${Math.round(v)}%`} />
        {!hasData && (
          <text x={CH.w / 2} y={CH.h / 2} textAnchor="middle" className="report-svg-empty">
            No telemetry in this period
          </text>
        )}
        {series.map((s) => {
          // Break the line where a day has no data.
          const parts: string[] = [];
          let cur = "";
          s.values.forEach((v, i) => {
            if (v === null) {
              if (cur) parts.push(cur);
              cur = "";
              return;
            }
            cur += `${cur ? "L" : "M"}${x(i).toFixed(1)},${y(v).toFixed(1)}`;
          });
          if (cur) parts.push(cur);
          return (
            <g key={s.label}>
              {parts.map((d, i) => (
                <path key={i} d={d} fill="none" stroke={s.color} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
              ))}
              {s.values.map((v, i) =>
                v === null ? null : (
                  <circle key={i} cx={x(i)} cy={y(v)} r={n > 45 ? 0 : 2.2} fill={s.color}>
                    <title>{`${labels[i]}: ${s.label} ${v.toFixed(1)}%`}</title>
                  </circle>
                ),
              )}
            </g>
          );
        })}
      </svg>
      <Legend items={series} />
    </>
  );
}

// ---------------------------------------------------------------------
// Data exports

interface DatasetOpts {
  customer: string;
  customerName: string;
  from: Date;
  to: Date;
}

interface Dataset {
  id: string;
  title: string;
  desc: string;
  perm: string;
  customer: boolean;
  period: boolean;
  load: (o: DatasetOpts) => Promise<ExportTable>;
}

// Datasets backed by the service report share one request per scope and
// period (React Query dedupes the fetch).
function fromReport(key: string) {
  return async (o: DatasetOpts, fetchReport: (o: DatasetOpts) => Promise<api.ServiceReport>) => {
    const r = await fetchReport(o);
    return reportTables(r, summarize(r))[key];
  };
}

function DataExports() {
  const { can } = useAuth();
  const [params, setParams] = useSearchParams();
  const [customer, setCustomer] = useState("");
  const [preset, setPreset] = useState<PeriodPreset>("last30");
  const [custom, setCustom] = useState(defaultCustomRange);
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers });

  const reportFetcher = (o: DatasetOpts) =>
    fetchReportCached({ customer: o.customer || undefined, from: o.from.toISOString(), to: o.to.toISOString() });

  const datasets: Dataset[] = [
    {
      id: "devices",
      title: "Devices",
      desc: "Every device with its customer, site, OS, agent, status, health and tags.",
      perm: "devices.read",
      customer: true,
      period: false,
      load: async (o) => {
        const { devices } = await api.listDevices();
        const rows = devices
          .filter((d) => !o.customer || d.customer_id === o.customer)
          .sort((a, b) => a.customer_name.localeCompare(b.customer_name) || a.hostname.localeCompare(b.hostname));
        return {
          name: "Devices",
          columns: [
            { header: "Hostname" },
            { header: "Customer" },
            { header: "Site" },
            { header: "OS" },
            { header: "Architecture" },
            { header: "Agent version" },
            { header: "Update channel" },
            { header: "Status" },
            { header: "Online", type: "bool" },
            { header: "Health" },
            { header: "Remote access" },
            { header: "Tags" },
            { header: "Last seen", type: "date" },
            { header: "Enrolled", type: "date" },
          ],
          rows: rows.map((d) => [
            d.hostname,
            d.customer_name,
            d.site_name,
            d.os,
            d.arch,
            d.agent_version,
            d.update_channel,
            d.status,
            d.online,
            d.health,
            d.screenconnect,
            d.tags.join(", "),
            toDate(d.last_seen_at),
            toDate(d.created_at),
          ]),
        };
      },
    },
    {
      id: "inventory",
      title: "Asset inventory",
      desc: "Hardware, model, serial number, CPU, memory, storage and installed app count per device.",
      perm: "devices.read",
      customer: true,
      period: false,
      load: (o) => fromReport("devices")(o, reportFetcher),
    },
    {
      id: "performance",
      title: "Availability and performance",
      desc: "Monitored uptime, CPU and memory averages and peaks, disk usage, alerts and tasks per device.",
      perm: "devices.read",
      customer: true,
      period: true,
      load: (o) => fromReport("performance")(o, reportFetcher),
    },
    {
      id: "patch",
      title: "Patch status",
      desc: "OS update state, pending and security updates, restarts and last install per device.",
      perm: "devices.read",
      customer: true,
      period: false,
      load: (o) => fromReport("patch")(o, reportFetcher),
    },
    {
      id: "alerts",
      title: "Alert history",
      desc: "Every alert open in the period, with severity, message, duration and acknowledgement.",
      perm: "devices.read",
      customer: true,
      period: true,
      load: (o) => fromReport("alerts")(o, reportFetcher),
    },
    {
      id: "jobs",
      title: "Task history",
      desc: "Scripts, OS updates, software deployments and agent upgrades run in the period.",
      perm: "devices.read",
      customer: true,
      period: true,
      load: (o) => fromReport("jobs")(o, reportFetcher),
    },
    {
      id: "software",
      title: "Installed applications",
      desc: "Applications across the devices (system components left out), with versions and device counts.",
      perm: "devices.read",
      customer: true,
      period: false,
      load: (o) => fromReport("software")(o, reportFetcher),
    },
    {
      id: "customers",
      title: "Customers and sites",
      desc: "Customers with their sites, timezones and device counts.",
      perm: "org.read",
      customer: false,
      period: false,
      load: async () => {
        const { customers: list } = await api.listCustomers();
        const devs = can("devices.read") ? (await api.listDevices()).devices : [];
        const perSite = new Map<string, number>();
        for (const d of devs) perSite.set(d.site_id, (perSite.get(d.site_id) ?? 0) + 1);
        const sites = await Promise.all(list.map((c) => api.listSites(c.id).then((r) => ({ c, sites: r.sites }))));
        const rows: ExportTable["rows"] = [];
        for (const { c, sites: ss } of sites) {
          if (ss.length === 0) rows.push([c.name, toDate(c.created_at), "", "", null]);
          for (const st of ss) rows.push([c.name, toDate(c.created_at), st.name, st.timezone, devs.length ? (perSite.get(st.id) ?? 0) : null]);
        }
        return {
          name: "Customers and sites",
          columns: [{ header: "Customer" }, { header: "Customer since", type: "day" }, { header: "Site" }, { header: "Timezone" }, { header: "Devices", type: "int" }],
          rows,
        };
      },
    },
    {
      id: "users",
      title: "Users and roles",
      desc: "Users with their status, MFA and role assignments.",
      perm: "users.read",
      customer: false,
      period: false,
      load: async () => {
        const [{ users }, { customers: cs }] = await Promise.all([api.listUsers(), api.listCustomers()]);
        const names = new Map(cs.map((c) => [c.id, c.name]));
        return {
          name: "Users",
          columns: [{ header: "Email" }, { header: "Status" }, { header: "MFA", type: "bool" }, { header: "Roles", width: 60 }],
          rows: users
            .slice()
            .sort((a, b) => a.email.localeCompare(b.email))
            .map((u) => [
              u.email,
              u.status,
              u.mfa_enabled,
              u.assignments
                .map((a) =>
                  a.scope_type === "tenant"
                    ? `${a.role_name} (all customers)`
                    : a.scope_type === "customer"
                      ? `${a.role_name} (${names.get(a.scope_id ?? "") ?? "customer"})`
                      : `${a.role_name} (site)`,
                )
                .join("; "),
            ]),
        };
      },
    },
    {
      id: "audit",
      title: "Audit log",
      desc: "Who did what and when, for the period (up to 20,000 entries).",
      perm: "audit.read",
      customer: false,
      period: true,
      load: async (o) => {
        const entries: api.AuditEntry[] = [];
        let before = o.to.toISOString();
        while (entries.length < 20_000) {
          const { entries: page } = await api.listAudit({ limit: 200, before });
          const inRange = page.filter((e) => new Date(e.created_at) >= o.from);
          entries.push(...inRange);
          if (page.length < 200 || inRange.length < page.length) break;
          before = page[page.length - 1].created_at;
        }
        return {
          name: "Audit log",
          columns: [
            { header: "Time", type: "date" },
            { header: "Actor" },
            { header: "Actor type" },
            { header: "Via" },
            { header: "Action" },
            { header: "Target type" },
            { header: "Target ID" },
            { header: "IP address" },
            { header: "Details", width: 60 },
          ],
          rows: entries.map((e) => [
            toDate(e.created_at),
            e.actor_name,
            e.actor_type,
            e.via,
            e.action,
            e.target_type,
            e.target_id,
            e.ip,
            e.details && typeof e.details === "object" && Object.keys(e.details as object).length ? JSON.stringify(e.details) : "",
          ]),
        };
      },
    },
  ];
  const available = datasets.filter((d) => can(d.perm));
  const selectedId = params.get("dataset") ?? available[0]?.id ?? "";
  const ds = available.find((d) => d.id === selectedId) ?? available[0];
  const select = (id: string) => {
    const next = new URLSearchParams(params);
    next.set("dataset", id);
    setParams(next, { replace: true });
  };

  const period = resolvePeriod(preset, custom.from, custom.to);
  const perr = ds?.period ? periodError(period) : null;
  const customerName = customer ? (customers.data?.customers.find((c) => c.id === customer)?.name ?? "") : "";
  const opts: DatasetOpts | null =
    ds && !perr
      ? {
          customer: ds.customer ? customer : "",
          customerName: ds.customer ? customerName : "",
          // Datasets without a period still read the report for "now".
          from: ds.period && period ? period.from : new Date(Date.now() - 86_400_000),
          to: ds.period && period ? period.to : new Date(Date.now() + 60_000),
        }
      : null;

  const data = useQuery({
    queryKey: ["data-export", ds?.id, opts?.customer, ds?.period ? opts?.from.toISOString() : null, ds?.period ? opts?.to.toISOString() : null],
    queryFn: () => ds!.load(opts!),
    enabled: !!ds && !!opts,
    staleTime: 30_000,
  });

  if (!ds) return <p className="muted">You have no data you can export.</p>;

  const scopeText = [ds.customer ? customerName || "All customers" : "", ds.period && period ? `${fmtDay(period.from)} to ${fmtDay(new Date(period.to.getTime() - 1))}` : ""]
    .filter(Boolean)
    .join(" · ");
  const fileName = [ds.title, ds.customer ? customerName : "", ds.period && period ? `${fmtDay(period.from)} to ${fmtDay(new Date(period.to.getTime() - 1))}` : fmtDay(new Date())]
    .filter(Boolean)
    .join(" ");

  return (
    <div className="data-exports">
      <div className="dataset-grid" role="radiogroup" aria-label="Dataset">
        {available.map((d) => (
          <button
            key={d.id}
            type="button"
            role="radio"
            aria-checked={d.id === ds.id}
            className={d.id === ds.id ? "dataset-card active" : "dataset-card"}
            onClick={() => select(d.id)}
          >
            <strong>{d.title}</strong>
            <span>{d.desc}</span>
          </button>
        ))}
      </div>

      <div className="card">
        <div className="report-toolbar">
          <div className="inline-form">
            {ds.customer && <CustomerPicker value={customer} onChange={setCustomer} />}
            {ds.period && <PeriodPicker preset={preset} setPreset={setPreset} custom={custom} setCustom={setCustom} />}
            {!ds.customer && !ds.period && <span className="muted">This export has no filters.</span>}
          </div>
          <ExportButtons
            disabled={!data.data}
            onExport={async (f) => {
              const t = data.data!;
              const meta = { title: ds.title, subtitle: `${scopeText ? `${scopeText} · ` : ""}${t.rows.length.toLocaleString()} rows · generated ${new Date().toLocaleString()}` };
              if (f === "csv") downloadCSV(t, fileName);
              else if (f === "xlsx") downloadXLSX([{ ...t, title: ds.title }], fileName, { ...meta, generatedAt: new Date() });
              else await downloadTablePDF([t], fileName, meta);
            }}
          />
        </div>
        {perr && <p className="error">{perr}</p>}
        {data.error && <ErrorText error={data.error} />}
        {data.isFetching && <p className="muted">Loading {ds.title.toLowerCase()}…</p>}
        {data.data && !data.isFetching && (
          <>
            <p className="muted report-hint">
              {data.data.rows.length.toLocaleString()} row{data.data.rows.length === 1 ? "" : "s"}
              {scopeText ? ` · ${scopeText}` : ""}.
              {data.data.rows.length > PDF_MAX_ROWS && ` PDFs hold the first ${PDF_MAX_ROWS.toLocaleString()} rows; Excel and CSV have them all.`}
            </p>
            <PreviewTable table={data.data} rows={25} />
          </>
        )}
      </div>
    </div>
  );
}

// Several datasets read the same service report: a short-lived cache
// dedupes the fetch when switching between them.
const reportCache = new Map<string, { at: number; p: Promise<api.ServiceReport> }>();

function fetchReportCached(p: { customer?: string; from: string; to: string }): Promise<api.ServiceReport> {
  // Periodless datasets pass a "now" window that moves every call; key
  // them to the minute so switching between them reuses one fetch.
  const key = `${p.customer ?? ""}|${p.from.slice(0, 16)}|${p.to.slice(0, 16)}`;
  const hit = reportCache.get(key);
  if (hit && Date.now() - hit.at < 30_000) return hit.p;
  const promise = api.getServiceReport(p);
  reportCache.set(key, { at: Date.now(), p: promise });
  promise.catch(() => reportCache.delete(key));
  if (reportCache.size > 20) reportCache.delete(reportCache.keys().next().value as string);
  return promise;
}
