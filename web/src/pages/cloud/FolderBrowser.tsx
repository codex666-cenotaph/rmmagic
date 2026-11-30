import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import * as api from "../../api/client";
import { ErrorText, Modal } from "../../components/ui";
import { useCloudTask } from "./common";

interface BrowseResult {
  ok: boolean;
  path: string;
  parent: string;
  exists: boolean;
  dirs: string[];
  error: string | null;
}

/**
 * Pick a directory on a cloud server. Each listing is a browse task run by
 * the server's agent, so it works only while the server is online.
 */
export function FolderBrowser({
  serverId,
  initial,
  onPick,
  onClose,
}: {
  serverId: string;
  initial: string;
  onPick: (path: string) => void;
  onClose: () => void;
}) {
  const [taskId, setTaskId] = useState<string | null>(null);
  const [typed, setTyped] = useState(initial || "/");
  const browse = useMutation({
    mutationFn: (path: string) => api.browseCloudServer(serverId, path),
    onSuccess: (r) => setTaskId(r.task_id),
  });
  const task = useCloudTask(taskId);
  const res = (task.done ? task.data?.result : null) as BrowseResult | null;
  const loading = browse.isPending || (!!taskId && !task.done);

  const go = (path: string) => {
    setTyped(path);
    browse.mutate(path);
  };
  const join = (base: string, name: string) => (base === "/" ? `/${name}` : `${base}/${name}`);

  return (
    <Modal title="Choose a folder on the server" onClose={onClose}>
      <form
        className="form"
        style={{ maxWidth: "none" }}
        onSubmit={(e) => {
          e.preventDefault();
          go(typed.trim() || "/");
        }}
      >
        <label>
          Path
          <div style={{ display: "flex", gap: 8 }}>
            <input value={typed} onChange={(e) => setTyped(e.target.value)} className="mono" />
            <button type="submit" disabled={loading}>
              {taskId ? "Go" : "List"}
            </button>
          </div>
          <span className="hint">Listings are fetched by the server's RMM agent.</span>
        </label>

        <ErrorText error={browse.error} />
        {loading && (
          <p className="muted">
            {task.data?.status === "pending" || task.data?.status === "sent"
              ? "Waiting for the agent…"
              : "Listing…"}
          </p>
        )}
        {task.done && task.data?.status === "expired" && (
          <p className="error">The server didn't answer — is it online?</p>
        )}
        {res && !res.ok && <p className="error">{res.error}</p>}
        {res && res.ok && (
          <div className="card" style={{ padding: 0, maxHeight: 300, overflowY: "auto" }}>
            <table className="data">
              <tbody>
                {res.parent && (
                  <tr>
                    <td>
                      <button type="button" className="link" onClick={() => go(res.parent)}>
                        ..
                      </button>
                    </td>
                  </tr>
                )}
                {!res.exists && (
                  <tr>
                    <td className="muted">
                      {res.path} doesn't exist yet — it will be created on first provisioning.
                    </td>
                  </tr>
                )}
                {res.exists && res.dirs.length === 0 && (
                  <tr>
                    <td className="muted">No subfolders.</td>
                  </tr>
                )}
                {res.dirs.map((d) => (
                  <tr key={d}>
                    <td>
                      <button type="button" className="link mono" onClick={() => go(join(res.path, d))}>
                        {d}/
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="form-actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button
            type="button"
            className="primary"
            disabled={!res?.ok}
            onClick={() => res && onPick(res.path)}
          >
            Use {res?.ok ? res.path : "this folder"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
