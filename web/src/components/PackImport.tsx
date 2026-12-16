import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { ErrorText, Modal } from "./ui";
import { KIND_LABEL, tagConditionText } from "./packs";

// Import or update a monitoring pack from a manifest (docs/PACKS.md
// "Manifest format"): upload a file or paste the JSON, check it (a dry run
// on the server, so the messages are the server's own), review what it
// changes, then save. A pack with scripts does nothing until a person
// approves it on the pack page.

type Target = { kind: "import" } | { kind: "update"; pack: api.Pack };

/** The manifest's id, or an error message when the text is not a JSON object. */
function manifestId(text: string): { id?: string; error?: string } {
  let doc: unknown;
  try {
    doc = JSON.parse(text);
  } catch (e) {
    return { error: `Not valid JSON: ${(e as Error).message}` };
  }
  if (!doc || typeof doc !== "object" || Array.isArray(doc)) return { error: "A pack manifest is a JSON object." };
  const id = (doc as { id?: unknown }).id;
  return { id: typeof id === "string" ? id : undefined };
}

export function ImportPackDialog({
  updateOf,
  onClose,
  onDone,
}: {
  /** Update this imported pack instead of importing a new one. */
  updateOf?: api.Pack;
  onClose: () => void;
  onDone: (pack: api.Pack) => void;
}) {
  const qc = useQueryClient();
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks });
  const fileRef = useRef<HTMLInputElement>(null);
  const [text, setText] = useState("");
  const [fileName, setFileName] = useState("");
  const [localError, setLocalError] = useState("");
  const [checked, setChecked] = useState<{ target: Target; result: api.PackWriteResult } | null>(null);

  const reset = () => {
    setChecked(null);
    setLocalError("");
    check.reset();
    save.reset();
  };

  const targetFor = (id: string | undefined): Target => {
    if (updateOf) return { kind: "update", pack: updateOf };
    const existing = (packs.data?.packs ?? []).find((p) => p.id === id && p.source === "imported");
    return existing ? { kind: "update", pack: existing } : { kind: "import" };
  };

  const check = useMutation({
    mutationFn: async () => {
      const { id, error } = manifestId(text);
      if (error) throw new Error(error);
      if (updateOf && id !== updateOf.id) {
        throw new Error(`This manifest is for ${id ?? "a pack without id"}, not ${updateOf.id}. Import it as a new pack instead.`);
      }
      const target = targetFor(id);
      const result =
        target.kind === "update" ? await api.updatePack(target.pack.id, text, true) : await api.importPack(text, true);
      return { target, result };
    },
    onSuccess: (c) => setChecked(c),
  });

  const save = useMutation({
    mutationFn: async () => {
      if (!checked) throw new Error("Check the manifest first.");
      return checked.target.kind === "update"
        ? api.updatePack(checked.target.pack.id, text)
        : api.importPack(text);
    },
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: ["packs"] });
      void qc.invalidateQueries({ queryKey: ["pack", res.pack.id] });
      void qc.invalidateQueries({ queryKey: ["pack-assignments"] });
      onDone(res.pack);
    },
  });

  const onFile = (f: File | undefined) => {
    if (!f) return;
    reset();
    if (f.size > 1 << 20) {
      setLocalError("The file is larger than 1 MiB, the limit for a pack manifest.");
      return;
    }
    setFileName(f.name);
    void f.text().then(setText);
  };

  const title = updateOf ? `Update ${updateOf.name}` : "Import monitoring pack";

  return (
    <Modal title={title} onClose={onClose}>
      <div className="pack-import">
        {!checked ? (
          <>
            <p className="muted">
              {updateOf
                ? `Upload or paste the new manifest of ${updateOf.id}. You see what changes before anything is saved.`
                : "Upload a pack manifest (.json) or paste it below. Packs exported from this or another rmmagic server import as they are; built-in packs must get an id of your own first (the core. prefix is reserved)."}
            </p>
            <div className="pack-import-file">
              <input
                ref={fileRef}
                type="file"
                accept=".json,application/json"
                hidden
                onChange={(e) => onFile(e.target.files?.[0])}
              />
              <button type="button" onClick={() => fileRef.current?.click()}>
                Choose file…
              </button>
              <span className="muted">{fileName || "or paste the manifest"}</span>
            </div>
            <label className="pack-import-text">
              Manifest
              <textarea
                className="mono"
                rows={14}
                spellCheck={false}
                value={text}
                placeholder={'{\n  "format_version": 1,\n  "id": "acme.ntp",\n  "name": "NTP",\n  ...\n}'}
                onChange={(e) => {
                  reset();
                  setFileName("");
                  setText(e.target.value);
                }}
              />
            </label>
            {localError && <p className="error">{localError}</p>}
            <ErrorText error={check.error} />
            <div className="row-actions">
              <button type="button" className="primary" disabled={!text.trim() || check.isPending} onClick={() => check.mutate()}>
                {check.isPending ? "Checking…" : "Check manifest"}
              </button>
              <button type="button" onClick={onClose}>
                Cancel
              </button>
            </div>
          </>
        ) : (
          <PackPreview
            target={checked.target}
            result={checked.result}
            error={save.error}
            saving={save.isPending}
            onBack={reset}
            onSave={() => save.mutate()}
          />
        )}
      </div>
    </Modal>
  );
}

function PackPreview({
  target,
  result,
  error,
  saving,
  onBack,
  onSave,
}: {
  target: Target;
  result: api.PackWriteResult;
  error: unknown;
  saving: boolean;
  onBack: () => void;
  onSave: () => void;
}) {
  const p = result.pack;
  const warnings = result.warnings ?? [];
  const old = target.kind === "update" ? target.pack : null;
  const unchanged = old && old.digest === p.digest;
  const scripts =
    p.monitors.filter((m) => m.source === "script").length +
    p.detection.probes.filter((pr) => pr.type === "script").length;
  return (
    <div className="pack-import-preview">
      <p className="notice ok">
        The manifest is valid.{" "}
        {old ? (unchanged ? "It is identical to the current version." : "Review the changes below, then save.") : "Review it, then import."}
      </p>
      <dl className="meta-grid">
        <div>
          <dt>Pack</dt>
          <dd>
            {p.name} <span className="muted mono">{p.id}</span>
          </dd>
        </div>
        <div>
          <dt>Version</dt>
          <dd className="mono">{old && old.version !== p.version ? `${old.version} → ${p.version}` : p.version}</dd>
        </div>
        <div>
          <dt>Kind</dt>
          <dd>
            {KIND_LABEL[p.kind] ?? p.kind}
            {p.parent === "os" ? " · under Operating system" : ""}
          </dd>
        </div>
        <div>
          <dt>Contents</dt>
          <dd>
            {p.monitors.length} monitor{p.monitors.length === 1 ? "" : "s"}, {p.rules.length} rule
            {p.rules.length === 1 ? "" : "s"}
            {scripts > 0 ? `, ${scripts} script${scripts === 1 ? "" : "s"}` : ""}
            {(p.tags ?? []).length > 0 ? `, ${(p.tags ?? []).length} automatic tag${(p.tags ?? []).length === 1 ? "" : "s"}` : ""}
          </dd>
        </div>
        {p.vendor && (
          <div>
            <dt>Vendor</dt>
            <dd>{p.vendor}</dd>
          </div>
        )}
      </dl>
      {p.description && <p className="muted">{p.description}</p>}
      <ul className="rule-list">
        {p.rules.map((r) => (
          <li key={r.id}>
            <strong>{r.name}</strong> <span className="muted mono">{r.id}</span>
            {!r.enabled && <span className="muted"> (off by default)</span>}
          </li>
        ))}
      </ul>
      {(p.tags ?? []).length > 0 && (
        <div className="notice warn pack-import-tags">
          <strong>
            Automatic tags: this pack adds {(p.tags ?? []).length === 1 ? "a tag" : `${(p.tags ?? []).length} tags`} to
            devices
          </strong>
          <p>
            Evaluated on every device, assigned or not. Whatever targets these tags (tag-scoped assignments, script
            schedules, OS update policies, deployments) then covers the tagged devices.
          </p>
          <ul className="tag-sources">
            {(p.tags ?? []).map((t) => (
              <li key={t.tag}>
                <span className="badge badge-auto">
                  {t.tag}
                  <span className="auto-mark">auto</span>
                </span>
                <span>where {tagConditionText(t)}</span>
                {t.description && <span className="muted">— {t.description}</span>}
              </li>
            ))}
          </ul>
        </div>
      )}
      {p.approval === "pending" && (p.has_scripts || p.grants_tags) && (
        <p className="notice warn">
          {p.has_scripts
            ? "This pack contains scripts that would run on devices"
            : "This pack grants tags, which change what is targeted"}
          {p.has_scripts && p.grants_tags ? " and grants tags" : ""}. It does nothing — not even its other rules — until a
          person with scripts.manage reviews and approves it on the pack page.
        </p>
      )}
      {warnings.length > 0 && (
        <div className="notice warn pack-import-warnings">
          <strong>What this update changes for existing configuration</strong>
          <ul>
            {warnings.map((w, i) => (
              <li key={i}>{w}</li>
            ))}
          </ul>
        </div>
      )}
      <ErrorText error={error} />
      <div className="row-actions">
        <button type="button" className="primary" disabled={saving || !!unchanged} onClick={onSave}>
          {saving ? "Saving…" : old ? `Update to ${p.version}` : "Import pack"}
        </button>
        <button type="button" onClick={onBack}>
          Back
        </button>
      </div>
    </div>
  );
}
