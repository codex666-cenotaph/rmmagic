import { useState } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { useAskAI } from "./askAI";
import { Markdown } from "./Markdown";
import { ErrorText } from "./ui";
import { alertTypeLabel } from "./packLabels";

export { alertTypeLabel, humanizeId } from "./packLabels";

// Shared pieces of the monitoring packs UI (docs/PACKS.md): state badges,
// human text for detection, thresholds and overrides, scope names, and the
// knowledge viewer used by the Packs pages, the device health tree, alerts
// and the issue popover.

const STATE_CLASS: Record<string, string> = {
  healthy: "badge-ok",
  warning: "badge-warn",
  critical: "badge-crit",
};

/** State of a pack rule or tree node; unknown = no current data. */
export function StateBadge({ state, title }: { state: api.PackState | ""; title?: string }) {
  return (
    <span className={`badge ${STATE_CLASS[state] ?? ""}`} title={title}>
      {state || "no packs"}
    </span>
  );
}

export const KIND_LABEL: Record<api.PackKind, string> = {
  agent: "Agent",
  os: "Operating system",
  hardware: "Hardware",
  app: "Application",
};

export const SCOPE_LABEL: Record<api.AssignmentScopeType, string> = {
  tenant: "All devices",
  customer: "Customer",
  site: "Site",
  tag: "Tag",
  device: "Device",
};

/** Broad to narrow, as packs.ScopeRank. */
export const SCOPE_RANK: Record<api.AssignmentScopeType, number> = {
  tenant: 0,
  customer: 1,
  site: 2,
  tag: 3,
  device: 4,
};

const OS_NAME: Record<string, string> = { linux: "Linux", windows: "Windows", darwin: "macOS" };

/** What one detection probe checks, in words. */
export function probeText(p: api.PackProbe): string {
  switch (p.type) {
    case "always":
      return "Every device";
    case "os":
      return `OS is ${(p.os ?? []).map((o) => OS_NAME[o] ?? o).join(" or ")}`;
    case "software":
      return `Discovery finds ${p.name ?? "software"}`;
    case "bmc":
      return "A BMC (iLO) is linked";
    case "service":
      return `Service ${p.name ?? ""} exists`;
    case "file":
      return `File ${p.path ?? ""} exists`;
    case "registry":
      return `Registry ${p.key ?? ""}${p.value ? `\\${p.value}` : ""}${p.match ? ` matches /${p.match}/` : ""}`;
    case "process":
      return `Process ${p.name ?? ""} runs`;
    case "script":
      return "Detection script succeeds";
    case "os_name":
      return `OS name matches /${p.match ?? ""}/`;
    case "chassis":
      return `Chassis is ${(p.chassis ?? []).join(" or ")}`;
    case "device_role":
      return p.role === "server" ? "The device is a server" : "The device is a workstation (end-user computer)";
    default:
      return String((p as { type: string }).type);
  }
}

/** The condition of an automatic tag in words. */
export function tagConditionText(t: api.PackTagGrant): string {
  return t.condition ? detectionText(t.condition) : "the pack's detection is positive";
}

/** The tags a pack grants automatically, as badges (pack lists, import preview). */
export function PackTagBadges({ pack }: { pack: Pick<api.Pack, "tags"> }) {
  const tags = pack.tags ?? [];
  if (tags.length === 0) return null;
  return (
    <span className="tag-row inline">
      {tags.map((t) => (
        <span key={t.tag} className="badge badge-auto" title={`Adds the tag ${t.tag} where ${tagConditionText(t)}`}>
          {t.tag}
          <span className="auto-mark">auto</span>
        </span>
      ))}
    </span>
  );
}

export function detectionText(d: api.PackDetection | null | undefined): string {
  const probes = d?.probes ?? [];
  if (probes.length === 0) return "—";
  return probes.map(probeText).join(d?.match === "all" ? " and " : " or ");
}

const DETECTION_LABEL: Record<api.Detection, string> = {
  positive: "detected",
  negative: "not detected",
  unknown: "not known yet",
};

export function DetectionBadge({ detection }: { detection: api.Detection | null }) {
  if (!detection) return <span className="badge">not evaluated yet</span>;
  return <span className={`badge${detection === "positive" ? " badge-ok" : ""}`}>{DETECTION_LABEL[detection]}</span>;
}

/** Seconds as "5m", "1h30m", "2d". */
export function fmtSeconds(s: number): string {
  if (!Number.isFinite(s)) return String(s);
  if (s < 60) return `${s}s`;
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const parts = [d && `${d}d`, h && `${h}h`, m && `${m}m`].filter(Boolean);
  return parts.join("") || `${s}s`;
}

/** The value spec a threshold rule judges (unit, type, format). */
export function ruleValueSpec(pack: api.Pack, rule: api.PackRule): api.PackValueSpec | undefined {
  const mon = pack.monitors.find((m) => m.id === rule.monitor);
  return (mon?.values ?? []).find((v) => v.name === rule.value);
}

export function ruleMonitor(pack: api.Pack, rule: api.PackRule): api.PackMonitor | undefined {
  return pack.monitors.find((m) => m.id === rule.monitor);
}

export function fmtThreshold(v: api.ThresholdValue, spec?: api.PackValueSpec): string {
  if (typeof v === "string") return `"${v}"`;
  if (spec?.format === "duration") return fmtSeconds(v);
  const unit = spec?.unit ?? "";
  return `${v}${unit === "%" ? "%" : unit ? ` ${unit}` : ""}`;
}

/** "warning ≥ 85%, critical ≥ 95%" (a level that is not set is left out). */
export function thresholdsText(
  rule: api.PackRule,
  t: { warning?: api.ThresholdValue | null; critical?: api.ThresholdValue | null },
  spec?: api.PackValueSpec,
): string {
  const op = OPERATOR_TEXT[rule.operator ?? ">="] ?? rule.operator;
  const parts: string[] = [];
  if (t.warning !== undefined && t.warning !== null) parts.push(`warning ${op} ${fmtThreshold(t.warning, spec)}`);
  if (t.critical !== undefined && t.critical !== null) parts.push(`critical ${op} ${fmtThreshold(t.critical, spec)}`);
  return parts.length ? parts.join(", ") : "no thresholds (never fires)";
}

export const OPERATOR_TEXT: Record<string, string> = {
  ">=": "≥",
  ">": ">",
  "<=": "≤",
  "<": "<",
  "==": "=",
  "!=": "≠",
};

const list = (v: unknown): string[] => (Array.isArray(v) ? v.map(String) : []);

/** Params of a rule in words (built-in evaluators, instance filters). */
export function paramsText(rule: api.PackRule, params: Record<string, unknown> | null | undefined, instancesLabel?: string | null): string {
  const p = params ?? {};
  const parts: string[] = [];
  const sev = p.severity ? String(p.severity) : "";
  switch (rule.evaluator) {
    case "service_state": {
      const s = list(p.services);
      parts.push(s.length ? `services ${s.join(", ")}` : "no services listed");
      parts.push(sev || "warning");
      break;
    }
    case "docker": {
      const c = list(p.containers);
      const i = list(p.ignore);
      if (c.length) parts.push(`must run: ${c.join(", ")}`);
      if (i.length) parts.push(`ignoring ${i.join(", ")}`);
      parts.push(sev || "warning");
      break;
    }
    case "kubernetes": {
      const ns = list(p.namespaces);
      const ig = list(p.ignore_namespaces);
      if (ns.length) parts.push(`namespaces ${ns.join(", ")}`);
      if (ig.length) parts.push(`ignoring ${ig.join(", ")}`);
      if (Number(p.restart_threshold) > 0) parts.push(`restarts ≥ ${p.restart_threshold}`);
      parts.push(sev || "warning");
      break;
    }
    case "hardware": {
      parts.push(`components ${p.min_health === "critical" ? "critical" : "warning or worse"}`);
      const kinds = list(p.kinds);
      if (kinds.length) parts.push(kinds.map((k) => api.HARDWARE_KINDS.find((x) => x.kind === k)?.label ?? k).join(", "));
      const ig = list(p.ignore);
      if (ig.length) parts.push(`ignoring ${ig.join(", ")}`);
      if (p.iml) parts.push("IML entries");
      parts.push(`no data for ${Math.round((Number(p.stale_after_s) || 1800) / 60)} min`);
      parts.push(sev || "severity by component health");
      break;
    }
    default: {
      const inst = list(p.instances);
      if (inst.length) parts.push(`only ${(instancesLabel ?? "instance").toLowerCase()}s ${inst.join(", ")}`);
      for (const [k, v] of Object.entries(p)) {
        if (k === "instances") continue;
        parts.push(`${k}: ${JSON.stringify(v)}`);
      }
    }
  }
  return parts.join("; ");
}

/** What a rule does with the pack's defaults. */
export function ruleDefaultText(pack: api.Pack, rule: api.PackRule): string {
  const mon = ruleMonitor(pack, rule);
  if (rule.kind === "threshold") {
    const t = thresholdsText(rule, { warning: rule.warning, critical: rule.critical }, ruleValueSpec(pack, rule));
    const p = paramsText(rule, rule.params, mon?.instances_label);
    return p ? `${t}; ${p}` : t;
  }
  return paramsText(rule, rule.params, mon?.instances_label);
}

/** What an assignment's override entry does to a rule, in words. */
export function overrideText(pack: api.Pack, rule: api.PackRule, ov: api.RuleOverride): string {
  const enabled = ov.enabled ?? rule.enabled;
  if (!enabled) return "off";
  const mon = ruleMonitor(pack, rule);
  const parts: string[] = [];
  if (rule.kind === "threshold") {
    const t = ov.thresholds ?? { warning: rule.warning ?? undefined, critical: rule.critical ?? undefined };
    parts.push(thresholdsText(rule, t, ruleValueSpec(pack, rule)));
  }
  const params = ov.params ? mergeParams(rule.params, ov.params) : rule.params;
  const p = paramsText(rule, params, mon?.instances_label);
  if (p) parts.push(p);
  if (!ov.thresholds && !ov.params) parts.push("(pack defaults)");
  return parts.join("; ");
}

/** Shallow merge of override params over the pack's (null = evaluator default). */
export function mergeParams(base: Record<string, unknown> | null | undefined, over: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = { ...(base ?? {}) };
  for (const [k, v] of Object.entries(over)) {
    if (v === null) delete out[k];
    else out[k] = v;
  }
  return out;
}

/** Pack and rule of an alert, for tables: "Disks", "Disk usage", "/var". */
export function AlertRuleCell({ alert }: { alert: api.Alert }) {
  if (alert.rule_type === "cloud_vip" || !alert.pack_id) {
    return <span className="muted">{alertTypeLabel(alert)}</span>;
  }
  return (
    <span className="alert-rule">
      <span>{alert.rule_name ?? alert.rule_id}</span>
      <span className="muted">
        {alert.pack_name ?? alert.pack_id}
        {alert.instance ? ` · ${alert.instance}` : ""}
      </span>
    </span>
  );
}

/** data-ai-context for an alert row: what the assistant can look up. */
export function alertAIContext(a: api.Alert): string {
  const rule = a.pack_id ? `${a.pack_name ?? a.pack_id} / ${a.rule_name ?? a.rule_id}${a.instance ? ` (${a.instance})` : ""}` : alertTypeLabel(a);
  return `alert "${rule}" (alert id ${a.id}; read its knowledge with get_alert_knowledge first) on device ${a.hostname} (device id ${a.device_id})`;
}

// ---- knowledge ----

/** Knowledge markdown in an inset box, or a note when the pack has none. */
export function KnowledgeBox({ markdown }: { markdown: string }) {
  if (!markdown.trim()) return <p className="muted knowledge-empty">The pack has no knowledge for this rule.</p>;
  return (
    <div className="knowledge-box">
      <Markdown text={markdown} />
    </div>
  );
}

/** Knowledge of the rule behind an alert, with "Ask AI" when available. */
export function AlertKnowledge({
  alert,
  onAsked,
}: {
  alert: Pick<api.Alert, "id" | "hostname" | "device_id" | "message" | "severity">;
  /** Called after the question went to the assistant (close a dialog). */
  onAsked?: () => void;
}) {
  const ask = useAskAI();
  const q = useQuery({
    queryKey: ["alert-knowledge", alert.id],
    queryFn: () => api.getAlertKnowledge(alert.id),
    staleTime: 5 * 60_000,
  });
  if (q.isLoading) return <p className="muted">Loading knowledge…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const k = q.data!;
  return (
    <div className="knowledge">
      {k.pack_name && (
        <div className="knowledge-src muted">
          {k.pack_name}
          {k.pack_version ? ` ${k.pack_version}` : ""} · {k.rule_name ?? k.rule_id}
        </div>
      )}
      <KnowledgeBox markdown={k.knowledge} />
      {ask && (
        <div className="row-actions">
          <button
            type="button"
            className="primary"
            onClick={() => {
              ask(alertPrompt(alert));
              onAsked?.();
            }}
          >
            ✦ Ask AI
          </button>
        </div>
      )}
    </div>
  );
}

export function alertPrompt(a: Pick<api.Alert, "id" | "hostname" | "device_id" | "message" | "severity">): string {
  return [
    `Help me handle this ${a.severity} alert on ${a.hostname}: "${a.message}".`,
    `Alert id ${a.id}, device id ${a.device_id}.`,
    "Read the alert's knowledge (get_alert_knowledge) first and follow it. Check what you can with your tools (device health, stats, services, software, job output) instead of guessing, tell me the cause and the fix step by step, and say which steps you could not check.",
  ].join("\n");
}

/** Knowledge of one rule of a pack (loaded with the pack's knowledge). */
export function RuleKnowledge({ packId, ruleId }: { packId: string; ruleId: string }) {
  const q = usePackKnowledge(packId);
  if (q.isLoading) return <p className="muted">Loading knowledge…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const r = q.data?.rules.find((x) => x.rule_id === ruleId);
  return <KnowledgeBox markdown={r?.knowledge ?? ""} />;
}

export function usePackKnowledge(packId: string, enabled = true) {
  return useQuery({
    queryKey: ["pack-knowledge", packId],
    queryFn: () => api.getPackKnowledge(packId),
    staleTime: 5 * 60_000,
    enabled,
  });
}

/** A "What to do" toggle that reveals a rule's knowledge. */
export function KnowledgeToggle({ packId, ruleId, label = "What to do" }: { packId: string; ruleId: string; label?: string }) {
  const { can } = useAuth();
  const [open, setOpen] = useState(false);
  if (!can("alerts.read")) return null;
  return (
    <>
      <button type="button" className="link-btn knowledge-toggle" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        {open ? "Hide" : label}
      </button>
      {open && (
        <div className="knowledge-inline">
          <RuleKnowledge packId={packId} ruleId={ruleId} />
        </div>
      )}
    </>
  );
}

// ---- scope names ----

/**
 * Names for assignment scopes: customers, sites (of every customer that has
 * a site-scoped assignment) and devices, loaded only as needed.
 */
export function useScopeNames(scopes: { scope_type: api.AssignmentScopeType; scope_id: string | null }[]) {
  const needCustomers = scopes.some((s) => s.scope_type === "customer" || s.scope_type === "site");
  const needSites = scopes.some((s) => s.scope_type === "site");
  const needDevices = scopes.some((s) => s.scope_type === "device");
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers, enabled: needCustomers });
  // All devices: an assignment may still name a decommissioned one.
  const devices = useQuery({ queryKey: ["devices", "all"], queryFn: api.listAllDevices, enabled: needDevices });
  const siteLists = useQueries({
    queries: (needSites ? (customers.data?.customers ?? []) : []).map((c) => ({
      queryKey: ["sites", c.id],
      queryFn: () => api.listSites(c.id),
    })),
  });
  const customerName = new Map((customers.data?.customers ?? []).map((c) => [c.id, c.name]));
  const site = new Map<string, { name: string; customer_id: string }>();
  for (const q of siteLists) for (const s of q.data?.sites ?? []) site.set(s.id, { name: s.name, customer_id: s.customer_id });
  const deviceName = new Map((devices.data?.devices ?? []).map((d) => [d.id, d.hostname]));

  return {
    /** "All devices", "Customer Acme", "Site Acme / HQ", "Tag server", "Device web-1". */
    label(s: { scope_type: api.AssignmentScopeType; scope_id: string | null; scope_tag: string | null }): string {
      switch (s.scope_type) {
        case "tenant":
          return "All devices";
        case "customer":
          return `Customer ${customerName.get(s.scope_id ?? "") ?? "…"}`;
        case "site": {
          const st = site.get(s.scope_id ?? "");
          return st ? `Site ${customerName.get(st.customer_id) ?? "…"} / ${st.name}` : "Site …";
        }
        case "tag":
          return `Tag ${s.scope_tag ?? ""}`;
        case "device":
          return `Device ${deviceName.get(s.scope_id ?? "") ?? "…"}`;
        default:
          return s.scope_type;
      }
    },
    siteCustomer: (siteId: string) => site.get(siteId)?.customer_id ?? "",
  };
}
