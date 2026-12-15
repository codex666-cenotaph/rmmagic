// Plain labels for pack rules and alerts, without React: shared by the
// dashboard (components/packs.tsx) and the report exports (reports/).

/** "Disk usage" for a rule id of a known pack, else a readable id. */
export function humanizeId(id: string): string {
  const s = id.replace(/[_-]+/g, " ").trim();
  return s.charAt(0).toUpperCase() + s.slice(1);
}

// Short labels of the built-in rules for reports ("Alerts by type"); the
// rule types the policies used, mapped to their packs.
const CORE_RULE_LABEL: Record<string, string> = {
  "core.cpu/usage": "High CPU",
  "core.memory/usage": "High memory",
  "core.disk/usage": "Disk space",
  "core.agent/offline": "Device offline",
  "core.os/service_down": "Service down",
  "core.docker/health": "Docker",
  "core.kubernetes/health": "Kubernetes",
  "core.hardware/health": "Hardware",
};

/** A short type label for an alert: built-in rule, pack/rule names or ids. */
export function alertTypeLabel(a: {
  rule_type: string;
  pack_id?: string | null;
  rule_id?: string | null;
  pack_name?: string | null;
  rule_name?: string | null;
}): string {
  if (a.rule_type === "cloud_vip") return "Cloud VIP";
  if (a.pack_id && a.rule_id) {
    const core = CORE_RULE_LABEL[`${a.pack_id}/${a.rule_id}`];
    if (core) return core;
    if (a.pack_name || a.rule_name) return [a.pack_name, a.rule_name].filter(Boolean).join(" / ");
    return `${a.pack_id} / ${a.rule_id}`;
  }
  return humanizeId(a.rule_type);
}

