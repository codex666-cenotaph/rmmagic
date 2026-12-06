import { ReactNode, useEffect, useMemo, useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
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
import { CHART, Donut, StatCard } from "../components/charts";
import { RemoteControlButton } from "../components/RemoteControl";

// The list is paged and filtered on the server: nobody reads a table of
// thousands of rows, so the page shows 50 at a time and the filters do
// the narrowing. All filter state lives in the URL, so the dashboard
// (and anyone sharing a link) can drill straight into e.g.
// /devices?state=offline&customer=<id>.

const STATES: { key: DeviceState; label: string }[] = [
  { key: "online", label: "Online" },
  { key: "offline", label: "Offline" },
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

export function DevicesPage() {
  const { can } = useAuth();
  const [params, setParams] = useSearchParams();

  const q = params.get("q") ?? "";
  const stateParam = params.get("state") ?? "";
  const state = (STATE_KEYS.has(stateParam) ? stateParam : "") as DeviceState | "";
  const customer = params.get("customer") ?? "";
  const os = params.get("os") ?? "";
  const sortParam = params.get("sort") ?? "";
  const sort = (SORTS.has(sortParam.replace(/^-/, "")) ? sortParam : "hostname") as DeviceSort | `-${DeviceSort}`;
  const page = Math.max(0, (parseInt(params.get("page") ?? "1", 10) || 1) - 1);
  const [pageSize, setPageSize] = usePageSize("devices", 50);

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
    queryKey: ["devices-search", { q, state, customer, os, sort, page, pageSize }],
    queryFn: () =>
      api.searchDevices({ q, state, customer_id: customer, os, sort, page, limit: pageSize }),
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
  const filtered = !!(q || customer || os);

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
            <Link to="/enroll" className="btn primary">
              Enroll device
            </Link>
          )
        }
      />

      {noDevicesAtAll ? (
        <EmptyState
          title="No devices enrolled yet"
          action={
            can("devices.enroll") && (
              <Link to="/enroll" className="btn primary">
                Create an enrollment token
              </Link>
            )
          }
        >
          Install the agent with an enrollment token and your devices will appear here within a minute.
        </EmptyState>
      ) : (
        <>
          {counts && (
            <div className="summary-row">
              <div className="panel summary-chart">
                <h2>Status{filtered ? " (filtered)" : ""}</h2>
                <Donut
                  size={132}
                  thickness={16}
                  centerLabel="devices"
                  segments={[
                    { label: "Online", value: counts.online, color: CHART.online },
                    { label: "Offline", value: counts.offline, color: CHART.offline },
                    { label: "Decommissioned", value: counts.decommissioned, color: CHART.decommissioned },
                  ]}
                />
              </div>
              <div className="mini-stats">
                <StatCard
                  label="Total devices"
                  value={nf.format(counts.all - counts.decommissioned)}
                  sub={counts.decommissioned > 0 ? `${nf.format(counts.decommissioned)} decommissioned` : "all active"}
                  tone="accent"
                />
                <StatCard label="Online" value={nf.format(counts.online)} sub="reporting now" tone="ok" />
                <StatCard
                  label="Offline"
                  value={nf.format(counts.offline)}
                  sub={counts.stale > 0 ? `${nf.format(counts.stale)} for over 24h` : counts.offline > 0 ? "needs attention" : "all reporting"}
                  tone={counts.offline > 0 ? "warn" : "ok"}
                />
                <StatCard
                  label="Outdated agents"
                  value={nf.format(counts.outdated)}
                  sub={data?.newest_agent ? `latest ${data.newest_agent}` : "—"}
                  tone={counts.outdated > 0 ? "warn" : "ok"}
                />
              </div>
            </div>
          )}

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
            {(filtered || state) && (
              <button
                type="button"
                className="link-btn"
                onClick={() => {
                  setText("");
                  setCustomerText("");
                  update({ q: "", state: "", customer: "", os: "" });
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
                            {d.tags.map((t) => (
                              <span key={t} className={t === "server" ? "badge badge-ok" : "badge"}>
                                {t}
                              </span>
                            ))}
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
                          <span className="badge badge-warn agent-update" title={`Update available: ${data?.newest_agent}`}>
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
                        <HealthBadge status={d.health} />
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
        </>
      )}
    </div>
  );
}
