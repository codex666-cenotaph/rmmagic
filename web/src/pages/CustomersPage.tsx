import { FormEvent, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { DeviceStatusBadge, ErrorText, HealthBadge, Modal, PageHeader, fmtRelative, fmtTime, IconActions, IconButton } from "../components/ui";
import { TenantHealthBadge, TenantStatusBadge } from "./cloud/common";
import { EditIcon, MapPinIcon, TrashIcon } from "../components/icons";

export function CustomersPage() {
  const { can } = useAuth();
  const canManage = can("org.manage");
  const qc = useQueryClient();
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers });
  const [expanded, setExpanded] = useState<string | null>(null);
  const [newName, setNewName] = useState("");
  const [creating, setCreating] = useState(false);

  const createMut = useMutation({
    mutationFn: (name: string) => api.createCustomer(name),
    onSuccess: (created) => {
      setNewName("");
      setCreating(false);
      // Open the new customer straight onto its sites so the next step
      // (adding a site) is right there.
      if (created?.id) setExpanded(created.id);
      void qc.invalidateQueries({ queryKey: ["customers"] });
    },
  });
  const renameMut = useMutation({
    mutationFn: ({ id, name }: { id: string; name: string }) =>
      api.renameCustomer(id, name),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["customers"] }),
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteCustomer(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["customers"] }),
  });

  function onCreate(e: FormEvent) {
    e.preventDefault();
    if (newName.trim()) createMut.mutate(newName.trim());
  }

  if (customers.isLoading) return <p>Loading customers…</p>;
  if (customers.error)
    return (
      <p className="error">
        Failed to load customers: {(customers.error as Error).message}
      </p>
    );

  const list = customers.data?.customers ?? [];

  return (
    <div>
      <PageHeader
        title="Customers"
        description="The organisations you manage. Each customer has one or more sites that devices enroll into."
        actions={
          canManage && (
            <button type="button" className="primary" onClick={() => setCreating(true)}>
              New customer
            </button>
          )
        }
      />
      {creating && (
        <Modal title="New customer" onClose={() => setCreating(false)}>
          <form className="form" onSubmit={onCreate}>
            <label>
              Customer name
              <input
                value={newName}
                autoFocus
                onChange={(e) => setNewName(e.target.value)}
                placeholder="Acme Corp"
                required
              />
            </label>
            <ErrorText error={createMut.error} />
            <div className="form-actions">
              <button type="button" onClick={() => setCreating(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={createMut.isPending}>
                Create customer
              </button>
            </div>
          </form>
        </Modal>
      )}
      {list.length === 0 && <p className="muted">No customers yet.</p>}
      <table className="data customers-table">
        <thead>
          <tr>
            <th>Name</th>
            <th>Created</th>
            <th>Actions</th>
          </tr>
        </thead>
        <tbody>
          {list.map((c) => (
            <CustomerRow
              key={c.id}
              customer={c}
              expanded={expanded === c.id}
              onToggle={() => setExpanded(expanded === c.id ? null : c.id)}
              canManage={canManage}
              onRename={(name) => renameMut.mutate({ id: c.id, name })}
              onDelete={() => {
                if (confirm(`Delete customer "${c.name}"?`)) deleteMut.mutate(c.id);
              }}
            />
          ))}
        </tbody>
      </table>
      <ErrorText error={renameMut.error} />
      <ErrorText error={deleteMut.error} />
    </div>
  );
}

function CustomerRow({
  customer,
  expanded,
  onToggle,
  canManage,
  onRename,
  onDelete,
}: {
  customer: api.Customer;
  expanded: boolean;
  onToggle: () => void;
  canManage: boolean;
  onRename: (name: string) => void;
  onDelete: () => void;
}) {
  return (
    <>
      <tr className={expanded ? "row-expanded" : undefined}>
        <td>
          <button
            type="button"
            className="disclosure"
            aria-expanded={expanded}
            onClick={onToggle}
          >
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="m9 18 6-6-6-6" />
            </svg>
            {customer.name}
          </button>
        </td>
        <td>{fmtTime(customer.created_at)}</td>
        <td>
          <IconActions>
            <IconButton
              label={expanded ? "Hide details" : "Show sites, devices, users and tenants"}
              name={customer.name}
              icon={<MapPinIcon />}
              tone={expanded ? "primary" : undefined}
              onClick={onToggle}
            />
            {canManage && (
              <>
                <IconButton
                  label="Rename"
                  name={customer.name}
                  icon={<EditIcon />}
                  onClick={() => {
                    const name = prompt("New name", customer.name);
                    if (name && name.trim() && name !== customer.name)
                      onRename(name.trim());
                  }}
                />
                <IconButton label="Delete" name={customer.name} icon={<TrashIcon />} tone="danger" onClick={onDelete} />
              </>
            )}
          </IconActions>
        </td>
      </tr>
      {expanded && (
        <tr className="row-detail">
          <td colSpan={3}>
            <CustomerPanel customerId={customer.id} canManage={canManage} />
          </td>
        </tr>
      )}
    </>
  );
}

type CustomerTab = "sites" | "devices" | "users" | "tenants";

// CustomerPanel is what an expanded customer shows: its sites, devices,
// users and CloudManager tenants, one tab each (only the tabs the user may
// see).
function CustomerPanel({ customerId, canManage }: { customerId: string; canManage: boolean }) {
  const { can } = useAuth();
  const tabs: [CustomerTab, string][] = [["sites", "Sites"]];
  if (can("devices.read")) tabs.push(["devices", "Devices"]);
  if (can("users.read")) tabs.push(["users", "Users"]);
  if (can("cloud.read")) tabs.push(["tenants", "Tenants"]);
  const [tab, setTab] = useState<CustomerTab>("sites");
  return (
    <div className="customer-panel">
      <div className="tabs" role="tablist" aria-label="Customer details">
        {tabs.map(([t, label]) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setTab(t)}
          >
            {label}
          </button>
        ))}
      </div>
      {tab === "sites" && <SitesPanel customerId={customerId} canManage={canManage} />}
      {tab === "devices" && <CustomerDevices customerId={customerId} />}
      {tab === "users" && <CustomerUsers customerId={customerId} />}
      {tab === "tenants" && <CustomerTenants customerId={customerId} />}
    </div>
  );
}

const OS_NAMES: Record<string, string> = { windows: "Windows", linux: "Linux", darwin: "macOS" };

function CustomerDevices({ customerId }: { customerId: string }) {
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices });
  if (devices.isLoading) return <p className="muted">Loading devices…</p>;
  if (devices.error) return <ErrorText error={devices.error} />;
  const list = (devices.data?.devices ?? [])
    .filter((d) => d.customer_id === customerId)
    .sort((a, b) => a.hostname.localeCompare(b.hostname));
  return (
    <div className="sites-panel">
      <div className="sites-panel-head">
        <strong>Devices</strong>
        <span className="muted">
          {list.length} device{list.length === 1 ? "" : "s"} across this customer&apos;s sites.{" "}
          <Link to={`/devices?customer=${customerId}`}>Open in Devices</Link>
        </span>
      </div>
      {list.length === 0 ? (
        <p className="sites-empty">No devices enrolled yet.</p>
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th>Device</th>
              <th>Site</th>
              <th>OS</th>
              <th>Status</th>
              <th>Health</th>
              <th>Last seen</th>
            </tr>
          </thead>
          <tbody>
            {list.map((d) => (
              <tr key={d.id}>
                <td>
                  <Link to={`/devices/${d.id}`}>{d.hostname}</Link>
                </td>
                <td>{d.site_name}</td>
                <td>{OS_NAMES[d.os] ?? d.os}</td>
                <td>
                  <DeviceStatusBadge status={d.status} online={d.online} />
                </td>
                <td>
                  <HealthBadge status={d.health} reason={d.health_reason} />
                </td>
                <td className="muted">{d.last_seen_at ? fmtRelative(d.last_seen_at) : "never"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

// Users with a role on this customer or one of its sites. Users with a
// tenant-wide role can reach every customer; they're counted, not listed.
function CustomerUsers({ customerId }: { customerId: string }) {
  const users = useQuery({ queryKey: ["users"], queryFn: api.listUsers });
  const sites = useQuery({ queryKey: ["sites", customerId], queryFn: () => api.listSites(customerId) });
  if (users.isLoading || sites.isLoading) return <p className="muted">Loading users…</p>;
  if (users.error) return <ErrorText error={users.error} />;
  const siteNames = new Map((sites.data?.sites ?? []).map((s) => [s.id, s.name]));
  const scoped: { user: api.User; roles: string[] }[] = [];
  let tenantWide = 0;
  for (const u of users.data?.users ?? []) {
    const roles: string[] = [];
    for (const a of u.assignments) {
      if (a.scope_type === "customer" && a.scope_id === customerId) roles.push(a.role_name);
      else if (a.scope_type === "site" && a.scope_id && siteNames.has(a.scope_id))
        roles.push(`${a.role_name} (site ${siteNames.get(a.scope_id)})`);
    }
    if (roles.length > 0) scoped.push({ user: u, roles });
    else if (u.status === "active" && u.assignments.some((a) => a.scope_type === "tenant")) tenantWide++;
  }
  scoped.sort((a, b) => a.user.email.localeCompare(b.user.email));
  return (
    <div className="sites-panel">
      <div className="sites-panel-head">
        <strong>Users</strong>
        <span className="muted">
          Users with a role on this customer or its sites
          {tenantWide > 0 && `; ${tenantWide} more user${tenantWide === 1 ? " has" : "s have"} tenant-wide access`}.{" "}
          <Link to="/users">Manage users</Link>
        </span>
      </div>
      {scoped.length === 0 ? (
        <p className="sites-empty">No users are assigned to this customer specifically.</p>
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th>User</th>
              <th>Roles</th>
              <th>Status</th>
              <th>MFA</th>
            </tr>
          </thead>
          <tbody>
            {scoped.map(({ user, roles }) => (
              <tr key={user.id}>
                <td>{user.email}</td>
                <td>{roles.join(", ")}</td>
                <td>
                  <span className={user.status === "active" ? "badge badge-ok" : "badge"}>{user.status}</span>
                </td>
                <td>{user.mfa_enabled ? "on" : <span className="muted">off</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

// The customer's CloudManager tenants.
function CustomerTenants({ customerId }: { customerId: string }) {
  const tenants = useQuery({ queryKey: ["cloud-tenants"], queryFn: () => api.listCloudTenants() });
  if (tenants.isLoading) return <p className="muted">Loading tenants…</p>;
  if (tenants.error) return <ErrorText error={tenants.error} />;
  const list = (tenants.data?.tenants ?? [])
    .filter((t) => t.customer_id === customerId)
    .sort((a, b) => (a.display_name || a.name).localeCompare(b.display_name || b.name));
  return (
    <div className="sites-panel">
      <div className="sites-panel-head">
        <strong>Tenants</strong>
        <span className="muted">
          CloudManager environments hosted for this customer.{" "}
          <Link to={`/cloud/tenants?customer=${customerId}`}>Open in CloudManager</Link>
        </span>
      </div>
      {list.length === 0 ? (
        <p className="sites-empty">No tenants assigned to this customer.</p>
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th>Tenant</th>
              <th>Template</th>
              <th>Server</th>
              <th>Status</th>
              <th>Health</th>
            </tr>
          </thead>
          <tbody>
            {list.map((t) => (
              <tr key={t.id}>
                <td>
                  <Link to={`/cloud/tenants?focus=${t.id}`}>{t.display_name || t.name}</Link>
                  {t.display_name && t.display_name !== t.name && <span className="muted mono"> {t.name}</span>}
                </td>
                <td>{t.template_name ?? <span className="muted">—</span>}</td>
                <td>{t.server_name}</td>
                <td>
                  <TenantStatusBadge tenant={t} />
                </td>
                <td>
                  <TenantHealthBadge tenant={t} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

function SitesPanel({
  customerId,
  canManage,
}: {
  customerId: string;
  canManage: boolean;
}) {
  const qc = useQueryClient();
  const sites = useQuery({
    queryKey: ["sites", customerId],
    queryFn: () => api.listSites(customerId),
  });
  const [name, setName] = useState("");
  const [timezone, setTimezone] = useState("");

  const invalidate = () =>
    void qc.invalidateQueries({ queryKey: ["sites", customerId] });

  const createMut = useMutation({
    mutationFn: () => api.createSite(customerId, name.trim(), timezone.trim() || undefined),
    onSuccess: () => {
      setName("");
      setTimezone("");
      invalidate();
    },
  });
  const renameMut = useMutation({
    mutationFn: ({ id, newName }: { id: string; newName: string }) =>
      api.updateSite(id, { name: newName }),
    onSuccess: invalidate,
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteSite(id),
    onSuccess: invalidate,
  });

  if (sites.isLoading) return <p>Loading sites…</p>;
  if (sites.error)
    return (
      <p className="error">Failed to load sites: {(sites.error as Error).message}</p>
    );

  const list = sites.data?.sites ?? [];

  return (
    <div className="sites-panel">
      <div className="sites-panel-head">
        <strong>Sites</strong>
        <span className="muted">
          Devices enroll into a site. Enrollment tokens and site-scoped rules need one.
        </span>
      </div>
      {list.length === 0 ? (
        <p className="sites-empty">No sites yet{canManage ? " — add the first one below." : "."}</p>
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th>Name</th>
              <th>Timezone</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {list.map((s) => (
              <tr key={s.id}>
                <td>{s.name}</td>
                <td>{s.timezone || "—"}</td>
                <td>
                  {canManage && (
                    <IconActions>
                      <IconButton
                        label="Rename"
                        name={s.name}
                        icon={<EditIcon />}
                        onClick={() => {
                          const newName = prompt("New site name", s.name);
                          if (newName && newName.trim() && newName !== s.name)
                            renameMut.mutate({ id: s.id, newName: newName.trim() });
                        }}
                      />
                      <IconButton
                        label="Delete"
                        name={s.name}
                        icon={<TrashIcon />}
                        tone="danger"
                        onClick={() => {
                          if (confirm(`Delete site "${s.name}"?`))
                            deleteMut.mutate(s.id);
                        }}
                      />
                    </IconActions>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {canManage && (
        <form
          className="inline-form sites-add"
          onSubmit={(e) => {
            e.preventDefault();
            if (name.trim()) createMut.mutate();
          }}
        >
          <label>
            Site name
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="e.g. Head office"
              autoFocus={list.length === 0}
              required
            />
          </label>
          <label>
            Timezone (optional)
            <input
              value={timezone}
              onChange={(e) => setTimezone(e.target.value)}
              placeholder="Europe/Amsterdam"
            />
          </label>
          <button type="submit" className="primary" disabled={createMut.isPending}>
            {createMut.isPending ? "Adding…" : "Add site"}
          </button>
        </form>
      )}
      <ErrorText error={createMut.error} />
      <ErrorText error={renameMut.error} />
      <ErrorText error={deleteMut.error} />
    </div>
  );
}
