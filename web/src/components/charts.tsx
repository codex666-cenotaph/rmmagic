import { ReactNode } from "react";

/** A single segment of a donut/legend. `color` is any CSS color string. */
export interface Segment {
  label: string;
  value: number;
  color: string;
}

export function StatCard({
  label,
  value,
  sub,
  tone = "default",
  icon,
  onClick,
  actionLabel,
}: {
  label: string;
  value: ReactNode;
  sub?: ReactNode;
  tone?: "default" | "ok" | "warn" | "error" | "accent";
  icon?: ReactNode;
  /** Makes the card a button, e.g. to list the devices it counts. */
  onClick?: () => void;
  actionLabel?: string;
}) {
  const body = (
    <>
      <div className="stat-card-head">
        <span className="stat-label">{label}</span>
        {icon && <span className="stat-icon">{icon}</span>}
      </div>
      <div className="stat-value">{value}</div>
      {sub !== undefined && <div className="stat-sub">{sub}</div>}
    </>
  );
  if (onClick) {
    return (
      <button
        type="button"
        className={`stat-card stat-card-btn tone-${tone}`}
        onClick={onClick}
        aria-label={actionLabel}
        title={actionLabel}
      >
        {body}
      </button>
    );
  }
  return <div className={`stat-card tone-${tone}`}>{body}</div>;
}

/** SVG donut chart with a centered total and a legend beside it. */
export function Donut({
  segments,
  size = 168,
  thickness = 22,
  centerLabel,
  onSegmentClick,
}: {
  segments: Segment[];
  size?: number;
  thickness?: number;
  centerLabel?: string;
  /** Makes the slices and legend entries clickable. */
  onSegmentClick?: (seg: Segment) => void;
}) {
  const total = segments.reduce((s, x) => s + x.value, 0);
  const r = (size - thickness) / 2;
  const c = size / 2;
  const circ = 2 * Math.PI * r;
  let offset = 0;

  return (
    <div className="donut-wrap">
      <svg width={size} height={size} viewBox={`0 0 ${size} ${size}`} role="img">
        <circle
          cx={c}
          cy={c}
          r={r}
          fill="none"
          stroke="var(--track)"
          strokeWidth={thickness}
        />
        {total > 0 &&
          segments.map((seg) => {
            const frac = seg.value / total;
            const len = frac * circ;
            const dash = `${len} ${circ - len}`;
            const el = (
              <circle
                key={seg.label}
                cx={c}
                cy={c}
                r={r}
                fill="none"
                stroke={seg.color}
                strokeWidth={thickness}
                strokeDasharray={dash}
                strokeDashoffset={-offset}
                transform={`rotate(-90 ${c} ${c})`}
                strokeLinecap="butt"
                className={onSegmentClick && seg.value > 0 ? "donut-seg-click" : undefined}
                onClick={onSegmentClick && seg.value > 0 ? () => onSegmentClick(seg) : undefined}
              >
                <title>{`${seg.label}: ${seg.value}`}</title>
              </circle>
            );
            offset += len;
            return el;
          })}
        <text
          x={c}
          y={c - 4}
          textAnchor="middle"
          className="donut-total"
        >
          {total}
        </text>
        {centerLabel && (
          <text
            x={c}
            y={c + 16}
            textAnchor="middle"
            className="donut-center-label"
          >
            {centerLabel}
          </text>
        )}
      </svg>
      <ul className="legend">
        {segments.map((seg) => {
          const inner = (
            <>
              <span className="legend-dot" style={{ background: seg.color }} />
              <span className="legend-label">{seg.label}</span>
              <span className="legend-value">{seg.value}</span>
            </>
          );
          return (
            <li key={seg.label}>
              {onSegmentClick && seg.value > 0 ? (
                <button type="button" className="legend-btn" onClick={() => onSegmentClick(seg)}>
                  {inner}
                </button>
              ) : (
                inner
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/** Horizontal bar list — good for "by OS", "by version", "by status". */
export function BarRows({
  items,
  max,
  fmt = (n) => String(n),
  emptyText = "No data.",
  onItemClick,
}: {
  items: { label: string; value: number; color?: string }[];
  max?: number;
  fmt?: (n: number) => string;
  emptyText?: string;
  /** Makes each row a button. */
  onItemClick?: (item: { label: string; value: number; color?: string }) => void;
}) {
  if (items.length === 0) return <p className="muted">{emptyText}</p>;
  const top = Math.max(max ?? 0, ...items.map((i) => i.value), 1);
  return (
    <div className="bar-rows">
      {items.map((it) => {
        const inner = (
          <>
            <span className="bar-label" title={it.label}>
              {it.label}
            </span>
            <span className="bar-track">
              <span
                className="bar-fill"
                style={{
                  width: `${(it.value / top) * 100}%`,
                  background: it.color ?? "var(--accent)",
                }}
              />
            </span>
            <span className="bar-value">{fmt(it.value)}</span>
          </>
        );
        return onItemClick ? (
          <button type="button" className="bar-row bar-row-btn" key={it.label} onClick={() => onItemClick(it)}>
            {inner}
          </button>
        ) : (
          <div className="bar-row" key={it.label}>
            {inner}
          </div>
        );
      })}
    </div>
  );
}

// Shared chart palette — built around the themed accent blue
// (var(--accent)) and the orange brand colour, plus teal, purple, pink
// and mint so categorical charts stay distinct in both themes.
export const CHART = {
  online: "var(--green)", // reporting
  offline: "var(--red)", // not reporting
  decommissioned: "var(--text-faint)", // neutral — retired
  warning: "var(--warn)",
  critical: "var(--error)",
  accent: "var(--accent)",
  series: [
    "var(--accent)", // blue (base)
    "var(--brand)", // orange
    "#2EC4B6", // teal
    "#9B5DE5", // purple
    "#F15BB5", // pink
    "#06D6A0", // mint
    "var(--amber)", // amber
    "#8D99AE", // slate
  ],
};

// ---------------------------------------------------------------------
// Monitoring history charts (pack reports, device rule history). They use
// the report chart classes (report-svg, report-axes, report-legend) and
// theme variables, so they follow light and dark mode.

/** Colours of rule states; "none" is time without a result. */
export const STATE_COLOR: Record<string, string> = {
  healthy: "var(--green)",
  warning: "var(--warn)",
  critical: "var(--error)",
  unknown: "var(--text-faint)",
  none: "var(--track)",
  // An end-user device was offline: no data, not counted.
  offline: "repeating-linear-gradient(135deg, var(--track) 0 4px, transparent 4px 8px)",
};

export const STATE_LABEL: Record<string, string> = {
  healthy: "Healthy",
  warning: "Warning",
  critical: "Critical",
  unknown: "Unknown",
  none: "Not monitored",
  offline: "Offline (not counted)",
};

function fmtSpan(s: number): string {
  if (s < 60) return `${Math.round(s)}s`;
  const m = Math.round(s / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ${m % 60}m`;
  return `${Math.floor(h / 24)}d ${h % 24}h`;
}

/** A horizontal bar split by time per state (healthy, warning, critical, unknown). */
export function StateSecondsBar({
  seconds,
  height = 10,
  showLegend = false,
}: {
  seconds: { healthy: number; warning: number; critical: number; unknown: number };
  height?: number;
  showLegend?: boolean;
}) {
  const parts = (["healthy", "warning", "critical", "unknown"] as const).map((k) => ({ k, v: seconds[k] }));
  const total = parts.reduce((a, p) => a + p.v, 0);
  return (
    <div className="state-bar-wrap">
      <div className="state-bar" style={{ height }} role="img" aria-label={parts.map((p) => `${STATE_LABEL[p.k]} ${fmtSpan(p.v)}`).join(", ")}>
        {total <= 0 ? (
          <span className="state-bar-seg" style={{ width: "100%", background: STATE_COLOR.none }} title="No data" />
        ) : (
          parts
            .filter((p) => p.v > 0)
            .map((p) => (
              <span
                key={p.k}
                className="state-bar-seg"
                style={{ width: `${(p.v / total) * 100}%`, background: STATE_COLOR[p.k] }}
                title={`${STATE_LABEL[p.k]}: ${fmtSpan(p.v)} (${((p.v / total) * 100).toFixed(1)}%)`}
              />
            ))
        )}
      </div>
      {showLegend && (
        <div className="report-legend">
          {parts.map((p) => (
            <span key={p.k}>
              <i style={{ background: STATE_COLOR[p.k] }} />
              {STATE_LABEL[p.k]} {fmtSpan(p.v)}
            </span>
          ))}
          {(seconds as { offline?: number }).offline ? (
            <span title="An end-user device was offline: no data, left out of the percentages">
              <i style={{ background: STATE_COLOR.offline }} />
              {STATE_LABEL.offline} {fmtSpan((seconds as { offline?: number }).offline ?? 0)}
            </span>
          ) : null}
        </div>
      )}
    </div>
  );
}

/** Tick labels for a time axis: times within two days, dates beyond. */
export function timeTicks(from: number, to: number, n = 6): { t: number; label: string }[] {
  const span = to - from;
  const out: { t: number; label: string }[] = [];
  for (let i = 0; i <= n; i++) {
    const t = from + (span * i) / n;
    const d = new Date(t);
    const label =
      span <= 2 * 86_400_000
        ? d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })
        : d.toLocaleDateString(undefined, { day: "numeric", month: "short" });
    out.push({ t, label });
  }
  return out;
}

/** Rule states over time as one band, with a time axis. */
export function StateTimeline({
  intervals,
  from,
  to,
  height = 16,
  axis = true,
}: {
  intervals: { from: string; to: string; state: string }[];
  from: number;
  to: number;
  height?: number;
  axis?: boolean;
}) {
  const span = Math.max(1, to - from);
  return (
    <div className="state-timeline">
      <div className="state-timeline-band" style={{ height }}>
        {intervals.map((iv, i) => {
          const a = Math.max(from, new Date(iv.from).getTime());
          const b = Math.min(to, new Date(iv.to).getTime());
          if (b <= a) return null;
          return (
            <span
              key={i}
              style={{ left: `${((a - from) / span) * 100}%`, width: `${((b - a) / span) * 100}%`, background: STATE_COLOR[iv.state] ?? STATE_COLOR.none }}
              title={`${STATE_LABEL[iv.state] ?? iv.state}: ${new Date(a).toLocaleString()} – ${new Date(b).toLocaleString()} (${fmtSpan((b - a) / 1000)})`}
            />
          );
        })}
      </div>
      {axis && (
        <div className="state-timeline-axis" aria-hidden="true">
          {timeTicks(from, to, 4).map((x, i) => (
            <span key={i}>{x.label}</span>
          ))}
        </div>
      )}
    </div>
  );
}

export interface TimeSeriesLine {
  label: string;
  color: string;
  points: { t: number; min: number; avg: number; max: number }[];
  /** Draw the min–max band behind the average line. */
  band?: boolean;
  dashed?: boolean;
}

/**
 * Line chart over time: the average per bucket as a line, optionally the
 * min–max band, and warning/critical threshold lines. Gaps in the data
 * (more than 1.5 buckets) break the line.
 */
export function TimeSeriesChart({
  lines,
  from,
  to,
  bucketS,
  warning,
  critical,
  fmt,
  yMax,
  height = 200,
  width = 1140,
  emptyText = "No data in this period",
}: {
  lines: TimeSeriesLine[];
  from: number;
  to: number;
  bucketS: number;
  warning?: number | null;
  critical?: number | null;
  fmt: (v: number) => string;
  /** Fixed axis maximum (100 for percentages); otherwise from the data. */
  yMax?: number;
  height?: number;
  width?: number;
  emptyText?: string;
}) {
  const CH = { w: width, h: height, l: 52, r: 14, t: 10, b: 22 };
  const pw = CH.w - CH.l - CH.r;
  const ph = CH.h - CH.t - CH.b;
  const peak = Math.max(
    0,
    ...lines.flatMap((l) => l.points.map((p) => (l.band ? p.max : p.avg))),
    warning ?? 0,
    critical ?? 0,
  );
  const max = yMax ?? niceMax(peak * 1.08);
  const span = Math.max(1, to - from);
  const x = (t: number) => CH.l + ((Math.min(Math.max(t, from), to) - from) / span) * pw;
  const y = (v: number) => CH.t + ph - (ph * Math.min(Math.max(v, 0), max)) / max;
  const gap = bucketS * 1500;
  const hasData = lines.some((l) => l.points.length > 0);
  const segments = (pts: TimeSeriesLine["points"]) => {
    const out: TimeSeriesLine["points"][] = [];
    let cur: TimeSeriesLine["points"] = [];
    pts.forEach((p, i) => {
      if (i > 0 && p.t - pts[i - 1].t > gap) {
        out.push(cur);
        cur = [];
      }
      cur.push(p);
    });
    if (cur.length) out.push(cur);
    return out;
  };
  // Points sit in the middle of their bucket.
  const mid = (t: number) => t + (bucketS * 1000) / 2;
  return (
    <>
      <svg viewBox={`0 0 ${CH.w} ${CH.h}`} className="report-svg" role="img" aria-label="Line chart over time">
        <g className="report-axes">
          {[0, 1, 2, 3, 4].map((i) => {
            const yy = CH.t + ph - (ph * i) / 4;
            return (
              <g key={i}>
                <line x1={CH.l} x2={CH.w - CH.r} y1={yy} y2={yy} />
                <text x={CH.l - 6} y={yy + 3} textAnchor="end">
                  {fmt((max * i) / 4)}
                </text>
              </g>
            );
          })}
          {timeTicks(from, to, 6).map((tk, i) => (
            <text key={i} x={x(tk.t)} y={CH.h - 6} textAnchor={i === 0 ? "start" : i === 6 ? "end" : "middle"}>
              {tk.label}
            </text>
          ))}
        </g>
        {!hasData && (
          <text x={CH.w / 2} y={CH.h / 2} textAnchor="middle" className="report-svg-empty">
            {emptyText}
          </text>
        )}
        {lines.map((l) =>
          segments(l.points).map((seg, si) => {
            const line = seg.map((p, i) => `${i ? "L" : "M"}${x(mid(p.t)).toFixed(1)},${y(p.avg).toFixed(1)}`).join("");
            const band =
              l.band && seg.length > 1
                ? seg.map((p, i) => `${i ? "L" : "M"}${x(mid(p.t)).toFixed(1)},${y(p.max).toFixed(1)}`).join("") +
                  [...seg].reverse().map((p) => `L${x(mid(p.t)).toFixed(1)},${y(p.min).toFixed(1)}`).join("") +
                  "Z"
                : null;
            return (
              <g key={`${l.label}-${si}`}>
                {band && <path d={band} fill={l.color} opacity={0.14} />}
                <path
                  d={line}
                  fill="none"
                  stroke={l.color}
                  strokeWidth={l.dashed ? 1.4 : 1.8}
                  strokeDasharray={l.dashed ? "3 4" : undefined}
                  strokeLinejoin="round"
                  strokeLinecap="round"
                />
                {seg.length === 1 && <circle cx={x(mid(seg[0].t))} cy={y(seg[0].avg)} r={2.4} fill={l.color} />}
              </g>
            );
          }),
        )}
        {[
          { v: warning, c: "var(--warn)", label: "warning" },
          { v: critical, c: "var(--error)", label: "critical" },
        ].map((th) =>
          th.v == null || th.v > max ? null : (
            <g key={th.label} className="report-threshold">
              <line x1={CH.l} x2={CH.w - CH.r} y1={y(th.v)} y2={y(th.v)} stroke={th.c} strokeWidth={1.2} strokeDasharray="6 4" />
              <text
                x={CH.w - CH.r - 2}
                y={y(th.v) - 4}
                textAnchor="end"
                fill={th.c}
                fontSize={10}
                stroke="var(--surface)"
                strokeWidth={4}
                strokeLinejoin="round"
                paintOrder="stroke"
              >
                {th.label} {fmt(th.v)}
              </text>
            </g>
          ),
        )}
      </svg>
      {lines.length > 0 && (
        <div className="report-legend">
          {lines.map((l) => (
            <span key={l.label}>
              <i style={{ background: l.color }} />
              {l.label}
            </span>
          ))}
          {lines.some((l) => l.band) && <span className="muted">shaded: min–max per bucket</span>}
        </div>
      )}
    </>
  );
}

/** A round axis maximum at or above v (four gridlines). */
function niceMax(v: number): number {
  if (!(v > 0)) return 1;
  const raw = v / 4;
  const p = Math.pow(10, Math.floor(Math.log10(raw)));
  for (const m of [1, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) if (m * p >= raw) return m * p * 4;
  return 40 * p;
}
