import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import {
  EmptyState,
  ErrorText,
  IconActions,
  IconButton,
  IconLink,
  Modal,
  PageHeader,
  SectionHeader,
} from "../components/ui";
import { EditIcon, TrashIcon } from "../components/icons";
import {
  detectionText,
  KIND_LABEL,
  overrideText,
  PackTagBadges,
  SCOPE_LABEL,
  SCOPE_RANK,
  useScopeNames,
} from "../components/packs";
import { ImportPackDialog } from "../components/PackImport";

// PacksPage is Monitoring › Packs (docs/PACKS.md): the assignments that
// enable packs per scope (the successor of policies), the pack catalogue,
// and the notification channels assignments notify.

type Tab = "assignments" | "catalogue" | "channels";
const TAB_LABEL: Record<Tab, string> = {
  assignments: "Assignments",
  catalogue: "Packs",
  channels: "Notification channels",
};

export const PACKS_BASE = "/packs";

/** URL of the assignment editor for a new assignment, optionally preset. */
export function newAssignmentUrl(preset?: {
  pack_id?: string;
  scope_type?: api.AssignmentScopeType;
  scope_id?: string | null;
  scope_tag?: string | null;
}): string {
  const q = new URLSearchParams();
  if (preset?.pack_id) q.set("pack_id", preset.pack_id);
  if (preset?.scope_type) q.set("scope_type", preset.scope_type);
  if (preset?.scope_id) q.set("scope_id", preset.scope_id);
  if (preset?.scope_tag) q.set("scope_tag", preset.scope_tag);
  const qs = q.toString();
  return `${PACKS_BASE}/assignments/new${qs ? `?${qs}` : ""}`;
}

export function PacksPage() {
  const { hasTenantWide } = useAuth();
  // Assignments and channels are shared by every customer: changing them
  // needs policies.manage for the whole organization.
  const canManage = hasTenantWide("policies.manage");
  const [params, setParams] = useSearchParams();
  const tab = (["assignments", "catalogue", "channels"].includes(params.get("tab") ?? "")
    ? params.get("tab")
    : "assignments") as Tab;

  return (
    <div>
      <PageHeader
        title="Monitoring packs"
        description="Packs describe what to monitor on a device or application: how it is detected, its rules with warning and critical thresholds, and what to do when a rule fires. Assign packs to customers, sites, tags or devices to turn them on."
        actions={
          canManage &&
          tab === "assignments" && (
            <Link to={newAssignmentUrl()} className="btn primary">
              New assignment
            </Link>
          )
        }
      />
      <div className="tabs" role="tablist">
        {(Object.keys(TAB_LABEL) as Tab[]).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setParams(t === "assignments" ? {} : { tab: t }, { replace: true })}
          >
            {TAB_LABEL[t]}
          </button>
        ))}
      </div>
      {tab === "assignments" && <RecommendedSetupCard canManage={canManage} />}
      {tab === "assignments" && <AssignmentsTab canManage={canManage} />}
      {tab === "catalogue" && <CatalogueTab canManage={canManage} />}
      {tab === "channels" && <ChannelsTab canManage={canManage} />}
    </div>
  );
}

// ---- recommended setup ----

/**
 * The role-based Agent setup, offered (never applied on upgrade): the
 * offline rule for devices tagged server, the "not seen for weeks" rule
 * instead of it for devices tagged workstation. Shows what it creates and
 * what it changes on today's devices before anything happens.
 */
function RecommendedSetupCard({ canManage }: { canManage: boolean }) {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const plan = useQuery({ queryKey: ["recommended-setup"], queryFn: api.getRecommendedSetup });
  const settings = useQuery({ queryKey: ["pack-settings"], queryFn: api.getPackSettings });
  const apply = useMutation({
    mutationFn: () => api.applyRecommendedSetup(),
    onSuccess: () => {
      setOpen(false);
      void qc.invalidateQueries({ queryKey: ["recommended-setup"] });
      void qc.invalidateQueries({ queryKey: ["pack-assignments"] });
      void qc.invalidateQueries({ queryKey: ["packs"] });
    },
  });
  const toggle = useMutation({
    mutationFn: (on: boolean) => api.updatePackSettings({ auto_tagging: on }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["pack-settings"] });
      void qc.invalidateQueries({ queryKey: ["recommended-setup"] });
      void qc.invalidateQueries({ queryKey: ["devices"] });
    },
  });
  const p = plan.data;
  const autoTagging = settings.data?.auto_tagging ?? true;
  return (
    <>
      <div className="card recommended-setup">
        <div className="card-header">
          <strong>Servers and workstations</strong>
          {p?.applied ? (
            <span className="badge badge-ok">recommended setup in place</span>
          ) : (
            <span className="badge badge-warn">recommended</span>
          )}
          <span className="muted">
            {autoTagging ? "Automatic tagging on" : "Automatic tagging off"}
            {canManage && (
              <>
                {" · "}
                <button
                  type="button"
                  className="link-btn"
                  disabled={toggle.isPending}
                  onClick={() => {
                    if (
                      !autoTagging ||
                      confirm(
                        "Switch automatic tagging off? Every automatic tag (server, workstation, docker-host, …) is removed from all devices at once; tags set by hand stay. Whatever targets those tags then covers fewer devices.",
                      )
                    )
                      toggle.mutate(!autoTagging);
                  }}
                >
                  {autoTagging ? "switch off" : "switch on"}
                </button>
              </>
            )}
          </span>
        </div>
        <p className="card-desc">
          The Operating system pack tags every device <code>server</code> or <code>workstation</code> automatically
          {p ? (
            <>
              {" "}
              (now: <Link to="/devices?tag=server">{p.devices.server} servers</Link>,{" "}
              <Link to="/devices?tag=workstation">{p.devices.workstation} workstations</Link>, {p.devices.untagged} not
              decided)
            </>
          ) : null}
          . Offline is normal for workstations: they should not alert when switched off, but should when they have not
          been seen for weeks. {p?.applied ? "Both Agent pack assignments exist." : "One click sets that up with two Agent pack assignments."}
        </p>
        {canManage && p && !p.applied && (
          <div className="row-actions">
            <button type="button" className="primary" onClick={() => setOpen(true)}>
              Review recommended setup…
            </button>
          </div>
        )}
        <ErrorText error={plan.error || toggle.error} />
      </div>
      {open && p && (
        <Modal title="Recommended setup: servers and workstations" onClose={() => setOpen(false)}>
          <p>This creates the following assignments of the Agent pack. Existing assignments are not changed.</p>
          <ul className="setup-steps">
            {p.steps.map((st) => (
              <li key={st.key}>
                <div>
                  <strong>{st.name}</strong> <span className="muted">— Agent pack, tag</span>{" "}
                  <code>{st.scope_tag}</code>
                  {st.existing_assignment_id && <span className="badge"> exists already: skipped</span>}
                </div>
                <div className="muted">{st.description}</div>
                <div className="muted cell-sub">
                  Rules:{" "}
                  {Object.entries(st.overrides)
                    .map(([id, o]) => `${id === "offline" ? "Device offline" : "Not seen for weeks"} ${o.enabled ? "on" : "off"}`)
                    .join(", ")}
                </div>
              </li>
            ))}
          </ul>
          <h3>What changes on today's devices</h3>
          <ul className="setup-effects">
            {p.effects.map((e) => (
              <li key={e.key} className={e.devices ? "" : "muted"}>
                <strong>{e.devices}</strong> {e.text}
              </li>
            ))}
          </ul>
          {!autoTagging && (
            <p className="notice warn">Automatic tagging is off: only devices tagged by hand are covered.</p>
          )}
          <p className="muted">
            No notification channel is attached; alerts show on the Alerts page. Add channels to the new assignments
            afterwards if wanted.
          </p>
          <ErrorText error={apply.error} />
          <div className="row-actions">
            <button type="button" className="primary" disabled={apply.isPending} onClick={() => apply.mutate()}>
              {apply.isPending ? "Creating…" : "Create the assignments"}
            </button>
            <button type="button" onClick={() => setOpen(false)}>
              Cancel
            </button>
          </div>
        </Modal>
      )}
    </>
  );
}

// ---- assignments ----

function AssignmentsTab({ canManage }: { canManage: boolean }) {
  const [packFilter, setPackFilter] = useState("");
  const assignments = useQuery({ queryKey: ["pack-assignments"], queryFn: () => api.listPackAssignments() });
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks });
  const list = (assignments.data?.assignments ?? []).filter((a) => !packFilter || a.pack_id === packFilter);

  return (
    <section className="page-section">
      <div className="toolbar">
        <label className="inline-label">
          Pack
          <select value={packFilter} onChange={(e) => setPackFilter(e.target.value)}>
            <option value="">All packs</option>
            {(packs.data?.packs ?? []).map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p className="muted section-desc assignments-hint">
        A pack runs on a device when an assignment applies to it and the pack detects its subject there. Per rule the
        nearest scope wins: device over tag over site over customer over all devices.
      </p>
      <ErrorText error={assignments.error || packs.error} />
      {assignments.isLoading && <p>Loading…</p>}
      {!assignments.isLoading && list.length === 0 && (
        <EmptyState
          title={packFilter ? "This pack is not assigned" : "No packs assigned yet"}
          action={
            canManage && (
              <Link to={newAssignmentUrl({ pack_id: packFilter || undefined })} className="btn primary">
                Assign a pack
              </Link>
            )
          }
        >
          Nothing is monitored until a pack is assigned. A typical start: CPU, Memory, Disks and Operating system for
          all devices, and the recommended Agent setup above (offline alerts for the <code>server</code> tag, "not seen
          for weeks" for the <code>workstation</code> tag).
        </EmptyState>
      )}
      {list.length > 0 && <AssignmentGroups assignments={list} packs={packs.data?.packs ?? []} canManage={canManage} />}
    </section>
  );
}

/**
 * Assignments grouped by scope, broad to narrow: a migrated policy with
 * several rules became several assignments with the same scope and name,
 * and reads as one group here.
 */
export function AssignmentGroups({
  assignments,
  packs,
  canManage,
  showPack = true,
}: {
  assignments: api.PackAssignment[];
  packs: api.Pack[];
  canManage: boolean;
  showPack?: boolean;
}) {
  const qc = useQueryClient();
  const scopes = useScopeNames(assignments);
  const channels = useQuery({ queryKey: ["channels"], queryFn: api.listChannels });
  const channelName = new Map((channels.data?.channels ?? []).map((c) => [c.id, c.name]));
  const packById = new Map(packs.map((p) => [p.id, p]));
  const del = useMutation({
    mutationFn: (id: string) => api.deletePackAssignment(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["pack-assignments"] });
      void qc.invalidateQueries({ queryKey: ["packs"] });
    },
  });

  const groups = new Map<string, api.PackAssignment[]>();
  for (const a of assignments) {
    const key = `${a.scope_type}:${a.scope_id ?? ""}:${a.scope_tag ?? ""}`;
    groups.set(key, [...(groups.get(key) ?? []), a]);
  }
  const sorted = [...groups.values()].sort((x, y) => {
    const r = SCOPE_RANK[x[0].scope_type] - SCOPE_RANK[y[0].scope_type];
    return r !== 0 ? r : scopes.label(x[0]).localeCompare(scopes.label(y[0]));
  });
  const packOrder = new Map(packs.map((p, i) => [p.id, i]));

  return (
    <>
      <ErrorText error={del.error} />
      {sorted.map((group) => {
        const first = group[0];
        const rows = [...group].sort((a, b) => (packOrder.get(a.pack_id) ?? 99) - (packOrder.get(b.pack_id) ?? 99));
        return (
          <div className="card assignment-group" key={`${first.scope_type}:${first.scope_id}:${first.scope_tag}`}>
            <div className="card-header">
              <strong>{scopes.label(first)}</strong>
              {first.scope_type !== "tenant" && <span className="badge">{SCOPE_LABEL[first.scope_type]}</span>}
              <span className="muted">
                {group.length} pack{group.length === 1 ? "" : "s"}
              </span>
              {canManage && showPack && (
                <Link
                  className="btn btn-sm assignment-group-add"
                  to={newAssignmentUrl({
                    scope_type: first.scope_type,
                    scope_id: first.scope_id,
                    scope_tag: first.scope_tag,
                  })}
                >
                  Add pack
                </Link>
              )}
            </div>
            <table className="data-table assignment-table">
              <colgroup>
                <col className="col-pack" />
                <col />
                <col className="col-notify" />
                <col className="col-status" />
                {canManage && <col className="col-actions" />}
              </colgroup>
              <thead>
                <tr>
                  <th>{showPack ? "Pack" : "Assignment"}</th>
                  <th>Rules</th>
                  <th>Notifies</th>
                  <th>Status</th>
                  {canManage && <th></th>}
                </tr>
              </thead>
              <tbody>
                {rows.map((a) => {
                  const pack = packById.get(a.pack_id);
                  const entries = Object.entries(a.overrides ?? {});
                  const label = a.name || a.pack_name;
                  return (
                    <tr key={a.id}>
                      <td>
                        {showPack ? (
                          <Link to={`${PACKS_BASE}/${a.pack_id}`}>{a.pack_name || a.pack_id}</Link>
                        ) : (
                          <span>{a.name || "Unnamed"}</span>
                        )}
                        {showPack && a.name && <div className="muted cell-sub">{a.name}</div>}
                        {!pack && packs.length > 0 && <div className="error cell-sub">Pack no longer exists</div>}
                        {pack?.approval === "pending" && (
                          <div className="warn-text cell-sub">Not running: the pack's scripts await approval</div>
                        )}
                        {pack?.approval === "rejected" && (
                          <div className="error cell-sub">Not running: the pack's scripts were rejected</div>
                        )}
                      </td>
                      <td>
                        {entries.length === 0 ? (
                          <span className="muted">Pack defaults</span>
                        ) : (
                          <ul className="rule-list">
                            {entries.map(([ruleId, ov]) => {
                              const rule = pack?.rules.find((r) => r.id === ruleId);
                              return (
                                <li key={ruleId} className={(ov.enabled ?? rule?.enabled) === false ? "rule-off" : ""}>
                                  <strong>{rule?.name ?? ruleId}</strong>
                                  {pack && rule ? overrideText(pack, rule, ov) : "rule not in the pack (ignored)"}
                                </li>
                              );
                            })}
                          </ul>
                        )}
                      </td>
                      <td className="muted">
                        {a.channel_ids?.length
                          ? a.channel_ids.map((id) => channelName.get(id) ?? "…").join(", ")
                          : "Console only"}
                      </td>
                      <td>
                        <span className={a.enabled ? "badge badge-ok" : "badge"}>{a.enabled ? "enabled" : "disabled"}</span>
                      </td>
                      {canManage && (
                        <td>
                          <IconActions>
                            <IconLink label="Edit" name={label} icon={<EditIcon />} to={`${PACKS_BASE}/assignments/${a.id}`} />
                            <IconButton
                              label="Delete"
                              name={label}
                              icon={<TrashIcon />}
                              tone="danger"
                              disabled={del.isPending}
                              onClick={() => {
                                if (confirm(`Remove ${a.pack_name || a.pack_id} from ${scopes.label(a)}?`)) del.mutate(a.id);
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
        );
      })}
    </>
  );
}

// ---- catalogue ----

const APPROVAL_LABEL: Record<api.PackApproval, string> = {
  not_required: "",
  pending: "approval pending",
  approved: "approved",
  rejected: "rejected",
};

export function SourceBadge({ pack }: { pack: api.Pack }) {
  if (pack.source === "builtin") return <span className="badge">built-in</span>;
  return (
    <>
      <span className="badge">imported</span>
      {pack.approval === "pending" && <span className="badge badge-warn">{APPROVAL_LABEL.pending}</span>}
      {pack.approval === "rejected" && <span className="badge badge-crit">{APPROVAL_LABEL.rejected}</span>}
      {pack.approval === "approved" && <span className="badge badge-ok">{APPROVAL_LABEL.approved}</span>}
    </>
  );
}

function CatalogueTab({ canManage }: { canManage: boolean }) {
  const navigate = useNavigate();
  const [importing, setImporting] = useState(false);
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks });
  const list = packs.data?.packs ?? [];
  const pending = list.filter((p) => p.approval === "pending").length;
  return (
    <section className="page-section">
      <SectionHeader
        title="Pack catalogue"
        description="Built-in packs ship with the server; imported packs are added by your organization. Export any pack as a manifest to share it or to start your own."
        actions={
          canManage && (
            <button type="button" className="primary" onClick={() => setImporting(true)}>
              Import pack
            </button>
          )
        }
      />
      {importing && (
        <ImportPackDialog
          onClose={() => setImporting(false)}
          onDone={(p) => {
            setImporting(false);
            navigate(`${PACKS_BASE}/${p.id}`);
          }}
        />
      )}
      {pending > 0 && (
        <p className="notice warn">
          {pending === 1
            ? "One imported pack is waiting for approval and does nothing until it is approved."
            : `${pending} imported packs are waiting for approval and do nothing until they are approved.`}{" "}
          Open the pack to review its scripts and the tags it grants.
        </p>
      )}
      <ErrorText error={packs.error} />
      {packs.isLoading && <p>Loading…</p>}
      {list.length > 0 && (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Pack</th>
                <th>Kind</th>
                <th>Detects</th>
                <th>Rules</th>
                <th>Source</th>
                <th>Version</th>
                <th>Assignments</th>
              </tr>
            </thead>
            <tbody>
              {list.map((p) => (
                <tr key={p.id}>
                  <td>
                    <span className={p.parent === "os" && p.kind !== "os" ? "pack-name under-os" : "pack-name"}>
                      <Link to={`${PACKS_BASE}/${p.id}`}>{p.name}</Link>
                      <span className="muted mono cell-sub">{p.id}</span>
                    </span>
                  </td>
                  <td>
                    {KIND_LABEL[p.kind] ?? p.kind}
                    <div className="muted cell-sub">{p.parent === "os" ? "under the OS" : "device level"}</div>
                  </td>
                  <td className="muted">
                    {detectionText(p.detection)}
                    {(p.tags ?? []).length > 0 && (
                      <div className="cell-sub">
                        adds <PackTagBadges pack={p} />
                      </div>
                    )}
                  </td>
                  <td>
                    {p.rules.map((r) => r.name).join(", ")}
                    <div className="muted cell-sub">
                      {p.monitors.length} monitor{p.monitors.length === 1 ? "" : "s"}
                    </div>
                  </td>
                  <td>
                    <span className="badge-stack">
                      <SourceBadge pack={p} />
                    </span>
                  </td>
                  <td className="mono">{p.version}</td>
                  <td>{p.assignment_count || <span className="muted">—</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

// ---- notification channels ----

function ChannelsTab({ canManage }: { canManage: boolean }) {
  const qc = useQueryClient();
  const [showNew, setShowNew] = useState(false);
  const [editing, setEditing] = useState<api.Channel | null>(null);
  const channels = useQuery({ queryKey: ["channels"], queryFn: api.listChannels });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteChannel(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["channels"] }),
  });
  const list = channels.data?.channels ?? [];

  return (
    <section className="page-section">
      <SectionHeader
        title="Notification channels"
        description="Email recipients and webhooks that pack assignments notify when an alert fires or resolves."
        actions={
          canManage && (
            <button type="button" onClick={() => setShowNew(true)}>
              New channel
            </button>
          )
        }
      />
      <ErrorText error={channels.error || deleteMut.error} />
      {channels.isLoading && <p>Loading…</p>}
      {(showNew || editing) && (
        <ChannelForm
          channel={editing ?? undefined}
          onClose={() => {
            setShowNew(false);
            setEditing(null);
          }}
        />
      )}
      {list.length === 0 && !channels.isLoading && <p className="muted">No notification channels yet.</p>}
      {list.length > 0 && (
        <table className="data-table">
          <thead>
            <tr>
              <th>Name</th>
              <th>Type</th>
              <th>Config</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {list.map((ch) => (
              <tr key={ch.id}>
                <td>{ch.name}</td>
                <td>{ch.type}</td>
                <td className="muted">
                  {ch.type === "email"
                    ? ((ch.config as { recipients?: string[] })?.recipients ?? []).join(", ")
                    : ((ch.config as { url?: string })?.url ?? "")}
                </td>
                <td>
                  {canManage && (
                    <IconActions>
                      <IconButton
                        label="Edit"
                        name={ch.name}
                        icon={<EditIcon />}
                        disabled={deleteMut.isPending}
                        onClick={() => setEditing(ch)}
                      />
                      <IconButton
                        label="Delete"
                        name={ch.name}
                        icon={<TrashIcon />}
                        tone="danger"
                        disabled={deleteMut.isPending}
                        onClick={() => {
                          if (confirm(`Delete channel "${ch.name}"?`)) deleteMut.mutate(ch.id);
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
    </section>
  );
}

function ChannelForm({ channel, onClose }: { channel?: api.Channel; onClose: () => void }) {
  const qc = useQueryClient();
  const isEditing = !!channel;
  const [name, setName] = useState(channel?.name ?? "");
  const [type, setType] = useState<api.ChannelType>(channel?.type ?? "email");
  const [recipients, setRecipients] = useState(
    channel?.type === "email" ? ((channel.config as { recipients?: string[] }).recipients ?? []).join("\n") : "",
  );
  const [webhookURL, setWebhookURL] = useState(
    channel?.type === "webhook" ? ((channel.config as { url?: string }).url ?? "") : "",
  );
  const [secret, setSecret] = useState("");
  const [err, setErr] = useState("");

  const mut = useMutation({
    mutationFn: async (body: api.ChannelBody) => {
      if (isEditing) await api.updateChannel(channel!.id, body);
      else await api.createChannel(body);
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["channels"] });
      onClose();
    },
    onError: (e) => setErr((e as Error).message),
  });

  function submit(ev: React.FormEvent) {
    ev.preventDefault();
    setErr("");
    let config: Record<string, unknown>;
    if (type === "email") {
      const r = recipients
        .split(/[,\n]/)
        .map((s) => s.trim())
        .filter(Boolean);
      if (r.length === 0) {
        setErr("At least one recipient required");
        return;
      }
      config = { recipients: r };
    } else {
      if (!webhookURL) {
        setErr("URL required");
        return;
      }
      if (secret && secret.length < 16) {
        setErr("Webhook signing secret must be at least 16 characters");
        return;
      }
      if (!isEditing && !secret) {
        setErr("Webhook deliveries are HMAC-signed; a secret is required");
        return;
      }
      config = { url: webhookURL };
    }
    mut.mutate({ name, type, config, secret: secret || undefined });
  }

  return (
    <form className="card form" onSubmit={submit}>
      <h3>{isEditing ? "Edit channel" : "New channel"}</h3>
      <label>
        Name
        <input value={name} onChange={(e) => setName(e.target.value)} required />
      </label>
      <label>
        Type
        <select value={type} onChange={(e) => setType(e.target.value as api.ChannelType)} disabled={isEditing}>
          <option value="email">Email</option>
          <option value="webhook">Webhook</option>
        </select>
      </label>
      {type === "email" ? (
        <label>
          Recipients (comma or newline separated)
          <textarea value={recipients} onChange={(e) => setRecipients(e.target.value)} rows={3} />
        </label>
      ) : (
        <>
          <label>
            Webhook URL
            <input type="url" value={webhookURL} onChange={(e) => setWebhookURL(e.target.value)} />
          </label>
          <label>
            Signing secret (min 16 chars; deliveries are HMAC-signed)
            <input
              type="password"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
              minLength={16}
              placeholder={isEditing ? "Leave blank to keep current secret" : ""}
              required={!isEditing}
            />
          </label>
        </>
      )}
      {err && <p className="error">{err}</p>}
      <div className="form-actions">
        <button type="submit" disabled={mut.isPending}>
          {isEditing ? "Save" : "Create"}
        </button>
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
    </form>
  );
}
