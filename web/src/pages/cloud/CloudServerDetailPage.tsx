import { ReactNode, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FirewallBadge } from "./CloudClusterDetailPage";
import { Link, useNavigate, useParams } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { StatCard } from "../../components/charts";
import { ErrorText, fmtRelative, fmtTime, Modal, Pagination, usePageSize, IconActions, IconButton } from "../../components/ui";
import { EditIcon, EraserIcon, PulseIcon, TrashIcon, EyeIcon } from "../../components/icons";
import { MetricCard } from "../DeviceDetailPage";
import { ServerFormModal } from "./CloudServersPage";
import { TenantTable } from "./CloudTenantsPage";
import { FindStacksButton, StacksOnDisk, useStacksOnDisk } from "./CloudImport";
import {
  ACTION_LABEL,
  dockerLabel,
  fmtGB,
  ServerStatusBadge,
  TaskStatusBadge,
  UsageBar,
  useCloudTask,
} from "./common";

type Tab = "tenants" | "metrics" | "log";

export function Meta({ label, value, mono }: { label: string; value: ReactNode; mono?: boolean }) {
  return (
    <div className="meta-item">
      <span className="meta-label">{label}</span>
      <span className={mono ? "meta-value mono" : "meta-value"}>{value}</span>
    </div>
  );
}

export function CloudServerDetailPage() {
  const { id = "" } = useParams();
  const { can } = useAuth();
  const canManage = can("cloud.manage");
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [tab, setTab] = useState<Tab>("tenants");
  const [editing, setEditing] = useState(false);
  const [cleanupTask, setCleanupTask] = useState<string | null>(null);

  const server = useQuery({
    queryKey: ["cloud-servers", id],
    queryFn: () => api.getCloudServer(id),
    refetchInterval: 10_000,
  });
  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
    void qc.invalidateQueries({ queryKey: ["cloud-server-tasks", id] });
  };
  const probe = useMutation({
    mutationFn: () => api.probeCloudServer(id),
    onSuccess: invalidate,
  });
  const cleanup = useMutation({
    mutationFn: () => api.cleanupCloudServer(id),
    onSuccess: (r) => {
      setCleanupTask(r.task_id);
      invalidate();
    },
  });
  const stacks = useStacksOnDisk(server.data);
  const del = useMutation({
    mutationFn: () => api.deleteCloudServer(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
      navigate("/cloud/servers");
    },
  });

  if (server.isLoading) return <p>Loading server…</p>;
  if (server.error) return <ErrorText error={server.error} />;
  const s = server.data!;
  const dot = s.status === "decommissioned" ? "decom" : s.status;
  const usable = s.status !== "decommissioned";
  const diskPct = s.disk_gb && s.disk_used_gb != null ? (s.disk_used_gb / s.disk_gb) * 100 : null;

  return (
    <div className="device-page">
      <div className="hero-breadcrumb">
        <Link to="/cloud/servers">Servers</Link>
        <span aria-hidden="true">/</span>
        <span>{s.name}</span>
      </div>

      <div className="device-hero card">
        <div className="hero-main">
          <div className="hero-title">
            <span className={`status-dot ${dot}`} aria-hidden="true" />
            <h1>{s.name}</h1>
            <ServerStatusBadge status={s.status} />
          </div>
          <div className="hero-meta">
            <Meta label="RMM device" value={<Link to={`/devices/${s.device_id}`}>{s.hostname}</Link>} />
            <Meta label="Customer / site" value={`${s.customer_name} / ${s.site_name}`} />
            <Meta label="Public host" value={s.public_host} mono />
            <Meta
              label="Cluster"
              value={
                s.cluster_id ? (
                  <Link to={`/cloud/clusters/${s.cluster_id}`}>
                    {s.cluster_name}
                    {s.private_address ? ` · via ${s.private_address}` : ""}
                  </Link>
                ) : (
                  "—"
                )
              }
            />
            {s.cluster_id && s.firewall_status !== "off" && (
              <Meta
                label="Host firewall"
                value={
                  <>
                    <FirewallBadge server={s} />
                    {s.firewall_status === "error" && s.firewall_error && (
                      <span className="error" style={{ marginLeft: 6 }}>
                        {s.firewall_error}
                      </span>
                    )}
                  </>
                }
              />
            )}
            <Meta label="Data root" value={s.effective_data_root} mono />
            <Meta label="Operating system" value={s.os_info ?? "—"} />
            <Meta label="Kernel" value={s.kernel ?? "—"} mono />
            <Meta label="Docker" value={dockerLabel(s.docker_version)} mono />
            <Meta label="Last probe" value={fmtRelative(s.probed_at)} />
          </div>
        </div>
        {canManage && (
          <div className="hero-actions hero-icon-actions" role="toolbar" aria-label="Server actions">
            <button
              type="button"
              className="icon-btn"
              aria-label="Probe"
              title="Probe: refresh OS, Docker and capacity details now"
              onClick={() => probe.mutate()}
              disabled={!usable || probe.isPending}
            >
              <PulseIcon />
            </button>
            <button
              type="button"
              className="icon-btn"
              aria-label="Edit server"
              title="Edit server"
              onClick={() => setEditing(true)}
            >
              <EditIcon />
            </button>
            <FindStacksButton server={s} st={stacks} />
            <button
              type="button"
              className="icon-btn"
              aria-label="Clean up"
              title="Clean up: remove tenant stacks on this server that no tenant record owns"
              disabled={!usable || cleanup.isPending}
              onClick={() => {
                if (
                  confirm(
                    `Remove orphaned tenant stacks under ${s.effective_data_root} on ${s.name}? Their containers, volumes and files are deleted. Stacks of existing tenants are kept.`,
                  )
                )
                  cleanup.mutate();
              }}
            >
              <EraserIcon />
            </button>
            <span className="hero-icon-sep" aria-hidden="true" />
            <button
              type="button"
              className="icon-btn icon-danger"
              aria-label="Remove from CloudManager"
              title="Remove from CloudManager"
              disabled={del.isPending}
              onClick={() => {
                if (confirm(`Remove ${s.name} from CloudManager? The RMM device itself stays enrolled.`))
                  del.mutate();
              }}
            >
              <TrashIcon />
            </button>
          </div>
        )}
      </div>
      {s.last_error && <p className="error">Last probe failed: {s.last_error}</p>}
      <ErrorText error={probe.error || cleanup.error || del.error} />
      {cleanupTask && <CleanupResult taskId={cleanupTask} onClose={() => setCleanupTask(null)} />}
      <StacksOnDisk server={s} st={stacks} />

      <div className="stat-grid">
        <StatCard label="CPU" value={s.cpu_cores ? `${s.cpu_cores} cores` : "—"} sub="probed" />
        <StatCard label="Memory" value={fmtGB(s.ram_gb)} sub="installed" />
        <StatCard
          label="Tenant disk"
          value={diskPct == null ? "—" : `${diskPct.toFixed(0)}%`}
          sub={`${fmtGB(s.disk_used_gb)} of ${fmtGB(s.disk_gb)}`}
          tone={diskPct == null ? "default" : diskPct >= 90 ? "error" : diskPct >= 75 ? "warn" : "ok"}
        />
        <StatCard
          label="Containers"
          value={s.docker_containers ?? "—"}
          sub={`${s.tenant_count} tenant${s.tenant_count === 1 ? "" : "s"}`}
          tone="accent"
        />
      </div>

      <div className="tabs" role="tablist">
        {(["tenants", "metrics", "log"] as Tab[]).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setTab(t)}
          >
            {t.charAt(0).toUpperCase() + t.slice(1)}
          </button>
        ))}
      </div>

      {tab === "tenants" && <ServerTenants serverId={s.id} />}
      {tab === "metrics" && <ServerMetrics server={s} diskPct={diskPct} />}
      {tab === "log" && <ServerLog serverId={s.id} />}

      {editing && (
        <ServerFormModal
          server={s}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            invalidate();
          }}
        />
      )}
    </div>
  );
}

function CleanupResult({ taskId, onClose }: { taskId: string; onClose: () => void }) {
  const task = useCloudTask(taskId);
  const res = task.data?.result as {
    ok: boolean;
    removed: string[];
    revoked?: string[];
    error: string | null;
  } | null;
  const revoked = res?.revoked ?? [];
  return (
    <div className="panel" style={{ display: "flex", gap: 12, alignItems: "center" }}>
      <div style={{ flex: 1 }}>
        {!task.done && <span className="muted">Cleaning up through the agent…</span>}
        {task.done && res?.ok && (
          <span>
            Cleanup finished:{" "}
            {res.removed.length
              ? `removed ${res.removed.join(", ")}`
              : "no orphaned stacks or partial copies found"}
            {revoked.length > 0 &&
              `; revoked ${revoked.length} leftover migration transfer key${revoked.length > 1 ? "s" : ""}`}
            .
          </span>
        )}
        {task.done && !res?.ok && (
          <span className="error">Cleanup failed: {res?.error ?? task.data?.status}</span>
        )}
      </div>
      <button type="button" className="btn-sm" onClick={onClose}>
        Dismiss
      </button>
    </div>
  );
}

function ServerTenants({ serverId }: { serverId: string }) {
  const tenants = useQuery({
    queryKey: ["cloud-tenants", { server: serverId }],
    queryFn: () => api.listCloudTenants(serverId),
    refetchInterval: 5_000,
  });
  if (tenants.isLoading) return <p>Loading tenants…</p>;
  if (tenants.error) return <ErrorText error={tenants.error} />;
  const list = tenants.data?.tenants ?? [];
  if (list.length === 0)
    return (
      <div className="panel">
        <p className="muted" style={{ margin: 0 }}>
          No tenants on this server yet.{" "}
          <Link to={`/cloud/tenants?provision=1&server=${serverId}`}>Provision one</Link>.
        </p>
      </div>
    );
  return <TenantTable tenants={list} showServer={false} />;
}

export function ServerMetrics({ server, diskPct }: { server: api.CloudServer; diskPct: number | null }) {
  const stats = useQuery({
    queryKey: ["devices", server.device_id, "stats"],
    queryFn: () => api.getDeviceStats(server.device_id),
    refetchInterval: 30_000,
  });
  if (stats.isLoading) return <p>Loading stats…</p>;
  if (stats.error) return <ErrorText error={stats.error} />;
  const samples = stats.data?.samples ?? [];
  const latest = samples.at(-1);
  const memMax = samples.reduce((m, x) => Math.max(m, x.mem_total), 0);
  return (
    <div className="stats-tab">
      {samples.length === 0 ? (
        <div className="panel">
          <p className="muted" style={{ margin: 0 }}>
            No telemetry yet. The RMM agent reports CPU and memory every minute.
          </p>
        </div>
      ) : (
        <div className="chart-grid">
          <MetricCard
            title="CPU utilization"
            current={`${Math.round(latest!.cpu_pct)}%`}
            values={samples.map((x) => x.cpu_pct)}
            yMin={0}
            yMax={100}
            color="var(--accent)"
          />
          <MetricCard
            title="Memory used"
            current={
              latest!.mem_total ? `${Math.round((latest!.mem_used / latest!.mem_total) * 100)}%` : "—"
            }
            values={samples.map((x) => x.mem_used)}
            yMin={0}
            yMax={memMax || 1}
            color="var(--chart-4)"
          />
        </div>
      )}
      <div className="panel">
        <h2>Tenant data volume</h2>
        <UsageBar
          label={server.effective_data_root}
          pct={diskPct}
          detail={`${fmtGB(server.disk_used_gb)} / ${fmtGB(server.disk_gb)}`}
        />
        <p className="muted" style={{ margin: "10px 0 0", fontSize: 12.5 }}>
          Refreshed by each health sweep and probe.{" "}
          <Link to={`/devices/${server.device_id}`}>Full device telemetry</Link>
        </p>
      </div>
    </div>
  );
}

function ServerLog({ serverId }: { serverId: string }) {
  const [includeHealth, setIncludeHealth] = useState(false);
  const [open, setOpen] = useState<api.CloudTask | null>(null);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("cloud-server-log", 25);
  const tasks = useQuery({
    queryKey: ["cloud-server-tasks", serverId, includeHealth],
    queryFn: () => api.listCloudServerTasks(serverId, includeHealth),
    refetchInterval: 5_000,
  });
  if (tasks.isLoading) return <p>Loading log…</p>;
  if (tasks.error) return <ErrorText error={tasks.error} />;
  const list = tasks.data?.tasks ?? [];
  const lastPage = Math.max(0, Math.ceil(list.length / pageSize) - 1);
  const cur = Math.min(page, lastPage);
  const rows = list.slice(cur * pageSize, (cur + 1) * pageSize);
  return (
    <>
      <div className="toolbar">
        <label className="check-label">
          <input
            type="checkbox"
            checked={includeHealth}
            onChange={(e) => {
              setIncludeHealth(e.target.checked);
              setPage(0);
            }}
          />
          Show health sweeps
        </label>
        <span className="muted toolbar-count">Tasks run by this server's RMM agent</span>
      </div>
      {list.length === 0 ? (
        <div className="panel">
          <p className="muted" style={{ margin: 0 }}>
            No tasks yet.
          </p>
        </div>
      ) : (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Task</th>
                <th>Status</th>
                <th>Queued</th>
                <th>Finished</th>
                <th>Output</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((t) => (
                <tr key={t.id}>
                  <td>{ACTION_LABEL[t.action]}</td>
                  <td>
                    <TaskStatusBadge status={t.status} />
                  </td>
                  <td className="muted">{fmtTime(t.created_at)}</td>
                  <td className="muted">{fmtTime(t.finished_at)}</td>
                  <td>
                    <IconActions>
                      <IconButton label="View output" name={ACTION_LABEL[t.action]} icon={<EyeIcon />} onClick={() => setOpen(t)} />
                    </IconActions>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {list.length > 0 && (
        <Pagination
          page={cur}
          pageSize={pageSize}
          total={list.length}
          noun="tasks"
          onPage={setPage}
          onPageSize={(n) => {
            setPageSize(n);
            setPage(0);
          }}
        />
      )}
      {open && <TaskOutputDialog task={open} onClose={() => setOpen(null)} />}
    </>
  );
}

const TASK_ACTIVE = ["pending", "sent", "running"];

/** A task's output in a dialog, like a job's on the Jobs page. Polls while the task runs. */
export function TaskOutputDialog({ task, onClose }: { task: api.CloudTask; onClose: () => void }) {
  const detail = useQuery({
    queryKey: ["cloud-task", task.id],
    queryFn: () => api.getCloudTask(task.id),
    refetchInterval: (q) => (q.state.data && !TASK_ACTIVE.includes(q.state.data.status) ? false : 3_000),
  });
  const t = detail.data ?? task;
  return (
    <Modal title={`${ACTION_LABEL[t.action]} · ${fmtTime(t.created_at)}`} onClose={onClose} resizable>
      <p>
        <TaskStatusBadge status={t.status} />{" "}
        {t.exit_code != null && <span className="muted">exit code {t.exit_code}</span>}
      </p>
      {detail.isLoading && <p>Loading output…</p>}
      <ErrorText error={detail.error} />
      {detail.data && (
        <pre className="output-pre">
          {detail.data.output || (TASK_ACTIVE.includes(detail.data.status) ? "Waiting for the agent…" : "(no output)")}
        </pre>
      )}
      <div className="row-actions">
        <button type="button" onClick={onClose}>
          Close
        </button>
      </div>
    </Modal>
  );
}
