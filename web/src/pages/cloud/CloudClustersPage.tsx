import { FormEvent, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import {
  EmptyState,
  ErrorText,
  fmtRelative,
  IconActions,
  IconButton,
  Modal,
  PageHeader,
} from "../../components/ui";
import { EditIcon, RedoIcon, TrashIcon } from "../../components/icons";

const LE_STAGING = "https://acme-staging-v02.api.letsencrypt.org/directory";

export function ProxyStatusBadge({ cluster }: { cluster: api.CloudCluster }) {
  switch (cluster.proxy_status) {
    case "in_sync":
      return <span className="badge badge-ok">in sync</span>;
    case "error":
      return (
        <span className="badge badge-crit" title={cluster.proxy_error ?? ""}>
          sync failed
        </span>
      );
    case "no_proxy":
      return <span className="badge off">no proxy</span>;
    default:
      return <span className="badge badge-warn">updating</span>;
  }
}

export function ClusterFormModal({
  cluster,
  onClose,
  onSaved,
}: {
  cluster?: api.CloudCluster;
  onClose: () => void;
  onSaved: () => void;
}) {
  const editing = !!cluster;
  const servers = useQuery({ queryKey: ["cloud-servers"], queryFn: api.listCloudServers });
  const policies = useQuery({ queryKey: ["cloud-backup-policies"], queryFn: api.listBackupPolicies });
  const [name, setName] = useState(cluster?.name ?? "");
  const [publicIP, setPublicIP] = useState(cluster?.public_ip ?? "");
  const [baseDomain, setBaseDomain] = useState(cluster?.base_domain ?? "");
  const [proxy, setProxy] = useState(cluster?.proxy_server_id ?? "");
  const [policy, setPolicy] = useState(cluster?.default_backup_policy_id ?? "");
  const [email, setEmail] = useState(cluster?.acme_email ?? "");
  const [ca, setCA] = useState(cluster?.acme_ca ?? "");
  const [notes, setNotes] = useState(cluster?.notes ?? "");

  // A proxy can serve one cluster; servers in another cluster are not offered.
  const candidates = (servers.data?.servers ?? []).filter(
    (s) => s.status !== "decommissioned" && (!s.cluster_id || s.cluster_id === cluster?.id),
  );

  const save = useMutation({
    mutationFn: async () => {
      const body: api.CloudClusterBody = {
        name: name.trim(),
        public_ip: publicIP.trim(),
        base_domain: baseDomain.trim(),
        proxy_server_id: proxy || null,
        default_backup_policy_id: policy || null,
        acme_email: email.trim(),
        acme_ca: ca.trim(),
        notes,
      };
      if (editing) await api.updateCloudCluster(cluster.id, body);
      else await api.createCloudCluster(body);
    },
    onSuccess: onSaved,
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };
  const caMode = ca === "" ? "prod" : ca === LE_STAGING ? "staging" : "custom";

  return (
    <Modal title={editing ? `Edit ${cluster.name}` : "Add cluster"} onClose={onClose}>
      <form className="form" onSubmit={submit}>
        <label>
          Name
          <input value={name} onChange={(e) => setName(e.target.value)} required autoFocus placeholder="ams-01" />
        </label>
        <label>
          Public IP
          <input
            value={publicIP}
            onChange={(e) => setPublicIP(e.target.value)}
            required
            className="mono"
            placeholder="203.0.113.10"
          />
          <span className="hint">
            The address customers' DNS points at. Forward ports 80 and 443 on it to the proxy server.
          </span>
        </label>
        <label>
          Base domain
          <input
            value={baseDomain}
            onChange={(e) => setBaseDomain(e.target.value)}
            required
            className="mono"
            placeholder="cloud.example.com"
          />
          <span className="hint">
            Tenants get <span className="mono">&lt;tenant&gt;.{baseDomain || "cloud.example.com"}</span>. Create a
            wildcard record <span className="mono">*.{baseDomain || "cloud.example.com"}</span> → the public IP once.
          </span>
        </label>
        <label>
          Proxy server
          <select value={proxy} onChange={(e) => setProxy(e.target.value)}>
            <option value="">None yet</option>
            {candidates.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} ({s.public_host})
              </option>
            ))}
          </select>
          <span className="hint">
            Runs Caddy in Docker on ports 80/443 and joins the cluster. It may host tenants too.
          </span>
        </label>
        <label>
          Backup policy for new tenants
          <select value={policy} onChange={(e) => setPolicy(e.target.value)}>
            <option value="">Use the global default</option>
            {(policies.data?.policies ?? []).map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          Let's Encrypt e-mail
          <input
            type="email"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            placeholder="ops@example.com"
          />
          <span className="hint">Receives certificate expiry warnings (optional).</span>
        </label>
        <label>
          Certificate authority
          <select
            value={caMode}
            onChange={(e) => setCA(e.target.value === "prod" ? "" : e.target.value === "staging" ? LE_STAGING : ca)}
          >
            <option value="prod">Let's Encrypt</option>
            <option value="staging">Let's Encrypt staging (testing, untrusted certificates)</option>
            <option value="custom">Other ACME directory…</option>
          </select>
          {caMode === "custom" && (
            <input
              value={ca}
              onChange={(e) => setCA(e.target.value)}
              className="mono"
              placeholder="https://acme.example.com/directory"
            />
          )}
        </label>
        <label>
          Notes
          <textarea value={notes} onChange={(e) => setNotes(e.target.value)} rows={2} />
        </label>
        <ErrorText error={save.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            {editing ? "Save" : "Add cluster"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

export function CloudClustersPage() {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const [editing, setEditing] = useState<api.CloudCluster | "new" | null>(null);
  const clusters = useQuery({
    queryKey: ["cloud-clusters"],
    queryFn: api.listCloudClusters,
    refetchInterval: 10_000,
  });
  const refresh = () => void qc.invalidateQueries({ queryKey: ["cloud-clusters"] });
  const sync = useMutation({ mutationFn: api.syncCloudCluster, onSuccess: refresh });
  const remove = useMutation({ mutationFn: api.deleteCloudCluster, onSuccess: refresh });

  if (clusters.isLoading) return <p>Loading clusters…</p>;
  if (clusters.error) return <ErrorText error={clusters.error} />;
  const list = clusters.data?.clusters ?? [];

  return (
    <div>
      <PageHeader
        title="Clusters"
        description="Servers sharing one public IP, proxy and backup policy. The proxy serves every tenant on https with Let's Encrypt certificates."
        actions={
          canManage && (
            <button type="button" className="primary" onClick={() => setEditing("new")}>
              Add cluster
            </button>
          )
        }
      />
      {list.length === 0 ? (
        <EmptyState
          title="No clusters yet"
          action={
            canManage && (
              <button type="button" className="primary" onClick={() => setEditing("new")}>
                Add a cluster
              </button>
            )
          }
        >
          Without a cluster, tenants are reached at http://&lt;server&gt;:&lt;port&gt;, usually only on the local
          network. A cluster puts a reverse proxy in front: one public IP, a host name and a certificate per
          tenant, and customers' own domains.
        </EmptyState>
      ) : (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Cluster</th>
                <th>Public IP</th>
                <th>Proxy</th>
                <th>Servers</th>
                <th>Proxy status</th>
                <th>Last applied</th>
                {canManage && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {list.map((c) => (
                <tr key={c.id}>
                  <td>
                    <Link to={`/cloud/clusters/${c.id}`}>{c.name}</Link>
                    <div className="muted mono" style={{ fontSize: 12 }}>
                      *.{c.base_domain}
                    </div>
                  </td>
                  <td className="mono">{c.public_ip}</td>
                  <td>
                    {c.proxy_server_id ? (
                      <Link to={`/cloud/servers/${c.proxy_server_id}`}>{c.proxy_server_name}</Link>
                    ) : (
                      <span className="muted">—</span>
                    )}
                    {c.caddy_version && (
                      <div className="muted mono" style={{ fontSize: 12 }}>
                        Caddy {c.caddy_version}
                      </div>
                    )}
                  </td>
                  <td>{c.server_count}</td>
                  <td>
                    <ProxyStatusBadge cluster={c} />
                    {c.proxy_status === "error" && c.proxy_error && (
                      <div className="error" style={{ fontSize: 12, margin: "4px 0 0", maxWidth: 320 }}>
                        {c.proxy_error}
                      </div>
                    )}
                  </td>
                  <td className="muted">{fmtRelative(c.applied_at)}</td>
                  {canManage && (
                    <td>
                      <IconActions>
                        <IconButton label="Edit" name={c.name} icon={<EditIcon />} onClick={() => setEditing(c)} />
                        <IconButton
                          label="Sync proxy"
                          name={c.name}
                          icon={<RedoIcon />}
                          title="Push the proxy configuration again"
                          disabled={!c.proxy_server_id || sync.isPending}
                          onClick={() => sync.mutate(c.id)}
                        />
                        <IconButton
                          label="Delete"
                          name={c.name}
                          icon={<TrashIcon />}
                          tone="danger"
                          title={c.server_count ? "Move its servers out of the cluster first" : "Delete cluster"}
                          disabled={c.server_count > 0 || remove.isPending}
                          onClick={() => {
                            if (confirm(`Delete cluster ${c.name}?`)) remove.mutate(c.id);
                          }}
                        />
                      </IconActions>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ErrorText error={sync.error ?? remove.error} />

      <div className="panel" style={{ marginTop: 16 }}>
        <h2>Setting up a cluster</h2>
        <ol style={{ margin: 0, paddingLeft: 20, lineHeight: 1.7 }}>
          <li>
            Pick a server as proxy (Linux, Docker) and forward ports 80 and 443 of the public IP to it.
          </li>
          <li>
            Create a wildcard DNS record <span className="mono">*.&lt;base domain&gt;</span> pointing at the public
            IP.
          </li>
          <li>
            Open the cluster and add its servers (Servers tab → Add server). If the proxy reaches a server on
            another address than its public host, set its private address there.
          </li>
          <li>
            Tenants get <span className="mono">https://&lt;tenant&gt;.&lt;base domain&gt;</span> automatically;
            customers' own domains are added on the tenant.
            {!clusters.data?.dns01_available && (
              <> DNS validation (acme-dns) is not configured on this server, so own domains use HTTP validation.</>
            )}
          </li>
        </ol>
      </div>

      {editing && (
        <ClusterFormModal
          cluster={editing === "new" ? undefined : editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
            void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
          }}
        />
      )}
    </div>
  );
}
