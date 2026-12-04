import { FormEvent, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { CopyButton, ErrorText, fmtRelative, Modal, IconActions, IconButton } from "../../components/ui";
import { policyRetention, policySchedule } from "./CloudBackups";
import { useCloudTask } from "./common";
import { EditIcon, PulseIcon, TrashIcon } from "../../components/icons";

// Backup destinations and policies: tenant-wide CloudManager configuration
// (Cloud Settings). Backups themselves run with restic on each tenant's
// server; a policy picks the destination, schedule and retention.

const KIND_LABEL: Record<api.BackupDestinationKind, string> = {
  local: "Folder on the server",
  sftp: "SFTP server",
  s3: "S3-compatible storage",
};

function useBackupConfig() {
  const destinations = useQuery({ queryKey: ["cloud-backup-destinations"], queryFn: api.listBackupDestinations });
  const policies = useQuery({ queryKey: ["cloud-backup-policies"], queryFn: api.listBackupPolicies });
  return { destinations, policies };
}

function useInvalidateBackups() {
  const qc = useQueryClient();
  return () => {
    void qc.invalidateQueries({ queryKey: ["cloud-backup-destinations"] });
    void qc.invalidateQueries({ queryKey: ["cloud-backup-policies"] });
  };
}

/** Where temporary keys are requested when no STS endpoint is set (as the server derives it). */
function stsDefault(c: api.BackupDestinationConfig): string {
  const ep = (c.endpoint || "https://s3.amazonaws.com").replace(/\/+$/, "");
  let host = "";
  try {
    host = new URL(ep).hostname;
  } catch {
    return ep;
  }
  if (host === "amazonaws.com" || host.endsWith(".amazonaws.com")) {
    const r = c.region || "us-east-1";
    return r === "us-east-1" ? "https://sts.amazonaws.com" : `https://sts.${r}.amazonaws.com`;
  }
  return ep;
}

export function BackupDestinationsSection() {
  const canManage = useCanManageBackups();
  const { destinations } = useBackupConfig();
  const [editing, setEditing] = useState<api.BackupDestination | "new" | null>(null);
  const [testing, setTesting] = useState<api.BackupDestination | null>(null);
  const invalidate = useInvalidateBackups();
  const remove = useMutation({ mutationFn: api.deleteBackupDestination, onSettled: invalidate });
  const list = destinations.data?.destinations ?? [];

  return (
    <section className="settings-section">
      <div className="settings-section-text">
        <h2>Backup destinations</h2>
        <p>
          Where tenant backups are stored, encrypted with restic: a folder on each server (local disk or an NFS/SMB
          mount), an SFTP server, or S3-compatible object storage. Each tenant gets its own repository.
        </p>
      </div>
      <div className="card settings-section-body">
        {destinations.isLoading && <p>Loading…</p>}
        <ErrorText error={destinations.error || remove.error} />
        {list.length === 0 && !destinations.isLoading && <p className="muted">No destinations yet.</p>}
        {list.map((d) => (
          <div key={d.id} className="settings-row">
            <div style={{ minWidth: 0 }}>
              <div>
                <strong>{d.name}</strong> <span className="badge">{d.kind}</span>{" "}
                {d.kind === "s3" && d.config.credentials === "sts" && (
                  <span
                    className="badge badge-ok"
                    title={`Servers get keys valid for ${d.config.session_hours ?? 1} h from ${d.sts_url}, only for the repository a task uses`}
                  >
                    temporary keys
                  </span>
                )}{" "}
                <span className="muted">
                  {d.policy_count} polic{d.policy_count === 1 ? "y" : "ies"}
                </span>
              </div>
              <div className="mono muted" style={{ fontSize: 12.5, overflowWrap: "anywhere" }}>
                {d.location}
              </div>
              {d.reachability.length > 0 && (
                <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 4 }}>
                  {d.reachability.map((r) => (
                    <span
                      key={r.server_id}
                      className={`badge ${r.ok ? "badge-ok" : "badge-crit"}`}
                      title={`${r.ok ? "Reachable" : r.error ?? "Unreachable"} · checked ${fmtRelative(r.checked_at)}`}
                    >
                      {r.server_name}
                    </span>
                  ))}
                </div>
              )}
            </div>
            {canManage && (
              <IconActions>
                <IconButton label="Test connection" name={d.name} icon={<PulseIcon />} onClick={() => setTesting(d)} />
                <IconButton label="Edit" name={d.name} icon={<EditIcon />} onClick={() => setEditing(d)} />
                <IconButton
                  label="Delete"
                  name={d.name}
                  icon={<TrashIcon />}
                  tone="danger"
                  title={d.policy_count > 0 ? "Used by policies, can't be deleted" : "Delete"}
                  disabled={d.policy_count > 0}
                  onClick={() => confirm(`Delete destination ${d.name}? Stored backups are not touched.`) && remove.mutate(d.id)}
                />
              </IconActions>
            )}
          </div>
        ))}
        {canManage && (
          <div className="form-actions" style={{ justifyContent: "flex-start" }}>
            <button type="button" onClick={() => setEditing("new")}>
              Add destination
            </button>
          </div>
        )}
      </div>
      {editing && (
        <DestinationModal dest={editing === "new" ? null : editing} onClose={() => setEditing(null)} />
      )}
      {testing && <TestDestinationModal dest={testing} onClose={() => setTesting(null)} />}
    </section>
  );
}

/** Backup configuration is tenant-wide: changing it needs cloud.manage
 * granted at tenant scope (what the API checks). */
function useCanManageBackups(): boolean {
  const { me } = useAuth();
  return me.grants.some((g) => g.scope_type === "tenant" && g.permissions.includes("cloud.manage"));
}

function DestinationModal({ dest, onClose }: { dest: api.BackupDestination | null; onClose: () => void }) {
  const invalidate = useInvalidateBackups();
  const [form, setForm] = useState<api.BackupDestinationBody>({
    name: dest?.name ?? "",
    kind: dest?.kind ?? "local",
    config: { ...(dest?.config ?? { path: "/var/backups/cloudmanager" }) },
  });
  const [created, setCreated] = useState<{ public_key: string } | null>(null);
  const [revealed, setRevealed] = useState<string | null>(null);
  const cfg = form.config;
  const setCfg = (k: keyof api.BackupDestinationConfig, v: string | number) =>
    setForm((f) => ({ ...f, config: { ...f.config, [k]: v } }));
  const save = useMutation({
    mutationFn: async (): Promise<{ public_key?: string }> => {
      if (dest) {
        await api.updateBackupDestination(dest.id, form);
        return {};
      }
      return api.createBackupDestination(form);
    },
    onSuccess: (r) => {
      invalidate();
      if (!dest && form.kind === "sftp" && r.public_key) setCreated({ public_key: r.public_key });
      else onClose();
    },
  });
  const reveal = useMutation({
    mutationFn: () => api.revealBackupPassword(dest!.id),
    onSuccess: (r) => setRevealed(r.repo_password),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate();
  };

  if (created)
    return (
      <Modal title="Authorize the backup key" onClose={onClose}>
        <div className="form">
          <p>
            Add this public key to <span className="mono">~{cfg.user}/.ssh/authorized_keys</span> on{" "}
            <span className="mono">{cfg.host}</span>, then use <strong>Test</strong> to check it from a server.
          </p>
          <pre className="details" style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
            {created.public_key} rmmagic-backup
          </pre>
          <div className="form-actions">
            <CopyButton text={`${created.public_key} rmmagic-backup`} label="Copy key" />
            <button type="button" className="primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      </Modal>
    );

  return (
    <Modal title={dest ? `Edit ${dest.name}` : "Add backup destination"} onClose={onClose}>
      <form className="form dest-form" onSubmit={submit}>
        <label>
          Name
          <input required autoFocus value={form.name} onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))} />
        </label>
        <label>
          Type
          <select
            value={form.kind}
            onChange={(e) => setForm((f) => ({ ...f, kind: e.target.value as api.BackupDestinationKind }))}
          >
            {(Object.keys(KIND_LABEL) as api.BackupDestinationKind[]).map((k) => (
              <option key={k} value={k}>
                {KIND_LABEL[k]}
              </option>
            ))}
          </select>
        </label>
        {form.kind === "local" && (
          <label>
            Folder
            <input className="mono" required value={cfg.path ?? ""} onChange={(e) => setCfg("path", e.target.value)} />
            <span className="hint">
              Must exist on every server that backs up here — use a shared mount (NFS/SMB) so a tenant's backups
              stay reachable after it moves to another server.
            </span>
          </label>
        )}
        {form.kind === "sftp" && (
          <>
            <div style={{ display: "grid", gridTemplateColumns: "minmax(0, 2fr) minmax(0, 1fr)", gap: 12 }}>
              <label>
                Host
                <input className="mono" required value={cfg.host ?? ""} onChange={(e) => setCfg("host", e.target.value)} />
              </label>
              <label>
                Port
                <input type="number" min={1} max={65535} value={cfg.port ?? 22} onChange={(e) => setCfg("port", Number(e.target.value))} />
              </label>
            </div>
            <div style={{ display: "grid", gridTemplateColumns: "1fr 2fr", gap: 12 }}>
              <label>
                User
                <input className="mono" required value={cfg.user ?? ""} onChange={(e) => setCfg("user", e.target.value)} />
              </label>
              <label>
                Folder
                <input className="mono" required value={cfg.path ?? ""} onChange={(e) => setCfg("path", e.target.value)} />
              </label>
            </div>
            <label>
              SSH private key <span className="muted">(optional)</span>
              <textarea
                className="mono"
                rows={3}
                placeholder={dest?.has_ssh_key ? "Leave empty to keep the current key" : "Leave empty to generate a key pair"}
                value={form.ssh_private_key ?? ""}
                onChange={(e) => setForm((f) => ({ ...f, ssh_private_key: e.target.value }))}
              />
              {dest?.config.public_key && (
                <span className="hint mono" style={{ overflowWrap: "anywhere" }}>
                  Public key: {dest.config.public_key}
                </span>
              )}
            </label>
          </>
        )}
        {form.kind === "s3" && (
          <>
            <label>
              Endpoint
              <input
                className="mono"
                placeholder="https://s3.amazonaws.com"
                value={cfg.endpoint ?? ""}
                onChange={(e) => setCfg("endpoint", e.target.value)}
              />
            </label>
            <div style={{ display: "grid", gridTemplateColumns: "repeat(3, minmax(0, 1fr))", gap: 12 }}>
              <label>
                Bucket
                <input className="mono" required value={cfg.bucket ?? ""} onChange={(e) => setCfg("bucket", e.target.value)} />
              </label>
              <label>
                Prefix
                <input className="mono" value={cfg.prefix ?? ""} onChange={(e) => setCfg("prefix", e.target.value)} />
              </label>
              <label>
                Region
                <input className="mono" value={cfg.region ?? ""} onChange={(e) => setCfg("region", e.target.value)} />
              </label>
            </div>
            <fieldset className="snapshot-mode" style={{ display: "grid", gap: 6 }}>
              <legend style={{ fontSize: 13, fontWeight: 600, marginBottom: 6 }}>Keys sent to the servers</legend>
              <label>
                <input
                  type="radio"
                  name="s3-credentials"
                  checked={cfg.credentials !== "sts"}
                  onChange={() => setCfg("credentials", "static")}
                />
                <span>
                  The access key itself <span className="muted">(works with every S3 service)</span>
                </span>
              </label>
              <label>
                <input
                  type="radio"
                  name="s3-credentials"
                  checked={cfg.credentials === "sts"}
                  onChange={() => setForm((f) => ({ ...f, config: { session_hours: 1, ...f.config, credentials: "sts" } }))}
                />
                <span>
                  Temporary keys <span className="muted">(STS AssumeRole: AWS, MinIO and compatible services)</span>
                </span>
              </label>
            </fieldset>
            {cfg.credentials === "sts" && (
              <>
                <div style={{ display: "grid", gridTemplateColumns: "minmax(0, 2fr) minmax(0, 2fr) minmax(0, 1fr)", gap: 12 }}>
                  <label>
                    <span>
                      Role ARN <span className="muted">(AWS: required)</span>
                    </span>
                    <input
                      className="mono"
                      placeholder="arn:aws:iam::123456789012:role/rmmagic-backup"
                      value={cfg.role_arn ?? ""}
                      onChange={(e) => setCfg("role_arn", e.target.value)}
                    />
                  </label>
                  <label>
                    <span>
                      STS endpoint <span className="muted">(optional)</span>
                    </span>
                    <input
                      className="mono"
                      placeholder={stsDefault(cfg)}
                      value={cfg.sts_endpoint ?? ""}
                      onChange={(e) => setCfg("sts_endpoint", e.target.value)}
                    />
                  </label>
                  <label>
                    Valid for
                    <select
                      value={cfg.session_hours ?? 1}
                      onChange={(e) => setCfg("session_hours", Number(e.target.value))}
                    >
                      {Array.from({ length: 12 }, (_, i) => i + 1).map((h) => (
                        <option key={h} value={h}>
                          {h} hour{h === 1 ? "" : "s"}
                        </option>
                      ))}
                    </select>
                  </label>
                </div>
                <p className="hint" style={{ margin: 0 }}>
                  The access key below stays on the RMM server. Each time a task is sent, the RMM server requests a
                  temporary key from the STS endpoint (so it must be able to reach it) that only works on the
                  repository of that tenant, and expires after this time or the task's time limit, whichever is
                  shorter. A backup still running when its key expires fails; the next one continues where it left
                  off. On AWS the role's maximum session duration must be at least this long. Saving checks that a
                  temporary key can be had.
                </p>
              </>
            )}
            <div style={{ display: "grid", gridTemplateColumns: "repeat(2, minmax(0, 1fr))", gap: 12 }}>
              <label>
                <span>
                  Access key{cfg.credentials === "sts" && <span className="muted"> (stays on the RMM server)</span>}
                </span>
                <input
                  className="mono"
                  required={!dest?.has_s3_keys}
                  placeholder={dest?.has_s3_keys ? "unchanged" : ""}
                  value={form.s3_access_key ?? ""}
                  onChange={(e) => setForm((f) => ({ ...f, s3_access_key: e.target.value }))}
                />
              </label>
              <label>
                Secret key
                <input
                  type="password"
                  required={!dest?.has_s3_keys}
                  placeholder={dest?.has_s3_keys ? "unchanged" : ""}
                  autoComplete="new-password"
                  value={form.s3_secret_key ?? ""}
                  onChange={(e) => setForm((f) => ({ ...f, s3_secret_key: e.target.value }))}
                />
              </label>
            </div>
          </>
        )}
        {!dest ? (
          <label>
            Repository password <span className="muted">(optional)</span>
            <input
              type="password"
              autoComplete="new-password"
              minLength={12}
              placeholder="Leave empty to generate one"
              value={form.repo_password ?? ""}
              onChange={(e) => setForm((f) => ({ ...f, repo_password: e.target.value }))}
            />
            <span className="hint">
              Encrypts every repository on this destination. It can't be changed later; you can reveal it here for
              restoring outside the RMM.
            </span>
          </label>
        ) : (
          <div>
            {revealed ? (
              <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
                <code className="mono" style={{ overflowWrap: "anywhere" }}>
                  {revealed}
                </code>
                <CopyButton text={revealed} />
              </div>
            ) : (
              <button type="button" className="btn-sm" onClick={() => reveal.mutate()} disabled={reveal.isPending}>
                Reveal repository password
              </button>
            )}
            <ErrorText error={reveal.error} />
          </div>
        )}
        <ErrorText error={save.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            {dest ? "Save" : "Add destination"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

function TestDestinationModal({ dest, onClose }: { dest: api.BackupDestination; onClose: () => void }) {
  const servers = useQuery({ queryKey: ["cloud-servers"], queryFn: api.listCloudServers });
  const invalidate = useInvalidateBackups();
  const usable = (servers.data?.servers ?? []).filter((s) => s.status !== "decommissioned");
  const [server, setServer] = useState("");
  const [taskId, setTaskId] = useState<string | null>(null);
  const task = useCloudTask(taskId);
  const start = useMutation({
    mutationFn: () => api.testBackupDestination(dest.id, server || usable[0]?.id),
    onSuccess: (r) => setTaskId(r.task_id),
  });
  const done = task.done;
  useEffect(() => {
    if (done) invalidate();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [done]);
  const res = task.data?.result as { ok?: boolean; error?: string | null } | null | undefined;
  return (
    <Modal title={`Test ${dest.name}`} onClose={onClose}>
      <div className="form">
        <p className="muted" style={{ margin: 0 }}>
          The server's agent opens (or creates) a small check repository on the destination. Run it from every server
          whose tenants should back up here.
        </p>
        <label>
          From server
          <select value={server || usable[0]?.id || ""} onChange={(e) => setServer(e.target.value)}>
            {usable.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
                {s.status === "offline" ? " — offline" : ""}
              </option>
            ))}
          </select>
        </label>
        {taskId && !task.done && <p className="muted">Checking from the server… (installs restic on first use)</p>}
        {task.done &&
          (res?.ok ? (
            <p>
              <span className="badge badge-ok">reachable</span>
            </p>
          ) : (
            <p className="error">Unreachable: {res?.error ?? "the check failed"}</p>
          ))}
        <ErrorText error={start.error || task.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Close
          </button>
          <button
            type="button"
            className="primary"
            disabled={start.isPending || (!!taskId && !task.done) || usable.length === 0}
            onClick={() => {
              setTaskId(null);
              start.mutate();
            }}
          >
            Run check
          </button>
        </div>
      </div>
    </Modal>
  );
}

const INTERVALS = [
  { h: 1, label: "Every hour" },
  { h: 4, label: "Every 4 hours" },
  { h: 6, label: "Every 6 hours" },
  { h: 12, label: "Every 12 hours" },
  { h: 24, label: "Daily" },
  { h: 168, label: "Weekly" },
];

export function BackupPoliciesSection() {
  const canManage = useCanManageBackups();
  const { destinations, policies } = useBackupConfig();
  const [editing, setEditing] = useState<api.BackupPolicy | "new" | null>(null);
  const invalidate = useInvalidateBackups();
  const remove = useMutation({ mutationFn: api.deleteBackupPolicy, onSettled: invalidate });
  const list = policies.data?.policies ?? [];
  const hasDest = (destinations.data?.destinations ?? []).length > 0;
  return (
    <section className="settings-section">
      <div className="settings-section-text">
        <h2>Backup policies</h2>
        <p>
          Schedule and retention for tenant backups. Assign a policy per tenant (tenant dialog → Backups) or as the
          default for new tenants below. A policy moves with its tenant when the destination is reachable from the
          new server.
        </p>
      </div>
      <div className="card settings-section-body">
        <ErrorText error={policies.error || remove.error} />
        {list.length === 0 && !policies.isLoading && (
          <p className="muted">{hasDest ? "No policies yet." : "Add a backup destination first."}</p>
        )}
        {list.map((p) => (
          <div key={p.id} className="settings-row">
            <div>
              <div>
                <strong>{p.name}</strong> {!p.enabled && <span className="badge">paused</span>}{" "}
                <span className="muted">
                  {p.tenant_count} tenant{p.tenant_count === 1 ? "" : "s"}
                </span>
              </div>
              <div className="muted" style={{ fontSize: 12.5 }}>
                {policySchedule(p)} → {p.destination_name} · keeps {policyRetention(p)}
              </div>
            </div>
            {canManage && (
              <IconActions>
                <IconButton label="Edit" name={p.name} icon={<EditIcon />} onClick={() => setEditing(p)} />
                <IconButton
                  label="Delete"
                  name={p.name}
                  icon={<TrashIcon />}
                  tone="danger"
                  title={p.tenant_count > 0 ? "Assigned to tenants, can't be deleted" : "Delete"}
                  disabled={p.tenant_count > 0}
                  onClick={() => confirm(`Delete policy ${p.name}?`) && remove.mutate(p.id)}
                />
              </IconActions>
            )}
          </div>
        ))}
        {canManage && hasDest && (
          <div className="form-actions" style={{ justifyContent: "flex-start" }}>
            <button type="button" onClick={() => setEditing("new")}>
              Add policy
            </button>
          </div>
        )}
      </div>
      {editing && (
        <PolicyModal
          policy={editing === "new" ? null : editing}
          destinations={destinations.data?.destinations ?? []}
          onClose={() => setEditing(null)}
        />
      )}
    </section>
  );
}

function PolicyModal({
  policy,
  destinations,
  onClose,
}: {
  policy: api.BackupPolicy | null;
  destinations: api.BackupDestination[];
  onClose: () => void;
}) {
  const invalidate = useInvalidateBackups();
  const [form, setForm] = useState<api.BackupPolicyBody>({
    name: policy?.name ?? "Nightly",
    destination_id: policy?.destination_id ?? destinations[0]?.id ?? "",
    interval_hours: policy?.interval_hours ?? 24,
    run_at_hour: policy ? policy.run_at_hour : 2,
    keep_last: policy?.keep_last ?? 7,
    keep_daily: policy?.keep_daily ?? 7,
    keep_weekly: policy?.keep_weekly ?? 4,
    keep_monthly: policy?.keep_monthly ?? 6,
    enabled: policy?.enabled ?? true,
  });
  const set = <K extends keyof api.BackupPolicyBody>(k: K, v: api.BackupPolicyBody[K]) =>
    setForm((f) => ({ ...f, [k]: v }));
  const save = useMutation({
    mutationFn: () => (policy ? api.updateBackupPolicy(policy.id, form) : api.createBackupPolicy(form)),
    onSuccess: () => {
      invalidate();
      onClose();
    },
  });
  const daily = form.interval_hours >= 24;
  return (
    <Modal title={policy ? `Edit ${policy.name}` : "Add backup policy"} onClose={onClose}>
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          save.mutate();
        }}
      >
        <label>
          Name
          <input required autoFocus value={form.name} onChange={(e) => set("name", e.target.value)} />
        </label>
        <label>
          Destination
          <select required value={form.destination_id} onChange={(e) => set("destination_id", e.target.value)}>
            {destinations.map((d) => (
              <option key={d.id} value={d.id}>
                {d.name} ({d.location})
              </option>
            ))}
          </select>
        </label>
        <div style={{ display: "grid", gridTemplateColumns: "repeat(2, minmax(0, 1fr))", gap: 12 }}>
          <label>
            Schedule
            <select value={form.interval_hours} onChange={(e) => set("interval_hours", Number(e.target.value))}>
              {INTERVALS.map((i) => (
                <option key={i.h} value={i.h}>
                  {i.label}
                </option>
              ))}
              {!INTERVALS.some((i) => i.h === form.interval_hours) && (
                <option value={form.interval_hours}>Every {form.interval_hours} h</option>
              )}
            </select>
          </label>
          <label>
            At (UTC)
            <select
              disabled={!daily}
              value={daily && form.run_at_hour != null ? form.run_at_hour : ""}
              onChange={(e) => set("run_at_hour", e.target.value === "" ? null : Number(e.target.value))}
            >
              <option value="">any time</option>
              {Array.from({ length: 24 }, (_, h) => (
                <option key={h} value={h}>
                  {String(h).padStart(2, "0")}:00
                </option>
              ))}
            </select>
          </label>
        </div>
        <fieldset>
          <legend>Keep</legend>
          <div style={{ display: "grid", gridTemplateColumns: "repeat(4, minmax(0, 1fr))", gap: 12 }}>
            {(
              [
                ["keep_last", "Latest"],
                ["keep_daily", "Daily"],
                ["keep_weekly", "Weekly"],
                ["keep_monthly", "Monthly"],
              ] as const
            ).map(([k, label]) => (
              <label key={k}>
                {label}
                <input type="number" min={0} max={1000} value={form[k]} onChange={(e) => set(k, Number(e.target.value))} />
              </label>
            ))}
          </div>
          <span className="hint">Older snapshots are pruned after each backup (restic forget --prune).</span>
        </fieldset>
        <label>
          <input type="checkbox" checked={form.enabled} onChange={(e) => set("enabled", e.target.checked)} />
          Enabled (paused policies keep their tenants but run no scheduled backups)
        </label>
        <ErrorText error={save.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending || !form.destination_id}>
            {policy ? "Save" : "Add policy"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
