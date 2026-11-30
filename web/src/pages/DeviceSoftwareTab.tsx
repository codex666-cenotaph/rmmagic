import { useEffect, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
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

// How long to wait for the agent's report after "Rediscover now" (a pass
// takes seconds), and after offering an agent update (download, swap,
// restart, first discovery pass).
const REDISCOVER_TIMEOUT_MS = 90_000;
const UPDATE_TIMEOUT_MS = 5 * 60_000;

type Rediscover =
  | { state: "idle" }
  | { state: "offline" }
  // The agent is connected but has never reported discovery: a build from
  // before discovery, which ignores the request — no point waiting.
  | { state: "unsupported" }
  | { state: "waiting"; since: string | null; startedAt: number }
  | { state: "updating"; version: string; online: boolean; startedAt: number }
  | { state: "done"; found: number }
  | { state: "timeout"; afterUpdate: boolean }
  | { state: "error"; message: string };

export function SoftwareTab({ device, canManage }: { device: api.Device; canManage: boolean }) {
  const { can } = useAuth();
  const canUpdateAgent = can("agent.update");
  const [re, setRe] = useState<Rediscover>({ state: "idle" });
  const waiting = re.state === "waiting" || re.state === "updating";

  const query = useQuery({
    queryKey: ["device-software", device.id],
    queryFn: () => api.getDeviceSoftware(device.id),
    // Poll fast only while waiting for the agent to report.
    refetchInterval: waiting ? 2_000 : 30_000,
  });
  const data = query.data ?? null;

  const mut = useMutation({
    mutationFn: () => api.refreshSoftware(device.id),
    onSuccess: (r) =>
      setRe(
        !r.requested
          ? { state: "offline" }
          : !r.ever_discovered
            ? { state: "unsupported" }
            : { state: "waiting", since: r.discovered_at, startedAt: Date.now() },
      ),
    onError: (e) => setRe({ state: "error", message: (e as Error).message }),
  });

  const updateMut = useMutation({
    mutationFn: (u: { release_id: string; version: string }) =>
      api.rolloutRelease(u.release_id, { target: { device_ids: [device.id] } }),
    onSuccess: (r) =>
      setRe({ state: "updating", version: r.version, online: r.online_offered > 0, startedAt: Date.now() }),
    onError: (e) => setRe({ state: "error", message: (e as Error).message }),
  });

  // Resolve the wait: a new report arrived, or we gave up.
  useEffect(() => {
    if (re.state !== "waiting" && re.state !== "updating") return;
    const since = re.state === "waiting" ? re.since : null;
    if (data?.discovered_at && data.discovered_at !== since) {
      setRe({ state: "done", found: data.software.length });
      return;
    }
    const limit = re.state === "updating" ? UPDATE_TIMEOUT_MS : REDISCOVER_TIMEOUT_MS;
    const t = setTimeout(
      () => setRe({ state: "timeout", afterUpdate: re.state === "updating" }),
      Math.max(limit - (Date.now() - re.startedAt), 0),
    );
    return () => clearTimeout(t);
  }, [re, data?.discovered_at, data?.software.length]);

  if (query.isLoading) return <p>Loading software…</p>;
  if (query.error) return <ErrorText error={query.error} />;

  const software = data?.software ?? [];
  const monitors = data?.monitors ?? {};
  const busy = mut.isPending || updateMut.isPending || waiting;
  const onRediscover = () => {
    setRe({ state: "idle" });
    mut.mutate();
  };
  // A device that has never reported runs an agent without discovery; the
  // fix is updating the agent, so offer that right here.
  const needsAgent = !data?.discovered_at;
  const update = data?.agent_update ?? null;

  return (
    <div>
      <div className="toolbar">
        <span className="muted">
          {data?.discovered_at
            ? `Discovered ${fmtRelative(data.discovered_at)} · re-checked every ${fmtInterval(data.interval_s)}`
            : "No discovery report from this device yet."}
        </span>
        {canManage && (
          <button
            type="button"
            disabled={busy}
            onClick={onRediscover}
            title="Ask the agent to re-run software discovery (and inventory) now"
          >
            {mut.isPending ? "Requesting…" : re.state === "waiting" ? "Discovering…" : "Rediscover now"}
          </button>
        )}
      </div>

      {needsAgent && re.state !== "updating" && re.state !== "done" && (
        <div className="notice warn agent-needed">
          <span>
            {re.state === "unsupported" ? "The request reached the agent, but agent " : "Agent "}
            <strong>{device.agent_version || "(unknown version)"}</strong> has never reported
            software discovery — it was built before Docker/Kubernetes discovery existed and ignores
            the request.{" "}
            {update
              ? `Update it to ${update.version} to enable discovery; it reports by itself after restarting.`
              : "Roll out a newer agent release under Agent Updates to enable it."}
          </span>
          {update && canUpdateAgent && (
            <button
              type="button"
              className="primary"
              disabled={updateMut.isPending}
              onClick={() => updateMut.mutate(update)}
            >
              {updateMut.isPending ? "Offering…" : `Update agent to ${update.version}`}
            </button>
          )}
        </div>
      )}
      <RediscoverStatus re={re} />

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

function RediscoverStatus({ re }: { re: Rediscover }) {
  switch (re.state) {
    case "offline":
      return (
        <p className="notice warn">
          The agent isn't connected, so it can't be asked right now. It runs
          discovery by itself as soon as it starts again.
        </p>
      );
    case "waiting":
      return <p className="notice">Request sent — waiting for the agent's discovery report…</p>;
    case "updating":
      return (
        <p className="notice">
          {re.online
            ? `Update to ${re.version} offered — waiting for the agent to install it, restart and send its first discovery report…`
            : `Update to ${re.version} queued — the device is offline and gets it when it reconnects.`}
        </p>
      );
    case "done":
      return (
        <p className="notice ok">
          Discovery finished: {re.found === 0 ? "no monitored software found" : `${re.found} found`}.
        </p>
      );
    case "timeout":
      return re.afterUpdate ? (
        <p className="notice warn">
          No discovery report yet after the update. Check the device's row under{" "}
          <strong>Agent Updates</strong> — if the update failed (for example an agent installed
          before update signing), use <strong>Upgrade once</strong> there.
        </p>
      ) : (
        <p className="notice warn">
          The agent received the request but hasn't reported back yet. It may still be busy —
          this page updates automatically when the report arrives.
        </p>
      );
    case "error":
      return <p className="notice warn">Request failed: {re.message}</p>;
  }
  return null;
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
