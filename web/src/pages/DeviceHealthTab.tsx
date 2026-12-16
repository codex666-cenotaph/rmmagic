import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, fmtRelative, fmtTime, HealthBadge } from "../components/ui";
import {
  DetectionBadge,
  humanizeId,
  KnowledgeToggle,
  paramsText,
  SCOPE_LABEL,
  StateBadge,
  thresholdsText,
  ruleMonitor,
  ruleValueSpec,
} from "../components/packs";

// DeviceHealthTab: the device's monitoring-pack health tree (Device →
// Agent, OS (→ apps), CPU, Memory, Disks, Hardware → instances) with each
// rule's state, message and knowledge; the script health checks; and which
// packs apply to the device and why.
export function DeviceHealthTab({ device }: { device: api.Device }) {
  const { can } = useAuth();
  const canPolicies = can("policies.read");
  const health = useQuery({
    queryKey: ["device-health", device.id],
    queryFn: () => api.getDeviceHealth(device.id),
    refetchInterval: 30_000,
  });
  const effective = useQuery({
    queryKey: ["device-effective-packs", device.id],
    queryFn: () => api.getEffectivePacks(device.id),
    enabled: canPolicies,
  });
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks, enabled: canPolicies });
  // Names of the assignments rules run under when nobody overrides them.
  const assignments = useQuery({
    queryKey: ["pack-assignments"],
    queryFn: () => api.listPackAssignments(),
    enabled: canPolicies,
  });

  if (health.isLoading) return <p>Loading health…</p>;
  if (health.error) return <ErrorText error={health.error} />;
  const h = health.data!;

  const packNodes = h.tree?.children ?? [];
  const checks = h.checks ?? [];

  return (
    <div className="device-health">
      <div className="card health-tree-card">
        <div className="card-header">
          <strong>Monitoring packs</strong>
          {h.tree_state && <StateBadge state={h.tree_state} />}
          <span className="muted">
            {h.evaluated_at ? `Evaluated ${fmtRelative(h.evaluated_at)}` : "Not evaluated yet"}
          </span>
          {canPolicies && (
            <Link className="btn btn-sm card-header-link" to="/packs">
              Assignments
            </Link>
          )}
        </div>
        {packNodes.length === 0 ? (
          <p className="muted">
            No monitoring packs apply to this device{h.tree ? "" : " yet"}. Packs run where an assignment covers the
            device and the pack detects its subject (see Applied packs below).
          </p>
        ) : (
          <ul className="health-tree" role="tree" aria-label={`Health of ${device.hostname}`}>
            {packNodes.map((n) => (
              <TreeNode key={n.id} node={n} depth={0} device={device} />
            ))}
          </ul>
        )}
      </div>

      <div className="card table-card">
        <div className="card-header table-card-header">
          <strong>Script health checks</strong>
          <span className="muted">From schedules with a check type; they count toward the device health.</span>
        </div>
        {checks.length === 0 ? (
          <p className="muted table-card-empty">No health checks have reported for this device yet.</p>
        ) : (
          <table className="data">
            <thead>
              <tr>
                <th>Check</th>
                <th>Status</th>
                <th>Detail</th>
                <th>Last checked</th>
              </tr>
            </thead>
            <tbody>
              {checks.map((c) => (
                <tr key={c.schedule_id} data-ai-context={`health check "${c.name}" (schedule id ${c.schedule_id})`}>
                  <td>{c.name}</td>
                  <td>
                    <HealthBadge status={c.status} />
                  </td>
                  <td className="muted">{c.message || "—"}</td>
                  <td className="muted">{fmtTime(c.checked_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {canPolicies && (
        <AppliedPacks
          effective={effective.data?.packs}
          packs={packs.data?.packs ?? []}
          assignments={assignments.data?.assignments ?? []}
          error={effective.error}
          loading={effective.isLoading}
        />
      )}
    </div>
  );
}

const hasProblem = (n: api.HealthNode) => n.state !== "healthy";

function TreeNode({
  node,
  depth,
  device,
}: {
  node: api.HealthNode;
  depth: number;
  device: api.Device;
}) {
  const children = node.children ?? [];
  const instances = children.filter((c) => c.kind === "instance");
  const subPacks = children.filter((c) => c.kind !== "instance");
  // Instances open when few or something is wrong; app packs always show.
  const [open, setOpen] = useState(() => instances.length <= 6 || instances.some(hasProblem));
  const rules = node.rules ?? [];
  const packId = node.pack_id ?? node.id;
  const isInstance = node.kind === "instance";
  const singleRule = rules.length === 1 ? rules[0] : null;

  const healthyInst = instances.filter((c) => c.state === "healthy").length;
  const label = instances[0]?.label?.toLowerCase() ?? "instance";

  return (
    <li role="treeitem" aria-expanded={instances.length ? open : undefined} className={`ht-node ht-${node.kind}`}>
      <div
        className="ht-row"
        data-pack-rule={singleRule ? `${packId}/${singleRule.rule_id}` : undefined}
        data-ai-context={`${isInstance ? `${node.label ?? "instance"} "${node.name}" of ` : ""}monitoring pack ${packId} on device ${device.hostname} (device id ${device.id})`}
      >
        {instances.length > 0 ? (
          <button
            type="button"
            className="ht-toggle"
            aria-label={open ? `Collapse ${node.name}` : `Expand ${node.name}`}
            onClick={() => setOpen((o) => !o)}
          >
            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" style={{ transform: open ? "rotate(90deg)" : undefined }}>
              <path d="m9 6 6 6-6 6" />
            </svg>
          </button>
        ) : (
          <span className="ht-toggle" aria-hidden="true" />
        )}
        <span className="ht-state">
          <StateBadge state={node.state} />
        </span>
        <div className="ht-main">
          <div className="ht-title">
            {isInstance && node.label && <span className="ht-label">{node.label}</span>}
            <span className={isInstance ? "ht-name mono" : "ht-name"}>{node.name}</span>
            {instances.length > 0 && !open && (
              <span className="muted ht-count">
                {instances.length} {label}
                {instances.length === 1 ? "" : "s"}
                {healthyInst === instances.length ? ", all healthy" : `, ${instances.length - healthyInst} not healthy`}
              </span>
            )}
          </div>
          {rules.length > 0 && (
            <ul className="ht-rules">
              {rules.map((r) => (
                <RuleLine
                  key={`${r.rule_id}:${r.instance ?? ""}`}
                  result={r}
                  // Every rule result carries its rule's name (PACKS.md "Health tree").
                  name={r.rule_name || humanizeId(r.rule_id)}
                  showState={rules.length > 1}
                  // Knowledge on every pack-level rule; on instances only where something is wrong.
                  knowledge={!isInstance || r.state !== "healthy"}
                />
              ))}
            </ul>
          )}
        </div>
      </div>
      {(subPacks.length > 0 || (open && instances.length > 0)) && (
        <ul className="ht-children" role="group">
          {subPacks.map((c) => (
            <TreeNode key={c.id} node={c} depth={depth + 1} device={device} />
          ))}
          {open &&
            instances.map((c) => <TreeNode key={c.id} node={c} depth={depth + 1} device={device} />)}
        </ul>
      )}
    </li>
  );
}

function RuleLine({
  result,
  name,
  showState,
  knowledge,
}: {
  result: api.RuleResult;
  name: string;
  showState: boolean;
  knowledge: boolean;
}) {
  return (
    <li
      className="ht-rule"
      data-pack-rule={`${result.pack_id}/${result.rule_id}`}
      data-ai-context={`rule "${name}" (${result.pack_id}/${result.rule_id})${result.instance ? ` instance "${result.instance}"` : ""}: ${result.state}${result.message ? `, "${result.message}"` : ""}`}
    >
      {showState && <StateBadge state={result.state} />}
      <span className="ht-rule-name">{name}</span>
      <span className="ht-rule-msg">
        {result.message || (result.state === "healthy" ? "OK" : "—")}
        {!result.evaluated && result.state === "unknown" && !result.message && " (no current data)"}
      </span>
      {knowledge && <KnowledgeToggle packId={result.pack_id} ruleId={result.rule_id} />}
    </li>
  );
}

function AppliedPacks({
  effective,
  packs,
  assignments,
  error,
  loading,
}: {
  effective: api.EffectivePack[] | undefined;
  packs: api.Pack[];
  assignments: api.PackAssignment[];
  error: unknown;
  loading: boolean;
}) {
  const packById = new Map(packs.map((p) => [p.id, p]));
  const assignmentName = new Map(assignments.map((a) => [a.id, a.name || a.pack_name]));
  const list = effective ?? [];
  return (
    <div className="card table-card">
      <div className="card-header table-card-header">
        <strong>Applied packs</strong>
        <span className="muted">
          Packs whose assignments cover this device, the setting each rule runs with and where it comes from.
        </span>
      </div>
      <ErrorText error={error} />
      {loading && <p className="muted table-card-empty">Loading…</p>}
      {!loading && list.length === 0 && !error && (
        <p className="muted table-card-empty">
          No pack is assigned to this device. Assign packs on <Link to="/packs">Monitoring packs</Link>.
        </p>
      )}
      {list.length > 0 && (
        <table className="data">
          <thead>
            <tr>
              <th>Pack</th>
              <th>Detection</th>
              <th>Rules</th>
            </tr>
          </thead>
          <tbody>
            {list.map((p) => {
              const pack = packById.get(p.pack_id);
              return (
                <tr key={p.pack_id}>
                  <td>
                    <Link to={`/packs/${p.pack_id}`}>{p.pack_name}</Link>
                  </td>
                  <td>
                    <DetectionBadge detection={p.detection} />
                  </td>
                  <td>
                    <ul className="applied-rules">
                      {p.rules.map((r) => {
                        const rule = pack?.rules.find((x) => x.id === r.rule_id);
                        const mon = pack && rule ? ruleMonitor(pack, rule) : undefined;
                        const setting =
                          rule && r.kind === "threshold" && r.thresholds
                            ? [
                                thresholdsText(rule, r.thresholds, pack ? ruleValueSpec(pack, rule) : undefined),
                                paramsText(rule, r.params, mon?.instances_label),
                              ]
                                .filter(Boolean)
                                .join("; ")
                            : rule
                              ? paramsText(rule, r.params, mon?.instances_label)
                              : "";
                        return (
                          <li key={r.rule_id}>
                            <strong>{r.name}</strong>
                            {setting && <span className="muted"> — {setting}</span>}
                            <div className="muted cell-sub">
                              {r.assignment_name ? (
                                <>
                                  from{" "}
                                  <Link to={`/packs/assignments/${r.assignment_id}`}>{r.assignment_name}</Link>
                                  {r.scope_type ? ` (${SCOPE_LABEL[r.scope_type].toLowerCase()} scope)` : ""}
                                </>
                              ) : (
                                <>
                                  pack defaults, assigned by{" "}
                                  <Link to={`/packs/assignments/${r.assignment_id}`}>
                                    {assignmentName.get(r.assignment_id) || "an assignment"}
                                  </Link>
                                </>
                              )}
                            </div>
                            {r.error && <div className="error cell-sub">Held: {r.error}</div>}
                          </li>
                        );
                      })}
                    </ul>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </div>
  );
}
