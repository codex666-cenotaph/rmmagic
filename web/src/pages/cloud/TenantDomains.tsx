import { FormEvent, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { CopyButton, ErrorText, fmtRelative, IconActions, IconButton } from "../../components/ui";
import { RedoIcon, TrashIcon } from "../../components/icons";

export function DomainStatusBadge({ d }: { d: api.CloudDomain }) {
  if (d.status === "active") return <span className="badge badge-ok">active</span>;
  if (d.status === "verified") return <span className="badge badge-warn">being configured</span>;
  return <span className="badge badge-warn">waiting for DNS</span>;
}

function DNSRecords({ records }: { records: api.CloudDNSInstruction[] }) {
  if (records.length === 0) return null;
  return (
    <table className="data" style={{ fontSize: 12.5, marginTop: 6 }}>
      <thead>
        <tr>
          <th>Name</th>
          <th>Type</th>
          <th>Value</th>
          <th />
        </tr>
      </thead>
      <tbody>
        {records.map((r) => (
          <tr key={r.name + r.type}>
            <td className="mono">{r.name}</td>
            <td className="mono">{r.type}</td>
            <td className="mono">
              {r.value} <CopyButton text={r.value} />
            </td>
            <td className="muted">{r.note}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/** Host names a tenant is served at by its cluster's proxy: generated
 * ones, and the customer's own domains with the DNS records they need. */
export function TenantDomains({ tenant }: { tenant: api.CloudTenant }) {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const key = ["cloud-tenant-domains", tenant.id];
  const domains = useQuery({
    queryKey: key,
    queryFn: () => api.listCloudTenantDomains(tenant.id),
    refetchInterval: 15_000,
  });
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: key });
    void qc.invalidateQueries({ queryKey: ["cloud-tenants", tenant.id] });
  };
  const publicPorts = tenant.ports.filter((p) => p.public);
  const [hostname, setHostname] = useState("");
  const [portKey, setPortKey] = useState(publicPorts[0]?.key ?? "");
  const [validation, setValidation] = useState<"http01" | "dns01">("http01");
  const add = useMutation({
    mutationFn: () => api.addCloudTenantDomain(tenant.id, { hostname: hostname.trim(), port_key: portKey, validation }),
    onSuccess: () => {
      setHostname("");
      refresh();
    },
  });
  const verify = useMutation({
    mutationFn: (id: string) => api.verifyCloudTenantDomain(tenant.id, id),
    onSuccess: refresh,
  });
  const remove = useMutation({
    mutationFn: (id: string) => api.deleteCloudTenantDomain(tenant.id, id),
    onSuccess: refresh,
  });

  if (domains.isLoading) return <p>Loading…</p>;
  if (domains.error) return <ErrorText error={domains.error} />;
  const data = domains.data!;
  if (!data.cluster) {
    return (
      <p className="muted">
        This tenant's server is not in a <Link to="/cloud/clusters">cluster</Link>, so it is reached directly at
        its server's address and ports (http). Add the server to a cluster to serve the tenant on https with its own
        host names and customer domains.
      </p>
    );
  }
  const label = (k: string) => publicPorts.find((p) => p.key === k)?.label ?? k;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    add.mutate();
  };

  return (
    <div style={{ display: "grid", gap: 14 }}>
      <p className="muted" style={{ margin: 0 }}>
        Served by cluster <strong>{data.cluster.name}</strong> on {data.cluster.public_ip}. Certificates come from
        Let's Encrypt automatically once a name's DNS points here.
      </p>
      <table className="data">
        <thead>
          <tr>
            <th>Host name</th>
            <th>Service</th>
            <th>Status</th>
            {canManage && <th />}
          </tr>
        </thead>
        <tbody>
          {data.domains.map((d) => (
            <tr key={d.id}>
              <td>
                <a href={d.url} target="_blank" rel="noreferrer" className="mono">
                  {d.hostname}
                </a>
                <div className="muted" style={{ fontSize: 12 }}>
                  {d.kind === "generated" ? "generated" : d.validation === "dns01" ? "own domain · DNS validation" : "own domain"}
                </div>
                {d.kind === "custom" && d.status === "pending_dns" && (
                  <>
                    <DNSRecords records={d.dns} />
                    {d.last_error && (
                      <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                        Last check {fmtRelative(d.last_checked_at)}: {d.last_error}
                      </div>
                    )}
                  </>
                )}
              </td>
              <td>{label(d.port_key)}</td>
              <td>
                <DomainStatusBadge d={d} />
              </td>
              {canManage && (
                <td>
                  {d.kind === "custom" && (
                    <IconActions>
                      {d.status === "pending_dns" && (
                        <IconButton
                          label="Check DNS now"
                          name={d.hostname}
                          icon={<RedoIcon />}
                          disabled={verify.isPending}
                          onClick={() => verify.mutate(d.id)}
                        />
                      )}
                      <IconButton
                        label="Remove"
                        name={d.hostname}
                        icon={<TrashIcon />}
                        tone="danger"
                        disabled={remove.isPending}
                        onClick={() => {
                          if (confirm(`Stop serving ${d.hostname}?`)) remove.mutate(d.id);
                        }}
                      />
                    </IconActions>
                  )}
                </td>
              )}
            </tr>
          ))}
        </tbody>
      </table>
      <ErrorText error={verify.error ?? remove.error} />

      {canManage && (
        <form className="form" onSubmit={submit}>
          <h3 style={{ margin: 0 }}>Add the customer's own domain</h3>
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
            <input
              value={hostname}
              onChange={(e) => setHostname(e.target.value)}
              placeholder="cloud.customer.com"
              className="mono"
              style={{ flex: "2 1 220px" }}
              required
            />
            {publicPorts.length > 1 && (
              <select value={portKey} onChange={(e) => setPortKey(e.target.value)} style={{ flex: "1 1 140px" }}>
                {publicPorts.map((p) => (
                  <option key={p.key} value={p.key}>
                    {p.label}
                  </option>
                ))}
              </select>
            )}
          </div>
          <label>
            Certificate validation
            <select value={validation} onChange={(e) => setValidation(e.target.value as "http01" | "dns01")}>
              <option value="http01">HTTP — the customer points the name at {data.cluster.public_ip}</option>
              <option value="dns01" disabled={!data.dns01_available}>
                DNS — the customer adds a one-time _acme-challenge CNAME
                {data.dns01_available ? "" : " (not configured on this server)"}
              </option>
            </select>
            <span className="hint">
              With DNS validation the certificate is issued before the name points here, so the switch has no
              certificate gap. A fixed TXT record can't be used: Let's Encrypt asks for a new value on every renewal.
            </span>
          </label>
          <ErrorText error={add.error} />
          <div className="form-actions">
            <button type="submit" className="primary" disabled={add.isPending || !hostname.trim()}>
              Add domain
            </button>
          </div>
        </form>
      )}
    </div>
  );
}
