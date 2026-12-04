import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { ErrorText, fmtBytes, fmtRelative, fmtTime, IconActions, IconButton } from "../../components/ui";
import { MIGRATION_ACTIVE, MigrationModal, MigrationStatusBadge } from "./CloudMigrations";
import { FolderSearchIcon, HistoryIcon } from "../../components/icons";
import { SnapshotBrowser } from "./SnapshotBrowser";

/** Human schedule of a policy: "daily at 02:00 UTC", "every 6 h". */
export function policySchedule(p: Pick<api.BackupPolicy, "interval_hours" | "run_at_hour">): string {
  const at = p.run_at_hour != null ? ` at ${String(p.run_at_hour).padStart(2, "0")}:00 UTC` : "";
  if (p.interval_hours === 24) return `daily${at}`;
  if (p.interval_hours === 168) return `weekly${at}`;
  if (p.interval_hours % 24 === 0) return `every ${p.interval_hours / 24} days${at}`;
  return `every ${p.interval_hours} h`;
}

export function policyRetention(p: Pick<api.BackupPolicy, "keep_last" | "keep_daily" | "keep_weekly" | "keep_monthly">): string {
  return (
    [
      p.keep_last && `${p.keep_last} latest`,
      p.keep_daily && `${p.keep_daily} daily`,
      p.keep_weekly && `${p.keep_weekly} weekly`,
      p.keep_monthly && `${p.keep_monthly} monthly`,
    ]
      .filter(Boolean)
      .join(", ") || "—"
  );
}

export function BackupBadge({ b }: { b: api.CloudBackup | null | undefined }) {
  if (!b) return <span className="muted">—</span>;
  if (b.status === "running") return <span className="badge badge-warn">running</span>;
  return (
    <span className={`badge ${b.status === "succeeded" ? "badge-ok" : "badge-crit"}`} title={b.error ?? undefined}>
      {b.status === "succeeded" ? fmtRelative(b.snapshot_time ?? b.finished_at) : "failed"}
    </span>
  );
}

export function TenantBackups({ tenant }: { tenant: api.CloudTenant }) {
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const backups = useQuery({
    queryKey: ["cloud-tenant-backups", tenant.id],
    queryFn: () => api.listCloudTenantBackups(tenant.id),
    refetchInterval: (q) => (q.state.data?.backups.some((b) => b.status === "running") ? 3000 : 20_000),
  });
  const policies = useQuery({ queryKey: ["cloud-backup-policies"], queryFn: api.listBackupPolicies });
  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: ["cloud-tenant-backups", tenant.id] });
    void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
    void qc.invalidateQueries({ queryKey: ["cloud-backup-policies"] });
  };
  const setPolicy = useMutation({
    mutationFn: (id: string | null) => api.setCloudTenantBackupPolicy(tenant.id, id),
    onSettled: invalidate,
  });
  const runNow = useMutation({ mutationFn: () => api.runCloudTenantBackup(tenant.id), onSettled: invalidate });
  const restore = useMutation({
    mutationFn: (backupId: string) => api.restoreCloudTenant(tenant.id, backupId),
    onSettled: invalidate,
  });

  const [browse, setBrowse] = useState<api.CloudBackup | null>(null);
  const list = backups.data?.backups ?? [];
  const sched = backups.data?.schedule;
  const pol = policies.data?.policies.find((p) => p.id === tenant.backup_policy_id);
  const running = list.some((b) => b.status === "running");
  const canBackup = tenant.status === "running" || tenant.status === "stopped";

  return (
    <div style={{ display: "grid", gap: 14 }}>
      <div className="form" style={{ gap: 8 }}>
        <label>
          Backup policy
          <select
            value={tenant.backup_policy_id ?? ""}
            disabled={!canManage || setPolicy.isPending || tenant.status === "migrating"}
            onChange={(e) => setPolicy.mutate(e.target.value || null)}
          >
            <option value="">No backups</option>
            {(policies.data?.policies ?? []).map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} — {policySchedule(p)} to {p.destination_name}
                {p.enabled ? "" : " (paused)"}
              </option>
            ))}
          </select>
          {pol ? (
            <span className="hint">
              Keeps {policyRetention(pol)}. Runs on the tenant's current server ({tenant.server_name}); a running
              stack is made consistent by its template's pre-backup hook (Nextcloud: briefly in maintenance mode).
            </span>
          ) : (
            <span className="hint">
              Policies and destinations are set up in <Link to="/cloud/settings">Cloud Settings</Link>.
            </span>
          )}
        </label>
        {pol && sched && <NextBackup sched={sched} />}
        <ErrorText error={setPolicy.error} />
        {canManage && (
          <div className="row-actions">
            <button
              type="button"
              className="btn-sm"
              disabled={!tenant.backup_policy_id || running || !canBackup || runNow.isPending}
              onClick={() => runNow.mutate()}
            >
              Back up now
            </button>
          </div>
        )}
        <ErrorText error={runNow.error || restore.error} />
      </div>

      {backups.isLoading ? (
        <p>Loading…</p>
      ) : list.length === 0 ? (
        <p className="muted">No backups yet.</p>
      ) : (
        <div className="card table-card" style={{ maxHeight: 340, overflow: "auto" }}>
          <table className="data">
            <thead>
              <tr>
                <th>When</th>
                <th>Snapshot</th>
                <th>Size</th>
                <th>Where</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {list.map((b) => (
                <tr key={b.id}>
                  <td style={{ whiteSpace: "nowrap" }}>
                    <div>{fmtTime(b.snapshot_time ?? b.started_at)}</div>
                    <div className="muted" style={{ fontSize: 12 }}>
                      {b.kind === "restore" ? "restore" : b.kind === "file_restore" ? "file restore" : b.trigger}
                    </div>
                  </td>
                  <td>
                    {b.status === "running" ? (
                      <span className="badge badge-warn">running</span>
                    ) : b.status === "failed" ? (
                      <span className="badge badge-crit" title={b.error ?? undefined}>
                        failed
                      </span>
                    ) : b.kind === "restore" ? (
                      <span className="badge badge-ok">restored {b.source_snapshot?.slice(0, 8)}</span>
                    ) : b.kind === "file_restore" ? (
                      <span
                        className="badge badge-ok"
                        title={`From snapshot ${b.source_snapshot?.slice(0, 8)}:\n${(b.paths ?? []).join("\n")}`}
                      >
                        {b.paths?.length ?? 0} item{b.paths?.length === 1 ? "" : "s"}
                        {b.restore_mode === "overwrite" ? " · overwritten" : " · beside"}
                      </span>
                    ) : (
                      <span className={`badge ${b.pruned ? "" : "badge-ok"}`} title={b.pruned ? "removed by retention" : undefined}>
                        <span className="mono">{b.snapshot_id?.slice(0, 8)}</span>
                        {b.pruned ? " · pruned" : ""}
                      </span>
                    )}
                    {b.status === "succeeded" && b.error && (
                      <div className="muted" style={{ fontSize: 12, margin: "4px 0 0", maxWidth: 220 }} title={b.error}>
                        ⚠ {b.error.length > 90 ? `${b.error.slice(0, 90)}…` : b.error}
                      </div>
                    )}
                    {b.kind === "file_restore" && b.status !== "failed" && (b.paths?.length ?? 0) > 0 && (
                      <div
                        className="muted"
                        style={{ fontSize: 12, margin: "4px 0 0", maxWidth: 220, overflowWrap: "anywhere" }}
                        title={(b.paths ?? []).join("\n")}
                      >
                        {b.paths![0].split("/").pop()}
                        {b.paths!.length > 1 ? ` +${b.paths!.length - 1}` : ""}
                      </div>
                    )}
                    {b.status === "failed" && b.error && (
                      <div className="error" style={{ fontSize: 12, margin: "4px 0 0", maxWidth: 260 }} title={b.error}>
                        {b.error.length > 90 ? `${b.error.slice(0, 90)}…` : b.error}
                      </div>
                    )}
                  </td>
                  <td className="mono" style={{ fontSize: 12.5, whiteSpace: "nowrap" }}>
                    {b.total_bytes != null ? fmtBytes(b.total_bytes) : "—"}
                    {b.added_bytes != null && <div className="muted">+{fmtBytes(b.added_bytes)}</div>}
                  </td>
                  <td className="muted" style={{ fontSize: 12.5 }}>
                    {b.destination_name ?? "—"}
                    <div>from {b.server_name ?? "—"}</div>
                  </td>
                  <td>
                    {canManage && b.kind === "backup" && b.status === "succeeded" && !b.pruned && (
                      <IconActions>
                        <IconButton
                          label="Browse and restore files"
                          icon={<FolderSearchIcon />}
                          disabled={!canBackup}
                          onClick={() => setBrowse(b)}
                        />
                        <IconButton
                          label="Restore this snapshot"
                          icon={<HistoryIcon />}
                          tone="danger"
                          disabled={restore.isPending || running || tenant.status === "migrating"}
                          onClick={() => {
                          if (
                            confirm(
                              `Restore ${tenant.display_name} to the snapshot of ${fmtTime(b.snapshot_time)}? ` +
                                `Everything changed since then is replaced. The stack is offline while it restores.`,
                            )
                          )
                            restore.mutate(b.id);
                        }}
                        />
                      </IconActions>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {browse && (
        <SnapshotBrowser tenant={tenant} backup={browse} onClose={() => setBrowse(null)} onStarted={invalidate} />
      )}
    </div>
  );
}

/** Moves / copies a tenant took part in. */
/** "Next backup: today 03:00 (in 4 h)", or why the scheduler is waiting. */
function NextBackup({ sched }: { sched: api.BackupScheduleInfo }) {
  const next = sched.next_at ? new Date(sched.next_at) : null;
  const mins = next ? Math.round((next.getTime() - Date.now()) / 60000) : 0;
  const when = !next
    ? null
    : mins <= 1
      ? sched.waiting
        ? "overdue, as soon as it can run"
        : "now, within a minute"
      : `${fmtTime(sched.next_at!)} (in ${mins < 60 ? `${mins} min` : mins < 2880 ? `${Math.round(mins / 60)} h` : `${Math.round(mins / 1440)} days`})`;
  return (
    <div className={sched.waiting ? "notice warn" : "muted"} style={{ fontSize: 12.5 }}>
      {when && (
        <div>
          Next scheduled backup: <strong>{when}</strong>
        </div>
      )}
      {sched.waiting && <div>Waiting: {sched.waiting}.</div>}
    </div>
  );
}

export function TenantMigrations({ tenant }: { tenant: api.CloudTenant }) {
  const [open, setOpen] = useState<string | null>(null);
  const q = useQuery({
    queryKey: ["cloud-migrations", "tenant", tenant.id],
    queryFn: () => api.listCloudMigrations(tenant.id),
    refetchInterval: (query) => (query.state.data?.migrations.some(MIGRATION_ACTIVE) ? 3000 : 30_000),
  });
  const list = q.data?.migrations ?? [];
  if (q.isLoading) return <p>Loading…</p>;
  if (list.length === 0)
    return <p className="muted">Never moved or copied. Select tenants on the Tenants page and use Move / copy.</p>;
  return (
    <>
      <table className="kv-table">
        <tbody>
          {list.map((m) => (
            <tr key={m.id}>
              <th style={{ whiteSpace: "nowrap" }}>{fmtTime(m.created_at)}</th>
              <td>
                <button type="button" className="link" onClick={() => setOpen(m.id)}>
                  {m.kind === "move" ? "Move" : m.target_tenant_id === tenant.id ? "Created as a copy," : "Copy"}{" "}
                  {m.source_server_name} → {m.target_server_name}
                </button>{" "}
                <MigrationStatusBadge m={m} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {open && <MigrationModal id={open} onClose={() => setOpen(null)} />}
    </>
  );
}
