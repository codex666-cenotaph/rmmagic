import { useState } from "react";
import * as api from "../api/client";
import { ErrorText, fmtBytes, fmtRelative } from "../components/ui";

// Software tab on the device page: what discovery found on the host and,
// for software that is monitored, the live view (Docker containers,
// Kubernetes nodes and pods).

function fmtInterval(s: number): string {
  if (s % 3600 === 0) return `${s / 3600}h`;
  if (s % 60 === 0) return `${s / 60}m`;
  return `${s}s`;
}

function StateBadge({ ok, warn, children }: { ok?: boolean; warn?: boolean; children: React.ReactNode }) {
  const cls = ok ? "badge-ok" : warn ? "badge-warn" : "badge-crit";
  return <span className={`badge ${cls}`}>{children}</span>;
}

export function SoftwareTab({
  canManage,
  data,
  isLoading,
  error,
  onRediscover,
  rediscovering,
}: {
  canManage: boolean;
  data: api.DeviceSoftware | null;
  isLoading: boolean;
  error: unknown;
  onRediscover: () => void;
  rediscovering: boolean;
}) {
  if (isLoading) return <p>Loading software…</p>;
  if (error) return <ErrorText error={error} />;

  const software = data?.software ?? [];
  const monitors = data?.monitors ?? {};

  return (
    <div>
      <div className="toolbar">
        <span className="muted">
          {data?.discovered_at
            ? `Discovered ${fmtRelative(data.discovered_at)} · re-checked every ${fmtInterval(data.interval_s)}`
            : "Discovery has not run yet — it runs when the agent starts (agent version with discovery required)."}
        </span>
        {canManage && (
          <button
            type="button"
            disabled={rediscovering}
            onClick={onRediscover}
            title="Ask the agent to re-run software discovery (and inventory) now"
          >
            {rediscovering ? "Requesting…" : "Rediscover now"}
          </button>
        )}
      </div>

      {data?.discovered_at && software.length === 0 && (
        <p className="muted">
          No monitored software found on this host. Checked for:{" "}
          {data.rules.join(", ") || "—"}.
        </p>
      )}

      {software.length > 0 && (
        <div className="card table-card">
          <table className="data-table">
            <thead>
              <tr>
                <th>Software</th>
                <th>State</th>
                <th>Version</th>
                <th>Detected via</th>
                <th>Monitoring</th>
                <th>First seen</th>
              </tr>
            </thead>
            <tbody>
              {software.map((s) => {
                const mon = monitors[s.name];
                return (
                  <tr key={s.name}>
                    <td>
                      <strong>{s.display_name || s.name}</strong>
                      {s.variants && s.variants.length > 0 && (
                        <span className="muted"> ({s.variants.join(", ")})</span>
                      )}
                    </td>
                    <td>
                      <StateBadge ok={s.active} warn={!s.active}>
                        {s.active ? "active" : "installed"}
                      </StateBadge>
                    </td>
                    <td className="mono">{s.version || "—"}</td>
                    <td className="muted" title={(s.evidence ?? []).join("\n")}>
                      {(s.evidence ?? [])[0] ?? "—"}
                      {(s.evidence ?? []).length > 1 && ` +${(s.evidence ?? []).length - 1}`}
                    </td>
                    <td>
                      {!s.monitor ? (
                        <span className="muted">detection only</span>
                      ) : !mon ? (
                        <span className="muted">{s.active ? "starting…" : "not active"}</span>
                      ) : (
                        <span title={mon.error}>
                          <StateBadge ok={mon.status === "ok"}>{mon.status === "ok" ? "ok" : "error"}</StateBadge>{" "}
                          <span className="muted">{fmtRelative(mon.collected_at)}</span>
                        </span>
                      )}
                    </td>
                    <td className="muted">{fmtRelative(s.first_seen_at)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {monitors.docker && (
        <DockerPanel snap={monitors.docker as api.MonitorSnapshot<api.DockerSnapshot>} />
      )}
      {monitors.kubernetes && (
        <KubernetesPanel snap={monitors.kubernetes as api.MonitorSnapshot<api.KubeSnapshot>} />
      )}
    </div>
  );
}

function containerBadge(c: api.DockerContainer) {
  if (c.state === "running") {
    if (c.health === "unhealthy") return <StateBadge>unhealthy</StateBadge>;
    if (c.health === "starting") return <StateBadge warn>starting</StateBadge>;
    return <StateBadge ok>{c.health === "healthy" ? "healthy" : "running"}</StateBadge>;
  }
  if (c.state === "restarting" || c.state === "dead") return <StateBadge>{c.state}</StateBadge>;
  if (c.state === "exited") {
    const label = c.oom_killed ? "OOM-killed" : `exited (${c.exit_code})`;
    return <span className={`badge ${c.exit_code === 0 && !c.oom_killed ? "" : "badge-warn"}`}>{label}</span>;
  }
  return <span className="badge">{c.state}</span>;
}

function DockerPanel({ snap }: { snap: api.MonitorSnapshot<api.DockerSnapshot> }) {
  const [filter, setFilter] = useState("");
  const d = snap.data;
  const containers = (d?.containers ?? []).filter(
    (c) =>
      !filter ||
      c.name.toLowerCase().includes(filter.toLowerCase()) ||
      c.image.toLowerCase().includes(filter.toLowerCase()) ||
      (c.compose_project ?? "").toLowerCase().includes(filter.toLowerCase()),
  );
  return (
    <div className="card">
      <h3>
        Docker{" "}
        <span className="muted">
          {d ? `${d.daemon.version} · ` : ""}updated {fmtRelative(snap.collected_at)}
        </span>
      </h3>
      {snap.status === "error" && <p className="error">{snap.error}</p>}
      {d && (
        <>
          <p className="muted">
            {d.daemon.containers_running} running · {d.daemon.containers_stopped} stopped ·{" "}
            {d.daemon.containers_paused} paused · {d.daemon.images} images
            {d.daemon.storage_driver ? ` · ${d.daemon.storage_driver}` : ""}
            {d.daemon.swarm_state ? ` · swarm ${d.daemon.swarm_state}` : ""}
          </p>
          {d.containers.length > 8 && (
            <input
              className="filter-input"
              placeholder="Filter containers…"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          )}
          {containers.length > 0 ? (
            <table className="data-table">
              <thead>
                <tr>
                  <th>Container</th>
                  <th>Image</th>
                  <th>State</th>
                  <th>Restarts</th>
                  <th>CPU</th>
                  <th>Memory</th>
                  <th>Status</th>
                </tr>
              </thead>
              <tbody>
                {containers.map((c) => (
                  <tr key={c.id}>
                    <td>
                      {c.name}
                      {c.compose_project && (
                        <span className="muted"> ({c.compose_project}/{c.compose_service})</span>
                      )}
                    </td>
                    <td className="muted mono">{c.image}</td>
                    <td>{containerBadge(c)}</td>
                    <td>
                      {c.restart_count}
                      {c.restart_policy && c.restart_policy !== "no" && (
                        <span className="muted"> · {c.restart_policy}</span>
                      )}
                    </td>
                    <td>{c.state === "running" && c.cpu_pct != null ? `${c.cpu_pct.toFixed(1)}%` : "—"}</td>
                    <td>
                      {c.mem_used ? (
                        <>
                          {fmtBytes(c.mem_used)}
                          {c.mem_limit ? <span className="muted"> / {fmtBytes(c.mem_limit)}</span> : null}
                        </>
                      ) : (
                        "—"
                      )}
                    </td>
                    <td className="muted">{c.status}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <p className="muted">No containers.</p>
          )}
          {d.truncated && <p className="muted">Showing the first containers only (host has more than the agent reports).</p>}
        </>
      )}
    </div>
  );
}

function KubernetesPanel({ snap }: { snap: api.MonitorSnapshot<api.KubeSnapshot> }) {
  const k = snap.data;
  return (
    <div className="card">
      <h3>
        Kubernetes{" "}
        <span className="muted">
          {k?.distribution ? `${k.distribution} · ` : ""}updated {fmtRelative(snap.collected_at)}
        </span>
      </h3>
      {snap.status === "error" && <p className="error">{snap.error}</p>}
      {k && (
        <>
          <table className="kv-table">
            <tbody>
              <tr>
                <th>Kubelet (this host)</th>
                <td>
                  {k.kubelet_healthy == null ? (
                    <span className="muted">not running here</span>
                  ) : k.kubelet_healthy ? (
                    <StateBadge ok>healthy</StateBadge>
                  ) : (
                    <>
                      <StateBadge>unhealthy</StateBadge> <span className="muted">{k.kubelet_error}</span>
                    </>
                  )}
                </td>
              </tr>
              <tr>
                <th>Cluster view</th>
                <td>
                  {k.cluster_access ? (
                    <StateBadge ok>available</StateBadge>
                  ) : k.cluster_error ? (
                    <>
                      <StateBadge>API unreachable</StateBadge> <span className="muted">{k.cluster_error}</span>
                    </>
                  ) : (
                    <span className="muted">worker node — no cluster-admin kubeconfig on this host</span>
                  )}
                </td>
              </tr>
              {k.cluster_access && (
                <tr>
                  <th>Pods</th>
                  <td>
                    {k.pods.total} total · {k.pods.running} running · {k.pods.pending} pending ·{" "}
                    {k.pods.failed} failed · {k.pods.succeeded} completed
                  </td>
                </tr>
              )}
            </tbody>
          </table>

          {(k.nodes ?? []).length > 0 && (
            <>
              <h4>Nodes</h4>
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Node</th>
                    <th>Status</th>
                    <th>Roles</th>
                    <th>Kubelet</th>
                  </tr>
                </thead>
                <tbody>
                  {(k.nodes ?? []).map((n) => (
                    <tr key={n.name}>
                      <td>
                        {n.name}
                        {n.local && <span className="muted"> (this host)</span>}
                      </td>
                      <td>
                        <StateBadge ok={n.ready && !(n.pressure ?? []).length} warn={n.ready}>
                          {n.ready ? ((n.pressure ?? []).length ? (n.pressure ?? []).join(", ") : "Ready") : "NotReady"}
                        </StateBadge>
                        {n.unschedulable && <span className="muted"> cordoned</span>}
                      </td>
                      <td className="muted">{(n.roles ?? []).join(", ") || "worker"}</td>
                      <td className="muted mono">{n.kubelet_version}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}

          {(k.problem_pods ?? []).length > 0 && (
            <>
              <h4>Pods needing attention</h4>
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Pod</th>
                    <th>Problem</th>
                    <th>Ready</th>
                    <th>Restarts</th>
                    <th>Node</th>
                  </tr>
                </thead>
                <tbody>
                  {(k.problem_pods ?? []).map((p) => (
                    <tr key={`${p.namespace}/${p.name}`}>
                      <td>
                        <span className="muted">{p.namespace}/</span>
                        {p.name}
                      </td>
                      <td>
                        {p.reason ? <StateBadge>{p.reason}</StateBadge> : <span className="muted">restarts only</span>}
                      </td>
                      <td>{p.ready}</td>
                      <td>{p.restarts}</td>
                      <td className="muted">{p.node ?? "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {k.truncated && <p className="muted">List truncated to the most relevant pods.</p>}
            </>
          )}
        </>
      )}
    </div>
  );
}
