import { FormEvent, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { EmptyState, ErrorText, fmtRelative, PageHeader, IconActions, IconButton, IconLink } from "../../components/ui";
import { CopyIcon, PlusIcon, TrashIcon } from "../../components/icons";

// Environment template library: the customer environment setups a tenant
// can be deployed from. Each template is a compose stack with ${KEY}
// references, the ports to allocate per tenant, its variables and an
// optional post-install hook.

const KIND_LABEL: Record<api.CloudVarKind, string> = {
  input: "Asked per tenant",
  constant: "Template constant",
  generated: "Generated secret",
};

function blankTemplate(): api.CloudTemplateDef {
  return {
    slug: "",
    name: "",
    description: "",
    compose: `services:
  app:
    image: \${APP_IMAGE}
    container_name: \${TENANT}-app
    restart: unless-stopped
    ports:
      - "\${APP_PORT}:80"
    volumes:
      - ./data:/data
`,
    pre_start: "",
    post_install: "",
    pre_backup: "",
    post_backup: "",
    post_file_restore: "",
    file_root: "",
    backup_excludes: [],
    freeze_first: [],
    variables: [{ key: "APP_IMAGE", label: "Image", kind: "constant", type: "image", default: "nginx:1.27" }],
    ports: [{ key: "APP_PORT", label: "App", base: 8300, public: true, health_path: "/" }],
    data_dirs: ["data"],
    provides: [],
    uses: [],
  };
}

function defOf(t: api.CloudTemplateDef): api.CloudTemplateDef {
  return {
    slug: t.slug,
    name: t.name,
    description: t.description,
    compose: t.compose,
    pre_start: t.pre_start ?? "",
    post_install: t.post_install ?? "",
    pre_backup: t.pre_backup ?? "",
    post_backup: t.post_backup ?? "",
    post_file_restore: t.post_file_restore ?? "",
    file_root: t.file_root ?? "",
    backup_excludes: [...(t.backup_excludes ?? [])],
    freeze_first: [...(t.freeze_first ?? [])],
    variables: t.variables.map((v) => ({ ...v })),
    ports: t.ports.map((p) => ({ ...p })),
    data_dirs: [...t.data_dirs],
    provides: (t.provides ?? []).map((p) => ({ ...p, ports: [...(p.ports ?? [])], values: [...(p.values ?? [])] })),
    uses: (t.uses ?? []).map((u) => ({ ...u })),
  };
}

const words = (s: string) => s.split(/[\s,]+/).filter(Boolean);

export function CloudTemplatesPage() {
  const { can, hasTenantWide } = useAuth();
  const canEdit = hasTenantWide("cloud.manage");
  const canProvision = can("cloud.manage");
  const qc = useQueryClient();
  const navigate = useNavigate();
  const q = useQuery({ queryKey: ["cloud-templates"], queryFn: api.listCloudTemplates });
  const remove = useMutation({
    mutationFn: (id: string) => api.deleteCloudTemplate(id),
    onSettled: () => void qc.invalidateQueries({ queryKey: ["cloud-templates"] }),
  });
  const restore = useMutation({
    mutationFn: (key: string) => api.createCloudTemplate({ from_builtin: key }),
    onSuccess: (r) => {
      void qc.invalidateQueries({ queryKey: ["cloud-templates"] });
      navigate(`/cloud/templates/${r.id}`);
    },
  });

  if (q.isLoading) return <p>Loading templates…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const templates = q.data?.templates ?? [];
  const builtins = q.data?.builtins ?? [];
  const missingBuiltins = builtins.filter((b) => !templates.some((t) => t.builtin_key === b.key));

  return (
    <div>
      <PageHeader
        title="Templates"
        description="Environment setups you can deploy for a customer: a Docker Compose stack, its ports, settings and post-install steps."
        actions={
          canEdit && (
            <Link to="/cloud/templates/new" className="btn primary">
              New template
            </Link>
          )
        }
      />
      {templates.length === 0 ? (
        <EmptyState title="No templates yet">
          Templates define what a tenant runs. Start from a built-in below or create your own.
        </EmptyState>
      ) : (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Template</th>
                <th>Ports</th>
                <th>Asked per tenant</th>
                <th>Tenants</th>
                <th>Updated</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {templates.map((t) => {
                const inputs = t.variables.filter((v) => v.kind === "input");
                return (
                  <tr key={t.id}>
                    <td style={{ maxWidth: 360 }}>
                      <Link to={`/cloud/templates/${t.id}`}>{t.name}</Link>
                      {t.builtin_key && (
                        <span className="badge" style={{ marginLeft: 6 }} title="Seeded from a built-in template">
                          built-in
                        </span>
                      )}
                      <div className="muted mono" style={{ fontSize: 12 }}>
                        {t.slug} · v{t.version}
                      </div>
                      {t.description && (
                        <div className="muted" style={{ fontSize: 12.5, marginTop: 2 }}>
                          {t.description}
                        </div>
                      )}
                    </td>
                    <td style={{ fontSize: 12.5 }}>
                      {t.ports.map((p) => (
                        <div key={p.key}>
                          {p.label}{" "}
                          <span className="muted mono">
                            {p.base}+{p.public ? "" : " · internal"}
                          </span>
                        </div>
                      ))}
                    </td>
                    <td style={{ fontSize: 12.5 }}>
                      {inputs.length === 0 ? <span className="muted">—</span> : inputs.map((v) => <div key={v.key}>{v.label}</div>)}
                    </td>
                    <td>{t.tenant_count}</td>
                    <td className="muted">{fmtRelative(t.updated_at)}</td>
                    <td>
                      <IconActions>
                        {canProvision && (
                          <IconLink
                            label="Provision a tenant"
                            name={`from ${t.name}`}
                            icon={<PlusIcon />}
                            tone="primary"
                            to={`/cloud/tenants?provision=1&template=${t.id}`}
                          />
                        )}
                        {canEdit && (
                          <IconLink label="Duplicate" name={t.name} icon={<CopyIcon />} to={`/cloud/templates/new?copy=${t.id}`} />
                        )}
                        {canEdit && (
                          <IconButton
                            label="Delete"
                            name={t.name}
                            icon={<TrashIcon />}
                            tone="danger"
                            title={t.tenant_count > 0 ? "Used by tenants, can't be deleted" : "Delete"}
                            disabled={t.tenant_count > 0 || remove.isPending}
                            onClick={() => confirm(`Delete the template ${t.name}?`) && remove.mutate(t.id)}
                          />
                        )}
                      </IconActions>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      <ErrorText error={remove.error || restore.error} />
      {canEdit && missingBuiltins.length > 0 && (
        <section style={{ marginTop: 24 }}>
          <h2 style={{ fontSize: 15 }}>Built-in templates</h2>
          <p className="muted" style={{ marginTop: 0 }}>Shipped with the server; add one to your library to use it.</p>
          <div className="card table-card">
            <table className="data">
              <tbody>
                {missingBuiltins.map((b) => (
                  <tr key={b.key}>
                    <td>
                      {b.name}
                      <div className="muted" style={{ fontSize: 12.5 }}>
                        {b.description}
                      </div>
                    </td>
                    <td style={{ width: 1 }}>
                      <IconActions>
                        <IconButton
                          label="Add to library"
                          name={b.name}
                          icon={<PlusIcon />}
                          tone="primary"
                          disabled={restore.isPending}
                          onClick={() => restore.mutate(b.key)}
                        />
                      </IconActions>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </div>
  );
}

/** Create (/cloud/templates/new[?copy=id]) or edit (/cloud/templates/:id). */
export function CloudTemplateEditPage() {
  const { id } = useParams();
  const isNew = !id || id === "new";
  const [params] = useSearchParams();
  const copyOf = params.get("copy");
  const navigate = useNavigate();
  const qc = useQueryClient();
  const { hasTenantWide } = useAuth();
  const canEdit = hasTenantWide("cloud.manage");

  const lib = useQuery({ queryKey: ["cloud-templates"], queryFn: api.listCloudTemplates });
  const existing = useQuery({
    queryKey: ["cloud-template", id],
    queryFn: () => api.getCloudTemplate(id!),
    enabled: !isNew,
  });
  const [form, setForm] = useState<api.CloudTemplateDef | null>(null);
  const [saved, setSaved] = useState(false);

  useEffect(() => {
    if (form) return;
    if (!isNew && existing.data) setForm(defOf(existing.data));
    if (isNew && !copyOf) setForm(blankTemplate());
    if (isNew && copyOf && lib.data) {
      const src = lib.data.templates.find((t) => t.id === copyOf);
      if (src) setForm({ ...defOf(src), slug: `${src.slug}-copy`.slice(0, 41), name: `${src.name} (copy)` });
      else setForm(blankTemplate());
    }
  }, [form, isNew, copyOf, existing.data, lib.data]);

  const save = useMutation({
    mutationFn: (body: api.CloudTemplateDef) =>
      isNew ? api.createCloudTemplate(body).then((r) => ({ id: r.id })) : api.updateCloudTemplate(id!, body).then(() => ({ id: id! })),
    onSuccess: (r) => {
      void qc.invalidateQueries({ queryKey: ["cloud-templates"] });
      void qc.invalidateQueries({ queryKey: ["cloud-template", r.id] });
      void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
      if (isNew) navigate(`/cloud/templates/${r.id}`, { replace: true });
      else {
        setSaved(true);
        setTimeout(() => setSaved(false), 2500);
      }
    },
  });

  if (existing.isLoading || !form) return <p>Loading template…</p>;
  if (existing.error) return <ErrorText error={existing.error} />;
  const tpl = existing.data;
  const builtin = tpl?.builtin_key ? lib.data?.builtins.find((b) => b.key === tpl.builtin_key) : undefined;
  const set = <K extends keyof api.CloudTemplateDef>(k: K, v: api.CloudTemplateDef[K]) =>
    setForm((f) => (f ? { ...f, [k]: v } : f));
  const setPort = (i: number, patch: Partial<api.CloudTemplatePort>) =>
    set("ports", form.ports.map((p, j) => (j === i ? { ...p, ...patch } : p)));
  const provides = form.provides ?? [];
  const uses = form.uses ?? [];
  const setProvide = (i: number, patch: Partial<api.CloudTemplateProvide>) =>
    set("provides", provides.map((p, j) => (j === i ? { ...p, ...patch } : p)));
  const setUse = (i: number, patch: Partial<api.CloudTemplateUse>) =>
    set("uses", uses.map((u, j) => (j === i ? { ...u, ...patch } : u)));
  const setVar = (i: number, patch: Partial<api.CloudTemplateVar>) =>
    set("variables", form.variables.map((v, j) => (j === i ? { ...v, ...patch } : v)));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate(form);
  };
  const keys = [...form.ports.map((p) => p.key), ...form.variables.map((v) => v.key)].filter(Boolean);

  return (
    <div>
      <PageHeader
        eyebrow={<Link to="/cloud/templates">Templates</Link>}
        title={isNew ? "New template" : form.name || "Template"}
        description={
          tpl
            ? `Version ${tpl.version} · used by ${tpl.tenant_count} tenant${tpl.tenant_count === 1 ? "" : "s"}`
            : "Define a customer environment setup."
        }
        actions={
          !isNew &&
          tpl && (
            <Link to={`/cloud/tenants?provision=1&template=${tpl.id}`} className="btn">
              Provision tenant
            </Link>
          )
        }
      />
      {tpl && tpl.tenant_count > 0 && (
        <p className="notice warn">
          Saving creates version {tpl.version + 1}. Tenants keep running what they were deployed with (a
          redeploy, move or restore too); they are marked "upgrade available" and move to the new version when
          you upgrade them from the tenant dialog. New ports are allocated and new generated secrets created then.
        </p>
      )}
      <form onSubmit={submit}>
        <fieldset disabled={!canEdit} style={{ border: 0, padding: 0, margin: 0 }}>
          <section className="settings-section">
            <div className="settings-section-text">
              <h2>General</h2>
              <p>How the template appears in the library and the provisioning form.</p>
            </div>
            <div className="card settings-section-body">
              <div className="form">
                <label>
                  Name
                  <input value={form.name} required onChange={(e) => set("name", e.target.value)} placeholder="Nextcloud + Euro-Office" />
                </label>
                <label>
                  Slug
                  <input
                    className="mono"
                    value={form.slug}
                    required
                    pattern="[a-z0-9][a-z0-9\-]{1,40}"
                    onChange={(e) => set("slug", e.target.value)}
                    placeholder="nextcloud-office"
                  />
                </label>
                <label>
                  Description
                  <textarea rows={2} value={form.description} onChange={(e) => set("description", e.target.value)} />
                </label>
              </div>
            </div>
          </section>

          <section className="settings-section wide">
            <div className="settings-section-text">
              <h2>Ports</h2>
              <p>
                Host ports allocated per tenant: the next free port on the server from the base. Use them in the
                compose file as <code>${"{KEY}"}</code>. Public ports are shown as links; a health path is checked
                over HTTP by the health sweep.
              </p>
            </div>
            <div className="card settings-section-body">
              <div style={{ overflowX: "auto" }}>
              <table className="data tpl-grid">
                <thead>
                  <tr>
                    <th>Key</th>
                    <th>Label</th>
                    <th>Base</th>
                    <th>Public</th>
                    <th>Health path</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {form.ports.map((p, i) => (
                    <tr key={i}>
                      <td>
                        <input className="mono" value={p.key} required size={12}
                          onChange={(e) => setPort(i, { key: e.target.value.toUpperCase() })} />
                      </td>
                      <td>
                        <input value={p.label} size={14} onChange={(e) => setPort(i, { label: e.target.value })} />
                      </td>
                      <td>
                        <input type="number" min={1024} max={65000} value={p.base} style={{ width: 90 }}
                          onChange={(e) => setPort(i, { base: Number(e.target.value) })} />
                      </td>
                      <td>
                        <input type="checkbox" checked={!!p.public} onChange={(e) => setPort(i, { public: e.target.checked })} />
                      </td>
                      <td>
                        <input className="mono" value={p.health_path ?? ""} size={12} placeholder="/status"
                          onChange={(e) => setPort(i, { health_path: e.target.value })} />
                      </td>
                      <td>
                        <IconButton
                          label="Remove port"
                          name={p.key}
                          icon={<TrashIcon />}
                          tone="danger"
                          onClick={() => set("ports", form.ports.filter((_, j) => j !== i))}
                        />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              </div>
              <button type="button" className="btn-sm" style={{ marginTop: 10 }}
                onClick={() => set("ports", [...form.ports, { key: "", label: "", base: 8300, public: true }])}>
                Add port
              </button>
            </div>
          </section>

          <section className="settings-section wide">
            <div className="settings-section-text">
              <h2>Variables</h2>
              <p>
                Everything else the stack needs, as <code>${"{KEY}"}</code>. <b>Asked per tenant</b> values are
                entered when provisioning; <b>constants</b> (e.g. images) reach a tenant when it is upgraded to this version;
                <b> generated secrets</b> are random per tenant. Secrets and passwords are written to{" "}
                <code>secrets/&lt;key&gt;</code> for docker secrets, and to <code>.env</code> only when
                "in .env" is ticked.
              </p>
            </div>
            <div className="card settings-section-body">
              <div style={{ overflowX: "auto" }}>
              <table className="data tpl-grid">
                <thead>
                  <tr>
                    <th>Key</th>
                    <th>Label</th>
                    <th>Kind</th>
                    <th>Type / length</th>
                    <th>Default</th>
                    <th>Options</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {form.variables.map((v, i) => (
                    <tr key={i}>
                      <td>
                        <input className="mono" value={v.key} required size={12}
                          onChange={(e) => setVar(i, { key: e.target.value.toUpperCase() })} />
                      </td>
                      <td>
                        <input value={v.label} size={14} onChange={(e) => setVar(i, { label: e.target.value })} />
                      </td>
                      <td>
                        <select value={v.kind} onChange={(e) => setVar(i, { kind: e.target.value as api.CloudVarKind })}>
                          {(Object.keys(KIND_LABEL) as api.CloudVarKind[]).map((k) => (
                            <option key={k} value={k}>
                              {KIND_LABEL[k]}
                            </option>
                          ))}
                        </select>
                      </td>
                      <td>
                        {v.kind === "generated" ? (
                          <input type="number" min={12} max={64} value={v.length ?? 24} style={{ width: 70 }}
                            onChange={(e) => setVar(i, { length: Number(e.target.value) })} />
                        ) : (
                          <select value={v.type ?? "text"} onChange={(e) => setVar(i, { type: e.target.value as api.CloudVarType })}>
                            <option value="text">text</option>
                            <option value="email">email</option>
                            <option value="number">number</option>
                            <option value="image">image</option>
                            {v.kind === "input" && <option value="password">password</option>}
                          </select>
                        )}
                      </td>
                      <td>
                        {v.kind !== "generated" && v.type !== "password" && (
                          <input className="mono" value={v.default ?? ""} size={18}
                            required={v.kind === "constant"}
                            onChange={(e) => setVar(i, { default: e.target.value })} />
                        )}
                      </td>
                      <td style={{ whiteSpace: "nowrap", fontSize: 12.5 }}>
                        {v.kind === "input" && (
                          <label style={{ display: "inline-flex", gap: 4, alignItems: "center" }}>
                            <input type="checkbox" checked={!!v.required} onChange={(e) => setVar(i, { required: e.target.checked })} />
                            required
                          </label>
                        )}
                        {(v.kind === "generated" || v.type === "password") && (
                          <label style={{ display: "inline-flex", gap: 4, alignItems: "center", marginLeft: 8 }}>
                            <input type="checkbox" checked={!!v.env} onChange={(e) => setVar(i, { env: e.target.checked })} />
                            in .env
                          </label>
                        )}
                      </td>
                      <td>
                        <IconButton
                          label="Remove variable"
                          name={v.key}
                          icon={<TrashIcon />}
                          tone="danger"
                          onClick={() => set("variables", form.variables.filter((_, j) => j !== i))}
                        />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              </div>
              <button type="button" className="btn-sm" style={{ marginTop: 10 }}
                onClick={() => set("variables", [...form.variables, { key: "", label: "", kind: "input", type: "text" }])}>
                Add variable
              </button>
            </div>
          </section>

          <section className="settings-section wide">
            <div className="settings-section-text">
              <h2>Links to the customer's other tenants</h2>
              <p>
                A customer runs one tenant per application. <b>Provides</b> is what this stack offers them (e.g.{" "}
                <code>oidc</code> from Keycloak): linked tenants get its URLs, the <b>ports</b> listed here (the host
                firewall opens them to linked tenants only) and the <b>values</b> listed here. <b>Uses</b> is what
                this stack can take from another tenant: with key <code>SSO</code> the compose file and hooks see{" "}
                <code>LINK_SSO_ENABLED</code>, <code>LINK_SSO_URL</code>, <code>LINK_SSO_HOST</code>,{" "}
                <code>LINK_SSO_ADDR</code>, <code>LINK_SSO_PORT_&lt;PORT&gt;</code> and{" "}
                <code>LINK_SSO_&lt;VALUE&gt;</code>. Every stack also gets <code>CUSTOMER_NAME</code>,{" "}
                <code>CUSTOMER_DOMAIN</code> and <code>CUSTOMER_ADMIN_EMAIL</code>.
              </p>
            </div>
            <div className="card settings-section-body">
              <h3 className="tpl-sub">Provides</h3>
              {provides.length > 0 && (
                <div style={{ overflowX: "auto" }}>
                  <table className="data tpl-grid">
                    <thead>
                      <tr>
                        <th>Capability</th>
                        <th>Label</th>
                        <th>Ports linked tenants reach</th>
                        <th>Values shared</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {provides.map((p, i) => (
                        <tr key={i}>
                          <td>
                            <input className="mono" value={p.name} required size={10} placeholder="oidc"
                              onChange={(e) => setProvide(i, { name: e.target.value.toLowerCase() })} />
                          </td>
                          <td>
                            <input value={p.label ?? ""} size={14} placeholder="OpenID Connect"
                              onChange={(e) => setProvide(i, { label: e.target.value })} />
                          </td>
                          <td>
                            <input className="mono" value={(p.ports ?? []).join(" ")} size={16}
                              placeholder={form.ports.map((x) => x.key).slice(0, 2).join(" ")}
                              onChange={(e) => setProvide(i, { ports: words(e.target.value.toUpperCase()) })} />
                          </td>
                          <td>
                            <input className="mono" value={(p.values ?? []).join(" ")} size={16} placeholder="REALM"
                              onChange={(e) => setProvide(i, { values: words(e.target.value.toUpperCase()) })} />
                          </td>
                          <td>
                            <IconButton label="Remove" name={p.name} icon={<TrashIcon />} tone="danger"
                              onClick={() => set("provides", provides.filter((_, j) => j !== i))} />
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              <button type="button" className="btn-sm" style={{ marginTop: 8 }}
                onClick={() => set("provides", [...provides, { name: "", label: "", ports: [], values: [] }])}>
                Add capability
              </button>

              <h3 className="tpl-sub" style={{ marginTop: 18 }}>Uses</h3>
              {uses.length > 0 && (
                <div style={{ overflowX: "auto" }}>
                  <table className="data tpl-grid">
                    <thead>
                      <tr>
                        <th>Key</th>
                        <th>Label</th>
                        <th>Needs</th>
                        <th>Required</th>
                        <th>Help</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {uses.map((u, i) => (
                        <tr key={i}>
                          <td>
                            <input className="mono" value={u.key} required size={8} placeholder="SSO"
                              onChange={(e) => setUse(i, { key: e.target.value.toUpperCase() })} />
                          </td>
                          <td>
                            <input value={u.label ?? ""} size={14} placeholder="Single sign-on"
                              onChange={(e) => setUse(i, { label: e.target.value })} />
                          </td>
                          <td>
                            <input className="mono" value={u.provides} required size={10} placeholder="oidc"
                              onChange={(e) => setUse(i, { provides: e.target.value.toLowerCase() })} />
                          </td>
                          <td>
                            <input type="checkbox" checked={!!u.required} onChange={(e) => setUse(i, { required: e.target.checked })} />
                          </td>
                          <td>
                            <input value={u.help ?? ""} size={20} onChange={(e) => setUse(i, { help: e.target.value })} />
                          </td>
                          <td>
                            <IconButton label="Remove" name={u.key} icon={<TrashIcon />} tone="danger"
                              onClick={() => set("uses", uses.filter((_, j) => j !== i))} />
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              <button type="button" className="btn-sm" style={{ marginTop: 8 }}
                onClick={() => set("uses", [...uses, { key: "", label: "", provides: "" }])}>
                Add use
              </button>
            </div>
          </section>

          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Compose stack</h2>
              <p>
                Written to the tenant folder as <code>docker-compose.yml</code>. Besides the keys above, the
                stack can use <code>${"{TENANT}"}</code>, <code>${"{PUBLIC_HOST}"}</code> and{" "}
                <code>${"{ADMIN_EMAIL}"}</code>. Data folders are created (relative to the tenant folder)
                before the stack starts.
              </p>
              {keys.length > 0 && (
                <p className="muted mono" style={{ fontSize: 12 }}>
                  {keys.map((k) => `\${${k}}`).join(" ")}
                </p>
              )}
            </div>
            <div className="card settings-section-body">
              <div className="form">
                <label>
                  docker-compose.yml
                  <textarea className="mono" rows={18} spellCheck={false} value={form.compose} required
                    onChange={(e) => set("compose", e.target.value)} style={{ fontFamily: "monospace", fontSize: 12.5 }} />
                </label>
                <label>
                  Data folders
                  <input className="mono" value={form.data_dirs.join(" ")} placeholder="data db-data logs"
                    onChange={(e) => set("data_dirs", e.target.value.split(/[\s,]+/).filter(Boolean))} />
                  <span className="hint">Space-separated, relative to the tenant folder.</span>
                </label>
              </div>
            </div>
          </section>

          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Post-install hook</h2>
              <p>
                Optional bash, run as root in the tenant folder after <code>docker compose up</code> on every
                (re)deploy — e.g. waiting for the app and configuring it with <code>docker compose exec</code>.
                All keys, secrets, <code>TENANT</code>, <code>DATA_PATH</code>, <code>PUBLIC_HOST</code> and{" "}
                <code>ADMIN_EMAIL</code> are in its environment. A non-zero exit marks the tenant "needs a
                look" while the stack stays up.
              </p>
            </div>
            <div className="card settings-section-body">
              <textarea className="mono" rows={14} spellCheck={false} value={form.post_install}
                onChange={(e) => set("post_install", e.target.value)}
                placeholder="# e.g. docker compose exec -T app ./configure --url http://$PUBLIC_HOST:$APP_PORT"
                style={{ fontFamily: "monospace", fontSize: 12.5, width: "100%" }} />
            </div>
          </section>

          <section className="settings-section">
            <div className="settings-section-text">
              <h2>Backups, restores &amp; moves</h2>
              <p>
                How the stack is snapshotted consistently. With the stack running, <b>pre-backup</b> runs first
                (e.g. maintenance mode and a database dump into the tenant folder) and the <b>excluded
                folders</b> (e.g. the raw database files) are left out; <b>post-backup</b> always runs after.
                A restore recreates excluded folders empty and <b>pre-start</b> — run on every deploy before{" "}
                <code>docker compose up</code> — can load the dump back. A move stops the <b>freeze-first</b>{" "}
                services before the rest. Backup hooks see the stack's <code>.env</code>.
              </p>
            </div>
            <div className="card settings-section-body">
              <div className="form">
                <label>
                  Pre-start hook
                  <textarea className="mono" rows={6} spellCheck={false} value={form.pre_start}
                    onChange={(e) => set("pre_start", e.target.value)}
                    placeholder="# e.g. load db-dump/ into a fresh database before the app starts"
                    style={{ fontFamily: "monospace", fontSize: 12.5 }} />
                </label>
                <label>
                  Pre-backup hook
                  <textarea className="mono" rows={6} spellCheck={false} value={form.pre_backup}
                    onChange={(e) => set("pre_backup", e.target.value)}
                    placeholder="# e.g. docker compose exec -T db pg_dumpall -U postgres > db-dump/all.sql"
                    style={{ fontFamily: "monospace", fontSize: 12.5 }} />
                </label>
                <label>
                  Post-backup hook
                  <textarea className="mono" rows={4} spellCheck={false} value={form.post_backup}
                    onChange={(e) => set("post_backup", e.target.value)}
                    placeholder="# e.g. rm -rf db-dump"
                    style={{ fontFamily: "monospace", fontSize: 12.5 }} />
                </label>
                <label>
                  Folders excluded from a running stack's snapshot
                  <input className="mono" value={form.backup_excludes.join(" ")} placeholder="db-data"
                    onChange={(e) => set("backup_excludes", e.target.value.split(/[\s,]+/).filter(Boolean))} />
                  <span className="hint">Only with a pre-backup hook; without one, files are copied while running.</span>
                </label>
                <label>
                  Services stopped first when a move freezes the stack
                  <input className="mono" value={form.freeze_first.join(" ")} placeholder="app"
                    onChange={(e) => set("freeze_first", e.target.value.split(/[\s,]+/).filter(Boolean))} />
                </label>
                <label>
                  Folder the file browser opens in
                  <input className="mono" value={form.file_root} placeholder="data"
                    onChange={(e) => set("file_root", e.target.value.trim())} />
                  <span className="hint">
                    Relative to the tenant folder; restoring single files starts here. Empty opens the tenant folder.
                  </span>
                </label>
                <label>
                  Post-file-restore hook
                  <textarea className="mono" rows={4} spellCheck={false} value={form.post_file_restore}
                    onChange={(e) => set("post_file_restore", e.target.value)}
                    placeholder={"# runs after single files are restored; RESTORED_PATHS lists them, one per line\n# e.g. tell the app to rescan its files"}
                    style={{ fontFamily: "monospace", fontSize: 12.5 }} />
                </label>
              </div>
            </div>
          </section>

          {canEdit && (
            <div className="form-actions" style={{ justifyContent: "flex-end" }}>
              {saved && <span className="muted">Saved.</span>}
              {builtin && (
                <button
                  type="button"
                  onClick={() =>
                    confirm("Replace the form with the built-in definition shipped with this server? Save to apply.") &&
                    setForm({ ...defOf(builtin), slug: form.slug, name: form.name })
                  }
                >
                  Reset to built-in
                </button>
              )}
              <button type="button" onClick={() => navigate("/cloud/templates")}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={save.isPending}>
                {isNew ? "Create template" : "Save template"}
              </button>
            </div>
          )}
          <ErrorText error={save.error} />
        </fieldset>
      </form>
    </div>
  );
}
