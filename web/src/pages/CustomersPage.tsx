import { FormEvent, ReactNode, useState } from "react";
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

type CustomerTab = "overview" | "sites" | "devices" | "users" | "tenants";

// What the Devices tab shows when the overview sends the user there from
// one slice of a chart: only that site, health state or connection state.
type DeviceFilter = { site?: string; health?: api.HealthStatus; online?: boolean };

// CustomerPanel is what an expanded customer shows: an overview of the
// customer at a glance, then its sites, devices, users and CloudManager
// tenants, one tab each (only the tabs the user may see).
function CustomerPanel({ customerId, canManage }: { customerId: string; canManage: boolean }) {
  const { can } = useAuth();
  const tabs: [CustomerTab, string][] = [
    ["overview", "Overview"],
    ["sites", "Sites"],
  ];
  if (can("devices.read")) tabs.push(["devices", "Devices"]);
  if (can("users.read")) tabs.push(["users", "Users"]);
  if (can("cloud.read")) tabs.push(["tenants", "Tenants"]);
  const [tab, setTab] = useState<CustomerTab>("overview");
  const [deviceFilter, setDeviceFilter] = useState<DeviceFilter>({});
  const open = (t: CustomerTab, filter: DeviceFilter = {}) => {
    setDeviceFilter(filter);
    setTab(t);
  };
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
            onClick={() => open(t)}
          >
            {label}
          </button>
        ))}
      </div>
      {tab === "overview" && <CustomerOverview customerId={customerId} onOpen={open} />}
      {tab === "sites" && <SitesPanel customerId={customerId} canManage={canManage} />}
      {tab === "devices" && (
        <CustomerDevices customerId={customerId} filter={deviceFilter} onClearFilter={() => setDeviceFilter({})} />
      )}
      {tab === "users" && <CustomerUsers customerId={customerId} />}
      {tab === "tenants" && <CustomerTenants customerId={customerId} />}
    </div>
  );
}

const HEALTH_ORDER: api.HealthStatus[] = ["healthy", "warning", "critical", "unknown"];
const HEALTH_COLOR: Record<api.HealthStatus, string> = {
  healthy: "var(--green)",
  warning: "var(--amber)",
  critical: "var(--red)",
  unknown: "var(--border-strong)",
};

type Slice = { key: string; label: string; value: number; color: string; onClick?: () => void };

// Donut draws slices as a ring; each slice (and its legend row) is a button
// when it has an onClick.
function Donut({ slices, center, label }: { slices: Slice[]; center: string; label: string }) {
  const total = slices.reduce((s, x) => s + x.value, 0);
  const r = 34;
  const c = 2 * Math.PI * r;
  let offset = 0;
  return (
    <div className="co-donut-wrap">
      <svg className="co-donut" viewBox="0 0 88 88" role="img" aria-label={label}>
        <circle cx="44" cy="44" r={r} className="co-donut-track" />
        {total > 0 &&
          slices.map((s) => {
            if (s.value === 0) return null;
            const len = (s.value / total) * c;
            const el = (
              <circle
                key={s.key}
                cx="44"
                cy="44"
                r={r}
                className={s.onClick ? "co-donut-seg clickable" : "co-donut-seg"}
                stroke={s.color}
                strokeDasharray={`${len} ${c - len}`}
                strokeDashoffset={-offset}
                onClick={(e) => {
                  e.stopPropagation();
                  s.onClick?.();
                }}
              >
                <title>{`${s.label}: ${s.value}`}</title>
              </circle>
            );
            offset += len;
            return el;
          })}
        <text x="44" y="44" className="co-donut-center">
          {center}
        </text>
      </svg>
      <Legend slices={slices} />
    </div>
  );
}

function Legend({ slices }: { slices: Slice[] }) {
  return (
    <ul className="co-legend">
      {slices.map((s) => (
        <li key={s.key}>
          <button
            type="button"
            className="co-legend-btn"
            disabled={!s.onClick || s.value === 0}
            onClick={(e) => {
              e.stopPropagation();
              s.onClick?.();
            }}
          >
            <i style={{ background: s.color }} />
            <span>{s.label}</span>
            <strong>{s.value}</strong>
          </button>
        </li>
      ))}
    </ul>
  );
}

// Bars draws one horizontal bar per row, scaled to the largest; each row
// is a button when it has an onClick.
function Bars({ rows, empty }: { rows: Slice[]; empty: string }) {
  if (rows.length === 0) return <p className="muted co-empty">{empty}</p>;
  const max = Math.max(1, ...rows.map((r) => r.value));
  return (
    <ul className="co-bars">
      {rows.map((r) => (
        <li key={r.key}>
          <button
            type="button"
            className="co-bar-row"
            disabled={!r.onClick}
            title={`${r.label}: ${r.value}`}
            onClick={(e) => {
              e.stopPropagation();
              r.onClick?.();
            }}
          >
            <span className="co-bar-label">{r.label}</span>
            <span className="co-bar-track">
              <i style={{ width: `${r.value ? Math.max(3, (r.value / max) * 100) : 0}%`, background: r.color }} />
            </span>
            <strong>{r.value}</strong>
          </button>
        </li>
      ))}
    </ul>
  );
}

// OverviewCard is one tile of the overview: the whole card opens its tab,
// the chart inside can open a narrower view.
function OverviewCard({
  title,
  value,
  sub,
  onOpen,
  children,
}: {
  title: string;
  value: ReactNode;
  sub?: ReactNode;
  onOpen: () => void;
  children?: ReactNode;
}) {
  return (
    <div
      className="co-card"
      role="link"
      tabIndex={0}
      aria-label={`Open ${title}`}
      onClick={onOpen}
      onKeyDown={(e) => {
        if (e.target === e.currentTarget && (e.key === "Enter" || e.key === " ")) {
          e.preventDefault();
          onOpen();
        }
      }}
    >
      <div className="co-card-head">
        <span className="co-card-title">{title}</span>
        <span className="co-card-open" aria-hidden="true">
          Open ›
        </span>
      </div>
      <div className="co-card-value">{value}</div>
      {sub && <div className="co-card-sub muted">{sub}</div>}
      {children}
    </div>
  );
}

// CustomerOverview is the customer at a glance: a small dashboard of the
// other tabs. Every card opens its tab; chart slices open the Devices tab
// filtered to that slice.
function CustomerOverview({
  customerId,
  onOpen,
}: {
  customerId: string;
  onOpen: (t: CustomerTab, filter?: DeviceFilter) => void;
}) {
  const { can } = useAuth();
  const canDevices = can("devices.read");
  const canUsers = can("users.read");
  const canCloud = can("cloud.read");
  const sites = useQuery({ queryKey: ["sites", customerId], queryFn: () => api.listSites(customerId) });
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices, enabled: canDevices });
  const users = useQuery({ queryKey: ["users"], queryFn: api.listUsers, enabled: canUsers });
  const tenants = useQuery({ queryKey: ["cloud-tenants"], queryFn: () => api.listCloudTenants(), enabled: canCloud });

  const siteList = sites.data?.sites ?? [];
  const deviceList = (devices.data?.devices ?? []).filter((d) => d.customer_id === customerId);
  const active = deviceList.filter((d) => d.status === "active");
  const online = active.filter((d) => d.online).length;

  const perSite = new Map<string, number>(siteList.map((s) => [s.id, 0]));
  for (const d of deviceList) perSite.set(d.site_id, (perSite.get(d.site_id) ?? 0) + 1);
  const siteRows: Slice[] = siteList
    .map((s) => ({
      key: s.id,
      label: s.name,
      value: perSite.get(s.id) ?? 0,
      color: "var(--accent)",
      onClick: canDevices ? () => onOpen("devices", { site: s.id }) : undefined,
    }))
    .sort((a, b) => b.value - a.value || a.label.localeCompare(b.label));

  const healthSlices: Slice[] = HEALTH_ORDER.map((h) => ({
    key: h,
    label: h,
    value: active.filter((d) => d.health === h).length,
    color: HEALTH_COLOR[h],
    onClick: () => onOpen("devices", { health: h }),
  }));

  const userInfo = users.data ? scopedUsers(users.data.users, new Set(siteList.map((s) => s.id)), customerId) : null;
  const mfaOn = userInfo?.scoped.filter((u) => u.user.mfa_enabled).length ?? 0;

  const tenantList = (tenants.data?.tenants ?? []).filter((t) => t.customer_id === customerId);
  const tenantBuckets = { healthy: 0, degraded: 0, unchecked: 0, stopped: 0 };
  for (const t of tenantList) {
    if (t.status !== "running") tenantBuckets.stopped++;
    else if (!t.health) tenantBuckets.unchecked++;
    else if (t.health.healthy) tenantBuckets.healthy++;
    else tenantBuckets.degraded++;
  }
  const toTenants = () => onOpen("tenants");

  return (
    <div className="co-grid">
      {canDevices && (
        <OverviewCard
          title="Device health"
          value={devices.isLoading ? "…" : active.length}
          sub={`${online} online · ${active.length - online} offline`}
          onOpen={() => onOpen("devices")}
        >
          <Donut
            slices={healthSlices}
            center={`${active.length ? Math.round((healthSlices[0].value / active.length) * 100) : 0}%`}
            label="Devices by health"
          />
        </OverviewCard>
      )}
      {canDevices && (
        <OverviewCard
          title="Connectivity"
          value={devices.isLoading ? "…" : `${online}/${active.length}`}
          sub="devices online now"
          onOpen={() => onOpen("devices")}
        >
          <Donut
            slices={[
              { key: "on", label: "online", value: online, color: "var(--green)", onClick: () => onOpen("devices", { online: true }) },
              {
                key: "off",
                label: "offline",
                value: active.length - online,
                color: "var(--muted)",
                onClick: () => onOpen("devices", { online: false }),
              },
            ]}
            center={`${active.length ? Math.round((online / active.length) * 100) : 0}%`}
            label="Devices online and offline"
          />
        </OverviewCard>
      )}
      <OverviewCard
        title="Sites"
        value={sites.isLoading ? "…" : siteList.length}
        sub={canDevices ? "devices per site" : undefined}
        onOpen={() => onOpen("sites")}
      >
        {canDevices && <Bars rows={siteRows.slice(0, 5)} empty="No sites yet." />}
        {canDevices && siteRows.length > 5 && <p className="muted co-more">+{siteRows.length - 5} more</p>}
      </OverviewCard>
      {canUsers && (
        <OverviewCard
          title="Users"
          value={users.isLoading ? "…" : (userInfo?.scoped.length ?? 0)}
          sub={userInfo && userInfo.tenantWide > 0 ? `+${userInfo.tenantWide} with tenant-wide access` : "assigned to this customer"}
          onOpen={() => onOpen("users")}
        >
          <Bars
            rows={[
              { key: "mfa", label: "MFA on", value: mfaOn, color: "var(--green)", onClick: () => onOpen("users") },
              {
                key: "nomfa",
                label: "MFA off",
                value: (userInfo?.scoped.length ?? 0) - mfaOn,
                color: "var(--amber)",
                onClick: () => onOpen("users"),
              },
            ]}
            empty=""
          />
        </OverviewCard>
      )}
      {canCloud && (
        <OverviewCard
          title="Tenants"
          value={tenants.isLoading ? "…" : tenantList.length}
          sub="CloudManager environments"
          onOpen={toTenants}
        >
          <Bars
            rows={[
              { key: "h", label: "healthy", value: tenantBuckets.healthy, color: "var(--green)", onClick: toTenants },
              { key: "d", label: "degraded", value: tenantBuckets.degraded, color: "var(--red)", onClick: toTenants },
              { key: "u", label: "no checks", value: tenantBuckets.unchecked, color: "var(--amber)", onClick: toTenants },
              { key: "s", label: "not running", value: tenantBuckets.stopped, color: "var(--muted)", onClick: toTenants },
            ]}
            empty=""
          />
        </OverviewCard>
      )}
    </div>
  );
}

// scopedUsers returns the users with a role on this customer or one of its
// sites, and how many more active users reach it through a tenant-wide role.
function scopedUsers(all: api.User[], siteIds: Set<string>, customerId: string, siteNames?: Map<string, string>) {
  const scoped: { user: api.User; roles: string[] }[] = [];
  let tenantWide = 0;
  for (const u of all) {
    const roles: string[] = [];
    for (const a of u.assignments) {
      if (a.scope_type === "customer" && a.scope_id === customerId) roles.push(a.role_name);
      else if (a.scope_type === "site" && a.scope_id && siteIds.has(a.scope_id))
        roles.push(`${a.role_name} (site ${siteNames?.get(a.scope_id) ?? a.scope_id})`);
    }
    if (roles.length > 0) scoped.push({ user: u, roles });
    else if (u.status === "active" && u.assignments.some((a) => a.scope_type === "tenant")) tenantWide++;
  }
  scoped.sort((a, b) => a.user.email.localeCompare(b.user.email));
  return { scoped, tenantWide };
}

const OS_NAMES: Record<string, string> = { windows: "Windows", linux: "Linux", darwin: "macOS" };

function CustomerDevices({
  customerId,
  filter = {},
  onClearFilter,
}: {
  customerId: string;
  filter?: DeviceFilter;
  onClearFilter?: () => void;
}) {
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices });
  if (devices.isLoading) return <p className="muted">Loading devices…</p>;
  if (devices.error) return <ErrorText error={devices.error} />;
  const all = (devices.data?.devices ?? []).filter((d) => d.customer_id === customerId);
  const filtered = filter.site !== undefined || filter.health !== undefined || filter.online !== undefined;
  const list = all
    .filter(
      (d) =>
        (filter.site === undefined || d.site_id === filter.site) &&
        // Health and connection slices on the overview count active devices only.
        (filter.health === undefined || (d.status === "active" && d.health === filter.health)) &&
        (filter.online === undefined || (d.status === "active" && d.online === filter.online)),
    )
    .sort((a, b) => a.hostname.localeCompare(b.hostname));
  const filterLabel = [
    filter.site !== undefined && `site ${all.find((d) => d.site_id === filter.site)?.site_name ?? ""}`.trim(),
    filter.health !== undefined && `health ${filter.health}`,
    filter.online !== undefined && (filter.online ? "online" : "offline"),
  ]
    .filter(Boolean)
    .join(", ");
  return (
    <div className="sites-panel">
      <div className="sites-panel-head">
        <strong>Devices</strong>
        <span className="muted">
          {list.length} device{list.length === 1 ? "" : "s"}
          {filtered ? ` of ${all.length}` : " across this customer’s sites"}.{" "}
          <Link to={`/devices?customer=${customerId}`}>Open in Devices</Link>
        </span>
        {filtered && (
          <button type="button" className="co-filter-chip" onClick={onClearFilter} title="Show all devices">
            {filterLabel} <span aria-hidden="true">×</span>
          </button>
        )}
      </div>
      {list.length === 0 ? (
        <p className="sites-empty">{filtered ? "No devices match this filter." : "No devices enrolled yet."}</p>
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
  const { scoped, tenantWide } = scopedUsers(users.data?.users ?? [], new Set(siteNames.keys()), customerId, siteNames);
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
