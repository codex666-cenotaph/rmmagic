import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import {
  compareVersions,
  DeviceStatusBadge,
  fmtRelative,
  HealthBadge,
  EmptyState,
  PageHeader,
} from "../components/ui";
import { CHART, Donut, StatCard } from "../components/charts";
import { RemoteControlButton } from "../components/RemoteControl";

// Quick filters; the dashboard links here with ?state=…&q=… so its
// counts drill down into the matching devices.
const STATES = {
  offline: "Offline",
  stale: "Offline > 24h",
  never: "Never seen",
  critical: "Critical",
  warning: "Warning",
  outdated: "Agent behind",
} as const;
type StateFilter = keyof typeof STATES;

export function DevicesPage() {
  const { can } = useAuth();
  const [params, setParams] = useSearchParams();
  const [filter, setFilterState] = useState(() => params.get("q") ?? "");
  const stateParam = params.get("state");
  const state: StateFilter | null = stateParam && stateParam in STATES ? (stateParam as StateFilter) : null;
  const setFilter = (v: string) => {
    setFilterState(v);
    const next = new URLSearchParams(params);
    if (v) next.set("q", v);
    else next.delete("q");
    setParams(next, { replace: true });
  };
  const setState = (v: StateFilter | null) => {
    const next = new URLSearchParams(params);
    if (v) next.set("state", v);
    else next.delete("state");
    setParams(next, { replace: true });
  };
  const devices = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    refetchInterval: 15_000,
  });

  const list = useMemo(
    () => devices.data?.devices ?? [],
    [devices.data],
  );

  // Fleet totals for the summary graphs.
  const summary = useMemo(() => {
    const active = list.filter((d) => d.status !== "decommissioned");
    const online = active.filter((d) => d.online).length;
    const offline = active.length - online;
    const decommissioned = list.length - active.length;
    const newest =
      active
        .map((d) => d.agent_version)
        .filter((v) => v && v !== "unknown")
        .sort(compareVersions)
        .at(-1) ?? null;
    const outdated = newest
      ? active.filter(
          (d) =>
            d.agent_version &&
            d.agent_version !== "unknown" &&
            compareVersions(d.agent_version, newest) < 0,
        ).length
      : 0;
    return { active, online, offline, decommissioned, newest, outdated };
  }, [list]);

  const filtered = useMemo(() => {
    const q = filter.trim().toLowerCase();
    const now = Date.now();
    const matchState = (d: (typeof list)[number]) => {
      if (!state) return true;
      if (d.status === "decommissioned") return false;
      switch (state) {
        case "offline":
          return !d.online;
        case "stale":
          return !d.online && !!d.last_seen_at && now - Date.parse(d.last_seen_at) > 86_400_000;
        case "never":
          return !d.last_seen_at;
        case "critical":
        case "warning":
          return d.health === state;
        case "outdated":
          return (
            !!summary.newest &&
            !!d.agent_version &&
            d.agent_version !== "unknown" &&
            compareVersions(d.agent_version, summary.newest) < 0
          );
      }
    };
    return list.filter(
      (d) =>
        matchState(d) &&
        (!q ||
          [d.hostname, d.customer_name, d.site_name, d.os, d.agent_version, ...(d.tags ?? [])]
            .join(" ")
            .toLowerCase()
            .includes(q)),
    );
  }, [list, filter, state, summary.newest]);

  if (devices.isLoading) return <p>Loading devices…</p>;
  if (devices.error)
    return (
      <p className="error">
        Failed to load devices: {(devices.error as Error).message}
      </p>
    );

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

      {list.length === 0 ? (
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
          <div className="summary-row">
            <div className="panel summary-chart">
              <h2>Status</h2>
              <Donut
                size={132}
                thickness={16}
                centerLabel="devices"
                segments={[
                  { label: "Online", value: summary.online, color: CHART.online },
                  {
                    label: "Offline",
                    value: summary.offline,
                    color: CHART.offline,
                  },
                  {
                    label: "Decommissioned",
                    value: summary.decommissioned,
                    color: CHART.decommissioned,
                  },
                ]}
              />
            </div>
            <div className="mini-stats">
              <StatCard
                label="Total devices"
                value={`${summary.active.length}`}
                sub={
                  summary.decommissioned > 0
                    ? `${summary.decommissioned} decommissioned`
                    : "all active"
                }
                tone="accent"
              />
              <StatCard
                label="Online"
                value={`${summary.online}`}
                sub="reporting now"
                tone="ok"
              />
              <StatCard
                label="Offline"
                value={`${summary.offline}`}
                sub={summary.offline > 0 ? "needs attention" : "all reporting"}
                tone={summary.offline > 0 ? "warn" : "ok"}
              />
              <StatCard
                label="Outdated agents"
                value={`${summary.outdated}`}
                sub={summary.newest ? `latest ${summary.newest}` : "—"}
                tone={summary.outdated > 0 ? "warn" : "ok"}
              />
            </div>
          </div>

          <div className="toolbar">
            <input
              type="search"
              className="filter-input"
              placeholder="Search hostname, customer, OS, tag…"
              aria-label="Filter devices"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
            <div className="chip-filters" role="group" aria-label="Quick filters">
              {(Object.keys(STATES) as StateFilter[]).map((k) => (
                <button
                  key={k}
                  type="button"
                  className={`chip-filter${state === k ? " on" : ""}`}
                  aria-pressed={state === k}
                  onClick={() => setState(state === k ? null : k)}
                >
                  {STATES[k]}
                </button>
              ))}
            </div>
            <span className="muted toolbar-count">
              {filtered.length === list.length
                ? `${list.length} devices`
                : `${filtered.length} of ${list.length}`}
            </span>
          </div>

          <div className="card table-card">
            <table className="data">
              <thead>
                <tr>
                  <th>Hostname</th>
                  <th>Customer / Site</th>
                  <th>OS</th>
                  <th>Agent</th>
                  <th>Status</th>
                  <th>Health</th>
                  <th>Last seen</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {filtered.map((d) => {
                  const outdated =
                    summary.newest &&
                    d.status !== "decommissioned" &&
                    d.agent_version &&
                    d.agent_version !== "unknown" &&
                    compareVersions(d.agent_version, summary.newest) < 0;
                  const dotClass =
                    d.status === "decommissioned"
                      ? "decom"
                      : d.online
                        ? "online"
                        : "offline";
                  return (
                    <tr key={d.id}>
                      <td>
                        <Link to={`/devices/${d.id}`} className="device-link">
                          {d.hostname}
                        </Link>
                        {(d.tags ?? []).length > 0 && (
                          <span className="tag-row inline">
                            {d.tags.map((t) => (
                              <span
                                key={t}
                                className={
                                  t === "server" ? "badge badge-ok" : "badge"
                                }
                              >
                                {t}
                              </span>
                            ))}
                          </span>
                        )}
                      </td>
                      <td>
                        {d.customer_name}{" "}
                        <span className="muted">/ {d.site_name}</span>
                      </td>
                      <td>
                        {d.os} <span className="muted">({d.arch})</span>
                      </td>
                      <td>
                        <span className="mono">{d.agent_version}</span>
                        {outdated && (
                          <span
                            className="badge badge-warn agent-update"
                            title={`Update available: ${summary.newest}`}
                          >
                            update
                          </span>
                        )}
                      </td>
                      <td>
                        <span className="status-cell">
                          <span
                            className={`status-dot ${dotClass}`}
                            aria-hidden="true"
                          />
                          <DeviceStatusBadge
                            status={d.status}
                            online={d.online}
                          />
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
                {filtered.length === 0 && (
                  <tr>
                    <td colSpan={8} className="muted">
                      No devices match
                      {state ? ` “${STATES[state]}”` : ""}
                      {state && filter ? " and" : ""}
                      {filter ? ` “${filter}”` : ""}.
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  );
}
