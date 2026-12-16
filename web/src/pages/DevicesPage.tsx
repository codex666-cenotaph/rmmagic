import { ReactNode, useEffect, useMemo, useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import type { DeviceSort, DeviceState } from "../api/client";
import { useAuth } from "../auth";
import {
  compareVersions,
  DeviceStatusBadge,
  fmtRelative,
  HealthBadge,
  EmptyState,
  PageHeader,
  Pagination,
  usePageSize,
} from "../components/ui";
import { BarRows, CHART, Donut } from "../components/charts";
import { RemoteControlButton } from "../components/RemoteControl";
import { issueActionAttr } from "../components/askAI";
import { EnrollWizard } from "../components/EnrollWizard";

// The list is paged and filtered on the server: nobody reads a table of
// thousands of rows, so the page shows 50 at a time and the filters do
// the narrowing. All filter state lives in the URL, so the dashboard
// (and anyone sharing a link) can drill straight into e.g.
// /devices?state=offline&customer=<id>.

const STATES: { key: DeviceState; label: string }[] = [
  { key: "online", label: "Online" },
  { key: "offline", label: "Offline" },
  { key: "away", label: "Workstations off" },
  { key: "stale", label: "Offline > 24h" },
  { key: "never", label: "Never seen" },
  { key: "critical", label: "Critical" },
  { key: "warning", label: "Warning" },
  { key: "outdated", label: "Agent behind" },
  { key: "decommissioned", label: "Decommissioned" },
];
const STATE_KEYS = new Set<string>(STATES.map((s) => s.key));
const SORTS = new Set<string>(["hostname", "customer", "os", "agent", "status", "health", "last_seen"]);

const nf = new Intl.NumberFormat();

const OS_STATE_LABELS: Record<api.OSUpdateState, string> = {
  security_updates: "Security updates",
  updates_available: "Updates available",
  reboot_required: "Reboot pending",
  error: "Scan error",
  not_scanned: "Not scanned",
  unsupported: "Unsupported",
  up_to_date: "Up to date",
};
const OS_STATE_COLORS: Record<api.OSUpdateState, string> = {
  security_updates: CHART.critical,
  updates_available: CHART.warning,
  reboot_required: CHART.series[3],
  error: CHART.offline,
  not_scanned: CHART.decommissioned,
  unsupported: CHART.series[7],
  up_to_date: CHART.online,
};

// Server vs workstation: the OS-update class when known (tag, else
// detected), otherwise the server tag or a server OS name.
function deviceClass(d: api.Device, cls?: api.DeviceClass): "server" | "workstation" {
  if (cls) return cls;
  if ((d.tags ?? []).includes("server")) return "server";
  if ((d.tags ?? []).includes("workstation")) return "workstation";
  return /server/i.test(d.os) ? "server" : "workstation";
}

// Short OS family + version for grouping, e.g. "Windows 11", "Ubuntu 24.04".
function osLabel(d: api.Device, st?: api.DeviceOSStatus): string {
  if (st?.os_name) return [st.os_name, st.os_version].filter(Boolean).join(" ");
  return d.os || "Unknown";
}

// Overview cards above the (collapsed) device list. Built client-side
// from the full device list plus the OS-update fleet status.
function DeviceSummary({ onFilter }: { onFilter: (changes: Record<string, string>) => void }) {
  const { can } = useAuth();
  const navigate = useNavigate();
  const devicesQ = useQuery({ queryKey: ["devices"], queryFn: api.listDevices, refetchInterval: 30_000 });
  const osQ = useQuery({
    queryKey: ["os-updates"],
    queryFn: api.listOSUpdates,
    enabled: can("devices.read"),
    staleTime: 60_000,
  });
  const all = devicesQ.data?.devices ?? [];
  const active = all.filter((d) => d.status !== "decommissioned");
  const osById = new Map((osQ.data?.devices ?? []).map((x) => [x.device_id, x]));

  const online = active.filter((d) => d.online).length;
  // Workstations that are switched off are allowed to be: not "offline".
  const away = active.filter((d) => !d.online && d.away).length;
  const offline = active.length - online - away;
  const decom = all.length - active.length;

  // Customers: device count and how many have something offline.
  const byCustomer = new Map<string, { id: string; name: string; total: number; offline: number }>();
  for (const d of active) {
    const c = byCustomer.get(d.customer_id) ?? { id: d.customer_id, name: d.customer_name, total: 0, offline: 0 };
    c.total++;
    if (!d.online && !d.away) c.offline++;
    byCustomer.set(d.customer_id, c);
  }
  const customers = [...byCustomer.values()].sort((a, b) => b.offline - a.offline || b.total - a.total);
  const custIssues = customers.filter((c) => c.offline > 0).length;

  let servers = 0;
  const osCounts = new Map<string, number>();
  const stateCounts = new Map<api.OSUpdateState, number>();
  for (const d of active) {
    const st = osById.get(d.id);
    if (deviceClass(d, st?.class) === "server") servers++;
    const l = osLabel(d, st);
    osCounts.set(l, (osCounts.get(l) ?? 0) + 1);
    if (st) stateCounts.set(st.state, (stateCounts.get(st.state) ?? 0) + 1);
  }
  const workstations = active.length - servers;
  const osItems = [...osCounts.entries()]
    .sort((a, b) => b[1] - a[1])
    .slice(0, 6)
    .map(([label, value], i) => ({ label, value, color: CHART.series[i % CHART.series.length] }));
  const osMore = osCounts.size - osItems.length;
  const stateOrder = Object.keys(OS_STATE_LABELS) as api.OSUpdateState[];
  const stateSegs = stateOrder
    .filter((k) => (stateCounts.get(k) ?? 0) > 0)
    .map((k) => ({ label: OS_STATE_LABELS[k], value: stateCounts.get(k)!, color: OS_STATE_COLORS[k], key: k }));
  const needsUpdates =
    (stateCounts.get("security_updates") ?? 0) + (stateCounts.get("updates_available") ?? 0) + (stateCounts.get("reboot_required") ?? 0);

  if (devicesQ.isLoading) return null;

  return (
    <div className="device-cards">
      <div className="panel device-card">
        <h2>Online / offline</h2>
        <Donut
          size={120}
          thickness={14}
          centerLabel="active"
          segments={[
            { label: "Online", value: online, color: CHART.online },
            { label: "Offline", value: offline, color: CHART.offline },
            ...(away > 0 ? [{ label: "Workstations off", value: away, color: CHART.decommissioned }] : []),
            ...(decom > 0 ? [{ label: "Decommissioned", value: decom, color: CHART.decommissioned }] : []),
          ]}
          onSegmentClick={(seg) =>
            onFilter({
              state:
                seg.label === "Online"
                  ? "online"
                  : seg.label === "Offline"
                    ? "offline"
                    : seg.label === "Workstations off"
                      ? "away"
                      : "decommissioned",
            })
          }
        />
      </div>

      <div className="panel device-card">
        <h2>
          Customers <span className="device-card-count">{nf.format(customers.length)}</span>
        </h2>
        <p className="device-card-sub">
          {custIssues > 0 ? (
            <span className="text-warn">{nf.format(custIssues)} with offline devices</span>
          ) : (
            "All customers fully online"
          )}
        </p>
        <BarRows
          items={customers.slice(0, 5).map((c) => ({
            label: c.offline > 0 ? `${c.name} (${c.offline} offline)` : c.name,
            value: c.total,
            color: c.offline > 0 ? CHART.warning : CHART.online,
          }))}
          fmt={(n) => nf.format(n)}
          emptyText="No customers."
          onItemClick={(it) => {
            const c = customers.find((x) => it.label === x.name || it.label.startsWith(`${x.name} (`));
            if (c) onFilter({ customer: c.id });
          }}
        />
      </div>

      <div className="panel device-card">
        <h2>Server / workstation</h2>
        <Donut
          size={120}
          thickness={14}
          centerLabel="devices"
          segments={[
            { label: "Servers", value: servers, color: CHART.series[0] },
            { label: "Workstations", value: workstations, color: CHART.series[2] },
          ]}
          onSegmentClick={(seg) => onFilter({ q: seg.label === "Servers" ? "server" : "" })}
        />
      </div>

      <div className="panel device-card">
        <h2>
          Operating systems <span className="device-card-count">{nf.format(osCounts.size)}</span>
        </h2>
        <BarRows
          items={osItems}
          fmt={(n) => nf.format(n)}
          emptyText="No devices."
          onItemClick={(it) => onFilter({ q: it.label })}
        />
        {osMore > 0 && <p className="device-card-sub">+{osMore} more</p>}
      </div>

      <div className="panel device-card">
        <h2>OS update status</h2>
        {osQ.isLoading ? (
          <p className="muted">Loading…</p>
        ) : stateSegs.length === 0 ? (
          <p className="muted">No OS update data yet.</p>
        ) : (
          <>
            <Donut
              size={120}
              thickness={14}
              centerLabel="scanned"
              segments={stateSegs}
              onSegmentClick={(seg) => {
                const k = stateSegs.find((x) => x.label === seg.label)?.key;
                navigate(k ? `/os-updates?filter=${k}` : "/os-updates");
              }}
            />
            {needsUpdates > 0 && (
              <p className="device-card-sub">
                <Link to="/os-updates?filter=attention">{nf.format(needsUpdates)} need updates or a reboot</Link>
              </p>
            )}
          </>
        )}
      </div>
    </div>
  );
}

export function DevicesPage() {
  const { can } = useAuth();
  const [params, setParams] = useSearchParams();

  const q = params.get("q") ?? "";
  const stateParam = params.get("state") ?? "";
  const state = (STATE_KEYS.has(stateParam) ? stateParam : "") as DeviceState | "";
  const customer = params.get("customer") ?? "";
  const os = params.get("os") ?? "";
  const tag = params.get("tag") ?? "";
  const sortParam = params.get("sort") ?? "";
  const sort = (SORTS.has(sortParam.replace(/^-/, "")) ? sortParam : "hostname") as DeviceSort | `-${DeviceSort}`;
  const page = Math.max(0, (parseInt(params.get("page") ?? "1", 10) || 1) - 1);
  const [pageSize, setPageSize] = usePageSize("devices", 50);
  const [adding, setAdding] = useState(params.get("add") === "1");
  // The device list is rolled up by default; any filter (from a link or
  // a card) opens it.
  const hasFilter = !!(q || stateParam || params.get("customer") || params.get("os") || tag || params.get("page"));
  const [listOpen, setListOpen] = useState(hasFilter);
  useEffect(() => {
    if (hasFilter) setListOpen(true);
  }, [hasFilter]);

  // Changing any filter resets to the first page.
  const update = (changes: Record<string, string>, keepPage = false) => {
    const next = new URLSearchParams(params);
    for (const [k, v] of Object.entries(changes)) {
      if (v) next.set(k, v);
      else next.delete(k);
    }
    if (!keepPage) next.delete("page");
    setParams(next, { replace: true });
  };

  // Debounced search box.
  const [text, setText] = useState(q);
  useEffect(() => setText(q), [q]);
  useEffect(() => {
    if (text === q) return;
    const t = setTimeout(() => update({ q: text.trim() }), 250);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [text]);

  const result = useQuery({
    queryKey: ["devices-search", { q, state, customer, os, tag, sort, page, pageSize }],
    queryFn: () =>
      api.searchDevices({ q, state, customer_id: customer, os, tag, sort, page, limit: pageSize }),
    refetchInterval: 15_000,
    placeholderData: keepPreviousData,
  });

  const customersQ = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    enabled: can("org.read"),
    staleTime: 60_000,
  });
  const customers = useMemo(
    () => [...(customersQ.data?.customers ?? [])].sort((a, b) => a.name.localeCompare(b.name)),
    [customersQ.data],
  );
  const customerName = customers.find((c) => c.id === customer)?.name ?? "";
  const [customerText, setCustomerText] = useState(customerName);
  useEffect(() => setCustomerText(customerName), [customerName]);

  const data = result.data;
  const counts = data?.counts;
  const filtered = !!(q || customer || os || tag);

  if (result.isLoading) return <p>Loading devices…</p>;
  if (result.error && !data)
    return (
      <p className="error">
        Failed to load devices: {(result.error as Error).message}
      </p>
    );

  const noDevicesAtAll = !filtered && !state && counts?.all === 0;

  const sortHeader = (key: DeviceSort, label: ReactNode) => {
    const active = sort.replace(/^-/, "") === key;
    const desc = sort.startsWith("-");
    return (
      <th aria-sort={active ? (desc ? "descending" : "ascending") : "none"}>
        <button
          type="button"
          className={`th-sort${active ? " on" : ""}`}
          onClick={() => update({ sort: active && !desc ? `-${key}` : key === "hostname" && active ? "" : key })}
        >
          {label}
          <span aria-hidden="true">{active ? (desc ? " ▼" : " ▲") : ""}</span>
        </button>
      </th>
    );
  };

  return (
    <div>
      <PageHeader
        title="Devices"
        description="Every endpoint across your customers, with live status, health and agent version."
        actions={
          can("devices.enroll") && (
            <button type="button" className="primary" onClick={() => setAdding(true)}>
              Add device
            </button>
          )
        }
      />
      {adding && <EnrollWizard onClose={() => setAdding(false)} />}

      {noDevicesAtAll ? (
        <EmptyState
          title="No devices enrolled yet"
          action={
            can("devices.enroll") && (
              <button type="button" className="primary" onClick={() => setAdding(true)}>
                Add your first device
              </button>
            )
          }
        >
          The wizard picks (or creates) the customer, makes an enrollment token and gives you the one command to run on
          the device; it shows up here within a minute.
        </EmptyState>
      ) : (
        <>
          <DeviceSummary
            onFilter={(changes) => {
              setText(changes.q ?? "");
              update({ q: "", state: "", customer: "", os: "", ...changes });
              setListOpen(true);
            }}
          />

          <div className="panel device-list-rollup">
            <button
              type="button"
              className="device-list-toggle"
              aria-expanded={listOpen}
              onClick={() => setListOpen((o) => !o)}
            >
              <span aria-hidden="true">{listOpen ? "▾" : "▸"}</span>
              <strong>Device list</strong>
              <span className="muted">
                {filtered || state
                  ? `${nf.format(data?.total ?? 0)} of ${nf.format(counts?.all ?? 0)} devices`
                  : `${nf.format(counts?.all ?? 0)} devices`}
              </span>
            </button>
            {listOpen && (
              <div className="device-list-body">
          <div className="toolbar">
            <input
              type="search"
              className="filter-input"
              placeholder="Search hostname, customer, site, OS, tag…"
              aria-label="Search devices"
              value={text}
              onChange={(e) => setText(e.target.value)}
            />
            {customers.length > 0 && (
              <input
                className="filter-select"
                list="devices-customer-list"
                placeholder={`All customers (${nf.format(customers.length)})`}
                aria-label="Customer"
                value={customerText}
                onChange={(e) => {
                  const v = e.target.value;
                  setCustomerText(v);
                  const hit = customers.find((c) => c.name.toLowerCase() === v.trim().toLowerCase());
                  if (hit) update({ customer: hit.id });
                  else if (!v.trim()) update({ customer: "" });
                }}
              />
            )}
            <datalist id="devices-customer-list">
              {customers.map((c) => (
                <option key={c.id} value={c.name} />
              ))}
            </datalist>
            <select
              className="filter-select"
              aria-label="Operating system"
              value={os}
              onChange={(e) => update({ os: e.target.value })}
            >
              <option value="">All platforms</option>
              <option value="windows">Windows</option>
              <option value="linux">Linux</option>
              <option value="darwin">macOS</option>
            </select>
            {tag && (
              <span className="badge badge-auto" title="Devices with this tag (manual or automatic)">
                tag: {tag}
                <button type="button" className="tag-remove" aria-label="Clear the tag filter" onClick={() => update({ tag: "" })}>
                  ×
                </button>
              </span>
            )}
            {(filtered || state) && (
              <button
                type="button"
                className="link-btn"
                onClick={() => {
                  setText("");
                  setCustomerText("");
                  update({ q: "", state: "", customer: "", os: "", tag: "" });
                }}
              >
                Clear filters
              </button>
            )}
          </div>

          <div className="chip-filters" role="group" aria-label="Quick filters" style={{ marginBottom: 12 }}>
            <button
              type="button"
              className={`chip-filter${!state ? " on" : ""}`}
              aria-pressed={!state}
              onClick={() => update({ state: "" })}
            >
              All <span className="chip-count">{nf.format(counts?.all ?? 0)}</span>
            </button>
            {STATES.map(({ key, label }) => {
              const n = counts?.[key] ?? 0;
              if (!n && state !== key) return null;
              return (
                <button
                  key={key}
                  type="button"
                  className={`chip-filter${state === key ? " on" : ""}`}
                  aria-pressed={state === key}
                  onClick={() => update({ state: state === key ? "" : key })}
                >
                  {label} <span className="chip-count">{nf.format(n)}</span>
                </button>
              );
            })}
          </div>

          <div className="card table-card" aria-busy={result.isFetching}>
            <table className="data">
              <thead>
                <tr>
                  {sortHeader("hostname", "Hostname")}
                  {sortHeader("customer", "Customer / Site")}
                  {sortHeader("os", "OS")}
                  {sortHeader("agent", "Agent")}
                  {sortHeader("status", "Status")}
                  {sortHeader("health", "Health")}
                  {sortHeader("last_seen", "Last seen")}
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {(data?.devices ?? []).map((d) => {
                  const outdated =
                    !!data?.newest_agent &&
                    d.status !== "decommissioned" &&
                    !!d.agent_version &&
                    d.agent_version !== "unknown" &&
                    compareVersions(d.agent_version, data.newest_agent) < 0;
                  const dotClass = d.status === "decommissioned" ? "decom" : d.online ? "online" : "offline";
                  return (
                    <tr key={d.id} data-ai-context={`device ${d.hostname} (device id ${d.id})`}>
                      <td>
                        <Link to={`/devices/${d.id}`} className="device-link">
                          {d.hostname}
                        </Link>
                        {(d.tags ?? []).length > 0 && (
                          <span className="tag-row inline">
                            {d.tags.map((t) => {
                              const auto = (d.auto_tags ?? []).includes(t);
                              return (
                                <button
                                  key={t}
                                  type="button"
                                  className={`badge tag-filter ${auto ? "badge-auto" : t === "server" ? "badge-ok" : ""}`}
                                  title={auto ? `Automatic tag (monitoring pack) · show devices tagged ${t}` : `Show devices tagged ${t}`}
                                  onClick={() => update({ tag: tag === t ? "" : t })}
                                >
                                  {t}
                                  {auto && <span className="auto-mark">auto</span>}
                                </button>
                              );
                            })}
                          </span>
                        )}
                      </td>
                      <td>
                        {d.customer_name} <span className="muted">/ {d.site_name}</span>
                      </td>
                      <td>
                        {d.os} <span className="muted">({d.arch})</span>
                      </td>
                      <td>
                        <span className="mono">{d.agent_version}</span>
                        {outdated && (
                          <span
                            className="badge badge-warn agent-update"
                            title={`Update available: ${data?.newest_agent}`}
                            data-issue-action={issueActionAttr({
                              kind: "agent",
                              device: { id: d.id, hostname: d.hostname, os: d.os, arch: d.arch, agent_version: d.agent_version },
                              version: data?.newest_agent,
                            })}
                          >
                            update
                          </span>
                        )}
                      </td>
                      <td>
                        <span className="status-cell">
                          <span className={`status-dot ${dotClass}`} aria-hidden="true" />
                          <DeviceStatusBadge status={d.status} online={d.online} />
                        </span>
                      </td>
                      <td>
                        {d.away && d.status !== "decommissioned" ? (
                          <span className="status-cell" title={`Offline since ${fmtRelative(d.away.since)}; last known health as of ${fmtRelative(d.away.as_of)}`}>
                            <span className="badge badge-offline">offline</span>
                            <span className="last-known">
                              <HealthBadge status={d.health} reason={d.health_reason} />
                            </span>
                          </span>
                        ) : (
                          <HealthBadge status={d.health} reason={d.health_reason} />
                        )}
                      </td>
                      <td className="muted">{fmtRelative(d.last_seen_at)}</td>
                      <td>
                        <div className="row-actions">
                          <RemoteControlButton device={d} compact />
                        </div>
                      </td>
                    </tr>
                  );
                })}
                {data && data.devices.length === 0 && (
                  <tr>
                    <td colSpan={8} className="muted">
                      No devices match these filters.
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
          <Pagination
            page={page}
            pageSize={pageSize}
            onPageSize={(n) => {
              setPageSize(n);
              update({ page: "" }, true);
            }}
            total={data?.total ?? 0}
            noun="devices"
            onPage={(p) => {
              update({ page: p > 0 ? String(p + 1) : "" }, true);
              window.scrollTo({ top: 0 });
            }}
          />
              </div>
            )}
          </div>
        </>
      )}
    </div>
  );
}
