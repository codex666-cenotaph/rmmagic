import { useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, PageHeader } from "../components/ui";
import { SiteSelect } from "../components/SiteSelect";
import {
  fmtSeconds,
  KnowledgeToggle,
  mergeParams,
  OPERATOR_TEXT,
  ruleDefaultText,
  ruleMonitor,
  ruleValueSpec,
  useScopeNames,
} from "../components/packs";
import { PACKS_BASE } from "./PacksPage";

// PackAssignmentEditPage creates (/packs/assignments/new?pack_id=&scope_type=…)
// or edits (/packs/assignments/:id) one assignment: a pack enabled for a
// scope, with per-rule overrides and notification channels.
export function PackAssignmentEditPage() {
  const { id } = useParams();
  const isNew = !id || id === "new";
  const a = useQuery({
    queryKey: ["pack-assignment", id],
    queryFn: () => api.getPackAssignment(id!),
    enabled: !isNew,
  });
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks });
  const eyebrow = <Link to={PACKS_BASE}>Monitoring packs</Link>;

  if (packs.isLoading || (!isNew && a.isLoading)) return <p>Loading…</p>;
  if (packs.error || a.error) {
    return (
      <div>
        <PageHeader eyebrow={eyebrow} title={isNew ? "New assignment" : "Assignment"} />
        <ErrorText error={packs.error || a.error} />
      </div>
    );
  }
  return <AssignmentEditor key={id ?? "new"} assignment={isNew ? undefined : a.data} packs={packs.data?.packs ?? []} />;
}

type Mode = "inherit" | "custom" | "off";

interface RuleDraft {
  mode: Mode;
  /** The entry as loaded (fields the editor doesn't know are kept). */
  base: api.RuleOverride | undefined;
  customThresholds: boolean;
  warning: string;
  critical: string;
  /** Pack params merged with the entry's: what the editors show. */
  params: Record<string, unknown>;
  /** JSON text for params no editor knows (imported packs). */
  paramsJSON: string;
}

const tv = (v: api.ThresholdValue | null | undefined) => (v === null || v === undefined ? "" : String(v));

function initDraft(rule: api.PackRule, entry: api.RuleOverride | undefined): RuleDraft {
  const mode: Mode = !entry ? "inherit" : (entry.enabled ?? rule.enabled) === false ? "off" : "custom";
  const params = mergeParams(rule.params, entry?.params ?? {});
  return {
    mode,
    base: entry,
    customThresholds: !!entry?.thresholds,
    warning: entry?.thresholds ? tv(entry.thresholds.warning) : tv(rule.warning),
    critical: entry?.thresholds ? tv(entry.thresholds.critical) : tv(rule.critical),
    params,
    paramsJSON: JSON.stringify(params, null, 2),
  };
}

const KNOWN_EVALUATORS = ["service_state", "docker", "kubernetes", "hardware"];

/** Builds the override entry of a rule, or an error message. */
function buildEntry(pack: api.Pack, rule: api.PackRule, d: RuleDraft): { entry?: api.RuleOverride; error?: string } {
  if (d.mode === "inherit") return {};
  if (d.mode === "off") return { entry: { enabled: false } };
  const entry: api.RuleOverride = {};
  if (!rule.enabled || d.base?.enabled === true) entry.enabled = true;

  if (rule.kind === "threshold" && d.customThresholds) {
    const spec = ruleValueSpec(pack, rule);
    const isNum = (spec?.type ?? "number") === "number";
    const t: api.Thresholds = {};
    for (const level of ["warning", "critical"] as const) {
      const raw = d[level].trim();
      if (!raw) continue;
      if (isNum) {
        const n = Number(raw);
        if (!Number.isFinite(n)) return { error: `${rule.name}: ${level} must be a number` };
        if (rule.min !== null && rule.min !== undefined && n < rule.min)
          return { error: `${rule.name}: ${level} must be at least ${rule.min}` };
        if (rule.max !== null && rule.max !== undefined && n > rule.max)
          return { error: `${rule.name}: ${level} must be at most ${rule.max}` };
        t[level] = n;
      } else {
        t[level] = raw;
      }
    }
    if (t.warning === undefined && t.critical === undefined)
      return { error: `${rule.name}: set a warning or a critical threshold, or switch the rule off` };
    if (typeof t.warning === "number" && typeof t.critical === "number") {
      const op = rule.operator ?? ">=";
      if ((op === ">=" || op === ">") && t.warning > t.critical)
        return { error: `${rule.name}: the warning threshold must not be above the critical one` };
      if ((op === "<=" || op === "<") && t.warning < t.critical)
        return { error: `${rule.name}: the warning threshold must not be below the critical one` };
    }
    entry.thresholds = t;
  }

  // Params: only keys that differ from the pack's defaults, plus the keys
  // the entry already had, so pack upgrades still change the rest.
  let params = d.params;
  const usesJSON = rule.kind === "builtin" && !KNOWN_EVALUATORS.includes(rule.evaluator ?? "");
  if (usesJSON) {
    try {
      const v = JSON.parse(d.paramsJSON || "{}") as unknown;
      if (!v || typeof v !== "object" || Array.isArray(v)) return { error: `${rule.name}: params must be a JSON object` };
      params = v as Record<string, unknown>;
    } catch {
      return { error: `${rule.name}: params are not valid JSON` };
    }
  }
  const def = rule.params ?? {};
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(params)) {
    if (JSON.stringify(v) !== JSON.stringify(def[k]) || (d.base?.params && k in d.base.params)) out[k] = v;
  }
  if (Object.keys(out).length > 0) entry.params = out;
  return { entry };
}

function AssignmentEditor({ assignment, packs }: { assignment?: api.PackAssignment; packs: api.Pack[] }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const { hasTenantWide } = useAuth();
  const canManage = hasTenantWide("policies.manage");
  const [search] = useSearchParams();
  const isEditing = !!assignment;

  const presetScope = (search.get("scope_type") ?? "tenant") as api.AssignmentScopeType;
  const [packId, setPackId] = useState(assignment?.pack_id ?? search.get("pack_id") ?? "");
  const [name, setName] = useState(assignment?.name ?? "");
  const [enabled, setEnabled] = useState(assignment?.enabled ?? true);
  const [scopeType, setScopeType] = useState<api.AssignmentScopeType>(assignment?.scope_type ?? presetScope);
  const initialId = assignment ? (assignment.scope_id ?? "") : (search.get("scope_id") ?? "");
  const [scopeCustomerId, setScopeCustomerId] = useState(scopeType === "customer" ? initialId : "");
  const [scopeSiteId, setScopeSiteId] = useState(scopeType === "site" ? initialId : "");
  const [scopeDeviceId, setScopeDeviceId] = useState(scopeType === "device" ? initialId : "");
  const [scopeTag, setScopeTag] = useState(assignment?.scope_tag ?? search.get("scope_tag") ?? "");
  const [channelIDs, setChannelIDs] = useState<string[]>(assignment?.channel_ids ?? []);
  const [err, setErr] = useState("");

  const pack = packs.find((p) => p.id === packId);
  const [drafts, setDrafts] = useState<Record<string, RuleDraft>>({});
  // (Re)build the rule drafts when another pack is chosen (not on refetches).
  const packKey = pack ? `${pack.id}@${pack.digest}` : "";
  useEffect(() => {
    if (!pack) return;
    const next: Record<string, RuleDraft> = {};
    for (const r of pack.rules) next[r.id] = initDraft(r, assignment?.pack_id === pack.id ? assignment.overrides?.[r.id] : undefined);
    setDrafts(next);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [packKey]);

  // A site scope needs its customer picked to show the site picker.
  const scopes = useScopeNames(scopeType === "site" && scopeSiteId ? [{ scope_type: "site", scope_id: scopeSiteId }] : []);
  const siteCustomer = scopeType === "site" && scopeSiteId ? scopes.siteCustomer(scopeSiteId) : "";
  useEffect(() => {
    if (siteCustomer && !scopeCustomerId) setScopeCustomerId(siteCustomer);
  }, [siteCustomer, scopeCustomerId]);

  const channels = useQuery({ queryKey: ["channels"], queryFn: api.listChannels });
  const customers = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    enabled: scopeType === "customer" || scopeType === "site",
  });
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices, enabled: scopeType === "device" });

  // Ignored overrides of rules the pack no longer has.
  const staleRules = useMemo(
    () => Object.keys(assignment?.overrides ?? {}).filter((r) => pack && !pack.rules.some((x) => x.id === r)),
    [assignment, pack],
  );

  const mut = useMutation({
    mutationFn: async (body: api.PackAssignmentBody) => {
      if (isEditing) await api.updatePackAssignment(assignment!.id, body);
      else await api.createPackAssignment(body);
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["pack-assignments"] });
      void qc.invalidateQueries({ queryKey: ["pack-assignment"] });
      void qc.invalidateQueries({ queryKey: ["packs"] });
      navigate(PACKS_BASE);
    },
    onError: (e) => setErr((e as Error).message),
  });

  function scopeID(): string {
    switch (scopeType) {
      case "customer":
        return scopeCustomerId;
      case "site":
        return scopeSiteId;
      case "device":
        return scopeDeviceId;
      default:
        return "";
    }
  }

  function submit(ev: React.FormEvent) {
    ev.preventDefault();
    setErr("");
    if (!pack) return setErr("Choose a pack");
    const tag = scopeTag.trim().toLowerCase();
    if (scopeType === "tag" && !tag) return setErr("Enter a tag (e.g. server)");
    const id = scopeID();
    if (scopeType !== "tenant" && scopeType !== "tag" && !id) return setErr(`Select a ${scopeType}`);
    const overrides: Record<string, api.RuleOverride> = {};
    for (const r of pack.rules) {
      const d = drafts[r.id];
      if (!d) continue;
      const res = buildEntry(pack, r, d);
      if (res.error) return setErr(res.error);
      if (res.entry) overrides[r.id] = res.entry;
    }
    mut.mutate({
      name: name.trim(),
      pack_id: pack.id,
      scope_type: scopeType,
      scope_id: scopeType === "tenant" || scopeType === "tag" ? undefined : id,
      scope_tag: scopeType === "tag" ? tag : undefined,
      enabled,
      overrides,
      channel_ids: channelIDs,
    });
  }

  const setDraft = (ruleId: string, patch: Partial<RuleDraft>) =>
    setDrafts((prev) => ({ ...prev, [ruleId]: { ...prev[ruleId], ...patch } }));

  return (
    <div>
      <PageHeader
        eyebrow={<Link to={PACKS_BASE}>Monitoring packs</Link>}
        title={isEditing ? `Edit ${assignment!.pack_name || assignment!.pack_id} assignment` : "New assignment"}
        description="Turn a pack on for a scope. Per rule, inherit the setting of a broader assignment (or the pack default), customize it here, or switch it off for this scope."
      />
      <form className="form assignment-form" onSubmit={submit}>
        <div className="card form-card">
          <div className="form-pair">
            <label>
              Pack
              <select value={packId} onChange={(e) => setPackId(e.target.value)} disabled={isEditing} required>
                <option value="">Select…</option>
                {packs.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.parent === "os" && p.kind !== "os" ? "  ↳ " : ""}
                    {p.name}
                  </option>
                ))}
              </select>
              {isEditing && <span className="muted field-hint">The pack of an assignment can't change.</span>}
            </label>
            <label>
              <span>
                Name <span className="muted">(optional)</span>
              </span>
              <input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. Servers: tighter disk thresholds" maxLength={120} />
            </label>
          </div>
          {pack?.description && <p className="muted field-hint">{pack.description}</p>}
          <div className="form-pair">
            <label>
              Scope
              <select
                value={scopeType}
                onChange={(e) => {
                  setScopeType(e.target.value as api.AssignmentScopeType);
                  setScopeCustomerId("");
                  setScopeSiteId("");
                  setScopeDeviceId("");
                  setScopeTag("");
                }}
              >
                <option value="tenant">All devices</option>
                <option value="customer">Customer</option>
                <option value="site">Site</option>
                <option value="tag">Tag (e.g. server)</option>
                <option value="device">Device</option>
              </select>
            </label>
            {scopeType === "tag" && (
              <label>
                Tag
                <input value={scopeTag} onChange={(e) => setScopeTag(e.target.value)} placeholder="server" required />
              </label>
            )}
            {(scopeType === "customer" || scopeType === "site") && (
              <label>
                Customer
                <select
                  value={scopeCustomerId}
                  onChange={(e) => {
                    setScopeCustomerId(e.target.value);
                    setScopeSiteId("");
                  }}
                  required
                >
                  <option value="">Select…</option>
                  {(customers.data?.customers ?? []).map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </select>
              </label>
            )}
            {scopeType === "device" && (
              <label>
                Device
                <select value={scopeDeviceId} onChange={(e) => setScopeDeviceId(e.target.value)} required>
                  <option value="">Select…</option>
                  {(devices.data?.devices ?? []).map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.hostname}
                    </option>
                  ))}
                </select>
              </label>
            )}
          </div>
          {scopeType === "site" && scopeCustomerId && (
            <SiteSelect customerId={scopeCustomerId} value={scopeSiteId} onChange={setScopeSiteId} />
          )}
          {scopeType === "tag" && (
            <p className="muted field-hint">
              Applies to every device carrying this tag.
              {pack?.id === "core.agent" && (
                <>
                  {" "}
                  Assign the Agent pack to <code>server</code> so servers alert when they go offline, without alerting
                  on laptops that are switched off.
                </>
              )}
            </p>
          )}
          <label className="inline">
            <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled
          </label>
        </div>

        {pack && (
          <fieldset className="card form-card">
            <legend>Rules</legend>
            {staleRules.length > 0 && (
              <div className="warning">
                Overrides of rules the pack no longer has ({staleRules.join(", ")}) are ignored and dropped on save.
              </div>
            )}
            {pack.rules.map((r) =>
              drafts[r.id] ? (
                <RuleEditor key={r.id} pack={pack} rule={r} draft={drafts[r.id]} onChange={(p) => setDraft(r.id, p)} />
              ) : null,
            )}
          </fieldset>
        )}

        <fieldset className="card form-card">
          <legend>Notify via</legend>
          {(channels.data?.channels ?? []).length === 0 && (
            <p className="muted">
              No notification channels yet: alerts show in the console only. Add channels under{" "}
              <Link to={`${PACKS_BASE}?tab=channels`}>Notification channels</Link>.
            </p>
          )}
          {(channels.data?.channels ?? []).map((ch) => (
            <label key={ch.id} className="inline">
              <input
                type="checkbox"
                checked={channelIDs.includes(ch.id)}
                onChange={(e) =>
                  setChannelIDs((prev) => (e.target.checked ? [...prev, ch.id] : prev.filter((x) => x !== ch.id)))
                }
              />{" "}
              {ch.name} <span className="muted">({ch.type})</span>
            </label>
          ))}
        </fieldset>

        {err && <p className="error">{err}</p>}
        <div className="form-actions">
          <button type="submit" className="primary" disabled={mut.isPending || !canManage}>
            {isEditing ? "Save" : "Create assignment"}
          </button>
          <Link to={PACKS_BASE} className="btn">
            Cancel
          </Link>
        </div>
      </form>
    </div>
  );
}

const MODE_LABEL: Record<Mode, string> = { inherit: "Inherit", custom: "Customize", off: "Off" };

function RuleEditor({
  pack,
  rule,
  draft,
  onChange,
}: {
  pack: api.Pack;
  rule: api.PackRule;
  draft: RuleDraft;
  onChange: (patch: Partial<RuleDraft>) => void;
}) {
  const mon = ruleMonitor(pack, rule);
  const setParam = (k: string, v: unknown) => onChange({ params: { ...draft.params, [k]: v } });
  return (
    <div className={`pack-rule-edit mode-${draft.mode}`}>
      <div className="pack-rule-edit-head">
        <div>
          <strong>{rule.name}</strong>
          <div className="muted field-hint">Pack default: {rule.enabled ? ruleDefaultText(pack, rule) : "off"}</div>
        </div>
        <div className="tabs segmented" role="radiogroup" aria-label={`${rule.name} setting`}>
          {(["inherit", "custom", "off"] as Mode[]).map((m) => (
            <button
              key={m}
              type="button"
              role="radio"
              aria-checked={draft.mode === m}
              className={draft.mode === m ? "tab active" : "tab"}
              onClick={() => onChange({ mode: m })}
            >
              {MODE_LABEL[m]}
            </button>
          ))}
        </div>
      </div>
      {draft.mode === "inherit" && (
        <p className="muted field-hint">Uses the setting of a broader assignment of this pack, else the pack default.</p>
      )}
      {draft.mode === "off" && <p className="muted field-hint">Off for this scope (a narrower assignment can switch it on again).</p>}
      {draft.mode === "custom" && (
        <div className="rule-options">
          {rule.kind === "threshold" && <ThresholdEditor pack={pack} rule={rule} draft={draft} onChange={onChange} />}
          {rule.kind === "threshold" && mon?.instances_label && (
            <ListInput
              label={`Only these ${mon.instances_label.toLowerCase()}s (exact names, empty = all)`}
              value={(draft.params.instances as string[] | undefined) ?? []}
              onChange={(v) => setParam("instances", v)}
              placeholder={mon.instances_label === "Mount" ? "/, /var, C:\\" : "all"}
            />
          )}
          {rule.kind === "builtin" && <EvaluatorParams rule={rule} draft={draft} setParam={setParam} onChange={onChange} />}
        </div>
      )}
      <KnowledgeToggle packId={pack.id} ruleId={rule.id} label="Knowledge" />
    </div>
  );
}

function ThresholdEditor({
  pack,
  rule,
  draft,
  onChange,
}: {
  pack: api.Pack;
  rule: api.PackRule;
  draft: RuleDraft;
  onChange: (patch: Partial<RuleDraft>) => void;
}) {
  const spec = ruleValueSpec(pack, rule);
  const isNum = (spec?.type ?? "number") === "number";
  const op = OPERATOR_TEXT[rule.operator ?? ">="] ?? rule.operator;
  const unit = spec?.format === "duration" ? "s" : (spec?.unit ?? "");
  const hint = (v: string) => (spec?.format === "duration" && v.trim() && Number.isFinite(Number(v)) ? ` = ${fmtSeconds(Number(v))}` : "");
  return (
    <>
      <label>
        <input
          type="checkbox"
          checked={draft.customThresholds}
          onChange={(e) =>
            onChange(
              e.target.checked
                ? { customThresholds: true }
                : { customThresholds: false, warning: tv(rule.warning), critical: tv(rule.critical) },
            )
          }
        />{" "}
        Custom thresholds
      </label>
      <div className="threshold-row">
        {(["warning", "critical"] as const).map((level) => (
          <label key={level} className={`threshold-field level-${level}`}>
            <span className="threshold-level">{level === "warning" ? "Warning" : "Critical"}</span>
            <span className="threshold-input">
              <span className="muted mono">
                {rule.value} {op}
              </span>
              <input
                type={isNum ? "number" : "text"}
                min={rule.min ?? undefined}
                max={rule.max ?? undefined}
                step="any"
                value={draft[level]}
                disabled={!draft.customThresholds}
                placeholder="off"
                onChange={(e) => onChange({ [level]: e.target.value })}
              />
              {unit && <span className="muted">{unit}</span>}
            </span>
            <span className="muted field-hint">{draft[level].trim() ? hint(draft[level]) : "empty = this level never fires"}</span>
          </label>
        ))}
      </div>
    </>
  );
}

function EvaluatorParams({
  rule,
  draft,
  setParam,
  onChange,
}: {
  rule: api.PackRule;
  draft: RuleDraft;
  setParam: (k: string, v: unknown) => void;
  onChange: (patch: Partial<RuleDraft>) => void;
}) {
  const p = draft.params;
  const arr = (k: string) => (Array.isArray(p[k]) ? (p[k] as string[]) : []);
  const sev = (p.severity as string | undefined) ?? "";
  switch (rule.evaluator) {
    case "service_state":
      return (
        <>
          <ListInput
            label="Services that must be running (exact unit or service names)"
            value={arr("services")}
            onChange={(v) => setParam("services", v)}
            placeholder="nginx.service, MSSQLSERVER"
          />
          <SeveritySelect value={sev || "warning"} onChange={(v) => setParam("severity", v)} />
        </>
      );
    case "docker":
      return (
        <>
          <ListInput label="Containers that must be running" value={arr("containers")} onChange={(v) => setParam("containers", v)} placeholder="web, db, worker-*" />
          <ListInput label="Ignore containers" value={arr("ignore")} onChange={(v) => setParam("ignore", v)} placeholder="ci-runner-*" />
          <SeveritySelect value={sev || "warning"} onChange={(v) => setParam("severity", v)} />
        </>
      );
    case "kubernetes":
      return (
        <>
          <ListInput label="Only namespaces" value={arr("namespaces")} onChange={(v) => setParam("namespaces", v)} placeholder="all namespaces" />
          <ListInput label="Ignore namespaces" value={arr("ignore_namespaces")} onChange={(v) => setParam("ignore_namespaces", v)} placeholder="ci, sandbox-*" />
          <label className="inline">
            Alert on pods restarted at least{" "}
            <input
              type="number"
              min={0}
              max={100000}
              style={{ width: "6em" }}
              value={Number(p.restart_threshold) > 0 ? String(p.restart_threshold) : ""}
              onChange={(e) => setParam("restart_threshold", e.target.value.trim() ? Math.max(0, Math.round(Number(e.target.value))) : 0)}
              placeholder="off"
            />{" "}
            times
          </label>
          <SeveritySelect value={sev || "warning"} onChange={(v) => setParam("severity", v)} />
        </>
      );
    case "hardware": {
      const kinds = arr("kinds") as api.HardwareKind[];
      const staleS = Number(p.stale_after_s) || 1800;
      return (
        <>
          <label>
            Alert on components that are
            <select value={p.min_health === "critical" ? "critical" : "warning"} onChange={(e) => setParam("min_health", e.target.value)}>
              <option value="warning">Warning or Critical</option>
              <option value="critical">Critical only</option>
            </select>
          </label>
          <div>
            <span className="muted">Only these kinds (none = all):</span>
            <div className="checkbox-row">
              {api.HARDWARE_KINDS.map((k) => (
                <label key={k.kind}>
                  <input
                    type="checkbox"
                    checked={kinds.includes(k.kind)}
                    onChange={(e) => setParam("kinds", e.target.checked ? [...kinds, k.kind] : kinds.filter((x) => x !== k.kind))}
                  />{" "}
                  {k.label}
                </label>
              ))}
            </div>
          </div>
          <ListInput label="Ignore components" value={arr("ignore")} onChange={(v) => setParam("ignore", v)} placeholder="Temp 3*, PROC 2 DIMM *" />
          <label>
            <input type="checkbox" checked={!!p.iml} onChange={(e) => setParam("iml", e.target.checked)} /> Also alert on
            unrepaired Integrated Management Log entries
          </label>
          <label className="inline">
            Alert when there is no data for{" "}
            <input
              type="number"
              min={5}
              max={1440}
              style={{ width: "6em" }}
              value={String(Math.round(staleS / 60))}
              onChange={(e) => {
                const s = Math.round(Number(e.target.value) * 60);
                setParam("stale_after_s", s === 1800 ? 0 : s);
              }}
            />{" "}
            minutes
          </label>
          <label>
            Severity
            <select value={sev} onChange={(e) => setParam("severity", e.target.value)}>
              <option value="">Follow the component health</option>
              <option value="warning">Always warning</option>
              <option value="critical">Always critical</option>
            </select>
          </label>
        </>
      );
    }
    default:
      return (
        <label>
          Params (JSON, merged over the pack's)
          <textarea rows={5} className="mono" value={draft.paramsJSON} onChange={(e) => onChange({ paramsJSON: e.target.value })} />
        </label>
      );
  }
}

/** Comma- or newline-separated list, edited as text. */
function ListInput({
  label,
  value,
  onChange,
  placeholder,
}: {
  label: string;
  value: string[];
  onChange: (v: string[]) => void;
  placeholder?: string;
}) {
  const [text, setText] = useState(value.join(", "));
  return (
    <label>
      {label}
      <input
        value={text}
        placeholder={placeholder}
        onChange={(e) => {
          setText(e.target.value);
          onChange(
            e.target.value
              .split(/[,\n]/)
              .map((x) => x.trim())
              .filter(Boolean),
          );
        }}
      />
    </label>
  );
}

function SeveritySelect({ value, onChange }: { value: string; onChange: (v: api.Severity) => void }) {
  return (
    <label>
      Severity
      <select value={value} onChange={(e) => onChange(e.target.value as api.Severity)}>
        <option value="warning">warning</option>
        <option value="critical">critical</option>
      </select>
    </label>
  );
}
