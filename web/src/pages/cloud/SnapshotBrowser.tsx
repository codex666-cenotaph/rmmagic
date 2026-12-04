import { useEffect, useState } from "react";
import { useMutation } from "@tanstack/react-query";
import * as api from "../../api/client";
import { ErrorText, fmtBytes, fmtTime, Modal } from "../../components/ui";
import { FileIcon, FolderIcon } from "../../components/icons";
import { useCloudTask } from "./common";

/** Files the deploy writes itself: never restored on their own. */
const MANAGED = new Set([".env", "docker-compose.yml", "secrets", "rmmagic-tenant.json", "rmmagic-template.json"]);
const MAX_ITEMS = 100;

/** "2026-12-04 10.15" in the browser's local time: the Restored folder's name. */
function localStamp(d = new Date()): string {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}.${p(d.getMinutes())}`;
}

/**
 * Browse one snapshot of a tenant and restore single files and folders
 * from it into the live stack. Every listing and search is a task run by
 * the agent on the tenant's server (restic reads the repository there).
 */
export function SnapshotBrowser({
  tenant,
  backup,
  onClose,
  onStarted,
}: {
  tenant: api.CloudTenant;
  backup: api.CloudBackup;
  onClose: () => void;
  onStarted: () => void;
}) {
  // Nothing is read from the snapshot until the user has acknowledged
  // that they are about to see personal data and that it is logged.
  const [agreed, setAgreed] = useState(false);
  const [listTask, setListTask] = useState<string | null>(null);
  const [findTask, setFindTask] = useState<string | null>(null);
  const [searching, setSearching] = useState(false);
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState<Map<string, api.SnapshotEntry>>(new Map());
  const [mode, setMode] = useState<"beside" | "overwrite">("beside");
  // The folder last listed successfully: navigation keeps it on screen
  // while the next one loads.
  const [shown, setShown] = useState<api.SnapshotListResult | null>(null);

  const ls = useMutation({
    mutationFn: (path: string | null) => api.listSnapshotFolder(tenant.id, backup.id, path),
    onSuccess: (r) => setListTask(r.task_id),
  });
  const find = useMutation({
    mutationFn: (q: string) => api.findInSnapshot(tenant.id, backup.id, q),
    onSuccess: (r) => setFindTask(r.task_id),
  });
  const restore = useMutation({
    mutationFn: () =>
      api.restoreSnapshotFiles(tenant.id, backup.id, { paths: [...selected.keys()], mode, stamp: localStamp() }),
    onSuccess: () => {
      onStarted();
      onClose();
    },
  });

  useEffect(() => {
    if (agreed) ls.mutate(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agreed]);

  const lt = useCloudTask(listTask);
  const ft = useCloudTask(findTask);
  const listRes = (lt.done ? lt.data?.result : null) as api.SnapshotListResult | null;
  const findRes = (ft.done ? ft.data?.result : null) as api.SnapshotFindResult | null;
  useEffect(() => {
    if (listRes?.ok) setShown(listRes);
  }, [listRes]);

  const listing = ls.isPending || (!!listTask && !lt.done);
  const finding = find.isPending || (!!findTask && !ft.done);
  const busy = searching ? finding : listing;
  const task = searching ? ft : lt;

  const open = (path: string) => {
    setSearching(false);
    ls.mutate(path);
  };
  const runFind = () => {
    const q = query.trim();
    if (q.length < 2) return;
    setSearching(true);
    find.mutate(q);
  };
  const toggle = (e: api.SnapshotEntry) =>
    setSelected((m) => {
      const n = new Map(m);
      if (n.has(e.path)) n.delete(e.path);
      else n.set(e.path, e);
      return n;
    });

  // Something already selected above this one restores it too.
  const coveredBy = (p: string) => [...selected.keys()].find((s) => s !== p && p.startsWith(`${s}/`));
  const isManaged = (p: string) => MANAGED.has(p.split("/")[0]);

  const entries = searching ? (findRes?.ok ? findRes.matches : []) : (shown?.entries ?? []);
  const cwd = shown?.path ?? "";
  const crumbs = cwd ? cwd.split("/") : [];
  const allHere = entries.filter((e) => !isManaged(e.path) && !coveredBy(e.path));
  const allChecked = allHere.length > 0 && allHere.every((e) => selected.has(e.path));

  const startRestore = () => {
    const n = selected.size;
    const what = n === 1 ? [...selected.keys()][0] : `${n} items`;
    const msg =
      mode === "beside"
        ? `Restore ${what} from the snapshot of ${fmtTime(backup.snapshot_time)}? ` +
          `Each item is put in a "Restored ${localStamp()}" folder next to where it was; nothing is overwritten.`
        : `Overwrite ${what} with the version from the snapshot of ${fmtTime(backup.snapshot_time)}? ` +
          `Files with the same name are replaced by the old version; files added since then stay.`;
    if (confirm(msg)) restore.mutate();
  };

  if (!agreed) {
    return (
      <Modal title="Personal data ahead" onClose={onClose}>
        <div className="snapshot-consent">
          <p className="notice warn">
            <b>You are about to look inside the files of {tenant.display_name || tenant.name}.</b> This backup holds
            the personal data of its users: their documents, photos and file names (snapshot of{" "}
            {fmtTime(backup.snapshot_time)}).
          </p>
          <ul>
            <li>Only open what you need for this restore, and only with the customer's request or consent.</li>
            <li>
              <b>Every folder you open and every search is logged</b> in the audit log with your name, the tenant, the
              snapshot and the folder or search term. So is every restore.
            </li>
            <li>File contents are not shown here: you see names, sizes and dates, and can put items back.</li>
          </ul>
          <div className="snapshot-actions">
            <button type="button" onClick={onClose} style={{ marginLeft: "auto" }}>
              Cancel
            </button>
            <button type="button" className="primary" onClick={() => setAgreed(true)} autoFocus>
              I understand, open the snapshot
            </button>
          </div>
        </div>
      </Modal>
    );
  }

  return (
    <Modal title={`Restore files — snapshot of ${fmtTime(backup.snapshot_time)}`} onClose={onClose} resizable>
      <div className="snapshot-browser">
        <p className="notice warn snapshot-logged" role="note">
          Personal data — every folder you open and every search is recorded in the audit log under your name.
        </p>
        <form
          className="snapshot-search"
          onSubmit={(e) => {
            e.preventDefault();
            runFind();
          }}
        >
          <input
            type="search"
            placeholder="Search names in the whole snapshot…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="Search the snapshot"
          />
          <button type="submit" className="btn-sm" disabled={query.trim().length < 2 || finding}>
            Search
          </button>
          {searching && (
            <button type="button" className="btn-sm" onClick={() => setSearching(false)}>
              Back to browsing
            </button>
          )}
        </form>

        {searching ? (
          <div className="snapshot-crumbs muted">
            {findRes?.ok
              ? `${findRes.matches.length}${findRes.truncated ? "+" : ""} match${findRes.matches.length === 1 ? "" : "es"} for “${findRes.query}”`
              : `Searching for “${query.trim()}”…`}
          </div>
        ) : (
          <nav className="snapshot-crumbs" aria-label="Folder">
            <button type="button" className="link-btn" onClick={() => open("")} disabled={listing}>
              {tenant.name}
            </button>
            {crumbs.map((c, i) => (
              <span key={i}>
                <span className="muted"> / </span>
                {i === crumbs.length - 1 ? (
                  <b>{c}</b>
                ) : (
                  <button
                    type="button"
                    className="link-btn"
                    disabled={listing}
                    onClick={() => open(crumbs.slice(0, i + 1).join("/"))}
                  >
                    {c}
                  </button>
                )}
              </span>
            ))}
          </nav>
        )}

        <ErrorText error={(searching ? find.error : ls.error) as Error | null} />
        {busy && (
          <p className="muted" style={{ margin: 0 }}>
            {task.data?.status === "pending" || task.data?.status === "sent"
              ? "Waiting for the server's agent…"
              : searching
                ? "Searching the snapshot… (a large snapshot can take a minute)"
                : "Reading the snapshot…"}
          </p>
        )}
        {!busy && task.done && task.data?.status === "expired" && (
          <p className="error">The server didn't answer — is it online?</p>
        )}
        {!busy && !searching && listRes && !listRes.ok && <p className="error">{listRes.error}</p>}
        {!busy && searching && findRes && !findRes.ok && <p className="error">{findRes.error}</p>}

        <div className="card table-card snapshot-table" aria-busy={busy}>
          <table className="data">
            <thead>
              <tr>
                <th style={{ width: 28 }}>
                  <input
                    type="checkbox"
                    aria-label="Select all"
                    checked={allChecked}
                    disabled={allHere.length === 0}
                    onChange={() =>
                      setSelected((m) => {
                        const n = new Map(m);
                        for (const e of allHere) {
                          if (allChecked) n.delete(e.path);
                          else n.set(e.path, e);
                        }
                        return n;
                      })
                    }
                  />
                </th>
                <th>Name</th>
                <th>Size</th>
                <th>Modified</th>
              </tr>
            </thead>
            <tbody>
              {!searching && cwd !== "" && (
                <tr>
                  <td />
                  <td colSpan={3}>
                    <button
                      type="button"
                      className="link-btn snapshot-name"
                      disabled={listing}
                      onClick={() => open(crumbs.slice(0, -1).join("/"))}
                    >
                      <FolderIcon /> ..
                    </button>
                  </td>
                </tr>
              )}
              {entries.map((e) => {
                const managed = isManaged(e.path);
                const covered = coveredBy(e.path);
                const dir = e.type === "dir";
                return (
                  <tr key={e.path} className={selected.has(e.path) ? "selected" : undefined}>
                    <td>
                      <input
                        type="checkbox"
                        aria-label={`Select ${e.path}`}
                        checked={selected.has(e.path) || !!covered}
                        disabled={managed || !!covered}
                        title={
                          managed
                            ? "Written by the deploy; can't be restored on its own"
                            : covered
                              ? `Included with ${covered}`
                              : undefined
                        }
                        onChange={() => toggle(e)}
                      />
                    </td>
                    <td>
                      {dir ? (
                        <button
                          type="button"
                          className="link-btn snapshot-name"
                          disabled={listing}
                          onClick={() => open(e.path)}
                          title={e.path}
                        >
                          <FolderIcon /> {searching ? e.path : e.name}
                        </button>
                      ) : (
                        <span className="snapshot-name" title={e.path}>
                          <FileIcon /> {searching ? e.path : e.name}
                        </span>
                      )}
                    </td>
                    <td className="mono muted" style={{ whiteSpace: "nowrap", fontSize: 12.5 }}>
                      {dir ? "—" : fmtBytes(e.size)}
                    </td>
                    <td className="muted" style={{ whiteSpace: "nowrap", fontSize: 12.5 }}>
                      {e.mtime ? fmtTime(e.mtime) : "—"}
                    </td>
                  </tr>
                );
              })}
              {!busy && entries.length === 0 && (searching ? findRes?.ok : shown) && (
                <tr>
                  <td />
                  <td colSpan={3} className="muted">
                    {searching ? "Nothing matches." : "This folder is empty."}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
        {(searching ? findRes?.truncated : shown?.truncated) && (
          <p className="hint" style={{ margin: 0 }}>
            {searching
              ? "Only the first matches are shown; search for a longer part of the name."
              : "This folder holds more items than can be shown; search to find the one you need."}
          </p>
        )}

        <div className="snapshot-footer">
          <div className="snapshot-selection">
            <b>{selected.size}</b> selected
            {selected.size > 0 && (
              <>
                {" · "}
                <button type="button" className="link-btn" onClick={() => setSelected(new Map())}>
                  clear
                </button>
                <div className="muted snapshot-selected-list" title={[...selected.keys()].join("\n")}>
                  {[...selected.keys()].join(", ")}
                </div>
              </>
            )}
            {selected.size > MAX_ITEMS && <div className="error">At most {MAX_ITEMS} items at a time.</div>}
          </div>
          <fieldset className="snapshot-mode">
            <label>
              <input type="radio" name="restore-mode" checked={mode === "beside"} onChange={() => setMode("beside")} />
              Beside the original <span className="muted">(in a “Restored {localStamp()}” folder)</span>
            </label>
            <label>
              <input
                type="radio"
                name="restore-mode"
                checked={mode === "overwrite"}
                onChange={() => setMode("overwrite")}
              />
              Overwrite the original <span className="muted">(newer files are kept)</span>
            </label>
          </fieldset>
          <ErrorText error={restore.error} />
          <div className="snapshot-actions">
            <span className="hint">The stack keeps running while the files are put back.</span>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button
              type="button"
              className={mode === "overwrite" ? "danger" : "primary"}
              disabled={selected.size === 0 || selected.size > MAX_ITEMS || restore.isPending}
              onClick={startRestore}
            >
              {mode === "overwrite" ? "Overwrite with selected" : "Restore selected"}
            </button>
          </div>
        </div>
      </div>
    </Modal>
  );
}
