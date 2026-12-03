import { FormEvent, ReactNode, useMemo, useState } from "react";
import { useMutation, useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { ErrorText, fmtBytes, fmtRelative, fmtTime, Modal, IconActions, IconButton } from "../../components/ui";
import { ArrowRightCircleIcon, OctagonXIcon, SkipIcon, XCircleIcon } from "../../components/icons";

// Moving / copying tenants between cloud servers. A move keeps the tenant
// (record, credentials, backup policy) and only changes where it runs; a
// copy creates a new tenant from the source. Both copy live, freeze the
// source briefly for the final delta, then start on the target.

const STEPS: { stage: api.CloudMigrationStage; label: string }[] = [
  { stage: "prepare", label: "Prepare target" },
  { stage: "sync", label: "Live copy" },
  { stage: "final", label: "Freeze + delta" },
  { stage: "finalize", label: "Start on target" },
  { stage: "done", label: "Done" },
];

function stepIndex(m: api.CloudMigration): number {
  if (m.status === "succeeded") return STEPS.length;
  const s = m.failed_stage ?? m.stage;
  if (s === "queued") return -1;
  if (s === "ready") return 1;
  if (s === "remove_source") return 4;
  const i = STEPS.findIndex((x) => x.stage === s);
  return i < 0 ? 0 : i;
}

export const MIGRATION_ACTIVE = (m: api.CloudMigration) => m.status === "queued" || m.status === "running";

export function MigrationStatusBadge({ m }: { m: api.CloudMigration }) {
  const cls =
    m.status === "succeeded"
      ? "badge-ok"
      : m.status === "failed"
        ? "badge-crit"
        : m.status === "cancelled"
          ? ""
          : "badge-warn";
  let label: string = m.status;
  if (m.status === "running") {
    if (m.failed_stage) label = m.cancel_requested ? "cancelling" : "rolling back";
    else if (m.stage === "ready") label = "ready for cutover";
    else label = STEPS.find((s) => s.stage === m.stage)?.label.toLowerCase() ?? m.stage.replace("_", " ");
    if (m.stuck_reason) label += " · stuck";
    else if (m.active_task_status === "pending" || m.active_task_status === "sent") label += " · queued";
  }
  return (
    <span className={`badge ${m.stuck_reason ? "badge-crit" : cls}`} title={m.stuck_reason || undefined}>
      {label}
    </span>
  );
}

/** Five-step progress strip. */
export function MigrationSteps({ m }: { m: api.CloudMigration }) {
  const cur = stepIndex(m);
  const failed = m.status === "failed" || (m.status === "running" && !!m.failed_stage);
  return (
    <ol className="mig-steps" aria-label="Migration progress">
      {STEPS.map((s, i) => {
        const state =
          i < cur ? "done" : i === cur ? (failed ? "failed" : MIGRATION_ACTIVE(m) ? "active" : "done") : "todo";
        return (
          <li key={s.stage} className={`mig-step ${state}`}>
            <span className="mig-dot" aria-hidden="true" />
            <span>{s.label}</span>
          </li>
        );
      })}
    </ol>
  );
}

const CHECK_ICON: Record<api.MigrationCheck["status"], string> = { ok: "✓", warn: "!", fail: "✕" };

/** A migration's checks (pre-flight results, or what a real move saw). */
export function Checklist({ checks }: { checks: api.MigrationCheck[] }) {
  if (checks.length === 0) return null;
  return (
    <ul className="checklist">
      {checks.map((c) => (
        <li key={c.id} className={`check-${c.status}`}>
          <span className="check-icon" aria-label={c.status}>
            {CHECK_ICON[c.status]}
          </span>
          <span>
            <strong>{c.label}</strong> <span className="muted">{c.detail}</span>
          </span>
        </li>
      ))}
    </ul>
  );
}

const PREFLIGHT_STEPS: Partial<Record<api.CloudMigrationStage, string>> = {
  queued: "Waiting for the servers…",
  prepare: "Preparing the target (sshd, transfer key, folder, Docker)…",
  sync: "Logging in from the source and copying a test payload…",
  revoke: "Verifying the copy, checking disk space, cleaning up…",
};

/** Live results of the pre-flight tests started from the dialog. */
function PreflightResults({ ids, tenants }: { ids: string[]; tenants: api.CloudTenant[] }) {
  const results = useQueries({
    queries: ids.map((id) => ({
      queryKey: ["cloud-migrations", id],
      queryFn: () => api.getCloudMigration(id),
      refetchInterval: (q: { state: { data?: api.CloudMigration } }) =>
        q.state.data && !MIGRATION_ACTIVE(q.state.data) ? (false as const) : 1500,
    })),
  });
  const done = results.filter((r) => r.data && !MIGRATION_ACTIVE(r.data));
  const failed = done.filter((r) => r.data!.status !== "succeeded").length;
  const warns = done.filter((r) => r.data!.checks.some((c) => c.status === "warn")).length;
  return (
    <fieldset>
      <legend>
        Pre-flight test{" "}
        {done.length < ids.length ? (
          <span className="muted">
            ({done.length}/{ids.length} done)
          </span>
        ) : failed ? (
          <span className="badge badge-crit">{failed} failed</span>
        ) : warns ? (
          <span className="badge badge-warn">passed with warnings</span>
        ) : (
          <span className="badge badge-ok">all passed</span>
        )}
      </legend>
      <div style={{ display: "grid", gap: 10, maxHeight: 300, overflow: "auto" }}>
        {results.map((r, i) => {
          const m = r.data;
          const t = tenants.find((x) => x.id === m?.cloud_tenant_id);
          return (
            <div key={ids[i]}>
              <div style={{ fontSize: 13, marginBottom: 4 }}>
                <strong>{t?.display_name ?? m?.tenant_name ?? "…"}</strong>{" "}
                {m && MIGRATION_ACTIVE(m) && (
                  <span className="muted">
                    {m.stuck_reason ? `stuck: ${m.stuck_reason}` : PREFLIGHT_STEPS[m.stage] ?? m.stage}
                  </span>
                )}
                {m && !MIGRATION_ACTIVE(m) && (
                  <span className={`badge ${m.status === "succeeded" ? "badge-ok" : "badge-crit"}`}>
                    {m.status === "succeeded" ? "passed" : m.status}
                  </span>
                )}
              </div>
              {m && <Checklist checks={m.checks} />}
              {m?.status === "failed" && m.error && !m.checks.some((c) => c.status === "fail") && (
                <p className="error" style={{ margin: 0 }}>
                  {m.error}
                </p>
              )}
            </div>
          );
        })}
      </div>
    </fieldset>
  );
}

function fmtDuration(s: number | null | undefined): string {
  if (s == null) return "—";
  if (s < 60) return `${Math.round(s)}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${Math.round(s % 60)}s`;
  return `${Math.floor(s / 3600)}h ${Math.round((s % 3600) / 60)}m`;
}

function useMigrationControls() {
  const qc = useQueryClient();
  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: ["cloud-migrations"] });
    void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
  };
  const cancel = useMutation({ mutationFn: api.cancelCloudMigration, onSettled: invalidate });
  const cutover = useMutation({ mutationFn: api.cutoverCloudMigration, onSettled: invalidate });
  const abort = useMutation({ mutationFn: api.abortCloudMigration, onSettled: invalidate });
  return { cancel, cutover, abort };
}

/** Abort / cut over / cancel for an active migration: icons in the
 *  migrations table, text buttons in the detail dialog. */
function MigrationControls({ m, icons = false }: { m: api.CloudMigration; icons?: boolean }) {
  const { can } = useAuth();
  const { cancel, cutover, abort } = useMigrationControls();
  if (!can("cloud.manage") || !MIGRATION_ACTIVE(m)) return null;
  const stuck = !!m.stuck_reason;
  const cancellable =
    !m.failed_stage && !m.cancel_requested && !stuck && ["queued", "prepare", "sync", "ready"].includes(m.stage);
  const frozen = ["final", "finalize"].includes(m.stage) && !m.failed_stage;
  const name = `${m.kind} of ${m.tenant_name}`;
  const list: { key: string; label: string; icon: ReactNode; tone: "primary" | "danger"; title?: string; disabled: boolean; onClick: () => void }[] = [];
  if (stuck)
    list.push({
      key: "abort",
      label: m.failed_stage ? "Skip clean-up" : "Abort",
      icon: m.failed_stage ? <SkipIcon /> : <XCircleIcon />,
      tone: "danger",
      title: `${m.failed_stage ? "Skip clean-up" : "Abort"}: stuck, ${m.stuck_reason}`,
      disabled: abort.isPending,
      onClick: () => {
        const what = m.failed_stage
          ? `Skip this clean-up step? Leftovers on the server (transfer key, partial copy) can be removed later with that server's Clean up.`
          : frozen
            ? `Abort the stuck step? The source stack is started again on ${m.source_server_name} and the copy on ${m.target_server_name} is removed. If the step is in fact still running on an unreachable server, its result is ignored.`
            : `Abort the stuck step? The partial copy on ${m.target_server_name} is cleaned up; ${m.tenant_name} keeps running where it is.`;
        if (confirm(`${m.stuck_reason[0].toUpperCase()}${m.stuck_reason.slice(1)}.\n\n${what}`)) abort.mutate(m.id);
      },
    });
  if (m.stage === "ready")
    list.push({
      key: "cutover",
      label: "Cut over now",
      icon: <ArrowRightCircleIcon />,
      tone: "primary",
      disabled: cutover.isPending,
      onClick: () => {
        if (
          confirm(
            `Cut ${m.tenant_name} over to ${m.target_server_name} now? ${
              m.kind === "move"
                ? "The tenant is offline from the freeze until it runs on the target."
                : "The source is frozen briefly for the final copy."
            }`,
          )
        )
          cutover.mutate(m.id);
      },
    });
  if (cancellable)
    list.push({
      key: "cancel",
      label: "Cancel",
      icon: <OctagonXIcon />,
      tone: "danger",
      disabled: cancel.isPending,
      onClick: () => {
        if (confirm(`Cancel the ${m.kind} of ${m.tenant_name}? The partial copy on ${m.target_server_name} is removed.`))
          cancel.mutate(m.id);
      },
    });
  return (
    <>
      {icons ? (
        list.length > 0 && (
          <IconActions>
            {list.map((x) => (
              <IconButton key={x.key} label={x.label} name={name} icon={x.icon} tone={x.tone} title={x.title} disabled={x.disabled} onClick={x.onClick} />
            ))}
          </IconActions>
        )
      ) : (
        <div className="row-actions">
          {list.map((x) => (
            <button key={x.key} type="button" className={`btn-sm ${x.tone}`} title={x.title} disabled={x.disabled} onClick={x.onClick}>
              {x.label}
            </button>
          ))}
        </div>
      )}
      <ErrorText error={cancel.error || cutover.error || abort.error} />
    </>
  );
}

/** Active and recent migrations, shown above the tenant table. */
export function MigrationsTable({
  migrations,
  initialOpen = null,
  onOpenChange,
}: {
  migrations: api.CloudMigration[];
  initialOpen?: string | null;
  onOpenChange?: (id: string | null) => void;
}) {
  const [open, setOpenState] = useState<string | null>(initialOpen);
  const setOpen = (id: string | null) => {
    setOpenState(id);
    onOpenChange?.(id);
  };
  if (migrations.length === 0) return null;
  return (
    <>
      <div className="card table-card">
        <table className="data">
          <thead>
            <tr>
              <th>Move / copy</th>
              <th>Route</th>
              <th>Progress</th>
              <th>Status</th>
              <th>Downtime</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {migrations.map((m) => (
              <tr key={m.id}>
                <td>
                  <button type="button" className="link" onClick={() => setOpen(m.id)}>
                    {m.kind === "move" ? "Move" : "Copy"} {m.tenant_name}
                  </button>
                  {m.kind === "copy" && (
                    <div className="muted mono" style={{ fontSize: 12 }}>
                      as {m.target_name}
                    </div>
                  )}
                </td>
                <td className="muted" style={{ whiteSpace: "nowrap" }}>
                  {m.source_server_name} → {m.target_server_name}
                  <div style={{ fontSize: 12 }}>{fmtRelative(m.created_at)}</div>
                </td>
                <td style={{ minWidth: 300 }}>
                  <MigrationSteps m={m} />
                </td>
                <td style={{ whiteSpace: "nowrap" }}>
                  {/* Errors, warnings and checks are in the detail dialog. */}
                  <MigrationStatusBadge m={m} />
                </td>
                <td className="mono" style={{ fontSize: 12.5 }}>
                  {m.downtime_seconds != null ? (
                    fmtDuration(m.downtime_seconds)
                  ) : (
                    <span className="muted">{MIGRATION_ACTIVE(m) ? "none yet" : "—"}</span>
                  )}
                </td>
                <td>
                  <MigrationControls m={m} icons />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {open && <MigrationModal id={open} onClose={() => setOpen(null)} />}
    </>
  );
}

export function MigrationModal({ id, onClose }: { id: string; onClose: () => void }) {
  const q = useQuery({
    queryKey: ["cloud-migrations", id],
    queryFn: () => api.getCloudMigration(id),
    refetchInterval: (query) => (query.state.data && MIGRATION_ACTIVE(query.state.data) ? 2000 : false),
  });
  const m = q.data;
  return (
    <Modal title={m ? `${m.kind === "move" ? "Move" : "Copy"} ${m.tenant_name}` : "Migration"} onClose={onClose}>
      {q.isLoading && <p>Loading…</p>}
      <ErrorText error={q.error} />
      {m && (
        <div style={{ display: "grid", gap: 14 }}>
          <MigrationSteps m={m} />
          <table className="kv-table">
            <tbody>
              <tr>
                <th>Status</th>
                <td>
                  <MigrationStatusBadge m={m} />
                </td>
              </tr>
              <tr>
                <th>Route</th>
                <td>
                  {m.source_server_name} → {m.target_server_name}{" "}
                  <span className="muted mono">(via {m.transfer_host})</span>
                </td>
              </tr>
              <tr>
                <th>Target</th>
                <td className="mono">
                  {m.target_name} · {m.target_path} · ports {Object.values(m.target_ports ?? {}).join(" / ") || "—"}
                </td>
              </tr>
              <tr>
                <th>Copied</th>
                <td>
                  {fmtBytes(m.transferred_bytes)} in {m.live_passes} live pass{m.live_passes === 1 ? "" : "es"}
                  {m.last_pass_seconds != null && <span className="muted"> · last pass {fmtDuration(m.last_pass_seconds)}</span>}
                </td>
              </tr>
              <tr>
                <th>Downtime</th>
                <td>
                  {m.downtime_seconds != null ? fmtDuration(m.downtime_seconds) : "—"}
                  {m.frozen_at && <span className="muted"> · frozen {fmtTime(m.frozen_at)}</span>}
                </td>
              </tr>
              {m.kind === "move" && (
                <tr>
                  <th>Backups</th>
                  <td>
                    {!m.backup_policy_id
                      ? "No backup policy"
                      : m.backup_reachable == null
                        ? "Destination is checked from the target while preparing"
                        : m.backup_reachable
                          ? "Destination reachable from the target — the policy moves along"
                          : "Destination not reachable from the target — the policy is detached"}
                  </td>
                </tr>
              )}
              <tr>
                <th>Options</th>
                <td className="muted">
                  {[
                    m.auto_cutover ? "automatic cutover" : "manual cutover",
                    m.kind === "move" && m.remove_source ? "remove source after" : null,
                    m.kind === "copy" ? (m.start_target ? "copy starts" : "copy stays stopped") : null,
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </td>
              </tr>
              <tr>
                <th>Started</th>
                <td>
                  {fmtTime(m.started_at ?? m.created_at)}
                  {m.finished_at && <span className="muted"> · finished {fmtRelative(m.finished_at)}</span>}
                </td>
              </tr>
            </tbody>
          </table>
          <Checklist checks={m.checks} />
          {m.error && !m.checks.some((c) => c.status === "fail" && m.error!.includes(c.detail)) && (
            <p className="error">{m.error}</p>
          )}
          {m.warnings.map((w) => (
            <p key={w} className="muted" style={{ margin: 0 }}>
              ⚠ {w}
            </p>
          ))}
          <MigrationControls m={m} />
          <pre className="details" style={{ maxHeight: 260, overflow: "auto" }}>
            {m.log || "No steps yet."}
          </pre>
        </div>
      )}
    </Modal>
  );
}

/** Move or copy the selected tenants to another server. */
export function MoveTenantsModal({
  tenants,
  servers,
  onClose,
  onDone,
}: {
  tenants: api.CloudTenant[];
  servers: api.CloudServer[];
  onClose: () => void;
  onDone: () => void;
}) {
  const [mode, setMode] = useState<"move" | "copy">("move");
  const sources = new Set(tenants.map((t) => t.server_id));
  const targets = servers.filter(
    (s) => s.status !== "decommissioned" && !(sources.size === 1 && sources.has(s.id) && mode === "move"),
  );
  // Prefer an online server none of the selected tenants runs on.
  const [target, setTarget] = useState(
    () =>
      (
        targets.find((s) => s.status === "online" && !sources.has(s.id)) ??
        targets.find((s) => !sources.has(s.id)) ??
        targets[0]
      )?.id ?? "",
  );
  const [autoCutover, setAutoCutover] = useState(true);
  const [removeSource, setRemoveSource] = useState(false);
  const [startCopy, setStartCopy] = useState(false);
  const [copyName, setCopyName] = useState(tenants.length === 1 ? `${tenants[0].name}-copy` : "");
  const [suffix, setSuffix] = useState("-copy");
  const [transferHost, setTransferHost] = useState("");
  const [showAdvanced, setShowAdvanced] = useState(false);

  const policies = useQuery({ queryKey: ["cloud-backup-policies"], queryFn: api.listBackupPolicies });
  const destinations = useQuery({ queryKey: ["cloud-backup-destinations"], queryFn: api.listBackupDestinations });

  const tgt = servers.find((s) => s.id === target);
  const blocked = tenants.filter((t) => t.status !== "running" && t.status !== "stopped");
  const sameHost = mode === "move" ? tenants.filter((t) => t.server_id === target) : [];

  // What happens to each tenant's backup policy on the target, from the
  // last reachability check (the migration re-checks while preparing).
  const backupNotes = useMemo(() => {
    if (mode !== "move") return [];
    const pols = new Map((policies.data?.policies ?? []).map((p) => [p.id, p]));
    const dests = new Map((destinations.data?.destinations ?? []).map((d) => [d.id, d]));
    const out: { tenant: string; policy: string; state: "ok" | "bad" | "unknown"; detail: string }[] = [];
    for (const t of tenants) {
      if (!t.backup_policy_id) continue;
      const p = pols.get(t.backup_policy_id);
      const d = p && dests.get(p.destination_id);
      const r = d?.reachability.find((x) => x.server_id === target);
      out.push({
        tenant: t.display_name,
        policy: p?.name ?? "policy",
        state: !r ? "unknown" : r.ok ? "ok" : "bad",
        detail: !r
          ? `not checked from ${tgt?.name ?? "the target"} yet`
          : r.ok
            ? `reachable from ${tgt?.name} (checked ${fmtRelative(r.checked_at)})`
            : `unreachable from ${tgt?.name}: ${r.error ?? "error"}`,
      });
    }
    return out;
  }, [mode, tenants, policies.data, destinations.data, target, tgt?.name]);

  const qc = useQueryClient();
  const body = (): api.CreateMigrationBody => ({
    tenant_ids: tenants.map((t) => t.id),
    target_server_id: target,
    mode,
    auto_cutover: autoCutover,
    remove_source: mode === "move" ? removeSource : undefined,
    start_copy: mode === "copy" ? startCopy : undefined,
    target_names: mode === "copy" && tenants.length === 1 ? { [tenants[0].id]: copyName } : undefined,
    name_suffix: mode === "copy" ? suffix : undefined,
    transfer_host: transferHost.trim() || undefined,
  });
  // Pre-flight results belong to the settings they were run with.
  const [preflight, setPreflight] = useState<{ key: string; ids: string[] } | null>(null);
  const settingsKey = JSON.stringify([target, mode, copyName, suffix, transferHost.trim()]);
  const shownPreflight = preflight?.key === settingsKey ? preflight : null;
  const test = useMutation({
    mutationFn: () => api.preflightCloudMigrations(body()),
    onSuccess: (r) => setPreflight({ key: settingsKey, ids: r.migration_ids }),
  });
  const submit = useMutation({
    mutationFn: () =>
      api.createCloudMigrations({
        tenant_ids: tenants.map((t) => t.id),
        target_server_id: target,
        mode,
        auto_cutover: autoCutover,
        remove_source: mode === "move" ? removeSource : undefined,
        start_copy: mode === "copy" ? startCopy : undefined,
        target_names: mode === "copy" && tenants.length === 1 ? { [tenants[0].id]: copyName } : undefined,
        name_suffix: mode === "copy" ? suffix : undefined,
        transfer_host: transferHost.trim() || undefined,
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["cloud-migrations"] });
      void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
      onDone();
    },
  });
  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    const what =
      mode === "move"
        ? `Move ${tenants.length} tenant${tenants.length > 1 ? "s" : ""} to ${tgt?.name}? Each is copied while it runs, then stopped briefly for the final copy and started on ${tgt?.name}.`
        : `Copy ${tenants.length} tenant${tenants.length > 1 ? "s" : ""} to ${tgt?.name}? The sources keep running; each is paused briefly for a consistent final copy.`;
    if (confirm(what)) submit.mutate();
  };

  return (
    <Modal title={`Move or copy ${tenants.length} tenant${tenants.length > 1 ? "s" : ""}`} onClose={onClose}>
      <form className="form" onSubmit={onSubmit}>
        <div className="seg" role="radiogroup" aria-label="Mode">
          {(["move", "copy"] as const).map((x) => (
            <label key={x} className={mode === x ? "seg-item active" : "seg-item"}>
              <input type="radio" name="mode" checked={mode === x} onChange={() => setMode(x)} />
              <span>
                <strong>{x === "move" ? "Move" : "Copy"}</strong>
                <span className="hint">
                  {x === "move"
                    ? "Same tenant, new server. Credentials and backups move along."
                    : "New tenant on the target, cloned from the source (standby / test)."}
                </span>
              </span>
            </label>
          ))}
        </div>

        <div className="card" style={{ padding: "8px 12px", maxHeight: 140, overflow: "auto" }}>
          {tenants.map((t) => (
            <div key={t.id} style={{ display: "flex", justifyContent: "space-between", gap: 8, fontSize: 13, padding: "3px 0" }}>
              <span>
                {t.display_name} <span className="muted mono">{t.name}</span>
              </span>
              <span className="muted">
                {t.server_name} · {t.status}
              </span>
            </div>
          ))}
        </div>

        <label>
          Target server
          <select value={target} required onChange={(e) => setTarget(e.target.value)}>
            {targets.length === 0 && <option value="">No other cloud servers</option>}
            {targets.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} ({s.public_host}) · {s.tenant_count} tenant{s.tenant_count === 1 ? "" : "s"}
                {s.status === "offline" ? " — offline" : ""}
              </option>
            ))}
          </select>
          {tgt?.status === "offline" && (
            <span className="hint">This server is offline — the migration waits until its agent reconnects.</span>
          )}
          {tgt && tgt.disk_gb != null && tgt.disk_used_gb != null && (
            <span className="hint">
              {(tgt.disk_gb - tgt.disk_used_gb).toFixed(0)} GB free under {tgt.effective_data_root}
            </span>
          )}
        </label>

        {mode === "copy" &&
          (tenants.length === 1 ? (
            <label>
              Copy's tenant ID
              <input
                className="mono"
                required
                pattern="[a-z0-9][a-z0-9\-]{1,40}"
                value={copyName}
                onChange={(e) => setCopyName(e.target.value)}
              />
            </label>
          ) : (
            <label>
              Suffix for the copies' tenant IDs
              <input className="mono" value={suffix} onChange={(e) => setSuffix(e.target.value)} />
              <span className="hint">e.g. {tenants[0]?.name}{suffix}</span>
            </label>
          ))}

        <fieldset>
          <legend>Cutover</legend>
          <label>
            <input type="checkbox" checked={autoCutover} onChange={(e) => setAutoCutover(e.target.checked)} />
            Cut over automatically once the live copy has caught up
          </label>
          {!autoCutover && (
            <span className="hint">
              The migration keeps the copy warm and waits at “ready for cutover” until you start the cutover, so you
              can pick the moment of the short downtime.
            </span>
          )}
          {mode === "move" ? (
            <label>
              <input type="checkbox" checked={removeSource} onChange={(e) => setRemoveSource(e.target.checked)} />
              Delete the old stack from the source server afterwards
            </label>
          ) : (
            <label>
              <input type="checkbox" checked={startCopy} onChange={(e) => setStartCopy(e.target.checked)} />
              Start the copy when it is done (otherwise it is left stopped)
            </label>
          )}
          {mode === "move" && !removeSource && (
            <span className="hint">The stopped old stack stays on the source until you run its server's Clean up.</span>
          )}
        </fieldset>

        {backupNotes.length > 0 && (
          <fieldset>
            <legend>Backups</legend>
            <span className="hint">
              A tenant's backup policy moves with it when the destination is reachable from the target; this is
              checked while preparing, otherwise the policy is detached.
            </span>
            {backupNotes.map((n) => (
              <div key={n.tenant} style={{ fontSize: 13 }}>
                <span className={`badge ${n.state === "ok" ? "badge-ok" : n.state === "bad" ? "badge-crit" : ""}`}>
                  {n.policy}
                </span>{" "}
                {n.tenant}: <span className="muted">{n.detail}</span>
              </div>
            ))}
          </fieldset>
        )}

        <button type="button" className="link" style={{ justifySelf: "start" }} onClick={() => setShowAdvanced((v) => !v)}>
          {showAdvanced ? "Hide" : "Show"} transfer settings
        </button>
        {showAdvanced && (
          <label>
            Transfer address of the target
            <input
              className="mono"
              placeholder={tgt?.public_host ?? ""}
              value={transferHost}
              onChange={(e) => setTransferHost(e.target.value)}
            />
            <span className="hint">
              Where the source server reaches the target over SSH (rsync). Defaults to its public host; use a
              private/LAN address when the servers share a network.
            </span>
          </label>
        )}

        {blocked.length > 0 && (
          <p className="error">
            {blocked.map((t) => t.display_name).join(", ")} {blocked.length > 1 ? "are" : "is"} busy or failed — only
            running or stopped tenants can be moved or copied.
          </p>
        )}
        {sameHost.length > 0 && (
          <p className="error">
            {sameHost.map((t) => t.display_name).join(", ")} already run{sameHost.length > 1 ? "" : "s"} on {tgt?.name}.
          </p>
        )}
        {shownPreflight && <PreflightResults ids={shownPreflight.ids} tenants={tenants} />}
        {preflight && !shownPreflight && (
          <p className="muted" style={{ margin: 0 }}>
            Settings changed since the last pre-flight test — run it again.
          </p>
        )}
        <ErrorText error={submit.error || test.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button
            type="button"
            disabled={test.isPending || !target || sameHost.length > 0}
            title="Checks network, SSH access, a test copy, integrity and disk space without touching the tenants"
            onClick={() => test.mutate()}
          >
            {shownPreflight ? "Test again" : "Run pre-flight test"}
          </button>
          <button
            type="submit"
            className="primary"
            disabled={submit.isPending || !target || blocked.length > 0 || sameHost.length > 0}
          >
            {mode === "move" ? "Start move" : "Start copy"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
