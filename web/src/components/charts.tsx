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
