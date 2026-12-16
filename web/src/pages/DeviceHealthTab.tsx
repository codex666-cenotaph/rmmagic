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
import { CHART, StateSecondsBar, StateTimeline, TimeSeriesChart } from "../components/charts";
import { valueFormatter, valueLabel } from "../reports/packReport";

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
  // What the agent reported for packs it runs (detection reasons, script runs).
  const agentResults = useQuery({
    queryKey: ["device-pack-results", device.id],
    queryFn: () => api.getDevicePackResults(device.id),
    refetchInterval: 30_000,
  });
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
          {h.away && <span className="badge badge-offline">offline</span>}
          {h.tree_state && <StateBadge state={h.tree_state} />}
          <span className="muted">
            {h.away
              ? `Last known, as of ${fmtRelative(h.away.as_of)}`
              : h.evaluated_at
                ? `Evaluated ${fmtRelative(h.evaluated_at)}`
                : "Not evaluated yet"}
          </span>
          {canPolicies && (
            <Link className="btn btn-sm card-header-link" to="/packs">
              Assignments
            </Link>
          )}
        </div>
        {h.away && (
          <div className="offline-banner" role="status">
            <span className="badge badge-offline">offline</span>
            <span>
              {device.online ? (
                <>Back online; refreshing. Showing the health as of {fmtRelative(h.away.as_of)} until fresh data arrives.</>
              ) : (
                <>
                  Offline since {fmtRelative(h.away.since)} ({new Date(h.away.since).toLocaleString()}). This device is
                  allowed to be offline (it does not run the Agent pack's offline rule), so it keeps its{" "}
                  <strong>last known health, as of {fmtRelative(h.away.as_of)}</strong>. Open alerts stay as they are
                  until it reports again; the Agent pack's "Not seen for weeks" rule is evaluated live.
                </>
              )}
            </span>
          </div>
        )}
        {packNodes.length === 0 ? (
          <p className="muted">
            No monitoring packs apply to this device{h.tree ? "" : " yet"}. Packs run where an assignment covers the
            device and the pack detects its subject (see Applied packs below).
          </p>
        ) : (
          <ul className="health-tree" role="tree" aria-label={`Health of ${device.hostname}`}>
            {packNodes.map((n) => (
              <TreeNode key={n.id} node={n} depth={0} device={device} agent={agentResults.data} />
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
          agent={agentResults.data}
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
  agent,
}: {
  node: api.HealthNode;
  depth: number;
  device: api.Device;
  agent?: api.DevicePackResults;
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
  // Script monitors the agent runs for this pack (current digest only).
  const scriptRuns =
    node.kind === "pack" ? (agent?.monitors ?? []).filter((m) => m.pack_id === packId && m.current) : [];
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
                  deviceId={device.id}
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
          {scriptRuns.length > 0 && (
            <ul className="ht-rules ht-scripts">
              {scriptRuns.map((m) => (
                <ScriptRunLine key={m.monitor_id} run={m} deviceId={device.id} />
              ))}
            </ul>
          )}
        </div>
      </div>
      {(subPacks.length > 0 || (open && instances.length > 0)) && (
        <ul className="ht-children" role="group">
          {subPacks.map((c) => (
            <TreeNode key={c.id} node={c} depth={depth + 1} device={device} agent={agent} />
          ))}
          {open &&
            instances.map((c) => <TreeNode key={c.id} node={c} depth={depth + 1} device={device} agent={agent} />)}
        </ul>
      )}
    </li>
  );
}

function RuleLine({
  deviceId,
  result,
  name,
  showState,
  knowledge,
}: {
  deviceId: string;
  result: api.RuleResult;
  name: string;
  showState: boolean;
  knowledge: boolean;
}) {
  const [history, setHistory] = useState(false);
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
      <button type="button" className="link-btn knowledge-toggle" aria-expanded={history} onClick={() => setHistory((h) => !h)}>
        {history ? "Hide history" : "History"}
      </button>
      {knowledge && <KnowledgeToggle packId={result.pack_id} ruleId={result.rule_id} />}
      {history && <RuleHistoryPanel deviceId={deviceId} result={result} name={name} />}
    </li>
  );
}

const HISTORY_RANGES: { id: string; label: string; days: number }[] = [
  { id: "1", label: "24 hours", days: 1 },
  { id: "7", label: "7 days", days: 7 },
  { id: "30", label: "30 days", days: 30 },
];

/** A rule's recent history on the device: state timeline and, for numeric
 *  threshold rules, the value per bucket with its thresholds. */
function RuleHistoryPanel({ deviceId, result, name }: { deviceId: string; result: api.RuleResult; name: string }) {
  const [days, setDays] = useState(7);
  // Rounded to the minute so the query key is stable between renders.
  const to = Math.ceil(Date.now() / 60_000) * 60_000;
  const from = to - days * 86_400_000;
  const q = useQuery({
    queryKey: ["rule-history", deviceId, result.pack_id, result.rule_id, result.instance ?? "", days],
    queryFn: () =>
      api.getRuleHistory(deviceId, {
        pack_id: result.pack_id,
        rule_id: result.rule_id,
        instance: result.instance || undefined,
        from: new Date(from).toISOString(),
        to: new Date(to).toISOString(),
      }),
    staleTime: 60_000,
  });
  const h = q.data;
  const s = h?.series;
  const fmt = s ? valueFormatter(s.unit, s.format) : (v: number) => String(v);
  return (
    <div className="rule-history" data-rule-history={`${result.pack_id}/${result.rule_id}${result.instance ? `:${result.instance}` : ""}`}>
      <div className="rule-history-head">
        <strong>
          {name}
          {result.instance ? ` · ${result.instance}` : ""}
        </strong>
        <div className="seg-control" role="group" aria-label="History range">
          {HISTORY_RANGES.map((r) => (
            <button key={r.id} type="button" className={days === r.days ? "active" : ""} aria-pressed={days === r.days} onClick={() => setDays(r.days)}>
              {r.label}
            </button>
          ))}
        </div>
      </div>
      {q.isLoading && <p className="muted">Loading history…</p>}
      <ErrorText error={q.error} />
      {h && (
        <>
          <StateTimeline intervals={h.intervals} from={new Date(h.from).getTime()} to={Math.min(new Date(h.to).getTime(), Date.now())} />
          <StateSecondsBar seconds={h.seconds} height={0} showLegend />
          {s && (
            <div className="rule-history-chart">
              <TimeSeriesChart
                from={new Date(h.from).getTime()}
                to={Math.min(new Date(h.to).getTime(), Date.now())}
                bucketS={s.bucket_s}
                fmt={fmt}
                yMax={s.unit === "%" ? 100 : undefined}
                warning={s.warning}
                critical={s.critical}
                height={190}
                width={1140}
                emptyText="No values recorded in this range yet"
                lines={[
                  {
                    label: `${valueLabel(s.value)} (average)`,
                    color: CHART.accent,
                    band: true,
                    points: s.points.map((p) => ({ t: new Date(p.t).getTime(), min: p.min, avg: p.avg, max: p.max })),
                  },
                ]}
              />
            </div>
          )}
          {h.changes.length > 0 && (
            <p className="muted cell-sub">
              {h.changes.length} state change{h.changes.length === 1 ? "" : "s"}; last{" "}
              {fmtRelative(h.changes[h.changes.length - 1].at)} ({h.changes[h.changes.length - 1].from} → {h.changes[h.changes.length - 1].to}).
            </p>
          )}
        </>
      )}
    </div>
  );
}

/** runSummary: "exit 0", "exit code 2", "timed out", ... in a few words. */
function runSummary(m: api.PackMonitorResult): string {
  if (m.timed_out) return "timed out";
  if (m.exit_code === null) return "could not run";
  return `exit ${m.exit_code}`;
}

// ScriptRunLine: the last run of one script monitor of a pack — what the
// agent sent and how the server judged it — with the raw output on demand.
function ScriptRunLine({ run, deviceId }: { run: api.PackMonitorResult; deviceId: string }) {
  const { can } = useAuth();
  const [open, setOpen] = useState(false);
  const output = useQuery({
    queryKey: ["device-pack-output", deviceId, run.pack_id, run.monitor_id, run.finished_at],
    queryFn: () => api.getDevicePackResultOutput(deviceId, run.pack_id, run.monitor_id),
    enabled: open,
  });
  const failed = run.error !== "";
  return (
    <li
      className="ht-rule ht-script"
      data-ai-context={`script monitor "${run.monitor_name}" of pack ${run.pack_id}: last run ${runSummary(run)}${failed ? `, failed: ${run.error}` : ""}`}
    >
      <span className={`badge${failed || run.stale ? " badge-warn" : " badge-ok"}`}>
        {failed ? "failed" : run.stale ? "stale" : "ran"}
      </span>
      <span className="ht-rule-name">Script: {run.monitor_name}</span>
      <span className="ht-rule-msg muted">
        {runSummary(run)} · {fmtRelative(run.finished_at)}
        {failed && <> · {run.error}</>}
        {run.truncated && " · output truncated"}
      </span>
      {can("scripts.read") && (
        <button type="button" className="link-btn knowledge-toggle" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
          {open ? "Hide output" : "Output"}
        </button>
      )}
      {open && (
        <div className="knowledge-inline">
          {output.isLoading && <p className="muted">Loading…</p>}
          <ErrorText error={output.error} />
          {output.data && (
            <>
              <div className="muted cell-sub">
                stdout ({output.data.stdout.length} bytes{output.data.truncated ? ", truncated" : ""}), finished{" "}
                {fmtTime(output.data.finished_at)}
              </div>
              <pre className="output-pre script-run-output">{output.data.stdout || "(empty)"}</pre>
              {output.data.stderr && (
                <>
                  <div className="muted cell-sub">stderr</div>
                  <pre className="output-pre script-run-output">{output.data.stderr}</pre>
                </>
              )}
            </>
          )}
        </div>
      )}
    </li>
  );
}

const AGENT_STATUS_LABEL: Record<NonNullable<api.EffectivePack["agent_status"]>, string> = {
  delivered: "agent runs it",
  not_delivered: "not on the agent",
  not_fetched: "agent too old",
};

function AppliedPacks({
  effective,
  packs,
  assignments,
  agent,
  error,
  loading,
}: {
  effective: api.EffectivePack[] | undefined;
  packs: api.Pack[];
  assignments: api.PackAssignment[];
  agent?: api.DevicePackResults;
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
                    {p.agent_status && (
                      <div className="cell-sub">
                        <span
                          className={`badge${p.agent_status === "delivered" ? "" : " badge-warn"}`}
                          title={p.agent_reason ?? undefined}
                        >
                          {AGENT_STATUS_LABEL[p.agent_status]}
                        </span>
                        {p.agent_reason && <div className="muted cell-sub">{p.agent_reason}</div>}
                      </div>
                    )}
                    {(agent?.detections ?? [])
                      .filter((d) => d.pack_id === p.pack_id && d.current)
                      .map((d) => (
                        <div key={d.probe_index} className="muted cell-sub" data-probe-index={d.probe_index}>
                          {d.probe_type || "probe"} #{d.probe_index}: {d.state}
                          {d.reason ? ` — ${d.reason}` : ""}
                        </div>
                      ))}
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
