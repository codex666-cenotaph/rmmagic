import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import type { CloudSummary } from "../../api/client";

// Server load as three spike charts (CPU, memory, disk). Every server is
// its own line; a dashed line is the average across servers.

type Metric = CloudSummary["server_metrics"][number];
type Key = "cpu" | "mem" | "disk";

const SERIES_COLORS = [
  "var(--accent)",
  "var(--chart-2)",
  "var(--chart-4)",
  "var(--chart-5)",
  "var(--chart-6)",
  "var(--chart-3)",
];
const AVG_COLOR = "var(--text)";

const BUCKET_MS = 60_000; // agents report every 60s
const BUCKETS = 60; // one hour
const W = 1000;
const H = 120;

const CHARTS: { key: Key; title: string }[] = [
  { key: "cpu", title: "CPU" },
  { key: "mem", title: "Memory" },
  { key: "disk", title: "Disk" },
];

type Grid = (number | null)[];

/** Averages a server's samples into fixed one-minute buckets so servers
 * line up on the same time axis. */
function bucketize(m: Metric, key: Key, start: number): Grid {
  const sum = new Array<number>(BUCKETS).fill(0);
  const n = new Array<number>(BUCKETS).fill(0);
  for (const p of m.history ?? []) {
    const v = p[key];
    if (v == null) continue;
    const i = Math.floor((Date.parse(p.ts) - start) / BUCKET_MS);
    if (i < 0 || i >= BUCKETS) continue;
    sum[i] += v;
    n[i] += 1;
  }
  return sum.map((s, i) => (n[i] ? s / n[i] : null));
}

function average(grids: Grid[]): Grid {
  return Array.from({ length: BUCKETS }, (_, i) => {
    let s = 0;
    let c = 0;
    for (const g of grids) {
      const v = g[i];
      if (v != null) {
        s += v;
        c += 1;
      }
    }
    return c ? s / c : null;
  });
}

const xAt = (i: number) => (i / (BUCKETS - 1)) * W;
const yAt = (v: number) => H - (Math.min(Math.max(v, 0), 100) / 100) * H;

/** SVG path that breaks at missing buckets. An isolated point becomes a
 * zero-length segment, drawn as a dot by the round line cap. */
function toPath(g: Grid): string {
  let d = "";
  let open = false;
  g.forEach((v, i) => {
    if (v == null) {
      open = false;
      return;
    }
    const pt = `${xAt(i).toFixed(1)} ${yAt(v).toFixed(1)}`;
    const nextMissing = i + 1 >= BUCKETS || g[i + 1] == null;
    if (!open) {
      d += `M${pt}`;
      if (nextMissing) d += "h0.01";
      open = true;
    } else d += `L${pt}`;
  });
  return d;
}

const last = (g: Grid) => {
  for (let i = g.length - 1; i >= 0; i--) if (g[i] != null) return g[i];
  return null;
};

const fmt = (v: number | null) => (v == null ? "—" : `${Math.round(v)}%`);

export function LoadSpikeCharts({ metrics }: { metrics: Metric[] }) {
  const [focus, setFocus] = useState<string | null>(null);
  const [hover, setHover] = useState<number | null>(null);
  const [hoverChart, setHoverChart] = useState<Key | null>(null);

  const { start, data } = useMemo(() => {
    // Align the window to whole minutes; recomputed on each refetch.
    const start = (Math.floor(Date.now() / BUCKET_MS) - (BUCKETS - 1)) * BUCKET_MS;
    const data = CHARTS.map((c) => {
      const series = metrics.map((m, idx) => ({
        id: m.server_id,
        name: m.server_name,
        color: SERIES_COLORS[idx % SERIES_COLORS.length],
        grid: bucketize(m, c.key, start),
      }));
      const avg = average(series.map((s) => s.grid));
      return { ...c, series, avg, hasData: avg.some((v) => v != null) };
    });
    return { start, data };
  }, [metrics]);

  const colorOf = (idx: number) => SERIES_COLORS[idx % SERIES_COLORS.length];

  return (
    <div className="cl-load">
      <div className="cl-legend" onMouseLeave={() => setFocus(null)}>
        {metrics.map((m, idx) => (
          <Link
            key={m.server_id}
            to={`/cloud/servers/${m.server_id}`}
            className="cl-legend-item ud-mono"
            onMouseEnter={() => setFocus(m.server_id)}
            onFocus={() => setFocus(m.server_id)}
            onBlur={() => setFocus(null)}
            title={`${m.server_name} · ${m.tenant_count} tenant${m.tenant_count === 1 ? "" : "s"} · ${m.docker_containers ?? "—"} containers`}
          >
            <span className="cl-swatch" style={{ background: colorOf(idx) }} />
            {m.server_name}
          </Link>
        ))}
        <span className="cl-legend-item">
          <span className="cl-swatch cl-swatch-avg" />
          Average
        </span>
      </div>

      {data.map((c) => {
        const avgNow = last(c.avg);
        return (
          <div key={c.key} className="cl-chart">
            <div className="cl-chart-head">
              <span className="cl-chart-title">{c.title}</span>
              <span className="ud-dim ud-num" style={{ fontSize: 12 }}>
                avg <strong style={{ color: "var(--text)" }}>{fmt(avgNow)}</strong>
              </span>
            </div>
            <div className="cl-chart-body">
              <div className="cl-axis" aria-hidden="true">
                <span>100</span>
                <span>50</span>
                <span>0</span>
              </div>
              <div
                className="cl-plot"
                onMouseMove={(e) => {
                  const r = e.currentTarget.getBoundingClientRect();
                  const f = (e.clientX - r.left) / r.width;
                  setHover(Math.min(BUCKETS - 1, Math.max(0, Math.round(f * (BUCKETS - 1)))));
                  setHoverChart(c.key);
                }}
                onMouseLeave={() => {
                  setHover(null);
                  setHoverChart(null);
                }}
              >
                <svg
                  viewBox={`0 0 ${W} ${H}`}
                  preserveAspectRatio="none"
                  role="img"
                  aria-label={`${c.title} per server over the last hour; average now ${fmt(avgNow)}`}
                >
                  {[0, H / 2, H].map((y) => (
                    <line
                      key={y}
                      x1="0"
                      x2={W}
                      y1={y}
                      y2={y}
                      vectorEffect="non-scaling-stroke"
                      style={{ stroke: "var(--border-soft)" }}
                    />
                  ))}
                  {c.series.map((s) => (
                    <path
                      key={s.id}
                      d={toPath(s.grid)}
                      fill="none"
                      vectorEffect="non-scaling-stroke"
                      strokeWidth={focus === s.id ? 2.4 : 1.5}
                      strokeLinejoin="round"
                      strokeLinecap="round"
                      style={{
                        stroke: s.color,
                        opacity: focus && focus !== s.id ? 0.18 : 0.9,
                        transition: "opacity 120ms",
                      }}
                    />
                  ))}
                  <path
                    d={toPath(c.avg)}
                    fill="none"
                    vectorEffect="non-scaling-stroke"
                    strokeWidth="2"
                    strokeDasharray="6 4"
                    strokeLinecap="round"
                    style={{ stroke: AVG_COLOR, opacity: focus ? 0.35 : 0.85 }}
                  />
                  {hover != null && (
                    <line
                      x1={xAt(hover)}
                      x2={xAt(hover)}
                      y1="0"
                      y2={H}
                      vectorEffect="non-scaling-stroke"
                      style={{ stroke: "var(--border-strong)" }}
                    />
                  )}
                </svg>
                {!c.hasData && <div className="ud-empty-chart">No samples in the last hour.</div>}
                {hover != null && hoverChart === c.key && c.hasData && (
                  <div
                    className="cl-tip"
                    style={
                      hover > BUCKETS / 2
                        ? { right: `${100 - (hover / (BUCKETS - 1)) * 100}%`, marginRight: 8 }
                        : { left: `${(hover / (BUCKETS - 1)) * 100}%`, marginLeft: 8 }
                    }
                  >
                    <div className="ud-faint">
                      {new Date(start + hover * BUCKET_MS).toLocaleTimeString(undefined, {
                        hour: "2-digit",
                        minute: "2-digit",
                      })}
                    </div>
                    {c.series.map((s) => (
                      <div key={s.id} className="cl-tip-row">
                        <span className="cl-swatch" style={{ background: s.color }} />
                        <span className="ud-mono cl-tip-name">{s.name}</span>
                        <span className="ud-num">{fmt(s.grid[hover])}</span>
                      </div>
                    ))}
                    <div className="cl-tip-row" style={{ fontWeight: 600 }}>
                      <span className="cl-swatch cl-swatch-avg" />
                      <span className="cl-tip-name">Average</span>
                      <span className="ud-num">{fmt(c.avg[hover])}</span>
                    </div>
                  </div>
                )}
              </div>
            </div>
          </div>
        );
      })}
      <div className="cl-xaxis ud-faint" aria-hidden="true">
        <span>60 min ago</span>
        <span>30 min</span>
        <span>now</span>
      </div>
    </div>
  );
}
