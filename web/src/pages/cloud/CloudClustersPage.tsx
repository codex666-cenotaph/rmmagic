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
  const [proxies, setProxies] = useState<string[]>(cluster?.proxies.map((p) => p.server_id) ?? []);
  const [vip, setVIP] = useState(cluster?.proxy_vip ?? "");
  const [storage, setStorage] = useState<api.CloudCertStorage>(cluster?.cert_storage ?? {});
  const [accessKey, setAccessKey] = useState("");
  const [secretKey, setSecretKey] = useState("");
  const [failover, setFailover] = useState(
    !!cluster?.proxy_vip || !!cluster?.cert_storage?.endpoint || (cluster?.proxies.length ?? 0) > 1,
  );
  const [policy, setPolicy] = useState(cluster?.default_backup_policy_id ?? "");
  const [email, setEmail] = useState(cluster?.acme_email ?? "");
  const [ca, setCA] = useState(cluster?.acme_ca ?? "");
  const [notes, setNotes] = useState(cluster?.notes ?? "");
  const [hostFirewall, setHostFirewall] = useState(cluster?.host_firewall ?? false);
  const [firewallAllow, setFirewallAllow] = useState((cluster?.firewall_allow ?? []).join(", "));

  // A proxy can serve one cluster; servers in another cluster are not offered.
  const candidates = (servers.data?.servers ?? []).filter(
    (s) =>
      s.status !== "decommissioned" &&
      (!s.cluster_id || s.cluster_id === cluster?.id) &&
      !proxies.includes(s.id),
  );
  const serverName = (id: string) =>
    servers.data?.servers.find((s) => s.id === id)?.name ??
    cluster?.proxies.find((p) => p.server_id === id)?.server_name ??
    id;
  const move = (i: number, d: number) => {
    const next = [...proxies];
    [next[i], next[i + d]] = [next[i + d], next[i]];
    setProxies(next);
  };
  const setStore = (k: keyof api.CloudCertStorage, v: string) => setStorage({ ...storage, [k]: v });

  const save = useMutation({
    mutationFn: async () => {
      const body: api.CloudClusterBody = {
        name: name.trim(),
        public_ip: publicIP.trim(),
        base_domain: baseDomain.trim(),
        proxy_server_ids: proxies,
        proxy_vip: failover ? vip.trim() : "",
        cert_storage: failover ? storage : {},
        cert_storage_access_key: failover ? accessKey.trim() : "",
        cert_storage_secret_key: failover ? secretKey.trim() : "",
        default_backup_policy_id: policy || null,
        acme_email: email.trim(),
        acme_ca: ca.trim(),
        notes,
        host_firewall: hostFirewall,
        firewall_allow: firewallAllow
          .split(/[\s,]+/)
          .map((x) => x.trim())
          .filter(Boolean),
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
            The address customers' DNS points at. Forward ports 80 and 443 on it to the proxy server
            {failover ? "s' floating IP" : ""}.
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
        <div className="form-field">
          <span className="form-field-label">Proxy servers</span>
          {proxies.length > 0 && (
            <ol className="proxy-order">
              {proxies.map((id, i) => (
                <li key={id}>
                  <span className="proxy-order-name">
                    {serverName(id)}
                    <span className="muted"> · {i === 0 ? "primary" : `standby ${i}`}</span>
                  </span>
                  <span className="proxy-order-actions">
                    <button type="button" className="btn-sm" disabled={i === 0} onClick={() => move(i, -1)} title="Higher priority">
                      ↑
                    </button>
                    <button
                      type="button"
                      className="btn-sm"
                      disabled={i === proxies.length - 1}
                      onClick={() => move(i, 1)}
                      title="Lower priority"
                    >
                      ↓
                    </button>
                    <button
                      type="button"
                      className="btn-sm"
                      onClick={() => setProxies(proxies.filter((p) => p !== id))}
                      title="No longer a proxy (Caddy is removed from it)"
                    >
                      Remove
                    </button>
                  </span>
                </li>
              ))}
            </ol>
          )}
          {proxies.length < 4 && (
            <select
              value=""
              onChange={(e) => {
                if (!e.target.value) return;
                setProxies([...proxies, e.target.value]);
                if (proxies.length >= 1) setFailover(true);
              }}
            >
              <option value="">{proxies.length ? "Add a standby proxy…" : "Pick a proxy server…"}</option>
              {candidates.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name} ({s.public_host})
                </option>
              ))}
            </select>
          )}
          <span className="hint">
            Run Caddy in Docker on ports 80/443 and join the cluster; they may host tenants too. With more than
            one, the first healthy one in this order holds the floating IP.
          </span>
        </div>
        <label>
          <input type="checkbox" checked={failover} onChange={(e) => setFailover(e.target.checked)} />
          Floating IP and shared certificates (failover)
        </label>
        {failover && (
          <fieldset>
            <legend>Failover</legend>
            <label>
              Floating IP
              <input value={vip} onChange={(e) => setVIP(e.target.value)} className="mono" placeholder="192.168.5.250" />
              <span className="hint">
                A free address on the proxies' network (outside DHCP). keepalived moves it to a standby within
                seconds when the active proxy fails; point the firewall's port forward at it.
              </span>
            </label>
            <label>
              Certificate storage (S3 endpoint)
              <input
                value={storage.endpoint ?? ""}
                onChange={(e) => setStore("endpoint", e.target.value)}
                className="mono"
                placeholder="https://s3.example.com"
              />
            </label>
            <div className="form-pair">
              <label>
                Bucket
                <input value={storage.bucket ?? ""} onChange={(e) => setStore("bucket", e.target.value)} className="mono" />
              </label>
              <label>
                Region
                <input
                  value={storage.region ?? ""}
                  onChange={(e) => setStore("region", e.target.value)}
                  className="mono"
                  placeholder="us-east-1"
                />
              </label>
            </div>
            <label>
              Prefix
              <input
                value={storage.prefix ?? ""}
                onChange={(e) => setStore("prefix", e.target.value)}
                className="mono"
                placeholder={`caddy/${cluster?.id ?? "<cluster id>"}`}
              />
            </label>
            <div className="form-pair">
              <label>
                Access key
                <input
                  value={accessKey}
                  onChange={(e) => setAccessKey(e.target.value)}
                  className="mono"
                  autoComplete="off"
                  placeholder={cluster?.cert_storage_keys_set ? "unchanged" : ""}
                />
              </label>
              <label>
                Secret key
                <input
                  type="password"
                  value={secretKey}
                  onChange={(e) => setSecretKey(e.target.value)}
                  autoComplete="new-password"
                  placeholder={cluster?.cert_storage_keys_set ? "unchanged" : ""}
                />
              </label>
            </div>
            <span className="hint">
              Every proxy keeps certificates and ACME state here, so a standby serves the same certificates when it
              takes over. Use a key for this bucket only: proxies face the internet and should never hold backup
              credentials.
            </span>
          </fieldset>
        )}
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
        <label className="inline">
          <input type="checkbox" checked={hostFirewall} onChange={(e) => setHostFirewall(e.target.checked)} /> Host
          firewall on the cluster's servers
        </label>
        <span className="hint">
          Installs an nftables ruleset on every server: tenant ports accept connections only from the proxies (and the
          floating IP); proxies accept VRRP only from each other. Other traffic is untouched.
        </span>
        {hostFirewall && (
          <label>
            Also allow (IPs or CIDRs)
            <input
              value={firewallAllow}
              onChange={(e) => setFirewallAllow(e.target.value)}
              className="mono"
              placeholder="10.20.0.0/24, 192.0.2.7"
            />
            <span className="hint">For example a monitoring host that checks tenant ports directly. At most 50.</span>
          </label>
        )}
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
  const { hasTenantWide } = useAuth();
  // Clusters are tenant-wide: the server needs cloud.manage for the whole organization.
  const canManage = hasTenantWide("cloud.manage");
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
                    {c.proxies.length ? (
                      c.proxies.map((p, i) => (
                        <span key={p.server_id}>
                          {i > 0 && ", "}
                          <Link to={`/cloud/servers/${p.server_id}`}>{p.server_name}</Link>
                          {c.proxy_vip && p.server_id === c.active_proxy_id && (
                            <span className="muted"> (active)</span>
                          )}
                        </span>
                      ))
                    ) : (
                      <span className="muted">—</span>
                    )}
                    {c.proxy_vip && (
                      <div className="muted mono" style={{ fontSize: 12 }}>
                        VIP {c.proxy_vip}
                      </div>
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
                          disabled={!c.proxies.length || sync.isPending}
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
            Pick a server as proxy (Linux, Docker) and forward ports 80 and 443 of the public IP to it. For failover,
            add standby proxies, a floating IP on their network and S3 storage for the certificates, and forward to
            the floating IP instead.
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
