import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import * as api from "../../api/client";

// Shared bits for the CloudManager pages.

const TENANT_BADGE: Record<api.CloudTenantStatus, string> = {
  running: "badge-ok",
  stopped: "",
  pending: "badge-warn",
  provisioning: "badge-warn",
  starting: "badge-warn",
  stopping: "badge-warn",
  deprovisioning: "badge-warn",
  deprovisioned: "",
  error: "badge-crit",
  migrating: "badge-warn",
  restoring: "badge-warn",
};

export const TENANT_BUSY: api.CloudTenantStatus[] = [
  "pending",
  "provisioning",
  "starting",
  "stopping",
  "deprovisioning",
  "migrating",
  "restoring",
];

/** Tenant lifecycle status; a busy tenant whose task hasn't reached the
 * agent yet reads "queued" so an offline server is obvious. */
export function TenantStatusBadge({ tenant }: { tenant: api.CloudTenant }) {
  const queued =
    TENANT_BUSY.includes(tenant.status) &&
    (tenant.active_task_status === "pending" || tenant.active_task_status === "sent");
  if (tenant.status === "migrating" || tenant.migration_stage) {
    const stage = tenant.migration_stage;
    const label =
      stage === "final" || stage === "finalize"
        ? "cutting over"
        : stage === "ready"
          ? "ready for cutover"
          : stage === "queued"
            ? "queued"
            : stage === "rollback" || stage === "revoke"
              ? "cleaning up"
              : "copying";
    return (
      <span className="badge badge-warn" title="Being moved or copied to another server">
        {tenant.status === "migrating" ? "migrating" : tenant.status} · {label}
      </span>
    );
  }
  return (
    <span
      className={`badge ${TENANT_BADGE[tenant.status] ?? ""}`}
      title={queued ? "Waiting for the server's agent to pick up the task" : undefined}
    >
      {queued ? `${tenant.status} · queued` : tenant.status}
    </span>
  );
}

export function ServerStatusBadge({ status }: { status: api.CloudServerStatus }) {
  if (status === "decommissioned") return <span className="badge off">decommissioned</span>;
  return <span className={`badge ${status === "online" ? "on" : ""}`}>{status}</span>;
}

/** Health of a running tenant from its latest check. */
export function TenantHealthBadge({ tenant }: { tenant: api.CloudTenant }) {
  if (tenant.status !== "running") return <span className="muted">—</span>;
  const h = tenant.health;
  if (!h) return <span className="badge">no checks yet</span>;
  if (h.nextcloud_reachable && h.onlyoffice_reachable)
    return <span className="badge badge-ok">healthy</span>;
  if (h.nextcloud_reachable) return <span className="badge badge-warn">office down</span>;
  return <span className="badge badge-crit">unreachable</span>;
}

/** Horizontal usage bar, colored by threshold. */
export function UsageBar({
  label,
  pct,
  detail,
}: {
  label: string;
  pct: number | null | undefined;
  detail?: string;
}) {
  const v = pct ?? 0;
  const color = v >= 90 ? "var(--error)" : v >= 75 ? "var(--warn)" : "var(--accent)";
  return (
    <div className="disk-row">
      <span className="muted">{label}</span>
      <span className="disk-bar">
        <span
          className="disk-bar-fill"
          style={{ width: `${Math.min(Math.max(v, 0), 100)}%`, background: color }}
        />
      </span>
      <span className="muted disk-figures">
        {pct == null ? "—" : `${v.toFixed(0)}%`}
        {detail ? ` · ${detail}` : ""}
      </span>
    </div>
  );
}

export function fmtGB(v: number | null | undefined): string {
  if (v == null) return "—";
  return v >= 1000 ? `${(v / 1024).toFixed(1)} TB` : `${v.toFixed(v >= 100 ? 0 : 1)} GB`;
}

const TERMINAL: api.JobStatus[] = ["succeeded", "failed", "timed_out", "expired"];

export function taskDone(t: api.CloudTask | undefined): boolean {
  return !!t && t.applied && TERMINAL.includes(t.status);
}

/** Polls a cloud task until the agent has run it and its result is applied. */
export function useCloudTask(taskId: string | null) {
  const [startedAt] = useState(() => Date.now());
  const q = useQuery({
    queryKey: ["cloud-task", taskId],
    queryFn: () => api.getCloudTask(taskId!),
    enabled: !!taskId,
    refetchInterval: (query) => (taskDone(query.state.data) ? false : 1500),
  });
  // Re-render periodically so "waiting for agent" messaging can age.
  const [, setTick] = useState(0);
  useEffect(() => {
    if (!taskId || taskDone(q.data)) return;
    const t = setInterval(() => setTick((n) => n + 1), 5000);
    return () => clearInterval(t);
  }, [taskId, q.data]);
  return { ...q, done: taskDone(q.data), waitedMs: Date.now() - startedAt };
}

export const ACTION_LABEL: Record<api.CloudTaskAction, string> = {
  probe: "Probe server",
  browse: "Browse folders",
  health: "Health sweep",
  cleanup: "Clean up orphans",
  provision: "Provision / redeploy",
  start: "Start tenant",
  stop: "Stop tenant",
  deprovision: "Remove tenant",
  migrate_prepare: "Migration: prepare target",
  migrate_sync: "Migration: live copy",
  migrate_final: "Migration: freeze + final copy",
  migrate_finalize: "Migration: start on target",
  migrate_rollback: "Migration: restart source",
  migrate_revoke: "Migration: clean up target",
  migrate_remove_source: "Migration: remove old stack",
  backup: "Backup",
  backup_check: "Check backup destination",
  restore: "Restore backup",
  upgrade: "Upgrade images",
  manifest: "Write manifest",
  discover: "Find stacks on disk",
};

export function TaskStatusBadge({ status }: { status: api.JobStatus }) {
  const cls =
    status === "succeeded"
      ? "badge-ok"
      : status === "failed" || status === "timed_out" || status === "expired"
        ? "badge-crit"
        : "badge-warn";
  const label = status === "pending" || status === "sent" ? "queued" : status.replace("_", " ");
  return <span className={`badge ${cls}`}>{label}</span>;
}

/** Docker state from the last probe: version, "daemon not running", or absent. */
export function dockerLabel(v: string | null): string {
  if (!v) return "not installed";
  if (v === "unavailable") return "daemon not running";
  return v;
}
