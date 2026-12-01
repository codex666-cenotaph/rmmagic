import { FormEvent, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { StatCard } from "../../components/charts";
import { EmptyState, ErrorText, fmtRelative, fmtTime, Modal, PageHeader } from "../../components/ui";
import { MetricCard } from "../DeviceDetailPage";
import { TENANT_BUSY, TenantHealthBadge, TenantStatusBadge } from "./common";
import { BackupBadge, TenantBackups, TenantMigrations } from "./CloudBackups";
import { MIGRATION_ACTIVE, MoveTenantsModal } from "./CloudMigrations";

function useTenantActions() {
  const qc = useQueryClient();
  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
    void qc.invalidateQueries({ queryKey: ["cloud-summary"] });
  };
  const action = useMutation({
    mutationFn: ({ id, action }: { id: string; action: api.CloudTenantAction }) =>
      api.cloudTenantAction(id, action),
    onSettled: invalidate,
  });
  const remove = useMutation({
    mutationFn: ({ id, force }: { id: string; force: boolean }) => api.deleteCloudTenant(id, force),
    onSettled: invalidate,
  });
  return { action, remove };
}

/** Lifecycle buttons appropriate for the tenant's state. */
function TenantActions({ t, onOpen }: { t: api.CloudTenant; onOpen?: () => void }) {
  const { can } = useAuth();
  const { action, remove } = useTenantActions();
  if (!can("cloud.manage"))
    return onOpen ? (
      <button type="button" className="btn-sm" onClick={onOpen}>
        Details
      </button>
    ) : null;
  const busy = TENANT_BUSY.includes(t.status) || action.isPending || remove.isPending;
  const run = (a: api.CloudTenantAction, confirmText?: string) => {
    if (confirmText && !confirm(confirmText)) return;
    action.mutate({ id: t.id, action: a });
  };
  return (
    <div className="row-actions">
      {onOpen && (
        <button type="button" className="btn-sm" onClick={onOpen}>
          Details
        </button>
      )}
      {t.status === "running" && (
        <button type="button" className="btn-sm" disabled={busy} onClick={() => run("stop")}>
          Stop
        </button>
      )}
      {(t.status === "stopped" || t.status === "error") && (
        <button type="button" className="btn-sm" disabled={busy} onClick={() => run("start")}>
          Start
        </button>
      )}
      {!busy && (
        <button
          type="button"
          className="btn-sm"
          onClick={() =>
            run(
              "redeploy",
              t.status === "deprovisioned"
                ? `Provision ${t.display_name} again on ${t.server_name}?`
                : `Redeploy ${t.display_name}? Containers are recreated with the same data and credentials.`,
            )
          }
        >
          Redeploy
        </button>
      )}
      {!busy && t.status !== "deprovisioned" && (
        <button
          type="button"
          className="btn-sm danger"
          onClick={() =>
            run(
              "deprovision",
              `Remove ${t.display_name}? Its containers, database and all files on ${t.server_name} are deleted. This cannot be undone.`,
            )
          }
        >
          Remove
        </button>
      )}
      {!busy && (t.status === "deprovisioned" || t.status === "error") && (
        <button
          type="button"
          className="btn-sm danger"
          onClick={() => {
            const force = t.status !== "deprovisioned";
            if (
              confirm(
                force
                  ? `Delete the record of ${t.display_name} without removing its stack? Any leftover containers can be swept with the server's Clean up action.`
                  : `Delete the record of ${t.display_name}?`,
              )
            )
              remove.mutate({ id: t.id, force });
          }}
        >
          Delete
        </button>
      )}
      <ErrorText error={action.error || remove.error} />
    </div>
  );
}

export function TenantTable({
  tenants,
  showServer = true,
  selected,
  onSelect,
}: {
  tenants: api.CloudTenant[];
  showServer?: boolean;
  /** With selection: a checkbox column (for Move / copy). */
  selected?: Set<string>;
  onSelect?: (ids: string[], on: boolean) => void;
}) {
  const [open, setOpen] = useState<string | null>(null);
  const selectable = !!selected && !!onSelect;
  const allOn = selectable && tenants.length > 0 && tenants.every((t) => selected!.has(t.id));
  return (
    <>
      <div className="card table-card">
        <table className="data">
          <thead>
            <tr>
              {selectable && (
                <th style={{ width: 36 }}>
                  <input
                    type="checkbox"
                    aria-label="Select all tenants"
                    checked={allOn}
                    onChange={(e) => onSelect!(tenants.map((t) => t.id), e.target.checked)}
                  />
                </th>
              )}
              <th>Tenant</th>
              {showServer && <th>Server</th>}
              <th>Nextcloud</th>
              <th>Status</th>
              <th>Health</th>
              <th>Backup</th>
              <th>Updated</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {tenants.map((t) => (
              <tr key={t.id} className={selected?.has(t.id) ? "row-selected" : undefined}>
                {selectable && (
                  <td>
                    <input
                      type="checkbox"
                      aria-label={`Select ${t.display_name}`}
                      checked={selected!.has(t.id)}
                      onChange={(e) => onSelect!([t.id], e.target.checked)}
                    />
                  </td>
                )}
                <td>
                  <button type="button" className="link" onClick={() => setOpen(t.id)}>
                    {t.display_name}
                  </button>
                  <div className="muted mono" style={{ fontSize: 12 }}>
                    {t.name}
                  </div>
                </td>
                {showServer && (
                  <td>
                    <Link to={`/cloud/servers/${t.server_id}`}>{t.server_name}</Link>
                  </td>
                )}
                <td className="mono" style={{ fontSize: 12.5 }}>
                  {t.status === "running" ? (
                    <a href={t.nextcloud_url} target="_blank" rel="noreferrer">
                      :{t.nextcloud_port}
                    </a>
                  ) : (
                    <span className="muted">:{t.nextcloud_port}</span>
                  )}
                  <span className="muted"> · office :{t.onlyoffice_port}</span>
                </td>
                <td>
                  <TenantStatusBadge tenant={t} />
                  {t.last_error && (
                    <div
                      className={t.status === "error" ? "error" : "muted"}
                      style={{ fontSize: 12, margin: "4px 0 0", maxWidth: 280 }}
                      title={t.last_error}
                    >
                      {t.last_error.length > 80 ? `${t.last_error.slice(0, 80)}…` : t.last_error}
                    </div>
                  )}
                </td>
                <td>
                  <TenantHealthBadge tenant={t} />
                </td>
                <td>
                  {t.backup_policy_id || t.last_backup ? (
                    <BackupBadge b={t.last_backup} />
                  ) : (
                    <span className="muted">none</span>
                  )}
                </td>
                <td className="muted">{fmtRelative(t.updated_at)}</td>
                <td>
                  <TenantActions t={t} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {open && <TenantModal id={open} onClose={() => setOpen(null)} />}
    </>
  );
}

function ProvisionModal({
  servers,
  initialServer,
  onClose,
  onDone,
}: {
  servers: api.CloudServer[];
  initialServer: string;
  onClose: () => void;
  onDone: (id: string) => void;
}) {
  const usable = servers.filter((s) => s.status !== "decommissioned");
  const [form, setForm] = useState({
    name: "",
    display_name: "",
    admin_email: "",
    admin_password: "",
    server_id: initialServer || usable[0]?.id || "",
    max_users: 50,
    storage_gb: 100,
  });
  const set = (k: keyof typeof form, v: string | number) => setForm((f) => ({ ...f, [k]: v }));
  const create = useMutation({
    mutationFn: () => api.createCloudTenant(form),
    onSuccess: (r) => onDone(r.id),
  });
  const srv = usable.find((s) => s.id === form.server_id);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    create.mutate();
  };
  return (
    <Modal title="Provision tenant" onClose={onClose}>
      <form className="form" onSubmit={submit}>
        <label>
          Display name
          <input
            value={form.display_name}
            autoFocus
            required
            placeholder="Acme Corporation"
            onChange={(e) => {
              const v = e.target.value;
              setForm((f) => ({
                ...f,
                display_name: v,
                // Suggest a slug until the user edits it.
                name:
                  f.name === slugify(f.display_name) || f.name === "" ? slugify(v) : f.name,
              }));
            }}
          />
        </label>
        <label>
          Tenant ID
          <input
            value={form.name}
            required
            pattern="[a-z0-9][a-z0-9\-]{1,40}"
            className="mono"
            placeholder="acme-corp"
            onChange={(e) => set("name", e.target.value)}
          />
          <span className="hint">Lowercase letters, digits and dashes; names the containers and folder.</span>
        </label>
        <label>
          Server
          <select value={form.server_id} required onChange={(e) => set("server_id", e.target.value)}>
            {usable.length === 0 && <option value="">No cloud servers</option>}
            {usable.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} ({s.public_host}){s.status === "offline" ? " — offline" : ""}
              </option>
            ))}
          </select>
          {srv?.status === "offline" && (
            <span className="hint">
              This server is offline — provisioning queues until its agent reconnects (up to 24h).
            </span>
          )}
        </label>
        <fieldset>
          <legend>Nextcloud admin</legend>
          <label>
            Admin email
            <input
              type="email"
              required
              value={form.admin_email}
              placeholder="admin@acme.com"
              onChange={(e) => set("admin_email", e.target.value)}
            />
          </label>
          <label>
            Admin password
            <input
              type="password"
              required
              minLength={10}
              autoComplete="new-password"
              value={form.admin_password}
              onChange={(e) => set("admin_password", e.target.value)}
            />
            <span className="hint">
              Login "admin". Stored encrypted and delivered to the server only inside the provisioning task.
            </span>
          </label>
        </fieldset>
        <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
          <label>
            Max users
            <input
              type="number"
              min={1}
              value={form.max_users}
              onChange={(e) => set("max_users", Number(e.target.value))}
            />
          </label>
          <label>
            Storage (GB)
            <input
              type="number"
              min={1}
              value={form.storage_gb}
              onChange={(e) => set("storage_gb", Number(e.target.value))}
            />
          </label>
        </div>
        <ErrorText error={create.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={create.isPending || !form.server_id}>
            Provision
          </button>
        </div>
      </form>
    </Modal>
  );
}

function slugify(s: string): string {
  return s
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 41);
}

type TenantTab = "overview" | "log" | "health" | "backups" | "moves";

const TAB_LABEL: Record<TenantTab, string> = {
  overview: "Overview",
  log: "Provisioning log",
  health: "Health",
  backups: "Backups",
  moves: "Moves",
};

function TenantModal({ id, onClose }: { id: string; onClose: () => void }) {
  const [tab, setTab] = useState<TenantTab>("overview");
  const tenant = useQuery({
    queryKey: ["cloud-tenants", id],
    queryFn: () => api.getCloudTenant(id),
    refetchInterval: (q) =>
      q.state.data && TENANT_BUSY.includes(q.state.data.status) ? 2_000 : 10_000,
  });
  const t = tenant.data;
  return (
    <Modal title={t ? t.display_name : "Tenant"} onClose={onClose}>
      {tenant.isLoading && <p>Loading…</p>}
      <ErrorText error={tenant.error} />
      {t && (
        <>
          <div className="tabs" role="tablist" style={{ marginTop: 0 }}>
            {(["overview", "log", "health", "backups", "moves"] as TenantTab[]).map((x) => (
              <button
                key={x}
                type="button"
                role="tab"
                aria-selected={tab === x}
                className={tab === x ? "tab active" : "tab"}
                onClick={() => setTab(x)}
              >
                {TAB_LABEL[x]}
              </button>
            ))}
          </div>
          {tab === "overview" && (
            <div style={{ display: "grid", gap: 14 }}>
              <table className="kv-table">
                <tbody>
                  <tr>
                    <th>Status</th>
                    <td>
                      <TenantStatusBadge tenant={t} /> <TenantHealthBadge tenant={t} />
                    </td>
                  </tr>
                  <tr>
                    <th>Nextcloud</th>
                    <td className="mono">
                      <a href={t.nextcloud_url} target="_blank" rel="noreferrer">
                        {t.nextcloud_url}
                      </a>
                    </td>
                  </tr>
                  <tr>
                    <th>Euro-Office</th>
                    <td className="mono">{t.onlyoffice_url}</td>
                  </tr>
                  <tr>
                    <th>Admin</th>
                    <td>
                      admin · {t.admin_email}
                    </td>
                  </tr>
                  <tr>
                    <th>Server</th>
                    <td>
                      <Link to={`/cloud/servers/${t.server_id}`} onClick={onClose}>
                        {t.server_name}
                      </Link>
                    </td>
                  </tr>
                  <tr>
                    <th>Data path</th>
                    <td className="mono">{t.data_path}</td>
                  </tr>
                  <tr>
                    <th>Ports</th>
                    <td className="mono">
                      nextcloud {t.nextcloud_port} · office {t.onlyoffice_port} · db 127.0.0.1:{t.db_port}
                    </td>
                  </tr>
                  <TenantImagesRow t={t} />
                  <tr>
                    <th>Plan</th>
                    <td>
                      {t.max_users} users · {t.storage_gb} GB
                    </td>
                  </tr>
                  <tr>
                    <th>Created</th>
                    <td>{fmtTime(t.created_at)}</td>
                  </tr>
                </tbody>
              </table>
              {t.last_error && <p className={t.status === "error" ? "error" : "muted"}>{t.last_error}</p>}
              <TenantActions t={t} />
            </div>
          )}
          {tab === "log" && (
            <pre className="details" style={{ maxHeight: 420, overflow: "auto", minHeight: 120 }}>
              {t.provision_log ||
                (TENANT_BUSY.includes(t.status)
                  ? t.active_task_status === "pending" || t.active_task_status === "sent"
                    ? "Queued — waiting for the server's agent to pick up the task…"
                    : "Running on the server… the log appears when the task finishes."
                  : "No log yet.")}
            </pre>
          )}
          {tab === "health" && <TenantHealth tenant={t} />}
          {tab === "backups" && <TenantBackups tenant={t} />}
          {tab === "moves" && <TenantMigrations tenant={t} />}
        </>
      )}
    </Modal>
  );
}

const shortDigest = (d: string | null) => (d ? d.replace("sha256:", "").slice(0, 12) : null);

/** The tenant's pinned images, and an upgrade to Cloud Settings' images
 * when those differ. */
function TenantImagesRow({ t }: { t: api.CloudTenant }) {
  const { can } = useAuth();
  const qc = useQueryClient();
  const settings = useQuery({ queryKey: ["cloud-settings"], queryFn: api.getCloudSettings });
  const upgrade = useMutation({
    mutationFn: () => api.cloudTenantAction(t.id, "upgrade"),
    onSuccess: (r) => {
      if (r.warning) alert(`Upgrade started. Note: ${r.warning}.`);
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
    },
  });
  const set = settings.data?.settings;
  const rows: [string, string, string | null, string | undefined][] = [
    ["Nextcloud", t.images.nextcloud, t.images.nextcloud_digest, set?.nextcloud_image],
    ["Euro-Office", t.images.onlyoffice, t.images.onlyoffice_digest, set?.onlyoffice_image],
    ["MariaDB", t.images.db, t.images.db_digest, set?.db_image],
  ];
  // Same rule as the server: Nextcloud never goes back a major version.
  const major = (ref: string) => Number(/:(\d+)(?:[.-]|$)/.exec(ref.split("@")[0])?.[1] ?? 0);
  const ncOlder =
    !!set && major(set.nextcloud_image) > 0 && major(set.nextcloud_image) < major(t.images.nextcloud);
  const newer = rows.filter(([label, cur, , want]) => want && want !== cur && !(label === "Nextcloud" && ncOlder));
  const busy = TENANT_BUSY.includes(t.status) || upgrade.isPending;
  return (
    <tr>
      <th>Images</th>
      <td>
        <div style={{ display: "grid", gap: 2 }}>
          {rows.map(([label, ref, digest]) => (
            <div key={label} className="mono" style={{ fontSize: 12.5 }}>
              {ref}
              {digest ? (
                <span className="muted" title={digest}>
                  {" "}
                  @{shortDigest(digest)}
                </span>
              ) : (
                <span className="muted"> (digest recorded on the next deploy)</span>
              )}
            </div>
          ))}
        </div>
        {newer.length > 0 && t.status !== "deprovisioned" && (
          <div style={{ marginTop: 6, display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
            <span className="badge badge-warn">upgrade available</span>
            <span className="muted" style={{ fontSize: 12.5 }}>
              {newer.map(([label, , , want]) => `${label} → ${want}`).join(", ")}
            </span>
            {can("cloud.manage") && (
              <button
                type="button"
                className="btn-sm"
                disabled={busy}
                onClick={() => {
                  if (
                    confirm(
                      `Upgrade ${t.display_name} to ${newer.map(([, , , w]) => w).join(", ")}? ` +
                        `The stack is redeployed on the new images (Nextcloud and MariaDB upgrade their data on start). ` +
                        `${t.backup_policy_id ? "Consider a backup first (Backups tab)." : "This tenant has no backups: consider one first."}`,
                    )
                  )
                    upgrade.mutate();
                }}
              >
                Upgrade
              </button>
            )}
          </div>
        )}
        {ncOlder && (
          <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
            Cloud Settings has an older Nextcloud ({set!.nextcloud_image}); Nextcloud can't be downgraded.
          </div>
        )}
        {t.manifest_at == null && (
          <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
            No manifest on the server yet (written automatically).
          </div>
        )}
        <ErrorText error={upgrade.error} />
      </td>
    </tr>
  );
}

function TenantHealth({ tenant }: { tenant: api.CloudTenant }) {
  const health = useQuery({
    queryKey: ["cloud-tenant-health", tenant.id],
    queryFn: () => api.getCloudTenantHealth(tenant.id, 6),
    refetchInterval: 30_000,
  });
  if (health.isLoading) return <p>Loading…</p>;
  if (health.error) return <ErrorText error={health.error} />;
  const checks = health.data?.checks ?? [];
  if (checks.length === 0)
    return (
      <p className="muted">
        No health checks yet. The server's agent checks running tenants on the interval set in Cloud
        Settings.
      </p>
    );
  const last = checks[checks.length - 1];
  const up = checks.filter((c) => c.nextcloud_reachable).length;
  const nc = checks.map((c) => c.nextcloud_response_ms ?? 0);
  return (
    <div style={{ display: "grid", gap: 14 }}>
      <div className="stat-grid" style={{ marginBottom: 0 }}>
        <StatCard
          label="Uptime (6h)"
          value={`${((up / checks.length) * 100).toFixed(0)}%`}
          sub={`${checks.length} checks`}
          tone={up === checks.length ? "ok" : "warn"}
        />
        <StatCard
          label="Nextcloud"
          value={last.nextcloud_reachable ? `${last.nextcloud_response_ms ?? "—"} ms` : "down"}
          tone={last.nextcloud_reachable ? "ok" : "error"}
        />
        <StatCard
          label="Euro-Office"
          value={last.onlyoffice_reachable ? `${last.onlyoffice_response_ms ?? "—"} ms` : "down"}
          tone={last.onlyoffice_reachable ? "ok" : "error"}
        />
      </div>
      <MetricCard
        title="Nextcloud response time"
        current={`${last.nextcloud_response_ms ?? "—"} ms`}
        values={nc}
        yMin={0}
        yMax={Math.max(...nc, 100)}
        color="var(--accent)"
      />
      <table className="kv-table">
        <tbody>
          {Object.entries(last.containers_status ?? {}).map(([svc, state]) => (
            <tr key={svc}>
              <th className="mono">{svc}</th>
              <td>
                <span className={`badge ${state === "running" ? "badge-ok" : "badge-crit"}`}>{state}</span>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="muted" style={{ margin: 0, fontSize: 12.5 }}>
        Last checked {fmtRelative(last.time)} from the server itself.
      </p>
    </div>
  );
}

export function CloudTenantsPage() {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const [params, setParams] = useSearchParams();
  const provisioning = params.get("provision") === "1";
  const focus = params.get("focus");
  const [filter, setFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("");

  const tenants = useQuery({
    queryKey: ["cloud-tenants"],
    queryFn: () => api.listCloudTenants(),
    refetchInterval: (q) =>
      q.state.data?.tenants.some((t) => TENANT_BUSY.includes(t.status)) ? 3_000 : 15_000,
  });
  const servers = useQuery({ queryKey: ["cloud-servers"], queryFn: api.listCloudServers });
  const migrations = useQuery({
    queryKey: ["cloud-migrations"],
    queryFn: () => api.listCloudMigrations(),
    refetchInterval: (q) => (q.state.data?.migrations.some(MIGRATION_ACTIVE) ? 2_500 : 20_000),
  });
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [moving, setMoving] = useState(false);
  const navigate = useNavigate();
  const onSelect = (ids: string[], on: boolean) =>
    setSelected((prev) => {
      const next = new Set(prev);
      ids.forEach((id) => (on ? next.add(id) : next.delete(id)));
      return next;
    });

  const list = useMemo(() => tenants.data?.tenants ?? [], [tenants.data]);
  const filtered = useMemo(() => {
    const q = filter.trim().toLowerCase();
    return list.filter(
      (t) =>
        (!statusFilter || t.status === statusFilter) &&
        (!q ||
          [t.display_name, t.name, t.server_name, t.admin_email].join(" ").toLowerCase().includes(q)),
    );
  }, [list, filter, statusFilter]);

  if (tenants.isLoading) return <p>Loading tenants…</p>;
  if (tenants.error) return <ErrorText error={tenants.error} />;

  const running = list.filter((t) => t.status === "running");
  const healthy = running.filter((t) => t.health?.nextcloud_reachable).length;
  const busy = list.filter((t) => TENANT_BUSY.includes(t.status)).length;
  const errors = list.filter((t) => t.status === "error").length;
  const serverList = servers.data?.servers ?? [];

  // Moves in flight get a one-line pointer; the list is its own page.
  const activeMigrations = (migrations.data?.migrations ?? []).filter(MIGRATION_ACTIVE);
  const selectedTenants = list.filter((t) => selected.has(t.id));
  const openProvision = () => setParams({ provision: "1" }, { replace: true });
  const clearParams = () => setParams({}, { replace: true });

  return (
    <div>
      <PageHeader
        title="Tenants"
        description="Nextcloud + Euro-Office stacks, one per customer, provisioned through each server's RMM agent."
        actions={
          canManage && (
            <>
              <button
                type="button"
                onClick={() => setMoving(true)}
                disabled={selectedTenants.length === 0 || serverList.length < 1}
                title={selectedTenants.length === 0 ? "Select one or more tenants in the table first" : undefined}
              >
                Move / copy{selectedTenants.length > 0 ? ` (${selectedTenants.length})` : "…"}
              </button>
              <button type="button" className="primary" onClick={openProvision} disabled={serverList.length === 0}>
                Provision tenant
              </button>
            </>
          )
        }
      />

      {list.length === 0 ? (
        <EmptyState
          title="No tenants yet"
          action={
            canManage &&
            (serverList.length === 0 ? (
              <Link to="/cloud/servers?add=1" className="btn primary">
                Add a cloud server first
              </Link>
            ) : (
              <button type="button" className="primary" onClick={openProvision}>
                Provision a tenant
              </button>
            ))
          }
        >
          A tenant is a Nextcloud instance with Euro-Office document editing and its own MariaDB,
          running as a Docker Compose stack on one of your cloud servers.
        </EmptyState>
      ) : (
        <>
          <div className="stat-grid">
            <StatCard label="Tenants" value={`${list.length}`} sub={`${running.length} running`} tone="accent" />
            <StatCard
              label="Healthy"
              value={`${healthy}`}
              sub={`of ${running.length} running`}
              tone={healthy === running.length ? "ok" : "warn"}
            />
            <StatCard label="In progress" value={`${busy}`} sub="tasks on agents" tone={busy ? "warn" : "default"} />
            <StatCard label="Errors" value={`${errors}`} sub={errors ? "needs attention" : "none"} tone={errors ? "error" : "ok"} />
          </div>
          <div className="toolbar">
            <input
              type="search"
              className="filter-input"
              placeholder="Search tenant, server, email…"
              aria-label="Filter tenants"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
            <select value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)} aria-label="Status">
              <option value="">All statuses</option>
              {["running", "stopped", "provisioning", "migrating", "restoring", "error", "deprovisioned"].map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
            <span className="muted toolbar-count">
              {filtered.length === list.length ? `${list.length} tenants` : `${filtered.length} of ${list.length}`}
            </span>
          </div>
          {activeMigrations.length > 0 && (
            <div className="bulk-bar" role="status">
              <span>
                <strong>{activeMigrations.length}</strong> move{activeMigrations.length > 1 ? "s" : ""} / cop
                {activeMigrations.length > 1 ? "ies" : "y"} in progress
              </span>
              <Link to="/cloud/migrations" className="btn btn-sm">
                View progress
              </Link>
            </div>
          )}
          {canManage && selectedTenants.length > 0 && (
            <div className="bulk-bar" role="region" aria-label="Selection">
              <span>
                <strong>{selectedTenants.length}</strong> selected
              </span>
              <button type="button" className="btn-sm primary" onClick={() => setMoving(true)}>
                Move / copy to another server…
              </button>
              <button type="button" className="btn-sm" onClick={() => setSelected(new Set())}>
                Clear
              </button>
            </div>
          )}
          <TenantTable
            tenants={filtered}
            selected={canManage ? selected : undefined}
            onSelect={canManage ? onSelect : undefined}
          />
        </>
      )}

      {provisioning && canManage && (
        <ProvisionModal
          servers={serverList}
          initialServer={params.get("server") ?? ""}
          onClose={clearParams}
          onDone={(id) => {
            void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
            setParams({ focus: id }, { replace: true });
          }}
        />
      )}
      {focus && <TenantModal id={focus} onClose={clearParams} />}
      {moving && selectedTenants.length > 0 && (
        <MoveTenantsModal
          tenants={selectedTenants}
          servers={serverList}
          onClose={() => setMoving(false)}
          onDone={() => {
            setMoving(false);
            setSelected(new Set());
            navigate("/cloud/migrations");
          }}
        />
      )}
    </div>
  );
}
