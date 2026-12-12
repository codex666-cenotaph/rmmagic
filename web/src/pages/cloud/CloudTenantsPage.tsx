import { FormEvent, ReactNode, useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { StatCard } from "../../components/charts";
import { EmptyState, ErrorText, fmtRelative, fmtTime, Modal, PageHeader, IconActions, IconButton } from "../../components/ui";
import { MetricCard } from "../DeviceDetailPage";
import { primaryCheck, TENANT_BUSY, TenantHealthBadge, TenantStatusBadge } from "./common";
import { BackupBadge, TenantBackups, TenantMigrations } from "./CloudBackups";
import { TenantDomains } from "./TenantDomains";
import { issueActionAttr } from "../../components/askAI";
import { MIGRATION_ACTIVE, MoveTenantsModal } from "./CloudMigrations";
import { EyeIcon, PlayIcon, RedoIcon, StopIcon, TrashIcon, XCircleIcon } from "../../components/icons";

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

type TenantAction = {
  key: string;
  label: string;
  icon: ReactNode;
  tone?: "primary" | "danger";
  disabled?: boolean;
  onClick: () => void;
};

/** Lifecycle actions appropriate for the tenant's state: icons in the
 *  tenant table, text buttons in the tenant dialog. */
function TenantActions({ t, onOpen, icons = false }: { t: api.CloudTenant; onOpen?: () => void; icons?: boolean }) {
  const { can } = useAuth();
  const { action, remove } = useTenantActions();
  const busy = TENANT_BUSY.includes(t.status) || action.isPending || remove.isPending;
  const run = (a: api.CloudTenantAction, confirmText?: string) => {
    if (confirmText && !confirm(confirmText)) return;
    action.mutate({ id: t.id, action: a });
  };
  const list: TenantAction[] = [];
  if (onOpen) list.push({ key: "details", label: "Details", icon: <EyeIcon />, onClick: onOpen });
  if (can("cloud.manage")) {
    if (t.status === "running")
      list.push({ key: "stop", label: "Stop", icon: <StopIcon />, disabled: busy, onClick: () => run("stop") });
    if (t.status === "stopped" || t.status === "error")
      list.push({ key: "start", label: "Start", icon: <PlayIcon />, tone: "primary", disabled: busy, onClick: () => run("start") });
    if (!busy)
      list.push({
        key: "redeploy",
        label: t.status === "deprovisioned" ? "Provision again" : "Redeploy",
        icon: <RedoIcon />,
        onClick: () =>
          run(
            "redeploy",
            t.status === "deprovisioned"
              ? `Provision ${t.display_name} again on ${t.server_name}?`
              : `Redeploy ${t.display_name}? Containers are recreated with the same data and credentials.`,
          ),
      });
    if (!busy && t.status !== "deprovisioned")
      list.push({
        key: "deprovision",
        label: "Remove (deletes its data)",
        icon: <TrashIcon />,
        tone: "danger",
        onClick: () =>
          run(
            "deprovision",
            `Remove ${t.display_name}? Its containers, database and all files on ${t.server_name} are deleted. This cannot be undone.`,
          ),
      });
    if (!busy && (t.status === "deprovisioned" || t.status === "error"))
      list.push({
        key: "delete",
        label: "Delete record",
        icon: <XCircleIcon />,
        tone: "danger",
        onClick: () => {
          const force = t.status !== "deprovisioned";
          if (
            confirm(
              force
                ? `Delete the record of ${t.display_name} without removing its stack? Any leftover containers can be swept with the server's Clean up action.`
                : `Delete the record of ${t.display_name}?`,
            )
          )
            remove.mutate({ id: t.id, force });
        },
      });
  }
  if (list.length === 0) return null;
  return (
    <>
      {icons ? (
        <IconActions>
          {list.map((x) => (
            <IconButton key={x.key} label={x.label} name={t.display_name} icon={x.icon} tone={x.tone} disabled={x.disabled} onClick={x.onClick} />
          ))}
        </IconActions>
      ) : (
        <div className="row-actions">
          {list.map((x) => (
            <button
              key={x.key}
              type="button"
              className={`btn-sm${x.tone === "danger" ? " danger" : ""}`}
              disabled={x.disabled}
              onClick={x.onClick}
            >
              {x.key === "deprovision" ? "Remove" : x.label}
            </button>
          ))}
        </div>
      )}
      <ErrorText error={action.error || remove.error} />
    </>
  );
}

// Tenants grouped by customer: named customers alphabetically, then the
// unassigned ones.
function groupByCustomer(tenants: api.CloudTenant[]): { key: string; name: string | null; tenants: api.CloudTenant[] }[] {
  const groups = new Map<string, { key: string; name: string | null; tenants: api.CloudTenant[] }>();
  for (const t of tenants) {
    const key = t.customer_id ?? "";
    const g = groups.get(key) ?? { key, name: t.customer_name, tenants: [] };
    g.tenants.push(t);
    groups.set(key, g);
  }
  return [...groups.values()].sort((a, b) => {
    if (!a.key) return 1;
    if (!b.key) return -1;
    return (a.name ?? "").localeCompare(b.name ?? "");
  });
}

export function TenantTable({
  tenants,
  showServer = true,
  grouped = false,
  selected,
  onSelect,
}: {
  tenants: api.CloudTenant[];
  showServer?: boolean;
  /** One section per customer; otherwise the customer shows per row. */
  grouped?: boolean;
  /** With selection: a checkbox column (for Move / copy). */
  selected?: Set<string>;
  onSelect?: (ids: string[], on: boolean) => void;
}) {
  const [open, setOpen] = useState<string | null>(null);
  const [customerSettings, setCustomerSettings] = useState<{ id: string; name: string } | null>(null);
  const canManageCloud = useAuth().can("cloud.manage");
  const selectable = !!selected && !!onSelect;
  const allOn = selectable && tenants.length > 0 && tenants.every((t) => selected!.has(t.id));
  const cols = 7 + (selectable ? 1 : 0) + (showServer ? 1 : 0);
  const sections = grouped ? groupByCustomer(tenants) : [{ key: "_all", name: null, tenants }];
  return (
    <>
      <div className="card table-card">
        <table className={`data${grouped ? " tenant-groups" : ""}`}>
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
              <th>Environment</th>
              <th>Status</th>
              <th>Health</th>
              <th>Backup</th>
              <th>Updated</th>
              <th>Actions</th>
            </tr>
          </thead>
          {sections.map((sec) => (
          <tbody key={sec.key}>
            {grouped && (
              <tr className="group-row">
                <th colSpan={cols} scope="rowgroup">
                  {sec.key ? (
                    <Link to={`/devices?customer=${sec.key}`} title="This customer's devices in RMM">
                      {sec.name}
                    </Link>
                  ) : (
                    "No customer"
                  )}
                  <span className="group-count">
                    {sec.tenants.length} {sec.tenants.length === 1 ? "tenant" : "tenants"}
                  </span>
                  {sec.key && canManageCloud && (
                    <button
                      type="button"
                      className="link-btn group-action"
                      onClick={() => setCustomerSettings({ id: sec.key, name: sec.name ?? "" })}
                    >
                      Customer settings
                    </button>
                  )}
                </th>
              </tr>
            )}
            {sec.tenants.map((t) => (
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
                  <button type="button" className="link row-title" onClick={() => setOpen(t.id)}>
                    {t.display_name}
                  </button>
                  <div className="muted mono" style={{ fontSize: 12 }}>
                    {t.name}
                  </div>
                  {!grouped && t.customer_name && (
                    <div className="muted" style={{ fontSize: 12 }}>
                      {t.customer_name}
                    </div>
                  )}
                </td>
                {showServer && (
                  <td>
                    <Link to={`/cloud/servers/${t.server_id}`}>{t.server_name}</Link>
                  </td>
                )}
                <td style={{ fontSize: 12.5 }}>
                  <div>
                    {t.template_name ?? <span className="muted">no template</span>}
                    {t.template_outdated && (
                      <span
                        className="badge badge-warn"
                        style={{ marginLeft: 6 }}
                        title="The template changed since this tenant was deployed. Upgrade it to apply."
                        data-issue-action={issueActionAttr({ kind: "tenant", tenant: { id: t.id, name: t.display_name } })}
                      >
                        update
                      </span>
                    )}
                  </div>
                  <div className="mono muted">
                    {t.ports
                      .filter((p) => p.public)
                      .map((p, i) => (
                        <span key={p.key}>
                          {i > 0 && " · "}
                          {t.status === "running" && p.url ? (
                            <a href={p.url} target="_blank" rel="noreferrer" title={p.label}>
                              :{p.port}
                            </a>
                          ) : (
                            <span title={p.label}>:{p.port}</span>
                          )}
                        </span>
                      ))}
                  </div>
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
                  <TenantActions t={t} icons />
                </td>
              </tr>
            ))}
          </tbody>
          ))}
        </table>
      </div>
      {open && <TenantModal id={open} onClose={() => setOpen(null)} />}
      {customerSettings && (
        <CustomerSettingsModal
          id={customerSettings.id}
          name={customerSettings.name}
          onClose={() => setCustomerSettings(null)}
        />
      )}
    </>
  );
}

function ProvisionModal({
  servers,
  initialServer,
  initialTemplate,
  initialCustomer,
  onClose,
  onDone,
}: {
  servers: api.CloudServer[];
  initialServer: string;
  initialTemplate: string;
  initialCustomer: string;
  onClose: () => void;
  onDone: (id: string) => void;
}) {
  const usable = servers.filter((s) => s.status !== "decommissioned");
  const templates = useQuery({ queryKey: ["cloud-templates"], queryFn: api.listCloudTemplates });
  const templateList = templates.data?.templates ?? [];
  const { can } = useAuth();
  const customersQ = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    enabled: can("org.read"),
    staleTime: 60_000,
  });
  const customers = [...(customersQ.data?.customers ?? [])].sort((a, b) => a.name.localeCompare(b.name));
  const [form, setForm] = useState({
    customer_id: initialCustomer,
    name: "",
    display_name: "",
    admin_email: "",
    template_id: initialTemplate,
    server_id: initialServer || usable[0]?.id || "",
    max_users: 50,
    storage_gb: 100,
  });
  const [vars, setVars] = useState<Record<string, string>>({});
  // Default to the first template once the library has loaded.
  const templateId = form.template_id || templateList[0]?.id || "";
  const tpl = templateList.find((t) => t.id === templateId);
  const inputs = (tpl?.variables ?? []).filter((v) => v.kind === "input");
  const set = (k: keyof typeof form, v: string | number) => setForm((f) => ({ ...f, [k]: v }));
  // The customer's shared settings prefill the admin email and offer a
  // host name under the customer's domain.
  const custSettings = useQuery({
    queryKey: ["cloud-customer", form.customer_id],
    queryFn: () => api.getCloudCustomerSettings(form.customer_id),
    enabled: !!form.customer_id,
  });
  const cs = form.customer_id ? custSettings.data : undefined;
  useEffect(() => {
    if (cs?.admin_email) setForm((f) => (f.admin_email ? f : { ...f, admin_email: cs.admin_email }));
  }, [cs?.admin_email]);
  const srv = usable.find((s) => s.id === form.server_id);
  const [addDomain, setAddDomain] = useState(true);
  const [hostEdited, setHostEdited] = useState("");
  const suggestedHost = cs?.domain ? `${(tpl?.slug ?? "app").split("-")[0]}.${cs.domain}` : "";
  const hostname = hostEdited || suggestedHost;
  const offerDomain = !!cs?.domain && !!srv?.cluster_id;
  const create = useMutation({
    mutationFn: async () => {
      const variables: Record<string, string> = {};
      for (const v of inputs) if (vars[v.key] !== undefined && vars[v.key] !== "") variables[v.key] = vars[v.key];
      const r = await api.createCloudTenant({ ...form, customer_id: form.customer_id || null, template_id: templateId, variables });
      let domainError = "";
      if (offerDomain && addDomain && hostname) {
        try {
          await api.addCloudTenantDomain(r.id, { hostname, validation: "http01" });
        } catch (e) {
          domainError = (e as Error).message;
        }
      }
      return { ...r, domainError };
    },
    onSuccess: (r) => {
      if (r.domainError) alert(`The tenant was created, but adding ${hostname} failed: ${r.domainError}`);
      onDone(r.id);
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    create.mutate();
  };
  return (
    <Modal title="Provision tenant" onClose={onClose}>
      <form className="form" onSubmit={submit}>
        {customers.length > 0 && (
          <label>
            Customer
            <select value={form.customer_id} onChange={(e) => set("customer_id", e.target.value)}>
              <option value="">No customer</option>
              {customers.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </select>
            <span className="hint">
              One tenant per application: a customer with Nextcloud, mail and Keycloak gets three tenants.
            </span>
          </label>
        )}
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
          Environment template
          <select
            value={templateId}
            required
            onChange={(e) => {
              set("template_id", e.target.value);
              setVars({});
            }}
          >
            {templates.isLoading && <option value="">Loading…</option>}
            {!templates.isLoading && templateList.length === 0 && <option value="">No templates</option>}
            {templateList.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </select>
          {tpl?.description && <span className="hint">{tpl.description}</span>}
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
        {offerDomain && (
          <fieldset>
            <legend>Host name</legend>
            <label className="checkbox-inline">
              <input type="checkbox" checked={addDomain} onChange={(e) => setAddDomain(e.target.checked)} /> Also serve
              it under the customer's domain
            </label>
            {addDomain && (
              <label>
                Host name
                <input className="mono" value={hostname} onChange={(e) => setHostEdited(e.target.value.trim().toLowerCase())} />
                <span className="hint">
                  Added as a custom domain: the customer points it at the cluster, then a certificate is issued.
                </span>
              </label>
            )}
          </fieldset>
        )}
        <fieldset>
          <legend>Customer admin</legend>
          <label>
            Admin email
            <input
              type="email"
              required
              value={form.admin_email}
              placeholder="admin@acme.com"
              onChange={(e) => set("admin_email", e.target.value)}
            />
            <span className="hint">
              Available to the template as ADMIN_EMAIL.
              {cs?.admin_email && form.admin_email === cs.admin_email && " From the customer's settings."}
            </span>
          </label>
          {inputs.map((v) => (
            <TemplateInput
              key={v.key}
              v={v}
              value={vars[v.key] ?? ""}
              onChange={(val) => setVars((cur) => ({ ...cur, [v.key]: val }))}
            />
          ))}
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
        <ErrorText error={create.error || templates.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={create.isPending || !form.server_id || !templateId}>
            Provision
          </button>
        </div>
      </form>
    </Modal>
  );
}

/** One input variable of a template, rendered by its type. */
function TemplateInput({
  v,
  value,
  onChange,
}: {
  v: api.CloudTemplateVar;
  value: string;
  onChange: (v: string) => void;
}) {
  const type =
    v.type === "password" ? "password" : v.type === "email" ? "email" : v.type === "number" ? "number" : "text";
  return (
    <label>
      {v.label}
      {!v.required && <span className="muted"> (optional)</span>}
      <input
        type={type}
        className={v.type === "image" ? "mono" : undefined}
        required={v.required && !v.default}
        minLength={v.type === "password" ? 10 : undefined}
        autoComplete={v.type === "password" ? "new-password" : undefined}
        placeholder={v.default ?? ""}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
      {(v.help || v.type === "password") && (
        <span className="hint">
          {v.help || "Stored encrypted and delivered to the server only inside the provisioning task."}
        </span>
      )}
    </label>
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

type TenantTab = "overview" | "domains" | "log" | "health" | "backups" | "moves";

const TAB_LABEL: Record<TenantTab, string> = {
  overview: "Overview",
  domains: "Domains",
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
            {(["overview", "domains", "log", "health", "backups", "moves"] as TenantTab[]).map((x) => (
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
                    <th>Customer</th>
                    <td>
                      <TenantCustomer t={t} />
                    </td>
                  </tr>
                  <TenantLinks t={t} />
                  <tr>
                    <th>Template</th>
                    <td>
                      {t.template_id ? (
                        <Link to={`/cloud/templates/${t.template_id}`} onClick={onClose}>
                          {t.template_name}
                        </Link>
                      ) : (
                        <span className="muted">none</span>
                      )}
                      {t.template_version != null && <span className="muted"> · v{t.template_version}</span>}
                      {t.template_outdated && (
                        <span
                          className="badge badge-warn"
                          style={{ marginLeft: 6 }}
                          data-issue-action={issueActionAttr({ kind: "tenant", tenant: { id: t.id, name: t.display_name } })}
                        >
                          template changed — upgrade to apply
                        </span>
                      )}
                    </td>
                  </tr>
                  {t.ports
                    .filter((p) => p.public)
                    .map((p) => (
                      <tr key={p.key}>
                        <th>{p.label}</th>
                        <td className="mono">
                          <a href={p.url} target="_blank" rel="noreferrer">
                            {p.url}
                          </a>
                        </td>
                      </tr>
                    ))}
                  <tr>
                    <th>Admin</th>
                    <td>{t.admin_email}</td>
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
                      {t.ports.map((p) => `${p.key} ${p.port}`).join(" · ") || "—"}
                    </td>
                  </tr>
                  {Object.keys(t.variables ?? {}).length > 0 && (
                    <tr>
                      <th>Settings</th>
                      <td className="mono" style={{ fontSize: 12.5 }}>
                        {Object.entries(t.variables).map(([k, v]) => (
                          <div key={k}>
                            {k}={v}
                          </div>
                        ))}
                      </td>
                    </tr>
                  )}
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
          {tab === "domains" && <TenantDomains tenant={t} />}
          {tab === "health" && <TenantHealth tenant={t} />}
          {tab === "backups" && <TenantBackups tenant={t} />}
          {tab === "moves" && <TenantMigrations tenant={t} />}
        </>
      )}
    </Modal>
  );
}

/** The tenant template's uses, each linked to a tenant of the same
 * customer that provides it. */
function TenantLinks({ t }: { t: api.CloudTenant }) {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const all = useQuery({ queryKey: ["cloud-tenants"], queryFn: () => api.listCloudTenants(), enabled: t.links.length > 0 });
  const mut = useMutation({
    mutationFn: (p: { key: string; target: string | null }) => api.setCloudTenantLinks(t.id, { [p.key]: p.target }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["cloud-tenants"] }),
  });
  if (t.links.length === 0) return null;
  const tenants = all.data?.tenants ?? [];
  return (
    <tr>
      <th>Links</th>
      <td>
        {!t.customer_id && (
          <p className="muted" style={{ margin: "0 0 6px" }}>
            Assign a customer first: links connect a customer's own tenants.
          </p>
        )}
        <div className="link-rows">
          {t.links.map((l) => {
            const candidates = tenants.filter(
              (x) => x.id !== t.id && !!t.customer_id && x.customer_id === t.customer_id && x.provides.includes(l.provides),
            );
            return (
              <div key={l.key} className="link-row">
                <span title={l.help || undefined}>
                  {l.label} <span className="muted mono">({l.provides})</span>
                </span>
                {canManage ? (
                  <select
                    aria-label={l.label}
                    value={l.target_id ?? ""}
                    disabled={mut.isPending || !t.customer_id}
                    onChange={(e) => mut.mutate({ key: l.key, target: e.target.value || null })}
                  >
                    <option value="">Not linked</option>
                    {l.target_id && !candidates.some((c) => c.id === l.target_id) && (
                      <option value={l.target_id}>{l.target_name}</option>
                    )}
                    {candidates.map((c) => (
                      <option key={c.id} value={c.id}>
                        {c.display_name}
                      </option>
                    ))}
                  </select>
                ) : (
                  <span>{l.target_name ?? <span className="muted">not linked</span>}</span>
                )}
                {l.required && !l.target_id && <span className="badge badge-warn">needed</span>}
                {t.customer_id && candidates.length === 0 && !l.target_id && (
                  <span className="muted" style={{ fontSize: 12 }}>
                    No tenant of this customer provides {l.provides}.
                  </span>
                )}
              </div>
            );
          })}
        </div>
        <ErrorText error={mut.error} />
        <span className="hint">The running stack picks up a changed link within a few minutes.</span>
      </td>
    </tr>
  );
}

/** A customer's CloudManager settings: the domain its tenants live under
 * and the admin email new tenants get. */
function CustomerSettingsModal({ id, name, onClose }: { id: string; name: string; onClose: () => void }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["cloud-customer", id], queryFn: () => api.getCloudCustomerSettings(id) });
  const [form, setForm] = useState<{ domain: string; admin_email: string } | null>(null);
  useEffect(() => {
    if (q.data && !form) setForm({ domain: q.data.domain, admin_email: q.data.admin_email });
  }, [q.data, form]);
  const save = useMutation({
    mutationFn: () => api.setCloudCustomerSettings(id, form!),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["cloud-customer", id] });
      onClose();
    },
  });
  return (
    <Modal title={`${name}: cloud settings`} onClose={onClose}>
      {q.isLoading || !form ? (
        <p>Loading…</p>
      ) : (
        <form
          className="form"
          onSubmit={(e) => {
            e.preventDefault();
            save.mutate();
          }}
        >
          <label>
            Domain
            <input
              className="mono"
              value={form.domain}
              placeholder="customer.example"
              onChange={(e) => setForm({ ...form, domain: e.target.value })}
            />
            <span className="hint">
              New tenants offer a host name under it (e.g. cloud.customer.example). Stacks see it as CUSTOMER_DOMAIN.
            </span>
          </label>
          <label>
            Admin email
            <input
              type="email"
              value={form.admin_email}
              placeholder="it@customer.example"
              onChange={(e) => setForm({ ...form, admin_email: e.target.value })}
            />
            <span className="hint">Prefilled for new tenants of this customer.</span>
          </label>
          <ErrorText error={save.error} />
          <div className="form-actions">
            <button type="submit" className="primary" disabled={save.isPending}>
              Save
            </button>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
          </div>
        </form>
      )}
    </Modal>
  );
}

/** The tenant's customer, changeable by cloud managers. */
function TenantCustomer({ t }: { t: api.CloudTenant }) {
  const { can } = useAuth();
  const qc = useQueryClient();
  const editable = can("cloud.manage") && can("org.read");
  const customersQ = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    enabled: editable,
    staleTime: 60_000,
  });
  const mut = useMutation({
    mutationFn: (customerId: string | null) => api.setCloudTenantCustomer(t.id, customerId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["cloud-tenants"] }),
  });
  if (!editable) return t.customer_name ? <>{t.customer_name}</> : <span className="muted">none</span>;
  const customers = [...(customersQ.data?.customers ?? [])].sort((a, b) => a.name.localeCompare(b.name));
  return (
    <>
      <select
        aria-label="Customer"
        value={t.customer_id ?? ""}
        disabled={mut.isPending}
        onChange={(e) => mut.mutate(e.target.value || null)}
      >
        <option value="">No customer</option>
        {t.customer_id && !customers.some((c) => c.id === t.customer_id) && (
          <option value={t.customer_id}>{t.customer_name}</option>
        )}
        {customers.map((c) => (
          <option key={c.id} value={c.id}>
            {c.name}
          </option>
        ))}
      </select>
      <ErrorText error={mut.error} />
    </>
  );
}

const shortDigest = (d: string | null | undefined) => (d ? d.replace("sha256:", "").slice(0, 12) : null);

/** The tenant's pinned images, and an upgrade to its template's current
 * version when the template changed since its last deploy. */
function TenantImagesRow({ t }: { t: api.CloudTenant }) {
  const { can } = useAuth();
  const qc = useQueryClient();
  const upgrade = useMutation({
    mutationFn: () => api.cloudTenantAction(t.id, "upgrade"),
    onSuccess: (r) => {
      if (r.warning) alert(`Upgrade started. Note: ${r.warning}.`);
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
    },
  });
  const images = Object.entries(t.images ?? {});
  const busy = TENANT_BUSY.includes(t.status) || upgrade.isPending;
  return (
    <tr>
      <th>Images</th>
      <td>
        <div style={{ display: "grid", gap: 2 }}>
          {images.length === 0 && <span className="muted">—</span>}
          {images.map(([key, im]) => (
            <div key={key} className="mono" style={{ fontSize: 12.5 }} title={key}>
              {im.ref}
              {im.digest ? (
                <span className="muted" title={im.digest}>
                  {" "}
                  @{shortDigest(im.digest)}
                </span>
              ) : (
                <span className="muted"> (digest recorded on the next deploy)</span>
              )}
            </div>
          ))}
        </div>
        {t.template_outdated && t.status !== "deprovisioned" && (
          <div style={{ marginTop: 6, display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
            <span className="badge badge-warn">upgrade available</span>
            <span className="muted" style={{ fontSize: 12.5 }}>
              {t.template_name} v{t.template_version} → v{t.template_current_version}
            </span>
            {can("cloud.manage") && (
              <button
                type="button"
                className="btn-sm"
                disabled={busy}
                onClick={() => {
                  if (
                    confirm(
                      `Upgrade ${t.display_name} to version ${t.template_current_version} of ${t.template_name}? ` +
                        `The stack is redeployed from the template as it is now (its images, compose file and hooks); ` +
                        `data stays. ` +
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
  const up = checks.filter((c) => c.healthy).length;
  const primary = primaryCheck(tenant, last);
  const series = checks.map((c) => {
    const p = primaryCheck(tenant, c);
    return p?.ms ?? 0;
  });
  return (
    <div style={{ display: "grid", gap: 14 }}>
      <div className="stat-grid" style={{ marginBottom: 0 }}>
        <StatCard
          label="Healthy (6h)"
          value={`${((up / checks.length) * 100).toFixed(0)}%`}
          sub={`${checks.length} checks`}
          tone={up === checks.length ? "ok" : "warn"}
        />
        {tenant.ports
          .filter((p) => last.checks?.[p.key])
          .map((p) => {
            const c = last.checks[p.key];
            return (
              <StatCard
                key={p.key}
                label={p.label}
                value={c.ok ? `${c.ms ?? "—"} ms` : "down"}
                tone={c.ok ? "ok" : "error"}
              />
            );
          })}
      </div>
      {primary && (
        <MetricCard
          title={`${primary.label} response time`}
          current={`${primary.ms ?? "—"} ms`}
          values={series}
          yMin={0}
          yMax={Math.max(...series, 100)}
          color="var(--accent)"
        />
      )}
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
  const customerFilter = params.get("customer") ?? "";
  const setCustomerFilter = (v: string) => {
    const next = new URLSearchParams(params);
    if (v) next.set("customer", v);
    else next.delete("customer");
    setParams(next, { replace: true });
  };
  const [grouped, setGrouped] = useState(() => localStorage.getItem("cloud.tenants.grouped") !== "0");
  const toggleGrouped = (on: boolean) => {
    setGrouped(on);
    try {
      localStorage.setItem("cloud.tenants.grouped", on ? "1" : "0");
    } catch {
      /* storage unavailable */
    }
  };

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
        (!customerFilter || (customerFilter === "none" ? !t.customer_id : t.customer_id === customerFilter)) &&
        (!q ||
          [t.display_name, t.name, t.server_name, t.admin_email, t.template_name ?? "", t.customer_name ?? ""]
            .join(" ")
            .toLowerCase()
            .includes(q)),
    );
  }, [list, filter, statusFilter, customerFilter]);

  if (tenants.isLoading) return <p>Loading tenants…</p>;
  if (tenants.error) return <ErrorText error={tenants.error} />;

  const running = list.filter((t) => t.status === "running");
  const healthy = running.filter((t) => t.health?.healthy).length;
  const busy = list.filter((t) => TENANT_BUSY.includes(t.status)).length;
  const errors = list.filter((t) => t.status === "error").length;
  const serverList = servers.data?.servers ?? [];

  // Moves in flight get a one-line pointer; the list is its own page.
  const activeMigrations = (migrations.data?.migrations ?? []).filter(MIGRATION_ACTIVE);
  const selectedTenants = list.filter((t) => selected.has(t.id));
  // Customers that have tenants, for the filter.
  const tenantCustomers = [...new Map(list.filter((t) => t.customer_id).map((t) => [t.customer_id!, t.customer_name ?? ""])).entries()]
    .sort((a, b) => a[1].localeCompare(b[1]));
  const customerCount = tenantCustomers.length;
  const openProvision = () =>
    setParams(customerFilter && customerFilter !== "none" ? { provision: "1", customer: customerFilter } : { provision: "1" }, { replace: true });
  // Closing a dialog keeps the customer filter.
  const clearParams = () => setParams(customerFilter ? { customer: customerFilter } : {}, { replace: true });

  return (
    <div>
      <PageHeader
        title="Tenants"
        description="Customer environments, each deployed from a template in the library, provisioned through each server's RMM agent."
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
          A tenant is one customer's environment — for example Nextcloud with Euro-Office — deployed
          from an <Link to="/cloud/templates">environment template</Link> as a Docker Compose stack on
          one of your cloud servers.
        </EmptyState>
      ) : (
        <>
          <div className="stat-grid">
            <StatCard label="Tenants" value={`${list.length}`} sub={`${running.length} running`} tone="accent" />
            <StatCard
              label="Customers"
              value={`${customerCount}`}
              sub={
                list.some((t) => !t.customer_id)
                  ? `${list.filter((t) => !t.customer_id).length} unassigned`
                  : "every tenant assigned"
              }
            />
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
              placeholder="Search tenant, server, template, email…"
              aria-label="Filter tenants"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
            {(tenantCustomers.length > 0 || customerFilter) && (
              <select value={customerFilter} onChange={(e) => setCustomerFilter(e.target.value)} aria-label="Customer">
                <option value="">All customers</option>
                {tenantCustomers.map(([id, name]) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
                <option value="none">No customer</option>
              </select>
            )}
            <select value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)} aria-label="Status">
              <option value="">All statuses</option>
              {["running", "stopped", "provisioning", "migrating", "restoring", "error", "deprovisioned"].map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
            <label className="checkbox-inline">
              <input type="checkbox" checked={grouped} onChange={(e) => toggleGrouped(e.target.checked)} /> Group by
              customer
            </label>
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
            grouped={grouped}
            selected={canManage ? selected : undefined}
            onSelect={canManage ? onSelect : undefined}
          />
        </>
      )}

      {provisioning && canManage && (
        <ProvisionModal
          servers={serverList}
          initialServer={params.get("server") ?? ""}
          initialTemplate={params.get("template") ?? ""}
          initialCustomer={params.get("customer") ?? ""}
          onClose={clearParams}
          onDone={(id) => {
            void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
            setParams(customerFilter ? { focus: id, customer: customerFilter } : { focus: id }, { replace: true });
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
