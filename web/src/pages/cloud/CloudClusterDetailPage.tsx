import { FormEvent, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { StatCard } from "../../components/charts";
import {
  ErrorText,
  fmtRelative,
  fmtTime,
  IconActions,
  IconButton,
  Modal,
  Pagination,
  usePageSize,
} from "../../components/ui";
import { EditIcon, EyeIcon, RedoIcon, TrashIcon } from "../../components/icons";
import { ClusterFormModal, ProxyStatusBadge } from "./CloudClustersPage";
import { Meta, ServerMetrics, TaskOutputDialog } from "./CloudServerDetailPage";
import { ClusterMap } from "./ClusterMap";
import { DomainStatusBadge } from "./TenantDomains";
import { ACTION_LABEL, fmtGB, ServerStatusBadge, TaskStatusBadge } from "./common";

const LE_STAGING = "https://acme-staging-v02.api.letsencrypt.org/directory";

type Tab = "overview" | "servers" | "domains" | "proxy" | "log";
const TAB_LABEL: Record<Tab, string> = { overview: "Overview", servers: "Servers", domains: "Host names", proxy: "Proxy", log: "Log" };

function caLabel(ca: string) {
  if (!ca) return "Let's Encrypt";
  if (ca === LE_STAGING) return "Let's Encrypt staging (untrusted)";
  return ca;
}

/** A cluster's own page: its settings, members, host names, proxy and history. */
export function CloudClusterDetailPage() {
  const { id = "" } = useParams();
  const { can, hasTenantWide } = useAuth();
  // Adding or removing a server is checked against that server's site;
  // the cluster itself (settings, proxy sync, delete) is tenant-wide.
  const canManage = can("cloud.manage");
  const canEditCluster = hasTenantWide("cloud.manage");
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [tab, setTab] = useState<Tab>("overview");
  const [editing, setEditing] = useState(false);

  const detail = useQuery({
    queryKey: ["cloud-clusters", id],
    queryFn: () => api.getCloudCluster(id),
    refetchInterval: 10_000,
  });
  const policies = useQuery({ queryKey: ["cloud-backup-policies"], queryFn: api.listBackupPolicies });
  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: ["cloud-clusters"] });
    void qc.invalidateQueries({ queryKey: ["cloud-cluster-tasks", id] });
    void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
  };
  const sync = useMutation({ mutationFn: () => api.syncCloudCluster(id), onSuccess: invalidate });
  const del = useMutation({
    mutationFn: () => api.deleteCloudCluster(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["cloud-clusters"] });
      navigate("/cloud/clusters");
    },
  });

  if (detail.isLoading) return <p>Loading cluster…</p>;
  if (detail.error) return <ErrorText error={detail.error} />;
  const { cluster: c, servers, domains } = detail.data!;
  const online = servers.filter((s) => s.status === "online").length;
  const tenants = servers.reduce((n, s) => n + s.tenant_count, 0);
  const active = domains.filter((d) => d.status === "active").length;
  const policy = (policies.data?.policies ?? []).find((p) => p.id === c.default_backup_policy_id);
  const dot = c.proxy_status === "in_sync" ? "online" : c.proxy_status === "error" ? "offline" : "decom";

  return (
    <div className="device-page">
      <div className="hero-breadcrumb">
        <Link to="/cloud/clusters">Clusters</Link>
        <span aria-hidden="true">/</span>
        <span>{c.name}</span>
      </div>

      <div className="device-hero card">
        <div className="hero-main">
          <div className="hero-title">
            <span className={`status-dot ${dot}`} aria-hidden="true" />
            <h1>{c.name}</h1>
            <ProxyStatusBadge cluster={c} />
          </div>
          <div className="hero-meta">
            <Meta label="Public IP" value={c.public_ip} mono />
            <Meta label="Base domain" value={`*.${c.base_domain}`} mono />
            <Meta
              label={c.proxies.length > 1 ? "Proxy servers" : "Proxy server"}
              value={
                c.proxies.length ? (
                  <>
                    {c.proxies.map((p, i) => (
                      <span key={p.server_id}>
                        {i > 0 && ", "}
                        <Link to={`/cloud/servers/${p.server_id}`}>{p.server_name}</Link>
                        {c.proxy_vip && p.server_id === c.active_proxy_id && " (active)"}
                      </span>
                    ))}
                  </>
                ) : (
                  "None yet"
                )
              }
            />
            {c.proxy_vip && <Meta label="Floating IP" value={c.proxy_vip} mono />}
            <Meta
              label="Certificate storage"
              value={
                c.cert_storage.endpoint
                  ? `${c.cert_storage.endpoint.replace(/^https?:\/\//, "")}/${c.cert_storage.bucket}`
                  : "on each proxy"
              }
              mono={!!c.cert_storage.endpoint}
            />
            <Meta label="Caddy" value={c.caddy_version ?? "—"} mono />
            <Meta label="Config applied" value={fmtRelative(c.applied_at)} />
            <Meta label="Config sent" value={fmtRelative(c.sync_at)} />
            <Meta label="Certificates" value={caLabel(c.acme_ca)} />
            <Meta label="Expiry e-mail" value={c.acme_email || "—"} />
            <Meta
              label="Host firewall"
              value={
                c.host_firewall
                  ? `on${c.firewall_allow.length ? ` (+${c.firewall_allow.length} allowed sources)` : ""}`
                  : "off"
              }
            />
            <Meta
              label="Segmentation"
              value={
                <Link to={`/cloud/clusters/${c.id}/segmentation`}>
                  {c.network_plan
                    ? `DMZ VLAN ${c.network_plan.dmz.vlan} · backend VLAN ${c.network_plan.backend.vlan}`
                    : "Set up…"}
                </Link>
              }
            />
            <Meta
              label="Backup policy (new tenants)"
              value={c.default_backup_policy_id ? (policy?.name ?? "…") : "Global default"}
            />
            <Meta label="Created" value={fmtTime(c.created_at)} />
          </div>
          {c.notes && (
            <p className="muted" style={{ margin: "10px 0 0", whiteSpace: "pre-wrap" }}>
              {c.notes}
            </p>
          )}
        </div>
        {canEditCluster && (
          <div className="hero-actions hero-icon-actions" role="toolbar" aria-label="Cluster actions">
            <button
              type="button"
              className="icon-btn"
              aria-label="Sync proxy"
              title="Push the proxy configuration again"
              disabled={!c.proxies.length || sync.isPending}
              onClick={() => sync.mutate()}
            >
              <RedoIcon />
            </button>
            <button
              type="button"
              className="icon-btn"
              aria-label="Edit cluster"
              title="Edit cluster settings"
              onClick={() => setEditing(true)}
            >
              <EditIcon />
            </button>
            <span className="hero-icon-sep" aria-hidden="true" />
            <button
              type="button"
              className="icon-btn icon-danger"
              aria-label="Delete cluster"
              title={c.server_count ? "Move its servers out of the cluster first" : "Delete cluster"}
              disabled={c.server_count > 0 || del.isPending}
              onClick={() => {
                if (confirm(`Delete cluster ${c.name}?`)) del.mutate();
              }}
            >
              <TrashIcon />
            </button>
          </div>
        )}
      </div>
      {c.proxy_status === "error" && c.proxy_error && <p className="error">Proxy sync failed: {c.proxy_error}</p>}
      <ErrorText error={sync.error || del.error} />

      <div className="stat-grid">
        <StatCard
          label="Servers"
          value={servers.length}
          sub={`${online} online`}
          tone={servers.length && online < servers.length ? "warn" : "default"}
        />
        <StatCard label="Tenants" value={tenants} sub="on the cluster's servers" tone="accent" />
        <StatCard
          label="Host names"
          value={`${active} / ${domains.length}`}
          sub="served on https"
          tone={domains.length === 0 ? "default" : active === domains.length ? "ok" : "warn"}
        />
        <StatCard
          label="Proxy"
          value={
            {
              in_sync: "In sync",
              pending: "Updating",
              error: "Sync failed",
              no_proxy: "No proxy",
            }[c.proxy_status]
          }
          sub={
            c.proxy_vip && c.proxies.length
              ? c.active_proxy_id
                ? `${c.proxies.find((p) => p.server_id === c.active_proxy_id)?.server_name} holds ${c.proxy_vip}`
                : `nobody holds ${c.proxy_vip}`
              : c.caddy_version
                ? `Caddy ${c.caddy_version}`
                : "not running yet"
          }
          tone={c.proxy_status === "in_sync" ? "ok" : c.proxy_status === "error" ? "error" : "warn"}
        />
      </div>

      <div className="tabs" role="tablist">
        {(Object.keys(TAB_LABEL) as Tab[]).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setTab(t)}
          >
            {TAB_LABEL[t]}
          </button>
        ))}
      </div>

      {tab === "overview" && <ClusterMap cluster={c} servers={servers} domains={domains} />}
      {tab === "servers" && <ClusterServers cluster={c} servers={servers} canManage={canManage} onChanged={invalidate} />}
      {tab === "domains" && <ClusterDomains cluster={c} domains={domains} />}
      {tab === "proxy" && <ClusterProxy cluster={c} servers={servers} />}
      {tab === "log" && <ClusterLog clusterId={c.id} servers={servers} />}

      {editing && (
        <ClusterFormModal
          cluster={c}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            invalidate();
          }}
        />
      )}
    </div>
  );
}

function ClusterServers({
  cluster,
  servers,
  canManage,
  onChanged,
}: {
  cluster: api.CloudCluster;
  servers: api.CloudServer[];
  canManage: boolean;
  onChanged: () => void;
}) {
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<api.CloudServer | null>(null);
  const remove = useMutation({
    mutationFn: (s: api.CloudServer) => api.removeCloudClusterServer(cluster.id, s.id),
    onSuccess: onChanged,
  });

  return (
    <>
      <div className="toolbar">
        <span className="muted toolbar-count">
          {servers.length} server{servers.length === 1 ? "" : "s"} behind {cluster.public_ip}
        </span>
        {canManage && (
          <button type="button" className="primary" onClick={() => setAdding(true)} style={{ marginLeft: "auto" }}>
            Add server
          </button>
        )}
      </div>
      <ErrorText error={remove.error} />
      {servers.length === 0 ? (
        <div className="panel">
          <p className="muted" style={{ margin: 0 }}>
            No servers in this cluster yet. Add the servers whose tenants the proxy should serve.
          </p>
        </div>
      ) : (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Server</th>
                <th>Status</th>
                <th>Proxy reaches it at</th>
                <th>Tenants</th>
                {cluster.host_firewall && <th>Firewall</th>}
                <th>Hardware</th>
                {canManage && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {servers.map((s) => {
                const node = cluster.proxies.find((p) => p.server_id === s.id);
                const isProxy = !!node;
                return (
                  <tr key={s.id}>
                    <td>
                      <Link to={`/cloud/servers/${s.id}`}>{s.name}</Link>{" "}
                      {node && <ProxyRoleBadge cluster={cluster} node={node} />}
                      <div className="muted" style={{ fontSize: 12 }}>
                        {s.customer_name} / {s.site_name}
                      </div>
                    </td>
                    <td>
                      <ServerStatusBadge status={s.status} />
                    </td>
                    <td className="mono">
                      {s.private_address || s.public_host}
                      <div className="muted" style={{ fontSize: 12, fontFamily: "inherit" }}>
                        {s.private_address ? "private address" : "public host"}
                      </div>
                    </td>
                    <td>{s.tenant_count}</td>
                    {cluster.host_firewall && (
                      <td>
                        <FirewallBadge server={s} />
                      </td>
                    )}
                    <td className="muted">
                      {s.cpu_cores ? `${s.cpu_cores} cores · ${fmtGB(s.ram_gb)}` : "—"}
                    </td>
                    {canManage && (
                      <td>
                        <IconActions>
                          <IconButton
                            label="Change address"
                            name={s.name}
                            icon={<EditIcon />}
                            title="Change the address the proxy reaches this server at"
                            onClick={() => setEditing(s)}
                          />
                          <IconButton
                            label="Remove from cluster"
                            name={s.name}
                            icon={<TrashIcon />}
                            tone="danger"
                            title={
                              isProxy
                                ? "This is one of the cluster's proxies; take it off the proxies first (Edit cluster)"
                                : "Remove from cluster"
                            }
                            disabled={isProxy || remove.isPending}
                            onClick={() => {
                              if (
                                confirm(
                                  `Remove ${s.name} from ${cluster.name}? Its ${s.tenant_count} tenant(s) lose their https host names under ${cluster.base_domain} and are reached at http://${s.public_host}:<port> again.`,
                                )
                              )
                                remove.mutate(s);
                            }}
                          />
                        </IconActions>
                      </td>
                    )}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {adding && (
        <ClusterServerModal
          cluster={cluster}
          onClose={() => setAdding(false)}
          onSaved={() => {
            setAdding(false);
            onChanged();
          }}
        />
      )}
      {editing && (
        <ClusterServerModal
          cluster={cluster}
          server={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            onChanged();
          }}
        />
      )}
    </>
  );
}

/** Add a server to the cluster, or change a member's private address. */
function ClusterServerModal({
  cluster,
  server,
  onClose,
  onSaved,
}: {
  cluster: api.CloudCluster;
  server?: api.CloudServer;
  onClose: () => void;
  onSaved: () => void;
}) {
  const editing = !!server;
  const all = useQuery({ queryKey: ["cloud-servers"], queryFn: api.listCloudServers, enabled: !editing });
  const clusters = useQuery({ queryKey: ["cloud-clusters"], queryFn: api.listCloudClusters, enabled: !editing });
  const [serverId, setServerId] = useState(server?.id ?? "");
  const [address, setAddress] = useState(server?.private_address ?? "");

  // A server proxying another cluster can't move; everything else can.
  const proxyOf = new Map(
    (clusters.data?.clusters ?? []).flatMap((c) => c.proxies.map((p) => [p.server_id, c.name] as const)),
  );
  const candidates = (all.data?.servers ?? []).filter(
    (s) => s.status !== "decommissioned" && s.cluster_id !== cluster.id,
  );
  const picked = server ?? candidates.find((s) => s.id === serverId);

  const save = useMutation({
    mutationFn: () =>
      api.addCloudClusterServer(cluster.id, { server_id: serverId, private_address: address.trim() }),
    onSuccess: onSaved,
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };

  return (
    <Modal title={editing ? `${server.name} in ${cluster.name}` : `Add a server to ${cluster.name}`} onClose={onClose}>
      <form className="form" onSubmit={submit}>
        {!editing && (
          <label>
            Server
            <select value={serverId} onChange={(e) => setServerId(e.target.value)} required autoFocus>
              <option value="" disabled>
                {all.isLoading ? "Loading servers…" : candidates.length ? "Pick a server" : "No other servers"}
              </option>
              {candidates.map((s) => {
                const proxying = proxyOf.get(s.id);
                return (
                  <option key={s.id} value={s.id} disabled={!!proxying}>
                    {s.name} ({s.public_host})
                    {proxying
                      ? ` — proxy of ${proxying}`
                      : s.cluster_id
                        ? ` — moves from ${s.cluster_name}`
                        : ""}
                  </option>
                );
              })}
            </select>
            {picked?.cluster_id && picked.cluster_id !== cluster.id && (
              <span className="hint">
                Its tenants move to host names under {cluster.base_domain}; the names under its current cluster stop
                working.
              </span>
            )}
          </label>
        )}
        <label>
          Private address
          <input
            value={address}
            onChange={(e) => setAddress(e.target.value)}
            className="mono"
            placeholder={picked?.public_host ?? "192.168.5.13"}
          />
          <span className="hint">
            The address the proxy reaches this server's tenant ports at, e.g. its LAN or DMZ IP. Leave empty to use its
            public host{picked ? ` (${picked.public_host})` : ""}.
          </span>
        </label>
        <ErrorText error={save.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending || !serverId}>
            {editing ? "Save" : "Add server"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

function ClusterDomains({ cluster, domains }: { cluster: api.CloudCluster; domains: api.CloudClusterDomain[] }) {
  const [filter, setFilter] = useState("");
  const q = filter.trim().toLowerCase();
  const list = q
    ? domains.filter((d) => d.hostname.includes(q) || d.tenant_name.toLowerCase().includes(q))
    : domains;
  return (
    <>
      <div className="toolbar">
        <input
          type="search"
          placeholder="Filter host name or tenant…"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          aria-label="Filter host names"
        />
        <span className="muted toolbar-count">
          Generated names need one DNS record: <span className="mono">*.{cluster.base_domain}</span> →{" "}
          <span className="mono">{cluster.public_ip}</span>. Customers' own domains are added on the tenant.
        </span>
      </div>
      {domains.length === 0 ? (
        <div className="panel">
          <p className="muted" style={{ margin: 0 }}>
            No host names yet. Tenants on the cluster's servers get{" "}
            <span className="mono">&lt;tenant&gt;.{cluster.base_domain}</span> automatically.
          </p>
        </div>
      ) : (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Host name</th>
                <th>Tenant</th>
                <th>Port</th>
                <th>Kind</th>
                <th>Status</th>
                <th>Serving since</th>
              </tr>
            </thead>
            <tbody>
              {list.map((d) => (
                <tr key={d.id}>
                  <td className="mono">
                    {d.status === "active" ? (
                      <a href={d.url} target="_blank" rel="noreferrer">
                        {d.hostname}
                      </a>
                    ) : (
                      d.hostname
                    )}
                    {d.last_error && (
                      <div className="error" style={{ fontSize: 12, margin: "2px 0 0", fontFamily: "inherit" }}>
                        {d.last_error}
                      </div>
                    )}
                  </td>
                  <td>
                    <Link to={`/cloud/tenants?focus=${d.tenant_id}`}>{d.tenant_name}</Link>
                    <div className="muted" style={{ fontSize: 12 }}>
                      on {d.server_name}
                    </div>
                  </td>
                  <td className="mono muted">{d.port_key}</td>
                  <td>
                    {d.kind === "generated" ? "generated" : "customer"}
                    {d.kind === "custom" && (
                      <div className="muted" style={{ fontSize: 12 }}>
                        {d.validation === "dns01" ? "DNS validation" : "HTTP validation"}
                      </div>
                    )}
                  </td>
                  <td>
                    <DomainStatusBadge d={d} />
                  </td>
                  <td className="muted">{fmtRelative(d.active_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

/** The proxy's role: with a floating IP, who holds it right now. */
function ProxyRoleBadge({ cluster, node }: { cluster: api.CloudCluster; node: api.CloudClusterProxy }) {
  if (!cluster.proxy_vip) return <span className="badge badge-ok">proxy</span>;
  switch (node.vrrp_state) {
    case "MASTER":
      return (
        <span className="badge badge-ok" title={`Holds ${cluster.proxy_vip}`}>
          proxy · active
        </span>
      );
    case "BACKUP":
      return (
        <span className="badge" title={`Takes over ${cluster.proxy_vip} if the proxies before it fail`}>
          proxy · standby
        </span>
      );
    case "FAULT":
    case "STOPPED":
      return (
        <span className="badge badge-crit" title="Caddy or keepalived is not healthy; it can't take over">
          proxy · {node.vrrp_state.toLowerCase()}
        </span>
      );
    default:
      return <span className="badge badge-warn">proxy · unknown</span>;
  }
}

function ClusterProxy({ cluster: c, servers }: { cluster: api.CloudCluster; servers: api.CloudServer[] }) {
  if (!c.proxies.length)
    return (
      <div className="panel">
        <p className="muted" style={{ margin: 0 }}>
          No proxy server yet. Edit the cluster and pick one: it runs Caddy on ports 80 and 443 for every tenant in the
          cluster.
        </p>
      </div>
    );
  const byId = new Map(servers.map((s) => [s.id, s]));
  const active = c.proxies.find((p) => p.server_id === c.active_proxy_id) ?? c.proxies[0];
  const activeServer = byId.get(active.server_id) ?? null;
  const target = c.proxy_vip
    ? c.proxy_vip
    : activeServer
      ? activeServer.private_address || activeServer.public_host
      : null;
  return (
    <div className="stats-tab">
      {c.proxy_vip && c.vip_lost_since && (
        <div className="warning" role="alert">
          <strong>No proxy holds the floating IP {c.proxy_vip}</strong> since {fmtRelative(c.vip_lost_since)}: tenants
          behind the cluster are unreachable.{" "}
          {c.vip_remediated_at
            ? `keepalived was restarted automatically ${c.vip_remediations}× (last ${fmtRelative(c.vip_remediated_at)}); it is tried again every 10 minutes while the address stays lost.`
            : "keepalived is restarted automatically if this lasts more than 2 minutes."}
        </div>
      )}
      {c.proxies.map((p) => {
        const srv = byId.get(p.server_id) ?? null;
        const checks: { ok: boolean; label: string; detail: string }[] = [
          {
            ok: srv?.status === "online",
            label: "Server online",
            detail: srv ? `${srv.name} is ${srv.status}` : "the server is not visible to you",
          },
          {
            ok: !!p.caddy_version,
            label: "Caddy running",
            detail: p.caddy_version ? `Caddy ${p.caddy_version} in container rmm-proxy` : "not reported yet",
          },
          {
            ok: p.status === "in_sync",
            label: "Configuration in sync",
            detail:
              p.status === "in_sync"
                ? `applied ${fmtRelative(p.applied_at)}`
                : p.status === "error"
                  ? (p.error ?? "the last sync failed")
                  : `sent ${fmtRelative(p.sync_at)}, waiting for the proxy`,
          },
        ];
        if (c.proxy_vip)
          checks.push({
            ok: p.vrrp_state === "MASTER" || p.vrrp_state === "BACKUP",
            label: "Floating IP",
            detail:
              p.vrrp_state === "MASTER"
                ? `holds ${c.proxy_vip} (reported ${fmtRelative(p.vrrp_state_at)})`
                : p.vrrp_state === "BACKUP"
                  ? `standby, takes over ${c.proxy_vip} if the proxies before it fail`
                  : p.vrrp_state
                    ? `keepalived reports ${p.vrrp_state}: this proxy can't take over`
                    : "not reported yet",
          });
        if (c.proxy_vip && p.vip_held !== null && (p.vip_held || p.vrrp_state === "MASTER"))
          checks.push({
            ok: !!p.vip_held,
            label: "Address on the interface",
            detail: p.vip_held
              ? `${c.proxy_vip} is on this server (checked ${fmtRelative(p.vip_checked_at)})`
              : `keepalived says it holds ${c.proxy_vip}, but the address isn't on any interface (checked ${fmtRelative(p.vip_checked_at)})`,
          });
        return (
          <div className="panel" key={p.server_id}>
            <h2>
              <Link to={`/cloud/servers/${p.server_id}`}>{p.server_name}</Link>{" "}
              <span className="muted" style={{ fontWeight: 400, fontSize: 13 }}>
                {p.position === 0 ? "primary" : `standby ${p.position}`}
                {c.proxy_vip && ` · priority ${p.priority}`}
              </span>{" "}
              <ProxyRoleBadge cluster={c} node={p} />
            </h2>
            <ul style={{ listStyle: "none", margin: 0, padding: 0, lineHeight: 1.9 }}>
              {checks.map((ch) => (
                <li key={ch.label}>
                  <span className={ch.ok ? "badge badge-ok" : "badge badge-warn"} style={{ minWidth: 34 }}>
                    {ch.ok ? "ok" : "check"}
                  </span>{" "}
                  <strong>{ch.label}</strong> <span className="muted">— {ch.detail}</span>
                </li>
              ))}
            </ul>
          </div>
        );
      })}
      <div className="panel">
        <h2>Reaching the proxy</h2>
        <p className="muted" style={{ margin: 0, fontSize: 12.5 }}>
          From the internet, ports 80 and 443 of <span className="mono">{c.public_ip}</span> must be forwarded to{" "}
          {target ? <span className="mono">{target}</span> : "the proxy server"}
          {c.proxy_vip ? ", the floating IP: it follows the active proxy, so the rule never changes" : ""}. Let's
          Encrypt validates every host name over port 80 before it issues a certificate.
          {c.proxy_vip && (
            <>
              {" "}
              The proxies elect who holds it with VRRP (IP protocol 112, multicast 224.0.0.18) on their shared network;
              a host firewall between them must allow it.
            </>
          )}
          {c.proxies.length > 1 && !c.cert_storage.endpoint && (
            <> Without shared certificate storage a standby has no certificates when it takes over.</>
          )}
        </p>
      </div>
      {activeServer && <ServerMetrics server={activeServer} diskPct={null} />}
    </div>
  );
}

function ClusterLog({ clusterId, servers }: { clusterId: string; servers: api.CloudServer[] }) {
  const [open, setOpen] = useState<api.CloudTask | null>(null);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("cloud-cluster-log", 25);
  const tasks = useQuery({
    queryKey: ["cloud-cluster-tasks", clusterId],
    queryFn: () => api.listCloudClusterTasks(clusterId),
    refetchInterval: 5_000,
  });
  if (tasks.isLoading) return <p>Loading log…</p>;
  if (tasks.error) return <ErrorText error={tasks.error} />;
  const names = new Map(servers.map((s) => [s.id, s.name]));
  const list = tasks.data?.tasks ?? [];
  const lastPage = Math.max(0, Math.ceil(list.length / pageSize) - 1);
  const cur = Math.min(page, lastPage);
  const rows = list.slice(cur * pageSize, (cur + 1) * pageSize);
  return (
    <>
      <div className="toolbar">
        <span className="muted toolbar-count">
          Proxy updates and tenants being told their new addresses, on the cluster's servers
        </span>
      </div>
      {list.length === 0 ? (
        <div className="panel">
          <p className="muted" style={{ margin: 0 }}>
            No proxy activity yet.
          </p>
        </div>
      ) : (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Task</th>
                <th>Server</th>
                <th>Status</th>
                <th>Queued</th>
                <th>Finished</th>
                <th>Output</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((t) => (
                <tr key={t.id}>
                  <td>{ACTION_LABEL[t.action]}</td>
                  <td>
                    <Link to={`/cloud/servers/${t.server_id}`}>{names.get(t.server_id) ?? "server"}</Link>
                  </td>
                  <td>
                    <TaskStatusBadge status={t.status} />
                  </td>
                  <td className="muted">{fmtTime(t.created_at)}</td>
                  <td className="muted">{fmtTime(t.finished_at)}</td>
                  <td>
                    <IconActions>
                      <IconButton
                        label="View output"
                        name={ACTION_LABEL[t.action]}
                        icon={<EyeIcon />}
                        onClick={() => setOpen(t)}
                      />
                    </IconActions>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {list.length > 0 && (
        <Pagination
          page={cur}
          pageSize={pageSize}
          total={list.length}
          noun="tasks"
          onPage={setPage}
          onPageSize={(n) => {
            setPageSize(n);
            setPage(0);
          }}
        />
      )}
      {open && <TaskOutputDialog task={open} onClose={() => setOpen(null)} />}
    </>
  );
}

/** Host firewall state of one cluster server. */
export function FirewallBadge({ server }: { server: api.CloudServer }) {
  switch (server.firewall_status) {
    case "in_sync":
      return <span className="badge badge-ok">applied</span>;
    case "pending":
      return <span className="badge badge-warn">pending</span>;
    case "error":
      return (
        <span className="badge badge-crit" title={server.firewall_error ?? undefined}>
          error
        </span>
      );
    default:
      return <span className="badge">off</span>;
  }
}
