import { useMemo } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { CloudIcon, NetworkIcon, ServerIcon, TenantIcon } from "../../components/icons";
import { ErrorText } from "../../components/ui";
import { unhealthyDetail } from "./common";
import { LoadSpikeCharts } from "./LoadSpikeCharts";

const ChevronRight = () => (
  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="m9 18 6-6-6-6" />
  </svg>
);
const Refresh = () => (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M21 12a9 9 0 1 1-2.6-6.4L21 8" />
    <path d="M21 3v5h-5" />
  </svg>
);
const CheckCircle = () => (
  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <circle cx="12" cy="12" r="9" />
    <path d="m8.5 12 2.5 2.5 4.5-5" />
  </svg>
);

/** A cluster's state in one word, for the dashboard. */
export function clusterState(c: api.CloudCluster): { label: string; tone: "ok" | "warn" | "error"; detail: string } {
  if (c.proxy_vip && c.vip_lost_since)
    return { label: "VIP lost", tone: "error", detail: `No proxy holds ${c.proxy_vip}` };
  if (c.proxy_status === "error") return { label: "proxy error", tone: "error", detail: c.proxy_error ?? "A proxy's last sync failed" };
  if (c.proxy_status === "no_proxy") return { label: "no proxy", tone: "warn", detail: "Pick a proxy server for the cluster" };
  if (c.proxy_status === "pending") return { label: "syncing", tone: "warn", detail: "A new proxy configuration is on its way" };
  if (c.proxy_vip && !c.active_proxy_id) return { label: "no active proxy", tone: "warn", detail: `No proxy reports holding ${c.proxy_vip} yet` };
  const active = c.proxies.find((p) => p.server_id === c.active_proxy_id) ?? c.proxies[0];
  return {
    label: "ok",
    tone: "ok",
    detail: c.proxy_vip ? `${c.proxy_vip} on ${active?.server_name ?? "—"}` : `proxy ${active?.server_name ?? "—"}`,
  };
}

interface Attention {
  key: string;
  title: string;
  sub?: string;
  to: string;
  tone: string;
}

export function CloudDashboardPage() {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const summary = useQuery({
    queryKey: ["cloud-summary"],
    queryFn: api.getCloudSummary,
    refetchInterval: 15_000,
  });
  const servers = useQuery({
    queryKey: ["cloud-servers"],
    queryFn: api.listCloudServers,
    refetchInterval: 15_000,
  });
  const tenants = useQuery({
    queryKey: ["cloud-tenants"],
    queryFn: () => api.listCloudTenants(),
    refetchInterval: 15_000,
  });
  const clusters = useQuery({
    queryKey: ["cloud-clusters"],
    queryFn: api.listCloudClusters,
    refetchInterval: 15_000,
  });

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["cloud-summary"] });
    void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
    void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
    void qc.invalidateQueries({ queryKey: ["cloud-clusters"] });
  };

  const serverList = useMemo(() => servers.data?.servers ?? [], [servers.data]);
  const tenantList = useMemo(() => tenants.data?.tenants ?? [], [tenants.data]);
  const clusterList = useMemo(() => clusters.data?.clusters ?? [], [clusters.data]);

  const attention = useMemo(() => {
    const out: Attention[] = [];
    for (const c of clusterList) {
      const st = clusterState(c);
      if (st.tone === "ok") continue;
      out.push({
        key: `cl-${c.id}`,
        title: st.tone === "error" ? `Cluster ${c.name}: ${st.label}` : `Cluster ${c.name} is ${st.label}`,
        sub: st.detail,
        to: `/cloud/clusters/${c.id}`,
        tone: st.tone === "error" ? "var(--red)" : "var(--amber)",
      });
    }
    for (const s of serverList) {
      if (s.status === "offline")
        out.push({
          key: `srv-off-${s.id}`,
          title: `${s.name} is offline`,
          sub: "Its agent hasn't checked in; queued tasks wait for it",
          to: `/cloud/servers/${s.id}`,
          tone: "var(--red)",
        });
      else if (s.probed_at && (!s.docker_version || s.docker_version === "unavailable"))
        out.push({
          key: `srv-docker-${s.id}`,
          title:
            s.docker_version === "unavailable"
              ? `Docker isn't running on ${s.name}`
              : `${s.name} has no Docker yet`,
          sub:
            s.docker_version === "unavailable"
              ? "Start the docker service before provisioning"
              : "It is installed on first provisioning",
          to: `/cloud/servers/${s.id}`,
          tone: "var(--amber)",
        });
    }
    for (const t of tenantList) {
      if (t.status === "error")
        out.push({
          key: `t-err-${t.id}`,
          title: `${t.display_name} failed`,
          sub: t.last_error ?? undefined,
          to: `/cloud/tenants?focus=${t.id}`,
          tone: "var(--red)",
        });
      else if (t.status === "running" && t.health && !t.health.healthy)
        out.push({
          key: `t-down-${t.id}`,
          title: `${t.display_name} is unhealthy`,
          sub: unhealthyDetail(t),
          to: `/cloud/tenants?focus=${t.id}`,
          tone: "var(--red)",
        });
      else if (t.status === "running" && t.last_error)
        out.push({
          key: `t-warn-${t.id}`,
          title: `${t.display_name} needs a look`,
          sub: t.last_error,
          to: `/cloud/tenants?focus=${t.id}`,
          tone: "var(--amber)",
        });
    }
    return out;
  }, [serverList, tenantList, clusterList]);

  if (summary.isLoading) return <p>Loading CloudManager…</p>;
  if (summary.error) return <ErrorText error={summary.error} />;
  const s = summary.data!;
  const metrics = s.server_metrics;

  const pipeline = [
    { label: "Running", count: s.tenants.running, color: "var(--green)", fg: "#0d1117" },
    { label: "Stopped", count: s.tenants.stopped, color: "var(--track)", fg: "var(--text)" },
    { label: "In progress", count: s.tenants.provisioning, color: "var(--amber)", fg: "#0d1117" },
    { label: "Error", count: s.tenants.error, color: "var(--red)", fg: "#fff" },
  ];

  return (
    <div className="ud">
      <h1
        style={{
          position: "absolute",
          width: 1,
          height: 1,
          overflow: "hidden",
          clip: "rect(0 0 0 0)",
          whiteSpace: "nowrap",
        }}
      >
        Cloud Dashboard
      </h1>

      {/* =================== Summary column =================== */}
      <div className="ud-side">
        <section className="ud-panel">
          <div className="ud-title">
            <CloudIcon size={18} />
            <h2>CloudManager</h2>
            <button
              type="button"
              className="icon-btn"
              onClick={refresh}
              aria-label="Refresh dashboard"
              title="Refresh"
              style={{ width: 30, height: 30, minHeight: 30 }}
            >
              <Refresh />
            </button>
          </div>
          <div className="ud-counts ud-num">
            <span title="Cloud servers">
              <ServerIcon size={15} />
              {s.servers.total}
            </span>
            <span title="Tenants">
              <TenantIcon size={15} />
              {s.tenants.total}
            </span>
            <span title="Clusters">
              <NetworkIcon size={15} />
              {clusterList.length}
            </span>
          </div>
          <div className="ud-kv">
            <span>Servers online</span>
            <span className="ud-num">
              {s.servers.online} of {s.servers.total}
            </span>
          </div>
          <div className="ud-kv">
            <span>Tenants running</span>
            <span className="ud-num">{s.tenants.running}</span>
          </div>
          <div className="ud-kv">
            <span>Healthy</span>
            <span className={`ud-num${s.tenants.unhealthy ? " ud-warn" : ""}`}>
              {s.tenants.healthy} of {s.tenants.running}
            </span>
          </div>
          <div className="ud-kv">
            <span>Errors</span>
            <span className={`ud-num${s.tenants.error ? " ud-err" : ""}`}>{s.tenants.error}</span>
          </div>
          {clusterList.length > 0 && (
            <div className="ud-clusters">
              <div className="ud-sub-head">Clusters</div>
              {clusterList.map((c) => {
                const st = clusterState(c);
                return (
                  <Link key={c.id} to={`/cloud/clusters/${c.id}`} className="ud-kv ud-cluster" title={st.detail}>
                    <span>
                      {c.name}
                      <span className="ud-cluster-detail">
                        {c.server_count} server{c.server_count === 1 ? "" : "s"} · {st.detail}
                      </span>
                    </span>
                    <span className={`badge badge-sm ${st.tone === "ok" ? "badge-ok" : st.tone === "error" ? "badge-crit" : "badge-warn"}`}>
                      {st.label}
                    </span>
                  </Link>
                );
              })}
            </div>
          )}
          {canManage && (
            <div style={{ display: "flex", gap: 8, marginTop: 14, flexWrap: "wrap" }}>
              <Link to="/cloud/servers?add=1" className="ud-obtn">
                Add server
              </Link>
              <Link to="/cloud/tenants?provision=1" className="ud-obtn">
                Provision tenant
              </Link>
            </div>
          )}
        </section>

        <section className="ud-panel">
          <div className="ud-panel-head">
            <h2>Needs attention</h2>
            <span className="ud-faint ud-num">{attention.length || ""}</span>
          </div>
          {attention.length === 0 ? (
            <div className="ud-att" style={{ color: "var(--ok-fg)" }}>
              <CheckCircle />
              <span>Nothing needs attention</span>
            </div>
          ) : (
            attention.slice(0, 6).map((a) => (
              <Link key={a.key} to={a.to} className="ud-att">
                <span className="ud-dot" style={{ background: a.tone }} />
                <span className="ud-att-body">
                  <span style={{ display: "block" }}>{a.title}</span>
                  {a.sub && (
                    <span className="ud-att-sub" style={{ display: "block" }}>
                      {a.sub}
                    </span>
                  )}
                </span>
                <span className="ud-chev">
                  <ChevronRight />
                </span>
              </Link>
            ))
          )}
        </section>

        <section className="ud-panel">
          <div className="ud-panel-head">
            <h2>How it works</h2>
          </div>
          <p className="ud-dim" style={{ margin: 0, fontSize: 13, lineHeight: 1.55 }}>
            Cloud servers are RMM devices. Provisioning, start/stop, health checks and cleanup
            run as tasks through each server's RMM agent — no SSH keys or inbound access needed.
          </p>
        </section>
      </div>

      {/* =================== Main column =================== */}
      <div className="ud-main">
        <section className="ud-panel">
          <div className="ud-panel-head">
            <h3>Tenants by status</h3>
            <Link to="/cloud/tenants" className="ud-chev" aria-label="Open tenants">
              <ChevronRight />
            </Link>
          </div>
          <div className="ud-strip" style={{ gridTemplateColumns: "repeat(4, minmax(0, 1fr))" }}>
            {pipeline.map((p) => (
              <div key={p.label} className="ud-strip-cell">
                <div
                  className="ud-strip-bar"
                  style={
                    p.count
                      ? { background: p.color, color: p.fg }
                      : { color: "var(--text-dim)", fontWeight: 500 }
                  }
                >
                  {p.label}
                </div>
                <span className="ud-strip-label">{p.count}</span>
              </div>
            ))}
          </div>
        </section>

        <section className="ud-panel ud-tiles-panel">
          <div>
            <h3 style={{ marginBottom: 10 }}>Servers</h3>
            <div className="ud-tiles">
              {serverList.length === 0 && (
                <span className="ud-faint">
                  No cloud servers yet. {canManage && <Link to="/cloud/servers?add=1">Add one</Link>}
                </span>
              )}
              {serverList.map((srv) => (
                <Link
                  key={srv.id}
                  to={`/cloud/servers/${srv.id}`}
                  className="ud-tile"
                  title={`${srv.name} · ${srv.status} · ${srv.tenant_count} tenant${srv.tenant_count === 1 ? "" : "s"}`}
                >
                  <span className="ud-tile-ic">
                    <ServerIcon size={20} />
                    <span
                      className="ud-tile-st"
                      style={{
                        background:
                          srv.status === "online"
                            ? "var(--green)"
                            : srv.status === "offline"
                              ? "var(--red)"
                              : "var(--text-faint)",
                      }}
                    />
                  </span>
                  <span className="ud-tile-l ud-mono" style={{ fontSize: 11 }}>
                    {srv.name}
                  </span>
                </Link>
              ))}
            </div>
          </div>
          <div>
            <h3 style={{ marginBottom: 10 }}>Tenants</h3>
            <div className="ud-tiles">
              {tenantList.length === 0 && <span className="ud-faint">No tenants provisioned yet.</span>}
              {tenantList.slice(0, 24).map((t) => (
                <Link
                  key={t.id}
                  to={`/cloud/tenants?focus=${t.id}`}
                  className="ud-tile"
                  title={`${t.display_name} · ${t.status} on ${t.server_name}`}
                >
                  <span
                    className="ud-tile-ic"
                    style={{ color: t.status === "running" ? "var(--accent-text)" : "var(--text-faint)" }}
                  >
                    {t.display_name.charAt(0).toUpperCase()}
                    {t.status === "error" && (
                      <span className="ud-tile-st" style={{ background: "var(--red)" }} />
                    )}
                  </span>
                  <span className="ud-tile-l">{t.display_name}</span>
                </Link>
              ))}
            </div>
          </div>
        </section>

        <section className="ud-panel">
          <div className="ud-panel-head">
            <h3>Server load</h3>
            <Link to="/cloud/servers" className="ud-chev" aria-label="Open servers">
              <ChevronRight />
            </Link>
          </div>
          {metrics.length === 0 ? (
            <p className="ud-faint" style={{ margin: 0 }}>
              Load appears once a server's agent reports stats.
            </p>
          ) : (
            <LoadSpikeCharts metrics={metrics} />
          )}
        </section>
      </div>
    </div>
  );
}
