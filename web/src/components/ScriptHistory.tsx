import { ReactElement, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, Modal, fmtTime } from "./ui";

type DiffLine = { kind: "same" | "add" | "del"; text: string };

// MAX_DIFF_CELLS bounds the LCS table (lines × lines).
const MAX_DIFF_CELLS = 4_000_000;

// lineDiff is a line-based LCS diff of a → b, or null when the scripts
// are too large to compare in the browser.
export function lineDiff(a: string, b: string): DiffLine[] | null {
  const x = a.split("\n");
  const y = b.split("\n");
  const n = x.length;
  const m = y.length;
  if ((n + 1) * (m + 1) > MAX_DIFF_CELLS) return null;
  const w = m + 1;
  const lcs = new Uint32Array((n + 1) * w);
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i * w + j] = x[i] === y[j] ? lcs[(i + 1) * w + j + 1] + 1 : Math.max(lcs[(i + 1) * w + j], lcs[i * w + j + 1]);
    }
  }
  const out: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (x[i] === y[j]) {
      out.push({ kind: "same", text: x[i] });
      i++;
      j++;
    } else if (lcs[(i + 1) * w + j] >= lcs[i * w + j + 1]) {
      out.push({ kind: "del", text: x[i++] });
    } else {
      out.push({ kind: "add", text: y[j++] });
    }
  }
  while (i < n) out.push({ kind: "del", text: x[i++] });
  while (j < m) out.push({ kind: "add", text: y[j++] });
  return out;
}

// Unchanged lines kept around each change; longer runs are folded.
const CONTEXT = 3;

function DiffView({ from, to }: { from: string; to: string }) {
  const diff = useMemo(() => lineDiff(from, to), [from, to]);
  if (!diff) return <p className="muted">These versions are too large to compare here.</p>;
  if (!diff.some((l) => l.kind !== "same")) return <p className="muted">The script body is identical.</p>;
  const near = diff.map(() => false);
  diff.forEach((l, i) => {
    if (l.kind === "same") return;
    for (let k = Math.max(0, i - CONTEXT); k <= Math.min(diff.length - 1, i + CONTEXT); k++) near[k] = true;
  });
  const rows: ReactElement[] = [];
  let folded = 0;
  diff.forEach((l, i) => {
    if (!near[i]) {
      folded++;
      return;
    }
    if (folded) {
      rows.push(
        <div key={`f${i}`} className="diff-fold">
          ⋯ {folded} unchanged line{folded > 1 ? "s" : ""}
        </div>,
      );
      folded = 0;
    }
    rows.push(
      <div key={i} className={`diff-line diff-${l.kind}`}>
        <span className="diff-sign">{l.kind === "add" ? "+" : l.kind === "del" ? "−" : " "}</span>
        {l.text || " "}
      </div>,
    );
  });
  if (folded) rows.push(<div key="fend" className="diff-fold">⋯ {folded} unchanged line{folded > 1 ? "s" : ""}</div>);
  return <pre className="diff-view">{rows}</pre>;
}

// metaChanges lists what differs besides the body.
function metaChanges(v: api.ScriptVersion, cur: api.ScriptVersion): string[] {
  const out: string[] = [];
  if (v.name !== cur.name) out.push(`name was “${v.name}”`);
  if (v.language !== cur.language) out.push(`language was ${v.language}`);
  if (v.description !== cur.description) out.push("description differs");
  if ((v.category ?? "") !== (cur.category ?? "")) out.push(`category was “${v.category || "none"}”`);
  if ((v.tags ?? []).join(",") !== (cur.tags ?? []).join(",")) out.push(`tags were ${(v.tags ?? []).join(", ") || "none"}`);
  if (JSON.stringify(v.parameters ?? []) !== JSON.stringify(cur.parameters ?? [])) out.push("parameters differ");
  return out;
}

// ScriptHistoryDialog lists a script's versions and restores an earlier
// one (saved as a new version).
export function ScriptHistoryDialog({ script, onClose }: { script: api.Script; onClose: () => void }) {
  const { hasTenantWide } = useAuth();
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["script-history", script.id], queryFn: () => api.getScriptHistory(script.id) });
  const [picked, setPicked] = useState<number | null>(null);
  const [mode, setMode] = useState<"diff" | "full">("diff");
  const restore = useMutation({
    mutationFn: (version: number) => api.restoreScriptVersion(script.id, version),
    onSuccess: (r) => {
      void qc.invalidateQueries({ queryKey: ["scripts"] });
      void qc.invalidateQueries({ queryKey: ["script-history", script.id] });
      setPicked(r.version);
    },
  });

  const h = q.data;
  const all = h ? [h.current, ...h.versions] : [];
  const sel = all.find((v) => v.version === picked) ?? h?.versions[0] ?? h?.current;
  const isCurrent = !!h && sel?.version === h.current.version;
  const canRestore = hasTenantWide("scripts.manage") && !script.archived && !isCurrent;

  return (
    <Modal title={`Version history · ${script.name}`} onClose={onClose} resizable>
      {q.isLoading && <p>Loading…</p>}
      <ErrorText error={q.error} />
      {h && sel && (
        <div className="script-history">
          <div className="script-history-list" role="listbox" aria-label="Versions">
            {all.map((v) => {
              const current = v.version === h.current.version;
              return (
                <button
                  key={v.version}
                  type="button"
                  role="option"
                  aria-selected={v.version === sel.version}
                  className={v.version === sel.version ? "active" : ""}
                  onClick={() => setPicked(v.version)}
                >
                  <span className="script-history-v">
                    v{v.version} {current && <span className="badge badge-sm on">current</span>}
                  </span>
                  <span className="muted">{fmtTime(v.written_at)}</span>
                  <span className="muted script-history-author">{v.author || "unknown"}</span>
                </button>
              );
            })}
            <p className="muted script-history-note">
              The last {h.keep_versions} earlier version{h.keep_versions > 1 ? "s are" : " is"} kept
              {hasTenantWide("tenant.manage") ? " (Settings › Scripts)." : "."}
              {h.versions.length === 0 && " No earlier versions yet: they appear after the first edit."}
            </p>
          </div>
          <div className="script-history-detail">
            <div className="section-header">
              <div>
                <h3>
                  v{sel.version} {isCurrent ? "(current)" : `· ${sel.name}`}
                </h3>
                <p className="section-desc">
                  Written {fmtTime(sel.written_at)} by {sel.author || "unknown"}
                  {sel.replaced_at && ` · replaced ${fmtTime(sel.replaced_at)}`} · {sel.language}
                </p>
              </div>
              {canRestore && (
                <button
                  type="button"
                  className="primary"
                  disabled={restore.isPending}
                  onClick={() => {
                    if (
                      confirm(
                        `Restore v${sel.version} of "${script.name}"? It is saved as v${h.current.version + 1}; the current version stays in the history.`,
                      )
                    )
                      restore.mutate(sel.version);
                  }}
                >
                  {restore.isPending ? "Restoring…" : `Restore v${sel.version}`}
                </button>
              )}
            </div>
            <ErrorText error={restore.error} />
            {restore.isSuccess && (
              <p>
                <span className="badge on">Restored as v{restore.data.version}</span>
              </p>
            )}
            {!isCurrent && metaChanges(sel, h.current).length > 0 && (
              <p className="muted">Compared with the current version: {metaChanges(sel, h.current).join(" · ")}.</p>
            )}
            {!isCurrent && (
              <div className="tabs segmented" role="group" aria-label="View">
                <button type="button" className={mode === "diff" ? "tab active" : "tab"} onClick={() => setMode("diff")}>
                  Changes since v{sel.version}
                </button>
                <button type="button" className={mode === "full" ? "tab active" : "tab"} onClick={() => setMode("full")}>
                  Full script
                </button>
              </div>
            )}
            {isCurrent || mode === "full" ? (
              <pre className="diff-view">{sel.body}</pre>
            ) : (
              <DiffView from={sel.body} to={h.current.body} />
            )}
          </div>
        </div>
      )}
    </Modal>
  );
}
