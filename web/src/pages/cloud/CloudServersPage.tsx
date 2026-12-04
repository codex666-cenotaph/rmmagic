import { FormEvent, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { CHART, Donut, StatCard } from "../../components/charts";
import { EmptyState, ErrorText, fmtRelative, Modal, PageHeader, IconActions, IconButton } from "../../components/ui";
import { FolderBrowser } from "./FolderBrowser";
import { dockerLabel, fmtGB, ServerStatusBadge } from "./common";
import { PulseIcon } from "../../components/icons";

/** Create (device picker) or edit a cloud server. */
export function ServerFormModal({
  server,
  onClose,
  onSaved,
}: {
  server?: api.CloudServer;
  onClose: () => void;
  onSaved: (id: string) => void;
}) {
  const editing = !!server;
  const devices = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    enabled: !editing,
  });
  const servers = useQuery({
    queryKey: ["cloud-servers"],
    queryFn: api.listCloudServers,
    enabled: !editing,
  });
  const [deviceId, setDeviceId] = useState("");
  const [name, setName] = useState(server?.name ?? "");
  const [publicHost, setPublicHost] = useState(server?.public_host ?? "");
  const [dataRoot, setDataRoot] = useState(server?.data_root ?? "");
  const [notes, setNotes] = useState(server?.notes ?? "");
  const [clusterId, setClusterId] = useState(server?.cluster_id ?? "");
  const [privateAddress, setPrivateAddress] = useState(server?.private_address ?? "");
  const [browsing, setBrowsing] = useState(false);
  const clusters = useQuery({ queryKey: ["cloud-clusters"], queryFn: api.listCloudClusters });

  const candidates = useMemo(() => {
    const taken = new Set((servers.data?.servers ?? []).map((s) => s.device_id));
    return (devices.data?.devices ?? []).filter(
      (d) => d.status === "active" && d.os === "linux" && !taken.has(d.id),
    );
  }, [devices.data, servers.data]);
  const picked = candidates.find((d) => d.id === deviceId);

  const save = useMutation({
    mutationFn: async () => {
      const body: api.CloudServerBody = {
        name: name.trim() || picked?.hostname || "",
        public_host: publicHost.trim() || picked?.hostname || "",
        data_root: dataRoot.trim() || null,
        notes,
        tags: server?.tags ?? [],
        cluster_id: clusterId,
        private_address: privateAddress.trim(),
      };
      if (editing) {
        await api.updateCloudServer(server.id, body);
        return server.id;
      }
      const r = await api.createCloudServer({ ...body, device_id: deviceId });
      return r.id;
    },
    onSuccess: (id) => onSaved(id),
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };

  return (
    <>
      <Modal title={editing ? `Edit ${server.name}` : "Add cloud server"} onClose={onClose}>
        <form className="form" onSubmit={submit}>
          {!editing && (
            <label>
              Device
              <select value={deviceId} onChange={(e) => setDeviceId(e.target.value)} required autoFocus>
                <option value="">Select an enrolled Linux device…</option>
                {candidates.map((d) => (
                  <option key={d.id} value={d.id}>
                    {d.hostname} — {d.customer_name} / {d.site_name}
                    {d.online ? "" : " (offline)"}
                  </option>
                ))}
              </select>
              <span className="hint">
                The server's RMM agent runs every CloudManager task as root.{" "}
                {devices.isSuccess && candidates.length === 0 && (
                  <>
                    No eligible devices — <Link to="/enroll">enroll the server</Link> first.
                  </>
                )}
              </span>
            </label>
          )}
          <label>
            Name
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={picked?.hostname ?? "dl360-01"}
            />
          </label>
          <label>
            Public host
            <input
              value={publicHost}
              onChange={(e) => setPublicHost(e.target.value)}
              placeholder={picked?.hostname ?? "cloud01.example.com or 10.0.0.10"}
              className="mono"
            />
            <span className="hint">
              Where users reach this server's tenants. Templates get it as PUBLIC_HOST (e.g. for
              Nextcloud's trusted domain) and tenant links use it.
            </span>
          </label>
          <label>
            Cluster
            <select value={clusterId} onChange={(e) => setClusterId(e.target.value)}>
              <option value="">None (tenants on http://{publicHost || "server"}:&lt;port&gt;)</option>
              {(clusters.data?.clusters ?? []).map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name} — *.{c.base_domain}
                </option>
              ))}
            </select>
            <span className="hint">
              In a <Link to="/cloud/clusters">cluster</Link>, the cluster's proxy serves this server's tenants on
              https with their own host names and certificates.
            </span>
          </label>
          {clusterId && (
            <label>
              Private address
              <input
                value={privateAddress}
                onChange={(e) => setPrivateAddress(e.target.value)}
                placeholder={publicHost || "10.0.0.10"}
                className="mono"
              />
              <span className="hint">
                Where the proxy reaches this server's tenant ports. Empty: the public host.
              </span>
            </label>
          )}
          <label>
            Tenant data root
            <div style={{ display: "flex", gap: 8 }}>
              <input
                value={dataRoot}
                onChange={(e) => setDataRoot(e.target.value)}
                placeholder="Use the global default"
                className="mono"
              />
              {editing && (
                <button type="button" onClick={() => setBrowsing(true)} disabled={server.status !== "online"}>
                  Browse…
                </button>
              )}
            </div>
            <span className="hint">
              Each tenant's stack lives in a subfolder. Changing it doesn't move existing tenants.
            </span>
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
            <button type="submit" className="primary" disabled={save.isPending || (!editing && !deviceId)}>
              {editing ? "Save" : "Add server"}
            </button>
          </div>
        </form>
      </Modal>
      {browsing && server && (
        <FolderBrowser
          serverId={server.id}
          initial={dataRoot || server.effective_data_root}
          onClose={() => setBrowsing(false)}
          onPick={(p) => {
            setDataRoot(p);
            setBrowsing(false);
          }}
        />
      )}
    </>
  );
}

export function CloudServersPage() {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const [params, setParams] = useSearchParams();
  const adding = params.get("add") === "1";
  const setAdding = (on: boolean) => setParams(on ? { add: "1" } : {}, { replace: true });
  const [filter, setFilter] = useState("");

  const servers = useQuery({
    queryKey: ["cloud-servers"],
    queryFn: api.listCloudServers,
    refetchInterval: 15_000,
  });
  const probe = useMutation({
    mutationFn: (id: string) => api.probeCloudServer(id),
    onSuccess: () => {
      setTimeout(() => void qc.invalidateQueries({ queryKey: ["cloud-servers"] }), 3000);
    },
  });

  const list = useMemo(() => servers.data?.servers ?? [], [servers.data]);
  const filtered = useMemo(() => {
    const q = filter.trim().toLowerCase();
    if (!q) return list;
    return list.filter((s) =>
      [s.name, s.hostname, s.public_host, s.customer_name, s.site_name, s.os_info ?? ""]
        .join(" ")
        .toLowerCase()
        .includes(q),
    );
  }, [list, filter]);

  if (servers.isLoading) return <p>Loading servers…</p>;
  if (servers.error) return <ErrorText error={servers.error} />;

  const online = list.filter((s) => s.status === "online").length;
  const offline = list.filter((s) => s.status === "offline").length;
  const decom = list.length - online - offline;
  const tenants = list.reduce((n, s) => n + s.tenant_count, 0);
  const noDocker = list.filter(
    (s) => s.probed_at && (!s.docker_version || s.docker_version === "unavailable"),
  ).length;

  return (
    <div>
      <PageHeader
        title="Servers"
        description="RMM devices that host customer environment stacks. Every task runs through the server's agent."
        actions={
          canManage && (
            <button type="button" className="primary" onClick={() => setAdding(true)}>
              Add server
            </button>
          )
        }
      />

      {list.length === 0 ? (
        <EmptyState
          title="No cloud servers yet"
          action={
            canManage && (
              <button type="button" className="primary" onClick={() => setAdding(true)}>
                Add a server
              </button>
            )
          }
        >
          Enroll an Ubuntu server with the RMM agent, then designate it as a cloud server here.
          Docker is installed automatically on first provisioning.
        </EmptyState>
      ) : (
        <>
          <div className="summary-row">
            <div className="panel summary-chart">
              <h2>Status</h2>
              <Donut
                size={132}
                thickness={16}
                centerLabel="servers"
                segments={[
                  { label: "Online", value: online, color: CHART.online },
                  { label: "Offline", value: offline, color: CHART.offline },
                  { label: "Decommissioned", value: decom, color: CHART.decommissioned },
                ]}
              />
            </div>
            <div className="mini-stats">
              <StatCard label="Servers" value={`${list.length}`} sub={`${online} online`} tone="accent" />
              <StatCard label="Tenants hosted" value={`${tenants}`} sub="across all servers" tone="ok" />
              <StatCard
                label="Offline"
                value={`${offline}`}
                sub={offline ? "tasks queue until back" : "all reporting"}
                tone={offline ? "warn" : "ok"}
              />
              <StatCard
                label="Without Docker"
                value={`${noDocker}`}
                sub={noDocker ? "installed on first provision" : "ready"}
                tone={noDocker ? "warn" : "ok"}
              />
            </div>
          </div>

          <div className="toolbar">
            <input
              type="search"
              className="filter-input"
              placeholder="Search name, host, customer, OS…"
              aria-label="Filter servers"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
            <span className="muted toolbar-count">
              {filtered.length === list.length ? `${list.length} servers` : `${filtered.length} of ${list.length}`}
            </span>
          </div>

          <div className="card table-card">
            <table className="data">
              <thead>
                <tr>
                  <th>Server</th>
                  <th>Customer / Site</th>
                  <th>Hardware</th>
                  <th>Docker</th>
                  <th>Tenants</th>
                  <th>Status</th>
                  <th>Last probe</th>
                  {canManage && <th>Actions</th>}
                </tr>
              </thead>
              <tbody>
                {filtered.map((s) => (
                  <tr key={s.id}>
                    <td>
                      <Link to={`/cloud/servers/${s.id}`}>{s.name}</Link>
                      <div className="muted mono" style={{ fontSize: 12 }}>
                        {s.public_host}
                      </div>
                    </td>
                    <td>
                      {s.customer_name}
                      <div className="muted" style={{ fontSize: 12 }}>
                        {s.site_name}
                      </div>
                    </td>
                    <td className="muted" style={{ fontSize: 12.5 }}>
                      {s.cpu_cores ? `${s.cpu_cores} cores` : "—"} · {fmtGB(s.ram_gb)} RAM
                      <div>
                        {fmtGB(s.disk_used_gb)} / {fmtGB(s.disk_gb)} disk
                      </div>
                    </td>
                    <td className="mono" style={{ fontSize: 12.5 }}>
                      {s.docker_version && s.docker_version !== "unavailable" ? (
                        s.docker_version
                      ) : (
                        <span className="muted">{dockerLabel(s.docker_version)}</span>
                      )}
                    </td>
                    <td>{s.tenant_count}</td>
                    <td>
                      <ServerStatusBadge status={s.status} />
                      {s.last_error && (
                        <div className="error" style={{ fontSize: 12, margin: "4px 0 0" }} title={s.last_error}>
                          probe failed
                        </div>
                      )}
                    </td>
                    <td className="muted">{fmtRelative(s.probed_at)}</td>
                    {canManage && (
                      <td>
                        <IconActions>
                          <IconButton
                            label="Probe"
                            name={s.name}
                            icon={<PulseIcon />}
                            title="Probe: re-discover hardware and Docker through the agent"
                            disabled={s.status === "decommissioned" || probe.isPending}
                            onClick={() => probe.mutate(s.id)}
                          />
                        </IconActions>
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <ErrorText error={probe.error} />
        </>
      )}

      {adding && (
        <ServerFormModal
          onClose={() => setAdding(false)}
          onSaved={() => {
            setAdding(false);
            void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
          }}
        />
      )}
    </div>
  );
}
