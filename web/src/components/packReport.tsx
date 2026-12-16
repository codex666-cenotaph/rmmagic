// Pack reports (docs/PACKS.md "Reports"): pick a report, a scope and a
// period, run it over the recorded monitoring history and render each
// section by its type, with PDF / Excel / CSV exports.

import { useMemo, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { ErrorText } from "./ui";
import { StateBadge } from "./packs";
import { BarRows, CHART, STATE_COLOR, STATE_LABEL, StatCard, StateSecondsBar, TimeSeriesChart } from "./charts";
import { CustomerPicker, ExportButtons, PeriodPicker } from "./reportControls";
import { fmtDuration } from "../reports/export";
import { defaultCustomRange, periodError, resolvePeriod, type PeriodPreset } from "../reports/period";
import {
  exportPackReportCSV,
  exportPackReportPDF,
  exportPackReportXLSX,
  bucketLabel,
  pctText,
  periodLabel,
  valueLabel,
  scopeLabel,
  valueFormatter,
} from "../reports/packReport";

const nf = new Intl.NumberFormat();

interface Request {
  packId: string;
  reportId: string;
  scope: api.ReportScopeType;
  scopeId: string;
  from: string;
  to: string;
}

/**
 * The report runner. With packId it offers that pack's reports (pack
 * detail page); without, every pack's (Reports page).
 */
export function PackReports({ packId, initial }: { packId?: string; initial?: { scope?: api.ReportScopeType; scopeId?: string; report?: string } }) {
  const catalogue = useQuery({ queryKey: ["pack-reports"], queryFn: api.listPackReports });
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices });
  const entries = (catalogue.data?.packs ?? []).filter((p) => (!packId || p.pack_id === packId) && p.reports.length > 0);
  const firstKey = entries[0] ? `${entries[0].pack_id}/${entries[0].reports[0].id}` : "";
  const [choice, setChoice] = useState(initial?.report ?? "");
  const key = choice || firstKey;
  const [scope, setScope] = useState<api.ReportScopeType>(initial?.scope ?? "tenant");
  const [scopeId, setScopeId] = useState(initial?.scopeId ?? "");
  const [preset, setPreset] = useState<PeriodPreset>("last30");
  const [custom, setCustom] = useState(defaultCustomRange);
  const [request, setRequest] = useState<Request | null>(null);
  const period = resolvePeriod(preset, custom.from, custom.to);
  const perr = periodError(period);

  const report = useQuery({
    queryKey: ["pack-report", request],
    queryFn: () =>
      api.runPackReport(request!.packId, request!.reportId, {
        scope: request!.scope,
        scope_id: request!.scope === "tenant" ? undefined : request!.scopeId,
        from: request!.from,
        to: request!.to,
      }),
    enabled: request !== null,
    staleTime: 60_000,
  });

  const [pk, rep] = key.split("/");
  const entry = entries.find((e) => e.pack_id === pk);
  const def = entry?.reports.find((r) => r.id === rep);
  const devList = devices.data?.devices ?? [];
  const sites = useMemo(() => {
    const m = new Map<string, string>();
    for (const d of devices.data?.devices ?? []) m.set(d.site_id, `${d.customer_name} · ${d.site_name}`);
    return [...m.entries()].sort((a, b) => a[1].localeCompare(b[1]));
  }, [devices.data]);
  const needsTarget = scope !== "tenant" && !scopeId;

  if (catalogue.isLoading) return <p className="muted">Loading reports…</p>;
  if (catalogue.error) return <ErrorText error={catalogue.error} />;
  if (entries.length === 0) return <p className="muted">This pack has no report definitions.</p>;

  return (
    <div className="pack-reports">
      <form
        className="card report-controls"
        onSubmit={(e) => {
          e.preventDefault();
          if (period && !perr && def && !needsTarget)
            setRequest({ packId: pk, reportId: rep, scope, scopeId, from: period.from.toISOString(), to: period.to.toISOString() });
        }}
      >
        <div className="inline-form">
          <label>
            Report
            <select value={key} onChange={(e) => setChoice(e.target.value)}>
              {packId
                ? entries[0].reports.map((r) => (
                    <option key={r.id} value={`${entries[0].pack_id}/${r.id}`}>
                      {r.name}
                    </option>
                  ))
                : entries.map((p) => (
                    <optgroup key={p.pack_id} label={p.pack_name}>
                      {p.reports.map((r) => (
                        <option key={r.id} value={`${p.pack_id}/${r.id}`}>
                          {r.name.toLowerCase().startsWith(p.pack_name.toLowerCase()) ? r.name : `${p.pack_name}: ${r.name}`}
                        </option>
                      ))}
                    </optgroup>
                  ))}
            </select>
          </label>
          <label>
            Scope
            <select
              value={scope}
              onChange={(e) => {
                setScope(e.target.value as api.ReportScopeType);
                setScopeId("");
              }}
            >
              <option value="tenant">All devices</option>
              <option value="customer">Customer</option>
              <option value="site">Site</option>
              <option value="device">Device</option>
            </select>
          </label>
          {scope === "customer" && <CustomerPicker value={scopeId} onChange={setScopeId} allowAll={false} />}
          {scope === "site" && (
            <label>
              Site
              <select value={scopeId} onChange={(e) => setScopeId(e.target.value)}>
                <option value="">Choose a site…</option>
                {sites.map(([id, name]) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
              </select>
            </label>
          )}
          {scope === "device" && (
            <label>
              Device
              <select value={scopeId} onChange={(e) => setScopeId(e.target.value)}>
                <option value="">Choose a device…</option>
                {[...devList]
                  .sort((a, b) => a.hostname.localeCompare(b.hostname))
                  .map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.hostname}
                    </option>
                  ))}
              </select>
            </label>
          )}
          <PeriodPicker preset={preset} setPreset={setPreset} custom={custom} setCustom={setCustom} />
          <button type="submit" className="primary" disabled={!!perr || !def || needsTarget || report.isFetching}>
            {report.isFetching ? "Running…" : "Run report"}
          </button>
        </div>
        {perr && preset === "custom" && <p className="error">{perr}</p>}
        {def && (
          <p className="muted report-hint">
            Runs over the recorded monitoring history. Sections: {def.sections.map((s) => s.title || SECTION_LABEL[s.type]).join(" · ")}.
          </p>
        )}
      </form>
      {report.error && <ErrorText error={report.error} />}
      {report.isFetching && !report.data && <p className="muted">Running report…</p>}
      {report.data && (
        <>
          <div className="report-toolbar">
            <div>
              <strong>
                {report.data.report.name.toLowerCase().startsWith(report.data.pack_name.toLowerCase())
                  ? report.data.report.name
                  : `${report.data.pack_name}: ${report.data.report.name}`}
              </strong>
              <span className="muted">
                {" "}
                · {scopeLabel(report.data)} · {periodLabel(report.data)}
              </span>
            </div>
            <ExportButtons
              csvLabel="CSV (zip)"
              onExport={async (f) => {
                if (f === "pdf") await exportPackReportPDF(report.data!);
                else if (f === "xlsx") exportPackReportXLSX(report.data!);
                else exportPackReportCSV(report.data!);
              }}
            />
          </div>
          <PackReportView r={report.data} />
        </>
      )}
    </div>
  );
}

export const SECTION_LABEL: Record<api.ReportSectionType, string> = {
  state_summary: "Time per state",
  availability: "Availability",
  top_instances: "Top instances",
  timeseries: "Trend",
  alerts: "Alerts",
  current_state: "Current state",
};

/** A run report as a document, one block per section. */
export function PackReportView({ r }: { r: api.PackReportResult }) {
  const historyStart = new Date(new Date(r.generated_at).getTime() - r.history_days * 86_400_000);
  const olderThanHistory = new Date(r.from) < historyStart;
  return (
    <article className="report-doc pack-report-doc">
      <header className="report-cover">
        <div>
          <div className="report-eyebrow">Monitoring report · {r.pack_name}</div>
          <h1>{r.report.name}</h1>
          <div className="report-cover-sub">
            {scopeLabel(r)} · {periodLabel(r)} · {nf.format(r.devices)} device{r.devices === 1 ? "" : "s"}
          </div>
        </div>
        <dl className="report-cover-meta">
          <div>
            <dt>Generated</dt>
            <dd>{new Date(r.generated_at).toLocaleString()}</dd>
          </div>
          <div>
            <dt>Pack</dt>
            <dd className="mono">
              {r.pack_id} {r.pack_version}
            </dd>
          </div>
        </dl>
      </header>
      {(r.report.description || olderThanHistory || r.truncated) && (
        <section className="report-section">
          {r.report.description && <p className="report-section-desc">{r.report.description}</p>}
          {olderThanHistory && (
            <p className="warn-text">
              Monitoring history is kept for {r.history_days} days (Settings → Log retention); the period starts before that, so its
              beginning has no data.
            </p>
          )}
          {r.truncated && <p className="warn-text">This scope and period hold more history than one report reads; choose a smaller scope or a shorter period.</p>}
        </section>
      )}
      {r.sections.map((s, i) => (
        <ReportSection key={i} sec={s} r={r} />
      ))}
    </article>
  );
}

function Block({ title, desc, children }: { title: string; desc?: ReactNode; children: ReactNode }) {
  return (
    <section className="report-section">
      <h2>{title}</h2>
      {desc && <p className="report-section-desc">{desc}</p>}
      {children}
    </section>
  );
}

const availTone = (p: number | null): "ok" | "warn" | "error" | "default" =>
  p === null ? "default" : p >= 99.9 ? "ok" : p >= 99 ? "warn" : "error";

function StateLegend() {
  return (
    <div className="report-legend">
      {["healthy", "warning", "critical", "unknown"].map((k) => (
        <span key={k}>
          <i style={{ background: STATE_COLOR[k] }} />
          {STATE_LABEL[k]}
        </span>
      ))}
    </div>
  );
}

function ReportSection({ sec, r }: { sec: api.ReportSectionResult; r: api.PackReportResult }) {
  const devLink = (id: string, name: string) => <Link to={`/devices/${id}?tab=health`}>{name}</Link>;
  const note = sec.note && <p className="muted report-empty">{sec.note}</p>;
  switch (sec.type) {
    case "state_summary":
      return (
        <Block title={sec.title} desc="Time each rule spent in each state, summed over the devices; time without monitoring is left out.">
          {sec.empty ? (
            <p className="muted report-empty">No monitoring history in this period.</p>
          ) : (
            <>
              <div className="report-table-wrap">
                <table className="data report-table pack-state-table">
                  <thead>
                    <tr>
                      <th>Rule</th>
                      <th className="num">Devices</th>
                      <th style={{ width: "40%" }}>Time per state</th>
                      <th className="num">Healthy</th>
                      <th className="num">Warning</th>
                      <th className="num">Critical</th>
                      <th className="num">Incidents</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(sec.states ?? []).map((row) => (
                      <tr key={row.rule_id}>
                        <td>{row.rule_name}</td>
                        <td className="num">{row.devices}</td>
                        <td>
                          <StateSecondsBar seconds={row.seconds} />
                        </td>
                        <td className="num">{pctText(row.healthy_pct, 1)}</td>
                        <td className="num">{fmtDuration(row.seconds.warning) || "—"}</td>
                        <td className="num">{fmtDuration(row.seconds.critical) || "—"}</td>
                        <td className="num">{row.incidents}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <StateLegend />
            </>
          )}
        </Block>
      );
    case "availability": {
      const a = sec.availability!;
      return (
        <Block title={sec.title} desc={<>Share of monitored time <em>{sec.rule_name}</em> was healthy. Unknown time (no current data) is not counted either way.</>}>
          <div className="stat-grid report-kpis">
            <StatCard label="Availability" value={pctText(a.pct)} sub="of monitored time" tone={availTone(a.pct)} />
            <StatCard
              label="Down time"
              value={fmtDuration(a.seconds.warning + a.seconds.critical) || "0s"}
              sub={`${fmtDuration(a.seconds.critical) || "0s"} critical`}
              tone={a.seconds.critical > 0 ? "error" : a.seconds.warning > 0 ? "warn" : "ok"}
            />
            <StatCard label="Incidents" value={nf.format(a.incidents)} sub="changes into warning or critical" />
            <StatCard
              label="Devices"
              value={nf.format(a.devices.length)}
              sub={a.unmonitored_devices ? `${a.unmonitored_devices} without data` : "with monitoring data"}
              tone="accent"
            />
          </div>
          <div className="report-chart wide">
            <div className="report-chart-title">Availability per day</div>
            <DailyAvailability days={a.daily} />
          </div>
          <h3>Per device{sec.truncated ? ` (worst ${a.devices.length})` : ""}</h3>
          {a.devices.length === 0 ? (
            <p className="muted report-empty">No device has monitoring data for this rule in the period.</p>
          ) : (
            <div className="report-table-wrap">
              <table className="data report-table">
                <thead>
                  <tr>
                    <th>Device</th>
                    <th className="num">Availability</th>
                    <th style={{ width: "36%" }}>Time per state</th>
                    <th className="num">Down</th>
                    <th className="num">Incidents</th>
                  </tr>
                </thead>
                <tbody>
                  {a.devices.map((d) => (
                    <tr key={d.device_id}>
                      <td>{devLink(d.device_id, d.hostname)}</td>
                      <td className={`num tone-text-${availTone(d.pct)}`}>{pctText(d.pct)}</td>
                      <td>
                        <StateSecondsBar seconds={d.seconds} />
                      </td>
                      <td className="num">{fmtDuration(d.down_s) || "—"}</td>
                      <td className="num">{d.incidents}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Block>
      );
    }
    case "top_instances": {
      const rows = sec.instances ?? [];
      const label = sec.instance_label || "Instance";
      if (sec.by === "value") {
        const fmt = valueFormatter(sec.unit, sec.format, sec.decimals);
        return (
          <Block title={sec.title} desc={`${label}s ranked by the ${sec.stat === "last" ? "latest" : sec.stat === "avg" ? "average" : sec.stat === "min" ? "lowest" : "highest"} ${valueLabel(sec.value)} in the period.`}>
            {rows.length === 0 ? (
              <p className="muted report-empty">No values recorded in this period.</p>
            ) : (
              <div className="report-two">
                <div className="report-chart">
                  <BarRows
                    items={rows.map((x) => ({
                      label: r.devices > 1 ? `${x.hostname} · ${x.instance}` : x.instance,
                      value: x.value ?? 0,
                      color: sec.unit === "%" && (x.value ?? 0) >= 85 ? "var(--warn)" : CHART.accent,
                    }))}
                    max={sec.unit === "%" ? 100 : undefined}
                    fmt={fmt}
                  />
                </div>
                <div className="report-table-wrap">
                  <table className="data report-table">
                    <thead>
                      <tr>
                        {r.devices > 1 && <th>Device</th>}
                        <th>{label}</th>
                        <th className="num">Min</th>
                        <th className="num">Avg</th>
                        <th className="num">Max</th>
                        <th className="num">Last</th>
                      </tr>
                    </thead>
                    <tbody>
                      {rows.map((x) => (
                        <tr key={`${x.device_id}/${x.instance}`}>
                          {r.devices > 1 && <td>{devLink(x.device_id, x.hostname)}</td>}
                          <td className="mono">{x.instance}</td>
                          <td className="num">{fmt(x.min ?? 0)}</td>
                          <td className="num">{fmt(x.avg ?? 0)}</td>
                          <td className="num">{fmt(x.max ?? 0)}</td>
                          <td className="num">{fmt(x.last ?? 0)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}
          </Block>
        );
      }
      return (
        <Block title={sec.title} desc={<>{label}s with the most time in warning or critical for <em>{sec.rule_name}</em>.</>}>
          {rows.length === 0 ? (
            note || <p className="muted report-empty">Nothing was in a bad state.</p>
          ) : (
            <>
              <div className="report-table-wrap">
                <table className="data report-table">
                  <thead>
                    <tr>
                      {r.devices > 1 && <th>Device</th>}
                      <th>{label}</th>
                      <th className="num">Time bad</th>
                      <th style={{ width: "34%" }}>Time per state</th>
                      <th className="num">Incidents</th>
                      <th>Now</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((x) => (
                      <tr key={`${x.device_id}/${x.instance}`}>
                        {r.devices > 1 && <td>{devLink(x.device_id, x.hostname)}</td>}
                        <td className="mono">{x.instance}</td>
                        <td className="num">{fmtDuration(x.bad_s)}</td>
                        <td>{x.seconds && <StateSecondsBar seconds={x.seconds} />}</td>
                        <td className="num">{x.incidents}</td>
                        <td>{x.state ? <StateBadge state={x.state as api.PackState} /> : <span className="muted">gone</span>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <StateLegend />
            </>
          )}
        </Block>
      );
    }
    case "timeseries": {
      const s = sec.series!;
      const fmt = valueFormatter(sec.unit, sec.format, sec.decimals);
      const from = new Date(r.from).getTime();
      const to = Math.min(new Date(r.to).getTime(), new Date(r.generated_at).getTime());
      const single = s.series.length === 1;
      return (
        <Block
          title={sec.title}
          desc={
            <>
              Average per {bucketLabel(s.bucket_s)}{single ? " with the minimum–maximum band" : ""}.
              {s.thresholds && (
                <>
                  {" "}
                  Dashed lines: {s.thresholds.source === "effective" ? "the thresholds in force" : "the pack's default thresholds (devices differ)"}{" "}
                  of <em>{sec.rule_name}</em>.
                </>
              )}
              {s.total_series > s.series.length && ` The ${s.series.length} series with the highest maximum of ${s.total_series} are shown.`}
            </>
          }
        >
          <div className="report-chart wide">
            <TimeSeriesChart
              from={from}
              to={to}
              bucketS={s.bucket_s}
              fmt={fmt}
              yMax={sec.unit === "%" ? 100 : undefined}
              warning={s.thresholds?.warning}
              critical={s.thresholds?.critical}
              lines={s.series.map((se, j) => ({
                label: se.label || se.hostname,
                color: CHART.series[j % CHART.series.length],
                band: single,
                points: se.points.map((p) => ({ t: new Date(p.t).getTime(), min: p.min, avg: p.avg, max: p.max })),
              }))}
            />
          </div>
        </Block>
      );
    }
    case "alerts": {
      const a = sec.alerts!;
      return (
        <Block title={sec.title} desc="Alerts of this pack that were open at some point in the period.">
          <div className="stat-grid report-kpis">
            <StatCard label="Alerts" value={nf.format(a.total)} sub={`${nf.format(a.open)} still open`} tone={a.open ? "warn" : "default"} />
            <StatCard label="Critical" value={nf.format(a.critical)} sub={`${nf.format(a.warning)} warning`} tone={a.critical ? "error" : "ok"} />
            <StatCard label="Time to acknowledge" value={a.mean_ack_s === null ? "—" : fmtDuration(a.mean_ack_s)} sub={`mean, ${nf.format(a.acknowledged)} acknowledged`} />
            <StatCard
              label="Time to resolve"
              value={a.mean_resolve_s === null ? "—" : fmtDuration(a.mean_resolve_s)}
              sub={a.median_resolve_s === null ? "mean" : `mean · median ${fmtDuration(a.median_resolve_s)}`}
            />
          </div>
          {a.rows.length === 0 ? (
            <p className="muted report-empty">No alerts in this period.</p>
          ) : (
            <div className="report-table-wrap">
              <table className="data report-table">
                <thead>
                  <tr>
                    <th>Fired</th>
                    <th>Device</th>
                    <th>Rule</th>
                    <th>Severity</th>
                    <th>Message</th>
                    <th className="num">Ack</th>
                    <th className="num">Resolved</th>
                  </tr>
                </thead>
                <tbody>
                  {a.rows.slice(0, 50).map((x) => (
                    <tr key={x.id}>
                      <td>{new Date(x.fired_at).toLocaleString()}</td>
                      <td>{devLink(x.device_id, x.hostname)}</td>
                      <td>
                        {x.rule_name}
                        {x.instance && <span className="muted"> · {x.instance}</span>}
                      </td>
                      <td>
                        <span className={`badge ${x.severity === "critical" ? "badge-error" : "badge-warn"}`}>{x.severity}</span>
                      </td>
                      <td title={x.message}>{x.message}</td>
                      <td className="num">{x.ack_s === null ? "—" : fmtDuration(x.ack_s)}</td>
                      <td className="num">{x.resolve_s === null ? (x.status === "firing" ? "open" : "—") : fmtDuration(x.resolve_s)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {a.rows.length > 50 && <p className="muted report-table-more">Showing 50 of {nf.format(a.rows.length)}; the exports have them all.</p>}
            </div>
          )}
          {sec.truncated && note}
        </Block>
      );
    }
    case "current_state": {
      const rows = sec.current ?? [];
      return (
        <Block title={sec.title} desc="The latest result of each rule (instances where the rule has them), worst first.">
          {rows.length === 0 ? (
            <p className="muted report-empty">No current results.</p>
          ) : (
            <div className="report-table-wrap">
              <table className="data report-table">
                <thead>
                  <tr>
                    <th>Device</th>
                    <th>Rule</th>
                    <th>{sec.instance_label || "Instance"}</th>
                    <th>State</th>
                    <th>Message</th>
                    <th>Since</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((x) => (
                    <tr key={`${x.device_id}/${x.rule_id}/${x.instance}`}>
                      <td>{devLink(x.device_id, x.hostname)}</td>
                      <td>{x.rule_name}</td>
                      <td className="mono">{x.instance || "—"}</td>
                      <td>
                        <StateBadge state={x.state} />
                      </td>
                      <td title={x.message}>{x.message}</td>
                      <td>{new Date(x.since).toLocaleString()}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {sec.truncated && <p className="muted">Only the worst {rows.length} are shown.</p>}
        </Block>
      );
    }
  }
  return null;
}

/** Daily availability as bars, coloured by how good the day was. */
function DailyAvailability({ days }: { days: api.AvailabilityData["daily"] }) {
  const CH = { w: 1140, h: 150, l: 40, r: 8, t: 8, b: 22 };
  const pw = CH.w - CH.l - CH.r;
  const ph = CH.h - CH.t - CH.b;
  const known = days.map((d) => d.pct).filter((v): v is number => v !== null);
  // Zoom in when every day is high, so a 99.5 % day is visible.
  const worst = known.length ? Math.min(...known) : 0;
  // Round gridlines: the largest of these floors a little below the worst day.
  const lo = [96, 90, 80, 60, 0].find((v) => worst - 1 >= v) ?? 0;
  const slot = pw / Math.max(days.length, 1);
  const bw = Math.max(2, Math.min(22, slot * 0.7));
  const y = (v: number) => CH.t + ph - (ph * (Math.max(v, lo) - lo)) / (100 - lo);
  const step = Math.max(1, Math.ceil(days.length / 10));
  return (
    <svg viewBox={`0 0 ${CH.w} ${CH.h}`} className="report-svg" role="img" aria-label="Availability per day">
      <g className="report-axes">
        {[0, 1, 2, 3, 4].map((i) => {
          const v = lo + ((100 - lo) * i) / 4;
          return (
            <g key={i}>
              <line x1={CH.l} x2={CH.w - CH.r} y1={y(v)} y2={y(v)} />
              <text x={CH.l - 5} y={y(v) + 3} textAnchor="end">
                {`${Math.round(v * 10) / 10}%`}
              </text>
            </g>
          );
        })}
        {days.map((d, i) =>
          i % step === 0 ? (
            <text key={d.day} x={CH.l + slot * (i + 0.5)} y={CH.h - 6} textAnchor="middle">
              {new Date(d.day + "T00:00:00Z").toLocaleDateString(undefined, { day: "numeric", month: "short", timeZone: "UTC" })}
            </text>
          ) : null,
        )}
      </g>
      {days.map((d, i) =>
        d.pct === null ? null : (
          <rect
            key={d.day}
            x={CH.l + slot * i + (slot - bw) / 2}
            y={y(d.pct)}
            width={bw}
            height={Math.max(1, CH.t + ph - y(d.pct))}
            rx={1.5}
            fill={d.pct >= 99.9 ? "var(--green)" : d.pct >= 99 ? "var(--warn)" : "var(--error)"}
          >
            <title>{`${d.day}: ${pctText(d.pct)} (down ${fmtDuration(d.seconds.warning + d.seconds.critical) || "0s"})`}</title>
          </rect>
        ),
      )}
    </svg>
  );
}
