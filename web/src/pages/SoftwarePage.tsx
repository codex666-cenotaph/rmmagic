import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { EmptyState, ErrorText, fmtRelative, PageHeader } from "../components/ui";

// Fleet view of software found by agent discovery (Docker, Kubernetes,
// ...): which hosts run it, whether it's active, and the health of its
// monitor. Hosts appear here automatically as agents discover them.
export function SoftwarePage() {
  const [name, setName] = useState("");
  const all = useQuery({
    queryKey: ["software"],
    queryFn: () => api.listSoftware(),
    refetchInterval: 60_000,
  });

  const rows = all.data?.software ?? [];
  const groups = new Map<string, { label: string; hosts: number; active: number; errors: number }>();
  for (const r of rows) {
    const g = groups.get(r.name) ?? { label: r.display_name || r.name, hosts: 0, active: 0, errors: 0 };
    g.hosts++;
    if (r.active) g.active++;
    if (r.monitor_status === "error") g.errors++;
    groups.set(r.name, g);
  }
  const shown = name ? rows.filter((r) => r.name === name) : rows;

  return (
    <div>
      <PageHeader
        title="Software"
        description="Software the agents discovered on your devices. Detection runs at agent start and every few hours; active Docker and Kubernetes hosts are monitored every minute."
      />
      <ErrorText error={all.error} />
      {all.isLoading && <p>Loading…</p>}

      {groups.size > 0 && (
        <div className="software-summary">
          <button
            type="button"
            className={name === "" ? "chip active" : "chip"}
            onClick={() => setName("")}
          >
            All <span className="muted">{rows.length}</span>
          </button>
          {[...groups.entries()].map(([key, g]) => (
            <button
              key={key}
              type="button"
              className={name === key ? "chip active" : "chip"}
              onClick={() => setName(key)}
              title={`${g.active} active · ${g.errors} with monitor errors`}
            >
              {g.label} <span className="muted">{g.hosts}</span>
              {g.errors > 0 && <span className="badge badge-crit">{g.errors} down</span>}
            </button>
          ))}
        </div>
      )}

      {!all.isLoading && rows.length === 0 && (
        <EmptyState title="Nothing discovered yet">
          Agents report Docker, Kubernetes and other known software as soon as
          they start. Devices running an older agent show up after they update.
        </EmptyState>
      )}

      {shown.length > 0 && (
        <div className="card table-card">
          <table className="data-table">
            <thead>
              <tr>
                <th>Device</th>
                <th>Software</th>
                <th>State</th>
                <th>Version</th>
                <th>Monitor</th>
                <th>Last discovered</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((r) => (
                <tr key={`${r.device_id}:${r.name}`}>
                  <td>
                    <Link to={`/devices/${r.device_id}`}>{r.hostname}</Link>
                  </td>
                  <td>
                    {r.display_name || r.name}
                    {r.variants && r.variants.length > 0 && (
                      <span className="muted"> ({r.variants.join(", ")})</span>
                    )}
                  </td>
                  <td>
                    <span className={`badge ${r.active ? "badge-ok" : "badge-warn"}`}>
                      {r.active ? "active" : "installed"}
                    </span>
                  </td>
                  <td className="mono">{r.version || "—"}</td>
                  <td>
                    {r.monitor_status === "ok" ? (
                      <span className="badge badge-ok">ok</span>
                    ) : r.monitor_status === "error" ? (
                      <span className="badge badge-crit" title={r.monitor_error}>
                        error
                      </span>
                    ) : (
                      <span className="muted">{r.monitor ? "—" : "detection only"}</span>
                    )}
                    {r.monitor_collected_at && (
                      <span className="muted"> {fmtRelative(r.monitor_collected_at)}</span>
                    )}
                  </td>
                  <td className="muted">{fmtRelative(r.updated_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
