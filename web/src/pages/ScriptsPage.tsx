import { FormEvent, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, Modal, PageHeader, fmtTime } from "../components/ui";
import { TargetPicker } from "../components/TargetPicker";
import { ScriptHistoryDialog } from "../components/ScriptHistory";
import {
  ArchiveIcon,
  EditIcon,
  PlayIcon,
  ShieldCheckIcon,
  ShieldOffIcon,
} from "../components/icons";

// Which operating systems a script's language runs on. Scripts carry no
// explicit OS; the interpreter determines it.
type ScriptOS = "windows" | "unix" | "any";

const OS_LABELS: Record<ScriptOS, string> = {
  windows: "Windows",
  unix: "Linux/macOS",
  any: "Any",
};

const OS_ORDER: Record<ScriptOS, number> = { windows: 0, unix: 1, any: 2 };

function scriptOS(language: api.ScriptLanguage): ScriptOS {
  switch (language) {
    case "powershell":
    case "batch":
      return "windows";
    case "bash":
      return "unix";
    default:
      return "any";
  }
}

// groupScripts groups by category (named categories alphabetically,
// uncategorized last), each sorted by OS, then name.
function groupScripts(list: api.Script[]): [string, api.Script[]][] {
  const byCat = new Map<string, api.Script[]>();
  for (const s of list) {
    const c = s.category ?? "";
    byCat.set(c, [...(byCat.get(c) ?? []), s]);
  }
  for (const items of byCat.values()) {
    items.sort(
      (a, b) =>
        OS_ORDER[scriptOS(a.language)] - OS_ORDER[scriptOS(b.language)] ||
        a.name.localeCompare(b.name),
    );
  }
  return [...byCat.entries()].sort(([a], [b]) => {
    if (!a) return 1;
    if (!b) return -1;
    return a.localeCompare(b);
  });
}

export function ScriptsPage() {
  const { can, hasTenantWide } = useAuth();
  // Scripts are shared by every customer: changing one needs the permission
  // for the whole organization, not only for a customer or site.
  const canManage = hasTenantWide("scripts.manage");
  const canExecute = can("scripts.execute");
  const qc = useQueryClient();
  const scripts = useQuery({ queryKey: ["scripts"], queryFn: () => api.listScripts() });

  const [editing, setEditing] = useState<api.Script | "new" | null>(null);
  const [running, setRunning] = useState<api.Script | null>(null);
  const [reviewing, setReviewing] = useState<api.Script | null>(null);
  const [history, setHistory] = useState<api.Script | null>(null);
  // Links can open the page filtered: ?tag=winget, ?script=<id> (shows
  // just that script, e.g. a winget package's uninstall script).
  const [searchParams] = useSearchParams();
  const [query, setQuery] = useState("");
  // Categories the user has expanded; all start collapsed.
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [osFilter, setOsFilter] = useState<"all" | ScriptOS>("all");
  const [tagFilter, setTagFilter] = useState(searchParams.get("tag") ?? "");
  const linkedScript = searchParams.get("script");
  const [linkApplied, setLinkApplied] = useState(false);
  useEffect(() => {
    if (linkApplied || !linkedScript || !scripts.data) return;
    const sc = scripts.data.scripts.find((x) => x.id === linkedScript);
    if (sc) setQuery(sc.name);
    setLinkApplied(true);
  }, [linkApplied, linkedScript, scripts.data]);

  const revokeMut = useMutation({
    mutationFn: (id: string) => api.setScriptAIClearance(id, false),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["scripts"] }),
  });

  const archiveMut = useMutation({
    mutationFn: (id: string) => api.archiveScript(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["scripts"] }),
  });

  if (scripts.isLoading) return <p>Loading scripts…</p>;
  if (scripts.error)
    return (
      <p className="error">Failed to load scripts: {(scripts.error as Error).message}</p>
    );

  const all = scripts.data?.scripts ?? [];
  const categories = Array.from(
    new Set(all.map((s) => s.category).filter((c): c is string => !!c)),
  ).sort((a, b) => a.localeCompare(b));
  // Every tag in use, with how many scripts carry it, for the filter.
  const tagCounts = new Map<string, number>();
  for (const s of all) for (const t of s.tags ?? []) tagCounts.set(t, (tagCounts.get(t) ?? 0) + 1);
  const allTags = [...tagCounts.keys()].sort((a, b) => a.localeCompare(b));
  const q = query.trim().toLowerCase();
  const visible = all.filter(
    (s) =>
      (osFilter === "all" || scriptOS(s.language) === osFilter) &&
      (!tagFilter || (s.tags ?? []).includes(tagFilter)) &&
      (!q ||
        s.name.toLowerCase().includes(q) ||
        s.description.toLowerCase().includes(q) ||
        (s.category ?? "").toLowerCase().includes(q) ||
        (s.tags ?? []).some((t) => t.includes(q))),
  );
  const filtered = !!(q || tagFilter || osFilter !== "all");
  const groups = groupScripts(visible);

  return (
    <div>
      <PageHeader
        title="Scripts"
        description="Your library of reusable scripts — run them ad hoc, on a schedule, or as health checks."
        actions={
          canManage && (
            <button type="button" className="primary" onClick={() => setEditing("new")}>
              New script
            </button>
          )
        }
      />
      {all.length === 0 ? (
        <p className="muted">No scripts in the library yet.</p>
      ) : (
        <>
          <div className="toolbar">
            <input
              type="search"
              className="filter-input"
              placeholder="Search name, description, category, tag…"
              aria-label="Filter scripts"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            <div className="tabs segmented" role="group" aria-label="Operating system">
              {(["all", "windows", "unix", "any"] as const).map((os) => (
                <button
                  key={os}
                  type="button"
                  className={osFilter === os ? "tab active" : "tab"}
                  aria-pressed={osFilter === os}
                  onClick={() => setOsFilter(os)}
                >
                  {os === "all" ? "All" : OS_LABELS[os]}
                </button>
              ))}
            </div>
            {(allTags.length > 0 || tagFilter) && (
              <select
                className="filter-select"
                aria-label="Tag"
                value={tagFilter}
                onChange={(e) => setTagFilter(e.target.value)}
              >
                <option value="">All tags ({allTags.length})</option>
                {tagFilter && !tagCounts.has(tagFilter) && <option value={tagFilter}>{tagFilter} (0)</option>}
                {allTags.map((t) => (
                  <option key={t} value={t}>
                    {t} ({tagCounts.get(t)})
                  </option>
                ))}
              </select>
            )}
            {filtered && (
              <button
                type="button"
                className="link-btn"
                onClick={() => {
                  setQuery("");
                  setTagFilter("");
                  setOsFilter("all");
                }}
              >
                Clear filters
              </button>
            )}
            <span className="muted toolbar-count">
              {visible.length === all.length ? `${all.length} scripts` : `${visible.length} of ${all.length}`}
            </span>
          </div>
          <div className="scripts-table-wrap">
            <table className="data scripts-table">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>OS</th>
                  <th>Language</th>
                  <th>Parameters</th>
                  <th title="Whether the AI assistant may run this script">AI</th>
                  <th>Updated</th>
                  <th aria-label="Actions" />
                </tr>
              </thead>
              {groups.map(([category, items]) => {
                const key = category || "_none";
                // While searching or filtering, show every match.
                const open = filtered || expanded.has(key);
                return (
                <tbody key={key}>
                  <tr className="group-row">
                    <th colSpan={7} scope="rowgroup">
                      <button
                        type="button"
                        className="group-toggle"
                        aria-expanded={open}
                        disabled={filtered}
                        onClick={() =>
                          setExpanded((prev) => {
                            const next = new Set(prev);
                            if (!next.delete(key)) next.add(key);
                            return next;
                          })
                        }
                      >
                        <span className="group-chevron" aria-hidden="true">
                          {open ? "▾" : "▸"}
                        </span>
                        {category || "Uncategorized"} <span className="group-count">{items.length}</span>
                      </button>
                    </th>
                  </tr>
                  {open && items.map((s) => (
                    <tr key={s.id}>
                      <td>
                        <span className="script-name" tabIndex={s.description ? 0 : undefined}>
                          {s.name}
                          <button
                            type="button"
                            className="script-version-btn"
                            title={`Version ${s.version}: show history and restore an earlier version`}
                            aria-label={`Version history of ${s.name} (v${s.version})`}
                            onClick={() => setHistory(s)}
                          >
                            v{s.version}
                          </button>
                          {s.description && (
                            <span className="hover-tip" role="tooltip">
                              {s.description}
                            </span>
                          )}
                        </span>
                        {(s.tags ?? []).length > 0 && (
                          <span className="tag-row inline">
                            {s.tags.map((t) => (
                              <button
                                key={t}
                                type="button"
                                className={`badge badge-sm tag-filter-chip${tagFilter === t ? " on" : ""}`}
                                title={tagFilter === t ? "Clear tag filter" : `Show only scripts tagged "${t}"`}
                                aria-pressed={tagFilter === t}
                                onClick={() => setTagFilter(tagFilter === t ? "" : t)}
                              >
                                {t}
                              </button>
                            ))}
                          </span>
                        )}
                      </td>
                      <td className="muted">{OS_LABELS[scriptOS(s.language)]}</td>
                      <td className="mono">{s.language}</td>
                      <td>
                        {(s.parameters ?? []).map((p) => (
                          <span key={p.name} className="badge badge-sm" style={{ marginRight: 4 }}>
                            {p.name}
                            {p.required ? "*" : ""}
                          </span>
                        ))}
                      </td>
                      <td>
                        {s.ai_cleared ? (
                          <span
                            className="badge on badge-sm"
                            title={s.ai_cleared_at ? `Approved for AI ${fmtTime(s.ai_cleared_at)}` : undefined}
                          >
                            Cleared
                          </span>
                        ) : (
                          <span className="badge badge-sm" title="The AI assistant cannot run this script until a person approves it">
                            Not cleared
                          </span>
                        )}
                      </td>
                      <td className="muted nowrap">{fmtTime(s.updated_at)}</td>
                      <td>
                        <span className="icon-actions">
                          {canExecute && (
                            <button
                              type="button"
                              className="icon-btn icon-primary"
                              title="Run"
                              aria-label={`Run ${s.name}`}
                              onClick={() => setRunning(s)}
                            >
                              <PlayIcon />
                            </button>
                          )}
                          {canManage && (
                            <>
                              {s.ai_cleared ? (
                                <button
                                  type="button"
                                  className="icon-btn"
                                  title="Revoke AI clearance"
                                  aria-label={`Revoke AI clearance for ${s.name}`}
                                  onClick={() => {
                                    if (confirm(`Revoke AI clearance for "${s.name}"? The assistant will no longer be able to run it.`))
                                      revokeMut.mutate(s.id);
                                  }}
                                >
                                  <ShieldOffIcon />
                                </button>
                              ) : (
                                <button
                                  type="button"
                                  className="icon-btn"
                                  title="Approve for AI"
                                  aria-label={`Approve ${s.name} for AI`}
                                  onClick={() => setReviewing(s)}
                                >
                                  <ShieldCheckIcon />
                                </button>
                              )}
                              <button
                                type="button"
                                className="icon-btn"
                                title="Edit"
                                aria-label={`Edit ${s.name}`}
                                onClick={() => setEditing(s)}
                              >
                                <EditIcon />
                              </button>
                              <button
                                type="button"
                                className="icon-btn icon-danger"
                                title="Archive"
                                aria-label={`Archive ${s.name}`}
                                onClick={() => {
                                  if (confirm(`Archive script "${s.name}"?`)) archiveMut.mutate(s.id);
                                }}
                              >
                                <ArchiveIcon />
                              </button>
                            </>
                          )}
                        </span>
                      </td>
                    </tr>
                  ))}
                </tbody>
                );
              })}
              {visible.length === 0 && (
                <tbody>
                  <tr>
                    <td colSpan={7} className="muted">
                      No scripts match.
                    </td>
                  </tr>
                </tbody>
              )}
            </table>
          </div>
        </>
      )}
      <ErrorText error={archiveMut.error} />
      <ErrorText error={revokeMut.error} />

      {editing && (
        <ScriptEditorDialog
          script={editing === "new" ? null : editing}
          categories={categories}
          allTags={allTags}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            void qc.invalidateQueries({ queryKey: ["scripts"] });
          }}
        />
      )}
      {history && <ScriptHistoryDialog script={history} onClose={() => setHistory(null)} />}
      {running && <RunScriptDialog script={running} onClose={() => setRunning(null)} />}
      {reviewing && (
        <AIClearanceDialog
          script={reviewing}
          onClose={() => setReviewing(null)}
          onApproved={() => {
            setReviewing(null);
            void qc.invalidateQueries({ queryKey: ["scripts"] });
          }}
        />
      )}
    </div>
  );
}

function ScriptEditorDialog({
  script,
  categories,
  allTags,
  onClose,
  onSaved,
}: {
  script: api.Script | null;
  categories: string[];
  allTags: string[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const [name, setName] = useState(script?.name ?? "");
  const [description, setDescription] = useState(script?.description ?? "");
  const [category, setCategory] = useState(script?.category ?? "");
  const [tags, setTags] = useState<string[]>(script?.tags ?? []);
  const [tagInput, setTagInput] = useState("");
  const [language, setLanguage] = useState<api.ScriptLanguage>(script?.language ?? "bash");
  const [body, setBody] = useState(script?.body ?? "");
  // Parameter definitions are edited as JSON; a structured editor can
  // come later.
  const [paramsText, setParamsText] = useState(
    JSON.stringify(script?.parameters ?? [], null, 2),
  );
  const [paramsError, setParamsError] = useState("");

  const saveMut = useMutation({
    mutationFn: (parameters: api.ScriptParameterDef[]) => {
      const payload = {
        name: name.trim(),
        description,
        category: category.trim(),
        // A tag still in the input box counts too.
        tags: addTags(tags, tagInput),
        language,
        body,
        parameters,
      };
      return script ? api.updateScript(script.id, payload) : api.createScript(payload);
    },
    onSuccess: onSaved,
  });

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    let parameters: api.ScriptParameterDef[];
    try {
      parameters = JSON.parse(paramsText);
      if (!Array.isArray(parameters)) throw new Error("not an array");
    } catch {
      setParamsError("Parameters must be a JSON array of {name, description?, default?, required?}");
      return;
    }
    setParamsError("");
    saveMut.mutate(parameters);
  }

  return (
    <Modal title={script ? `Edit "${script.name}"` : "New script"} onClose={onClose}>
      <form style={{ display: "grid", gap: 12 }} onSubmit={onSubmit}>
        <label>
          Name
          <input value={name} onChange={(e) => setName(e.target.value)} required />
        </label>
        <label>
          Description
          <input value={description} onChange={(e) => setDescription(e.target.value)} />
        </label>
        <label>
          Category
          <input
            value={category}
            onChange={(e) => setCategory(e.target.value)}
            list="script-categories"
            maxLength={60}
            placeholder="e.g. Diagnostics, Maintenance, Health checks"
          />
          <datalist id="script-categories">
            {categories.map((c) => (
              <option key={c} value={c} />
            ))}
          </datalist>
        </label>
        <div className="field">
          <span id="script-tags-label">Tags</span>
          <div className="tag-input" onClick={(e) => (e.currentTarget.querySelector("input") as HTMLInputElement)?.focus()}>
            {tags.map((t) => (
              <span key={t} className="badge">
                {t}
                <button
                  type="button"
                  className="tag-remove"
                  aria-label={`Remove tag ${t}`}
                  onClick={() => setTags(tags.filter((x) => x !== t))}
                >
                  ×
                </button>
              </span>
            ))}
            <input
              aria-labelledby="script-tags-label"
              value={tagInput}
              list="script-tag-options"
              maxLength={32}
              placeholder={tags.length ? "" : "e.g. windows, cleanup, network"}
              onChange={(e) => {
                const v = e.target.value;
                // Typing a comma or space finishes a tag; picking one
                // from the suggestions (a replacement, not typing) adds it
                // straight away.
                const picked = (e.nativeEvent as InputEvent).inputType === "insertReplacementText" ||
                  !(e.nativeEvent instanceof InputEvent);
                if (/[,\s]/.test(v) || (picked && allTags.includes(v.trim().toLowerCase()))) {
                  setTags(addTags(tags, v));
                  setTagInput("");
                } else setTagInput(v);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  // Enter finishes the tag; it never submits the form.
                  e.preventDefault();
                  if (tagInput.trim()) {
                    setTags(addTags(tags, tagInput));
                    setTagInput("");
                  }
                } else if (e.key === "Backspace" && !tagInput && tags.length) {
                  setTags(tags.slice(0, -1));
                }
              }}
              onBlur={() => {
                if (tagInput.trim()) {
                  setTags(addTags(tags, tagInput));
                  setTagInput("");
                }
              }}
            />
          </div>
          <datalist id="script-tag-options">
            {allTags
              .filter((t) => !tags.includes(t))
              .map((t) => (
                <option key={t} value={t} />
              ))}
          </datalist>
          <span className="muted field-hint">Lower-case letters, digits, - and _. Press Enter or comma to add.</span>
        </div>
        <label>
          Language
          <select
            value={language}
            onChange={(e) => setLanguage(e.target.value as api.ScriptLanguage)}
          >
            <option value="bash">bash</option>
            <option value="python">python</option>
            <option value="powershell">powershell</option>
            <option value="batch">batch</option>
          </select>
        </label>
        <label>
          Script body
          <textarea
            value={body}
            onChange={(e) => setBody(e.target.value)}
            rows={12}
            style={{ fontFamily: "monospace" }}
            required
          />
        </label>
        <label>
          Parameter definitions (JSON)
          <textarea
            value={paramsText}
            onChange={(e) => setParamsText(e.target.value)}
            rows={4}
            style={{ fontFamily: "monospace" }}
          />
        </label>
        {paramsError && <p className="error">{paramsError}</p>}
        {script?.ai_cleared && (
          <p className="notice warn">
            This script is cleared for AI. Changing its body, language or parameters revokes that
            approval; it then has to be reviewed again before the assistant can run it.
          </p>
        )}
        <ErrorText error={saveMut.error} />
        <div className="row-actions">
          <button
            type="submit"
            className="primary"
            disabled={!name.trim() || !body.trim() || saveMut.isPending}
          >
            {script ? "Save" : "Create"}
          </button>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </form>
    </Modal>
  );
}

// addTags merges comma/space separated tags from text into list,
// lower-cased and de-duplicated (the server validates the shape).
function addTags(list: string[], text: string): string[] {
  const out = [...list];
  for (const raw of text.split(/[,\s]+/)) {
    const t = raw.trim().toLowerCase();
    if (t && !out.includes(t)) out.push(t);
  }
  return out;
}

// AIClearanceDialog shows the full script for review before a person
// approves it for use by the AI assistant.
function AIClearanceDialog({
  script,
  onClose,
  onApproved,
}: {
  script: api.Script;
  onClose: () => void;
  onApproved: () => void;
}) {
  const [checked, setChecked] = useState(false);
  const approveMut = useMutation({
    mutationFn: () => api.setScriptAIClearance(script.id, true),
    onSuccess: onApproved,
  });
  const params = script.parameters ?? [];

  return (
    <Modal title={`Approve "${script.name}" for AI`} onClose={onClose}>
      {/* minmax(0, 1fr): a long line in any child wraps instead of widening the column. */}
      <div style={{ display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: 12 }}>
        <p className="muted" style={{ margin: 0 }}>
          Once approved, the AI assistant may run this script on any device you can manage, without
          asking first. Review exactly what it does. Approval covers this version (v{script.version});
          changing the body, language or parameters revokes it.
        </p>
        <div>
          <strong>{script.language}</strong>
          {script.description && <span className="muted"> · {script.description}</span>}
        </div>
        {params.length > 0 && (
          <div>
            <div style={{ marginBottom: 4 }}>Parameters:</div>
            <ul style={{ margin: 0, paddingLeft: 18, display: "grid", gap: 2 }}>
              {params.map((p) => (
                <li key={p.name}>
                  <span className="mono">
                    {p.name}
                    {p.required ? "*" : ""}
                  </span>
                  {p.default && (
                    <span className="muted">
                      {" "}
                      = <span className="mono">{p.default}</span>
                    </span>
                  )}
                </li>
              ))}
            </ul>
          </div>
        )}
        <pre className="output-pre" style={{ maxHeight: 360, margin: 0 }}>
          {script.body}
        </pre>
        <label style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <input type="checkbox" checked={checked} onChange={(e) => setChecked(e.target.checked)} />
          I reviewed this script and it is safe for the AI assistant to run.
        </label>
        <ErrorText error={approveMut.error} />
        <div className="row-actions">
          <button
            type="button"
            className="primary"
            disabled={!checked || approveMut.isPending}
            onClick={() => approveMut.mutate()}
          >
            Approve for AI
          </button>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </div>
    </Modal>
  );
}

export function RunScriptDialog({
  script,
  onClose,
}: {
  script: api.Script;
  onClose: () => void;
}) {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [target, setTarget] = useState<api.JobTarget | null>(null);
  const [paramValues, setParamValues] = useState<Record<string, string>>(() => {
    const init: Record<string, string> = {};
    for (const p of script.parameters ?? []) init[p.name] = p.default ?? "";
    return init;
  });
  const [timeoutS, setTimeoutS] = useState(300);
  // Set when the server demands a blast-radius ack (409).
  const [confirmation, setConfirmation] = useState<api.DispatchConfirmation | null>(null);

  const runMut = useMutation({
    mutationFn: (confirmToken?: string) =>
      api.dispatchScript(script.id, {
        target: target!,
        parameters: paramValues,
        timeout_s: timeoutS,
        confirm_token: confirmToken,
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["jobs"] });
      onClose();
      navigate("/jobs");
    },
    onError: (err) => {
      const c = api.confirmationFrom(err);
      if (c) setConfirmation(c);
    },
  });

  const missingRequired = (script.parameters ?? []).some(
    (p) => p.required && !paramValues[p.name]?.trim(),
  );

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (target && !missingRequired) {
      setConfirmation(null);
      runMut.mutate(undefined);
    }
  }

  return (
    <Modal title={`Run "${script.name}"`} onClose={onClose}>
      <form style={{ display: "grid", gap: 12 }} onSubmit={onSubmit}>
        <TargetPicker onChange={setTarget} />
        {(script.parameters ?? []).map((p) => (
          <label key={p.name}>
            {p.name}
            {p.required ? " *" : ""}
            {p.description && <span className="muted"> — {p.description}</span>}
            <input
              value={paramValues[p.name] ?? ""}
              onChange={(e) =>
                setParamValues((prev) => ({ ...prev, [p.name]: e.target.value }))
              }
              required={p.required}
            />
          </label>
        ))}
        <label>
          Timeout (seconds)
          <input
            type="number"
            min={1}
            max={86400}
            value={timeoutS}
            onChange={(e) => setTimeoutS(Number(e.target.value))}
          />
        </label>

        {confirmation ? (
          <div className="warning">
            This will run on <strong>{confirmation.device_count} devices</strong>.
            Confirm to proceed.
          </div>
        ) : (
          <ErrorText error={runMut.error} />
        )}
        <div className="row-actions">
          {confirmation ? (
            <button
              type="button"
              className="danger"
              disabled={runMut.isPending}
              onClick={() => runMut.mutate(confirmation.confirm_token)}
            >
              Run on {confirmation.device_count} devices
            </button>
          ) : (
            <button
              type="submit"
              className="primary"
              disabled={!target || missingRequired || runMut.isPending}
            >
              Run
            </button>
          )}
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </form>
    </Modal>
  );
}
