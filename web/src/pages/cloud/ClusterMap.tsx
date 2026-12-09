import { KeyboardEvent, ReactNode, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import * as api from "../../api/client";
import { ErrorText } from "../../components/ui";

/*
 * A schematic of one cluster: the internet, the edge (public IP + NAT), the
 * proxies in the DMZ (with the floating IP), the backend hosts and their
 * tenants. Hosts with many tenants show them as groups (by template or by
 * status); click a group to open it.
 */

type Grouping = "auto" | "template" | "status" | "none";
const GROUPING_LABEL: Record<Grouping, string> = {
  auto: "Auto",
  template: "By template",
  status: "By status",
  none: "Every tenant",
};
/** Auto mode shows a host's tenants one by one up to this many. */
const AUTO_LIMIT = 6;
/** An open group lists this many members, then links to the tenants page. */
const OPEN_LIMIT = 10;

type Tone = "ok" | "busy" | "error" | "off";
const TONE_LABEL: Record<Tone, string> = { ok: "running", busy: "busy", error: "error", off: "stopped" };

function tenantTone(t: api.CloudTenant): Tone {
  if (t.status === "error" || (t.status === "running" && t.health && !t.health.healthy)) return "error";
  if (t.status === "running") return "ok";
  if (t.status === "stopped") return "off";
  return "busy";
}

function serverTone(s: api.CloudServer | undefined): Tone {
  if (!s) return "off";
  if (s.status === "online") return "ok";
  if (s.status === "offline") return "error";
  return "off";
}

/** Truncates to fit a box (the SVG doesn't wrap text). */
function clip(s: string, n: number) {
  return s.length > n ? `${s.slice(0, n - 1)}…` : s;
}

// Layout (SVG user units; the drawing scales to the card's width).
const W = 1180;
const TOP = 58;
const COL = {
  inet: { x: 16, w: 150 },
  edge: { x: 196, w: 184 },
  proxy: { x: 428, w: 196 },
  host: { x: 686, w: 210 },
  tenant: { x: 944, w: 220 },
};
const BUS_X = 658;
const TREE_X = 920;
const HOST_H = 76;
const PROXY_H = 76;
const ITEM_H = 30;
const ITEM_GAP = 6;
const ROW_GAP = 22;

type Item =
  | { kind: "tenant"; key: string; tenant: api.CloudTenant; indent: boolean }
  | { kind: "group"; key: string; label: string; tenants: api.CloudTenant[]; open: boolean }
  | { kind: "more"; key: string; count: number; serverId: string }
  | { kind: "empty"; key: string };

interface HostRow {
  server: api.CloudServer;
  alsoProxy: boolean;
  items: Item[];
  y: number;
  h: number;
}

function groupKey(t: api.CloudTenant, by: "template" | "status") {
  return by === "template" ? (t.template_name ?? "No template") : TONE_LABEL[tenantTone(t)];
}

function hostItems(
  server: api.CloudServer,
  tenants: api.CloudTenant[],
  grouping: Grouping,
  open: Set<string>,
): Item[] {
  if (tenants.length === 0) return [{ kind: "empty", key: `${server.id}|empty` }];
  const rank: Record<Tone, number> = { error: 0, busy: 1, off: 2, ok: 3 };
  // Problems first, then by name (cust2 before cust10).
  const sorted = [...tenants].sort(
    (a, b) =>
      rank[tenantTone(a)] - rank[tenantTone(b)] || a.name.localeCompare(b.name, undefined, { numeric: true }),
  );
  const by = grouping === "status" ? "status" : grouping === "template" ? "template" : null;
  if (grouping === "none" || (grouping === "auto" && tenants.length <= AUTO_LIMIT)) {
    return sorted.map((t) => ({ kind: "tenant", key: t.id, tenant: t, indent: false }));
  }
  const groups = new Map<string, api.CloudTenant[]>();
  for (const t of sorted) {
    const k = groupKey(t, by ?? "template");
    groups.set(k, [...(groups.get(k) ?? []), t]);
  }
  const items: Item[] = [];
  for (const [label, members] of [...groups].sort((a, b) => b[1].length - a[1].length || a[0].localeCompare(b[0]))) {
    if (members.length === 1) {
      items.push({ kind: "tenant", key: members[0].id, tenant: members[0], indent: false });
      continue;
    }
    const key = `${server.id}|${label}`;
    const isOpen = open.has(key);
    items.push({ kind: "group", key, label, tenants: members, open: isOpen });
    if (isOpen) {
      for (const t of members.slice(0, OPEN_LIMIT)) items.push({ kind: "tenant", key: t.id, tenant: t, indent: true });
      if (members.length > OPEN_LIMIT) {
        items.push({ kind: "more", key: `${key}|more`, count: members.length - OPEN_LIMIT, serverId: server.id });
      }
    }
  }
  return items;
}

function itemsHeight(items: Item[]) {
  return items.length * (ITEM_H + ITEM_GAP) - ITEM_GAP;
}

function onActivate(fn: () => void) {
  return (e: KeyboardEvent) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      fn();
    }
  };
}

/** A clickable SVG group (link or toggle), reachable by keyboard. */
function Hit({ label, onClick, children }: { label: string; onClick: () => void; children: ReactNode }) {
  return (
    <g
      className="cmap-hit"
      role="link"
      tabIndex={0}
      aria-label={label}
      onClick={onClick}
      onKeyDown={onActivate(onClick)}
    >
      {children}
    </g>
  );
}

/** Running / busy / error / stopped counts as a stacked bar. */
function ToneBar({ tenants, x, y, w }: { tenants: api.CloudTenant[]; x: number; y: number; w: number }) {
  const counts: Record<Tone, number> = { ok: 0, busy: 0, error: 0, off: 0 };
  for (const t of tenants) counts[tenantTone(t)]++;
  let cx = x;
  return (
    <g>
      <rect className="cmap-track" x={x} y={y} width={w} height={4} rx={2} />
      {(["ok", "busy", "error", "off"] as Tone[]).map((tone) => {
        if (!counts[tone]) return null;
        const seg = (counts[tone] / tenants.length) * w;
        const r = <rect key={tone} className={`cmap-fill-${tone}`} x={cx} y={y} width={seg} height={4} />;
        cx += seg;
        return r;
      })}
    </g>
  );
}

export function ClusterMap({
  cluster: c,
  servers,
  domains,
}: {
  cluster: api.CloudCluster;
  servers: api.CloudServer[];
  domains: api.CloudClusterDomain[];
}) {
  const navigate = useNavigate();
  const [grouping, setGrouping] = useState<Grouping>("auto");
  const [open, setOpen] = useState<Set<string>>(new Set());
  const tenantsQ = useQuery({
    queryKey: ["cloud-tenants"],
    queryFn: () => api.listCloudTenants(),
    refetchInterval: 15_000,
  });

  const byServer = useMemo(() => {
    const ids = new Set(servers.map((s) => s.id));
    const m = new Map<string, api.CloudTenant[]>();
    for (const t of tenantsQ.data?.tenants ?? []) {
      if (!ids.has(t.server_id) || t.status === "deprovisioned") continue;
      m.set(t.server_id, [...(m.get(t.server_id) ?? []), t]);
    }
    return m;
  }, [tenantsQ.data, servers]);

  const hostnames = useMemo(() => {
    const m = new Map<string, string[]>();
    for (const d of domains) m.set(d.tenant_id, [...(m.get(d.tenant_id) ?? []), d.hostname]);
    return m;
  }, [domains]);

  const serverById = new Map(servers.map((s) => [s.id, s]));
  const proxyIds = new Set(c.proxies.map((p) => p.server_id));
  const addr = (s: api.CloudServer | undefined) => (s ? s.private_address || s.public_host || s.hostname : "");

  // Hosts: every member that isn't a proxy, plus proxies that still host tenants.
  const hostServers = servers
    .filter((s) => !proxyIds.has(s.id) || (byServer.get(s.id)?.length ?? 0) > 0)
    .sort((a, b) => a.name.localeCompare(b.name));
  let y = TOP;
  const rows: HostRow[] = hostServers.map((s) => {
    const items = hostItems(s, byServer.get(s.id) ?? [], grouping, open);
    const h = Math.max(HOST_H, itemsHeight(items));
    const row = { server: s, alsoProxy: proxyIds.has(s.id), items, y, h };
    y += h + ROW_GAP;
    return row;
  });
  const hostsBottom = rows.length ? y - ROW_GAP : TOP + HOST_H;

  const vip = c.proxy_vip;
  const vipH = vip ? 34 : 0;
  const proxyCount = Math.max(c.proxies.length, 1);
  const proxiesH = vipH + (vip ? 26 : 0) + proxyCount * PROXY_H + (proxyCount - 1) * 16;
  const height = Math.max(hostsBottom, TOP + proxiesH, TOP + 200) + 26;
  const mid = (TOP + height - 26) / 2;
  const proxyTop = Math.max(TOP, mid - proxiesH / 2);
  const vipY = proxyTop;
  const firstProxyY = proxyTop + (vip ? vipH + 26 : 0);
  const proxyY = (i: number) => firstProxyY + i * (PROXY_H + 16);
  const edgeH = 86;
  const edgeY = mid - edgeH / 2;
  const primary = c.proxies[0];
  const target = vip || addr(serverById.get(primary?.server_id ?? "")) || "no proxy";
  const tenantTotal = [...byServer.values()].reduce((n, l) => n + l.length, 0);

  const toggle = (key: string) =>
    setOpen((cur) => {
      const next = new Set(cur);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  const allGroups = rows.flatMap((r) => r.items.filter((i) => i.kind === "group").map((i) => i.key));
  const plan = c.network_plan;
  const seg = (name: string, s?: api.NetworkSegment | null) =>
    s ? `${name} · VLAN ${s.vlan} · ${s.cidr}` : name;

  // Connector endpoints.
  const edgeOut = { x: COL.edge.x + COL.edge.w, y: mid };
  const proxyIn = (i: number) => ({ x: COL.proxy.x, y: proxyY(i) + PROXY_H / 2 });
  const busTop = Math.min(...rows.map((r) => r.y + HOST_H / 2), ...c.proxies.map((_, i) => proxyIn(i).y));
  const busBottom = Math.max(...rows.map((r) => r.y + HOST_H / 2), ...c.proxies.map((_, i) => proxyIn(i).y));

  return (
    <>
      <div className="toolbar">
        <span className="muted toolbar-count">
          {c.proxies.length} prox{c.proxies.length === 1 ? "y" : "ies"} · {rows.length} host
          {rows.length === 1 ? "" : "s"} · {tenantTotal} tenant{tenantTotal === 1 ? "" : "s"}
        </span>
        <div className="toolbar-right" style={{ marginLeft: "auto", display: "flex", gap: 8, alignItems: "center" }}>
          <label className="muted" htmlFor="cmap-grouping">
            Tenants
          </label>
          <select id="cmap-grouping" value={grouping} onChange={(e) => setGrouping(e.target.value as Grouping)}>
            {(Object.keys(GROUPING_LABEL) as Grouping[]).map((g) => (
              <option key={g} value={g}>
                {GROUPING_LABEL[g]}
              </option>
            ))}
          </select>
          {allGroups.length > 0 && (
            <button
              type="button"
              onClick={() => setOpen(open.size ? new Set() : new Set(allGroups))}
              title={open.size ? "Collapse every group" : "Open every group"}
            >
              {open.size ? "Collapse all" : "Expand all"}
            </button>
          )}
        </div>
      </div>
      <ErrorText error={tenantsQ.error} />

      <div className="card cmap-card">
        <div className="cmap-scroll">
          <svg
            className="cmap"
            viewBox={`0 0 ${W} ${height}`}
            role="img"
            aria-label={`Schematic of cluster ${c.name}`}
            style={{ minWidth: 900 }}
          >
            <defs>
              <marker id="cmap-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto">
                <path d="M0,0 L10,5 L0,10 z" className="cmap-arrowhead" />
              </marker>
            </defs>

            {/* Zones */}
            <rect className="cmap-zone cmap-zone-dmz" x={404} y={10} width={244} height={height - 20} rx={12} />
            <rect className="cmap-zone cmap-zone-backend" x={668} y={10} width={W - 676} height={height - 20} rx={12} />
            <text className="cmap-zone-label" x={COL.inet.x} y={32}>
              Internet
            </text>
            <text className="cmap-zone-label" x={COL.edge.x} y={32}>
              Edge firewall / NAT
            </text>
            <text className="cmap-zone-label" x={418} y={32}>
              {clip(seg("DMZ", plan?.dmz), 32)}
            </text>
            <text className="cmap-zone-label" x={682} y={32}>
              {clip(seg("Backend", plan?.backend), 60)}
            </text>

            {/* Internet */}
            <g>
              <rect className="cmap-box cmap-inet" x={COL.inet.x} y={mid - 46} width={COL.inet.w} height={92} rx={46} />
              <text className="cmap-title" x={COL.inet.x + COL.inet.w / 2} y={mid - 12} textAnchor="middle">
                Internet
              </text>
              <text className="cmap-mono" x={COL.inet.x + COL.inet.w / 2} y={mid + 6} textAnchor="middle">
                {clip(`*.${c.base_domain}`, 20)}
              </text>
              <text className="cmap-sub" x={COL.inet.x + COL.inet.w / 2} y={mid + 23} textAnchor="middle">
                {domains.length} host name{domains.length === 1 ? "" : "s"}
              </text>
            </g>
            <line className="cmap-link" x1={COL.inet.x + COL.inet.w} y1={mid} x2={COL.edge.x} y2={mid} markerEnd="url(#cmap-arrow)" />

            {/* Edge */}
            <g>
              <title>{`Forward ${c.public_ip} ports 80 and 443 to ${target}`}</title>
              <rect className="cmap-box" x={COL.edge.x} y={edgeY} width={COL.edge.w} height={edgeH} rx={8} />
              <text className="cmap-label" x={COL.edge.x + 12} y={edgeY + 20}>
                Public IP
              </text>
              <text className="cmap-title cmap-mono-strong" x={COL.edge.x + 12} y={edgeY + 40}>
                {clip(c.public_ip || "—", 22)}
              </text>
              <text className="cmap-sub" x={COL.edge.x + 12} y={edgeY + 58}>
                :80, :443 forwarded to
              </text>
              <text className="cmap-mono" x={COL.edge.x + 12} y={edgeY + 74}>
                {clip(target, 24)}
              </text>
            </g>

            {/* Floating IP and proxies */}
            {vip && (
              <g>
                <title>{`Floating IP (VRRP${c.vrrp_id ? ` ${c.vrrp_id}` : ""}), held by the active proxy`}</title>
                <rect className="cmap-pill" x={COL.proxy.x + 18} y={vipY} width={COL.proxy.w - 36} height={vipH} rx={vipH / 2} />
                <text className="cmap-mono-strong" x={COL.proxy.x + COL.proxy.w / 2} y={vipY + 21} textAnchor="middle">
                  VIP {clip(vip, 18)}
                </text>
              </g>
            )}
            {vip ? (
              <>
                <path
                  className="cmap-link"
                  d={`M${edgeOut.x},${edgeOut.y} C${edgeOut.x + 30},${edgeOut.y} ${COL.proxy.x - 20},${vipY + vipH / 2} ${COL.proxy.x + 18},${vipY + vipH / 2}`}
                  fill="none"
                  markerEnd="url(#cmap-arrow)"
                />
                {/* the VIP sits on the active proxy */}
                {(() => {
                  const ai = c.proxies.findIndex((p) => p.server_id === c.active_proxy_id);
                  if (ai < 0) return null;
                  const cx = COL.proxy.x + COL.proxy.w / 2;
                  if (ai === 0) {
                    return <line className="cmap-link cmap-link-active" x1={cx} y1={vipY + vipH} x2={cx} y2={proxyY(0)} />;
                  }
                  const gx = COL.proxy.x - 12;
                  const ay = proxyY(ai) + PROXY_H / 2;
                  return (
                    <path
                      className="cmap-link cmap-link-active"
                      d={`M${COL.proxy.x + 18},${vipY + vipH / 2} H${gx} V${ay} H${COL.proxy.x}`}
                      fill="none"
                    />
                  );
                })()}
                {/* VRRP between the proxies */}
                {c.proxies.slice(1).map((p, i) => (
                  <g key={p.server_id}>
                    <line
                      className="cmap-link cmap-link-standby"
                      x1={COL.proxy.x + COL.proxy.w / 2}
                      y1={proxyY(i) + PROXY_H}
                      x2={COL.proxy.x + COL.proxy.w / 2}
                      y2={proxyY(i + 1)}
                    />
                    <text className="cmap-sub" x={COL.proxy.x + COL.proxy.w / 2 + 8} y={proxyY(i + 1) - 4}>
                      VRRP
                    </text>
                  </g>
                ))}
              </>
            ) : (
              c.proxies.length > 0 && (
                <path
                  className="cmap-link cmap-link-active"
                  d={`M${edgeOut.x},${edgeOut.y} C${edgeOut.x + 30},${edgeOut.y} ${COL.proxy.x - 30},${proxyIn(0).y} ${COL.proxy.x},${proxyIn(0).y}`}
                  fill="none"
                  markerEnd="url(#cmap-arrow)"
                />
              )
            )}
            {c.proxies.length === 0 && (
              <g>
                <rect className="cmap-box cmap-empty" x={COL.proxy.x} y={proxyY(0)} width={COL.proxy.w} height={PROXY_H} rx={8} />
                <text className="cmap-sub" x={COL.proxy.x + COL.proxy.w / 2} y={proxyY(0) + 42} textAnchor="middle">
                  No proxy yet
                </text>
              </g>
            )}
            {c.proxies.map((p, i) => {
              const s = serverById.get(p.server_id);
              const active = vip ? p.server_id === c.active_proxy_id : i === 0;
              const tone: Tone =
                serverTone(s) === "error" || p.status === "error" ? "error" : p.status === "pending" ? "busy" : "ok";
              const role = vip ? (active ? "active · holds VIP" : `standby ${i === 0 ? "(primary)" : `#${i + 1}`}`) : "proxy";
              const py = proxyY(i);
              return (
                <Hit key={p.server_id} label={`Proxy ${p.server_name}`} onClick={() => navigate(`/cloud/servers/${p.server_id}`)}>
                  <title>{`${p.server_name}: ${p.status.replace("_", " ")}${p.caddy_version ? `, Caddy ${p.caddy_version}` : ""}${p.error ? ` (${p.error})` : ""}`}</title>
                  <rect className={`cmap-box ${active ? "cmap-active" : ""}`} x={COL.proxy.x} y={py} width={COL.proxy.w} height={PROXY_H} rx={8} />
                  <circle className={`cmap-dot-${tone}`} cx={COL.proxy.x + 16} cy={py + 19} r={4.5} />
                  <text className="cmap-title" x={COL.proxy.x + 28} y={py + 24}>
                    {clip(p.server_name, 20)}
                  </text>
                  <text className="cmap-mono" x={COL.proxy.x + 12} y={py + 44}>
                    {clip(addr(s) || "—", 24)}
                  </text>
                  <text className={`cmap-sub ${active ? "cmap-accent" : ""}`} x={COL.proxy.x + 12} y={py + 63}>
                    Caddy · {role}
                  </text>
                </Hit>
              );
            })}

            {/* Proxies → backend bus → hosts */}
            {c.proxies.length > 0 && rows.length > 0 && (
              <>
                {c.proxies.map((p, i) => {
                  const active = vip ? p.server_id === c.active_proxy_id : i === 0;
                  return (
                    <line
                      key={p.server_id}
                      className={active ? "cmap-link cmap-link-active" : "cmap-link cmap-link-standby"}
                      x1={COL.proxy.x + COL.proxy.w}
                      y1={proxyIn(i).y}
                      x2={BUS_X}
                      y2={proxyIn(i).y}
                    />
                  );
                })}
                <line className="cmap-bus" x1={BUS_X} y1={busTop} x2={BUS_X} y2={busBottom} />
                {rows.map((r) => (
                  <line
                    key={r.server.id}
                    className="cmap-link"
                    x1={BUS_X}
                    y1={r.y + HOST_H / 2}
                    x2={COL.host.x}
                    y2={r.y + HOST_H / 2}
                    markerEnd="url(#cmap-arrow)"
                  />
                ))}
              </>
            )}

            {rows.length === 0 && (
              <text className="cmap-sub" x={COL.host.x + 12} y={TOP + 40}>
                No servers host tenants yet.
              </text>
            )}

            {/* Hosts and their tenants */}
            {rows.map((r) => {
              const s = r.server;
              const list = byServer.get(s.id) ?? [];
              const hy = r.y;
              const fw = c.host_firewall ? ` · firewall ${s.firewall_status.replace("_", " ")}` : "";
              const itemY = (i: number) => r.y + i * (ITEM_H + ITEM_GAP);
              const lastY = itemY(r.items.length - 1) + ITEM_H / 2;
              return (
                <g key={s.id}>
                  <Hit label={`Server ${s.name}`} onClick={() => navigate(`/cloud/servers/${s.id}`)}>
                    <title>{`${s.name} (${s.status})${fw}${s.last_error ? `\n${s.last_error}` : ""}`}</title>
                    <rect className="cmap-box" x={COL.host.x} y={hy} width={COL.host.w} height={HOST_H} rx={8} />
                    <circle className={`cmap-dot-${serverTone(s)}`} cx={COL.host.x + 16} cy={hy + 19} r={4.5} />
                    <text className="cmap-title" x={COL.host.x + 28} y={hy + 24}>
                      {clip(s.name, 22)}
                    </text>
                    <text className="cmap-mono" x={COL.host.x + 12} y={hy + 44}>
                      {clip(addr(s), 26)}
                    </text>
                    <text className="cmap-sub" x={COL.host.x + 12} y={hy + 63}>
                      {list.length} tenant{list.length === 1 ? "" : "s"}
                      {r.alsoProxy ? " · also proxy" : ""}
                      {c.host_firewall && s.firewall_status !== "in_sync" ? " · fw " + s.firewall_status.replace("_", " ") : ""}
                    </text>
                  </Hit>

                  {/* tree from host to its tenants */}
                  <line className="cmap-tree" x1={COL.host.x + COL.host.w} y1={hy + HOST_H / 2} x2={TREE_X} y2={hy + HOST_H / 2} />
                  <line
                    className="cmap-tree"
                    x1={TREE_X}
                    y1={Math.min(hy + HOST_H / 2, itemY(0) + ITEM_H / 2)}
                    x2={TREE_X}
                    y2={Math.max(hy + HOST_H / 2, lastY)}
                  />
                  {r.items.map((it, i) => {
                    const iy = itemY(i);
                    const x = COL.tenant.x + (it.kind === "tenant" && it.indent ? 16 : 0);
                    const w = COL.tenant.w - (x - COL.tenant.x);
                    const branch = (
                      <line key={`${it.key}-b`} className="cmap-tree" x1={TREE_X} y1={iy + ITEM_H / 2} x2={x} y2={iy + ITEM_H / 2} />
                    );
                    if (it.kind === "empty") {
                      return (
                        <g key={it.key}>
                          {branch}
                          <rect className="cmap-item cmap-empty" x={x} y={iy} width={w} height={ITEM_H} rx={6} />
                          <text className="cmap-sub" x={x + 10} y={iy + 19}>
                            No tenants
                          </text>
                        </g>
                      );
                    }
                    if (it.kind === "more") {
                      return (
                        <Hit
                          key={it.key}
                          label={`${it.count} more tenants`}
                          onClick={() => navigate(`/cloud/servers/${it.serverId}`)}
                        >
                          {branch}
                          <rect className="cmap-item cmap-empty" x={x + 16} y={iy} width={w - 16} height={ITEM_H} rx={6} />
                          <text className="cmap-sub cmap-accent" x={x + 26} y={iy + 19}>
                            +{it.count} more · open the server
                          </text>
                        </Hit>
                      );
                    }
                    if (it.kind === "group") {
                      const errs = it.tenants.filter((t) => tenantTone(t) === "error").length;
                      return (
                        <Hit
                          key={it.key}
                          label={`${it.open ? "Collapse" : "Expand"} ${it.label}, ${it.tenants.length} tenants`}
                          onClick={() => toggle(it.key)}
                        >
                          <title>{`${it.label}: ${it.tenants.length} tenants${errs ? `, ${errs} with errors` : ""}. Click to ${it.open ? "collapse" : "expand"}.`}</title>
                          {branch}
                          {/* stacked cards hint at a group */}
                          {!it.open && <rect className="cmap-item cmap-stack" x={x + 6} y={iy - 4} width={w - 12} height={ITEM_H} rx={6} />}
                          <rect className={`cmap-item cmap-group ${errs ? "cmap-has-error" : ""}`} x={x} y={iy} width={w} height={ITEM_H} rx={6} />
                          <text className="cmap-chev" x={x + 10} y={iy + 19}>
                            {it.open ? "▾" : "▸"}
                          </text>
                          <text className="cmap-item-title" x={x + 24} y={iy + 17}>
                            {clip(it.label, 19)}
                          </text>
                          <text className="cmap-count" x={x + w - 10} y={iy + 17} textAnchor="end">
                            ×{it.tenants.length}
                          </text>
                          <ToneBar tenants={it.tenants} x={x + 24} y={iy + 22} w={w - 34} />
                        </Hit>
                      );
                    }
                    const t = it.tenant;
                    const names = hostnames.get(t.id) ?? [];
                    const tone = tenantTone(t);
                    return (
                      <Hit
                        key={it.key}
                        label={`Tenant ${t.display_name || t.name}`}
                        onClick={() => navigate(`/cloud/tenants?focus=${encodeURIComponent(t.id)}`)}
                      >
                        <title>
                          {`${t.display_name || t.name} (${t.status})${t.template_name ? `\n${t.template_name}` : ""}${names.length ? `\n${names.join("\n")}` : ""}`}
                        </title>
                        {branch}
                        <rect className={`cmap-item ${tone === "error" ? "cmap-has-error" : ""}`} x={x} y={iy} width={w} height={ITEM_H} rx={6} />
                        <circle className={`cmap-dot-${tone}`} cx={x + 12} cy={iy + ITEM_H / 2} r={4} />
                        <text className="cmap-item-title" x={x + 24} y={iy + 19}>
                          {clip(t.name, it.indent ? 18 : 20)}
                        </text>
                        {names.length > 0 && (
                          <text className="cmap-count" x={x + w - 10} y={iy + 19} textAnchor="end">
                            {names.length} url{names.length === 1 ? "" : "s"}
                          </text>
                        )}
                      </Hit>
                    );
                  })}
                </g>
              );
            })}
          </svg>
        </div>
        <div className="cmap-legend muted">
          <span>
            <i className="cmap-key cmap-dot-ok" /> running / online
          </span>
          <span>
            <i className="cmap-key cmap-dot-busy" /> busy
          </span>
          <span>
            <i className="cmap-key cmap-dot-error" /> error / offline
          </span>
          <span>
            <i className="cmap-key cmap-dot-off" /> stopped
          </span>
          <span>
            <i className="cmap-key-line" /> active path
          </span>
          <span>
            <i className="cmap-key-line cmap-key-dashed" /> standby
          </span>
          <span>Click a server or tenant to open it; click a group to expand it.</span>
        </div>
      </div>
    </>
  );
}
