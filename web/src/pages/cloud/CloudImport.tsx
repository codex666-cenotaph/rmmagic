import { FolderSearchIcon } from "../../components/icons";
import { useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../../api/client";
import { useAuth } from "../../auth";
import { ErrorText, fmtRelative, Modal } from "../../components/ui";
import { useCloudTask } from "./common";

// Stacks on a server's disk, found by their manifests
// (rmmagic-tenant.json): import them, or reattach tenants whose record
// is still on a decommissioned server (a host added back).

const STATUS: Record<api.DiscoveredStatus, { label: string; cls: string }> = {
  importable: { label: "can be imported", cls: "badge-ok" },
  reattach: { label: "reattach", cls: "badge-ok" },
  known: { label: "already managed", cls: "" },
  elsewhere: { label: "stale copy", cls: "badge-warn" },
  conflict: { label: "conflict", cls: "badge-crit" },
  invalid: { label: "unusable", cls: "badge-crit" },
};

const actionable = (s: api.DiscoveredStack) => s.status === "importable" || s.status === "reattach";

/** State shared by the "Find stacks on disk" button and the banner. */
export function useStacksOnDisk(server: api.CloudServer | undefined) {
  const qc = useQueryClient();
  const [taskId, setTaskId] = useState<string | null>(null);
  const [open, setOpen] = useState(false);
  const id = server?.id ?? "";
  const tasks = useQuery({
    queryKey: ["cloud-server-tasks", id],
    queryFn: () => api.listCloudServerTasks(id),
    enabled: !!server,
    refetchInterval: 15_000,
  });
  // The latest finished discovery of the last day (a new server runs one).
  const latest = useMemo(
    () =>
      (tasks.data?.tasks ?? []).find(
        (t) => t.action === "discover" && t.applied && Date.now() - new Date(t.created_at).getTime() < 24 * 3600_000,
      ),
    [tasks.data],
  );
  const shownTask = taskId ?? latest?.id ?? null;
  const task = useCloudTask(shownTask);
  const result = task.data?.result as api.DiscoverResult | null | undefined;
  const found = result?.ok ? result.stacks.filter(actionable) : [];
  const discover = useMutation({
    mutationFn: () => api.discoverCloudServer(id),
    onSuccess: (r) => {
      setTaskId(r.task_id);
      setOpen(true);
      void qc.invalidateQueries({ queryKey: ["cloud-server-tasks", id] });
    },
  });
  return { taskId: shownTask, task, found, open, setOpen, discover };
}

type StacksState = ReturnType<typeof useStacksOnDisk>;

export function FindStacksButton({ server, st }: { server: api.CloudServer; st: StacksState }) {
  return (
    <button
      type="button"
      className="icon-btn"
      disabled={server.status === "decommissioned" || st.discover.isPending}
      aria-label="Find stacks on disk"
      title="Find stacks on disk: look under the data root for tenant manifests to import or reattach"
      onClick={() => st.discover.mutate()}
    >
      <FolderSearchIcon />
    </button>
  );
}

/** Banner when the latest discovery found something to import, and the dialog. */
export function StacksOnDisk({ server, st }: { server: api.CloudServer; st: StacksState }) {
  const { can } = useAuth();
  if (!can("cloud.manage")) return null;
  return (
    <>
      {st.found.length > 0 && !st.open && (
        <div className="bulk-bar" role="status">
          <span>
            <strong>{st.found.length}</strong> tenant stack{st.found.length > 1 ? "s" : ""} on this server's disk can
            be imported or reattached.
          </span>
          <button type="button" className="btn-sm primary" onClick={() => st.setOpen(true)}>
            Review
          </button>
        </div>
      )}
      <ErrorText error={st.discover.error} />
      {st.open && <ImportModal server={server} taskId={st.taskId} task={st.task} onClose={() => st.setOpen(false)} />}
    </>
  );
}

function ImportModal({
  server,
  taskId,
  task,
  onClose,
}: {
  server: api.CloudServer;
  taskId: string | null;
  task: ReturnType<typeof useCloudTask>;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const result = task.data?.result as api.DiscoverResult | null | undefined;
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [results, setResults] = useState<Record<string, string> | null>(null);
  // Pre-select everything importable once the result is in.
  useEffect(() => {
    if (result?.ok) setPicked(new Set(result.stacks.filter(actionable).map((s) => s.folder)));
  }, [result?.ok, result?.stacks]);
  const imp = useMutation({
    mutationFn: () => api.importCloudStacks(server.id, taskId!, [...picked]),
    onSuccess: (r) => {
      setResults(r.results);
      void qc.invalidateQueries({ queryKey: ["cloud-tenants"] });
      void qc.invalidateQueries({ queryKey: ["cloud-servers"] });
      void qc.invalidateQueries({ queryKey: ["cloud-server-tasks", server.id] });
    },
  });
  return (
    <Modal title={`Stacks on ${server.name}`} onClose={onClose}>
      <div className="form">
        {!task.done && <p className="muted">Looking under {server.effective_data_root} through the agent…</p>}
        {task.done && result && !result.ok && <p className="error">Discovery failed: {result.error}</p>}
        {task.done && result?.ok && (
          <>
            <p className="muted" style={{ margin: 0 }}>
              Found under <span className="mono">{result.data_root}</span>
              {task.data?.finished_at && ` · ${fmtRelative(task.data.finished_at)}`}. Imported tenants keep their ID,
              ports, images and data; their credentials are read from the stack.
            </p>
            {result.stacks.length === 0 && <p>No stacks with a manifest.</p>}
            <ul className="checklist" style={{ gap: 8 }}>
              {result.stacks.map((s) => (
                <li key={s.folder} style={{ alignItems: "flex-start" }}>
                  <input
                    type="checkbox"
                    aria-label={`Import ${s.folder}`}
                    disabled={!actionable(s) || !!results}
                    checked={picked.has(s.folder)}
                    onChange={(e) =>
                      setPicked((p) => {
                        const n = new Set(p);
                        if (e.target.checked) n.add(s.folder);
                        else n.delete(s.folder);
                        return n;
                      })
                    }
                    style={{ marginTop: 3 }}
                  />
                  <span>
                    <strong>{s.manifest.display_name || s.folder}</strong>{" "}
                    <span className="mono muted">{s.folder}</span>{" "}
                    <span className={`badge ${STATUS[s.status].cls}`}>{STATUS[s.status].label}</span>{" "}
                    {s.running && <span className="badge on">running</span>}
                    <div className="muted">
                      {results?.[s.folder] ?? s.detail}
                      {s.existing_tenant_id && s.status !== "reattach" && (
                        <>
                          {" "}
                          · <Link to={`/cloud/tenants?focus=${s.existing_tenant_id}`}>open tenant</Link>
                        </>
                      )}
                    </div>
                    <div className="muted mono" style={{ fontSize: 11.5 }}>
                      {s.manifest.template_slug ?? "?"}
                      {Object.values(s.manifest.ports ?? {}).length > 0 &&
                        ` · :${Object.values(s.manifest.ports).join(" :")}`}
                      {Object.values(s.manifest.images ?? {})[0] &&
                        ` · ${Object.values(s.manifest.images)[0].ref}`}
                    </div>
                  </span>
                </li>
              ))}
            </ul>
            {result.legacy.length > 0 && (
              <p className="muted" style={{ margin: 0 }}>
                Without a manifest (can't be imported): <span className="mono">{result.legacy.join(", ")}</span>.
                Stacks get a manifest on their next deploy, and existing tenants automatically.
              </p>
            )}
          </>
        )}
        <ErrorText error={task.error || imp.error} />
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            {results ? "Done" : "Cancel"}
          </button>
          {!results && (
            <button
              type="button"
              className="primary"
              disabled={!task.done || picked.size === 0 || imp.isPending || !taskId}
              onClick={() => imp.mutate()}
            >
              Import {picked.size || ""}
            </button>
          )}
        </div>
      </div>
    </Modal>
  );
}
