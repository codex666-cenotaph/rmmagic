import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { EmptyState, ErrorText, fmtRelative, PageHeader, SectionHeader } from "../components/ui";
import { DownloadIcon } from "../components/icons";
import {
  KIND_LABEL,
  KnowledgeBox,
  OPERATOR_TEXT,
  paramsText,
  probeText,
  ruleDefaultText,
  ruleMonitor,
  StateBadge,
} from "../components/packs";
import { AssignmentGroups, newAssignmentUrl, PACKS_BASE, SourceBadge } from "./PacksPage";

// PackDetailPage shows one pack: what it detects, its monitors, its rules
// with their defaults and knowledge, where it is assigned and how its rules
// stand across the fleet.
export function PackDetailPage() {
  const { packId = "" } = useParams<{ packId: string }>();
  const { can, hasTenantWide } = useAuth();
  const canManage = hasTenantWide("policies.manage");
  const q = useQuery({ queryKey: ["pack", packId], queryFn: () => api.getPack(packId) });
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks });
  const assignments = useQuery({
    queryKey: ["pack-assignments", packId],
    queryFn: () => api.listPackAssignments(packId),
  });

  if (q.isLoading) return <p>Loading pack…</p>;
  if (q.error) {
    return (
      <div>
        <PageHeader eyebrow={<Link to={`${PACKS_BASE}?tab=catalogue`}>Monitoring packs</Link>} title={packId} />
        <ErrorText error={q.error} />
      </div>
    );
  }
  const pack = q.data!.pack;
  const knowledge = manifestKnowledge(q.data!.manifest);

  return (
    <div>
      <PageHeader
        eyebrow={<Link to={`${PACKS_BASE}?tab=catalogue`}>Monitoring packs</Link>}
        title={pack.name}
        description={pack.description || undefined}
        actions={
          <>
            {/* Imported packs: approve / reject / update / delete go here (later step). */}
            <a className="btn" href={api.packExportUrl(pack.id)} download>
              <DownloadIcon size={14} /> Export
            </a>
            {canManage && (
              <Link className="btn primary" to={newAssignmentUrl({ pack_id: pack.id })}>
                Assign
              </Link>
            )}
          </>
        }
      />

      <div className="card">
        <dl className="meta-grid">
          <div>
            <dt>Pack id</dt>
            <dd className="mono">{pack.id}</dd>
          </div>
          <div>
            <dt>Version</dt>
            <dd className="mono">{pack.version}</dd>
          </div>
          <div>
            <dt>Kind</dt>
            <dd>
              {KIND_LABEL[pack.kind] ?? pack.kind}
              {pack.parent === "os" ? " · under Operating system" : ""}
            </dd>
          </div>
          <div>
            <dt>Source</dt>
            <dd>
              <span className="badge-stack">
                <SourceBadge pack={pack} />
              </span>
            </dd>
          </div>
          {pack.vendor && (
            <div>
              <dt>Vendor</dt>
              <dd>{pack.vendor}</dd>
            </div>
          )}
          {pack.source === "imported" && (
            <div>
              <dt>Imported</dt>
              <dd>{fmtRelative(pack.imported_at)}</dd>
            </div>
          )}
          <div>
            <dt>Assignments</dt>
            <dd>{pack.assignment_count}</dd>
          </div>
        </dl>
      </div>

      <div className="pack-detail-grid">
        <div className="card">
          <h2>Detection</h2>
          <p className="card-desc">
            Rules run only where detection is positive.{" "}
            {pack.detection.probes.length > 1 && (pack.detection.match === "all" ? "Every probe must match." : "Any probe may match.")}
          </p>
          <ul className="rule-list">
            {pack.detection.probes.map((p, i) => (
              <li key={i}>{probeText(p)}</li>
            ))}
          </ul>
        </div>
        <div className="card">
          <h2>Monitors</h2>
          <table className="data-table">
            <thead>
              <tr>
                <th>Monitor</th>
                <th>Source</th>
                <th>Values</th>
              </tr>
            </thead>
            <tbody>
              {pack.monitors.map((m) => (
                <tr key={m.id}>
                  <td>
                    {m.name}
                    {m.instances_label && <div className="muted cell-sub">per {m.instances_label.toLowerCase()}</div>}
                  </td>
                  <td className="muted">
                    {m.source === "script" ? `script, every ${m.interval_s ?? "?"} s` : m.source === "server" ? "server" : "agent data"}
                  </td>
                  <td className="muted">
                    {(m.values ?? []).map((v) => `${v.name}${v.unit ? ` (${v.unit})` : ""}`).join(", ") || "—"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      <section className="page-section">
        <SectionHeader title="Rules" description="Defaults of each rule. Assignments can switch rules on or off and override thresholds and parameters per scope." />
        {pack.rules.map((r) => (
          <RuleCard key={r.id} pack={pack} rule={r} knowledge={knowledge.get(r.id) ?? ""} />
        ))}
      </section>

      {(pack.reports ?? []).length > 0 && (
        <section className="page-section">
          <SectionHeader title="Reports" description="Report definitions of the pack. Not run yet." />
          <ul className="rule-list">
            {(pack.reports ?? []).map((r) => (
              <li key={r.id}>{r.name}</li>
            ))}
          </ul>
        </section>
      )}

      <section className="page-section">
        <SectionHeader
          title="Assignments"
          description="Where this pack is turned on."
        />
        <ErrorText error={assignments.error} />
        {!assignments.isLoading && (assignments.data?.assignments ?? []).length === 0 && (
          <EmptyState
            title="Not assigned"
            action={
              canManage && (
                <Link className="btn primary" to={newAssignmentUrl({ pack_id: pack.id })}>
                  Assign {pack.name}
                </Link>
              )
            }
          >
            The pack does nothing until it is assigned to a scope.
          </EmptyState>
        )}
        {(assignments.data?.assignments ?? []).length > 0 && (
          <AssignmentGroups
            assignments={assignments.data!.assignments}
            packs={packs.data?.packs ?? [pack]}
            canManage={canManage}
            showPack={false}
          />
        )}
      </section>

      {can("devices.read") && <FleetStates pack={pack} />}
    </div>
  );
}

/** rule id -> knowledge, from the manifest GET /packs/{id} returns. */
function manifestKnowledge(manifest: unknown): Map<string, string> {
  const out = new Map<string, string>();
  const rules = (manifest as { rules?: { id?: unknown; knowledge?: unknown }[] } | null)?.rules;
  if (Array.isArray(rules)) {
    for (const r of rules) if (typeof r.id === "string" && typeof r.knowledge === "string") out.set(r.id, r.knowledge);
  }
  return out;
}

function RuleCard({ pack, rule, knowledge }: { pack: api.Pack; rule: api.PackRule; knowledge: string }) {
  const [open, setOpen] = useState(false);
  const mon = ruleMonitor(pack, rule);
  return (
    <div className="card pack-rule-card">
      <div className="card-header">
        <strong>{rule.name}</strong>
        <span className="badge">{rule.kind === "threshold" ? "threshold" : `built-in: ${rule.evaluator}`}</span>
        {!rule.enabled && <span className="badge">off by default</span>}
        <span className="muted mono">{rule.id}</span>
      </div>
      <div className="card-body">
        <dl className="meta-grid">
          <div>
            <dt>Monitor</dt>
            <dd>
              {mon?.name ?? rule.monitor}
              {mon?.instances_label ? ` (per ${mon.instances_label.toLowerCase()})` : ""}
            </dd>
          </div>
          {rule.kind === "threshold" ? (
            <>
              <div>
                <dt>Condition</dt>
                <dd className="mono">
                  {rule.value} {OPERATOR_TEXT[rule.operator ?? ""] ?? rule.operator} threshold
                </dd>
              </div>
              <div>
                <dt>Defaults</dt>
                <dd>{ruleDefaultText(pack, rule)}</dd>
              </div>
              {(rule.min !== null && rule.min !== undefined) || (rule.max !== null && rule.max !== undefined) ? (
                <div>
                  <dt>Allowed range</dt>
                  <dd>
                    {rule.min ?? "…"} – {rule.max ?? "…"}
                  </dd>
                </div>
              ) : null}
            </>
          ) : (
            <div>
              <dt>Defaults</dt>
              <dd>{paramsText(rule, rule.params, mon?.instances_label) || "—"}</dd>
            </div>
          )}
        </dl>
        <div className="pack-rule-knowledge">
          <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
            {open ? "Hide knowledge" : "Knowledge: what to do when it fires"}
          </button>
          {open && <KnowledgeBox markdown={knowledge} />}
        </div>
      </div>
    </div>
  );
}

/** Non-healthy results of the pack's rules across the fleet. */
function FleetStates({ pack }: { pack: api.Pack }) {
  const q = useQuery({
    queryKey: ["rule-states", pack.id],
    queryFn: () => api.listRuleStates({ pack_id: pack.id }),
    refetchInterval: 60_000,
  });
  const rows = q.data?.rules ?? [];
  const bad = rows.filter((r) => r.state !== "healthy");
  const ruleName = new Map(pack.rules.map((r) => [r.id, r.name]));
  return (
    <section className="page-section">
      <SectionHeader
        title="Current state"
        description={
          q.data
            ? `${rows.length} rule result${rows.length === 1 ? "" : "s"} on devices where the pack runs; ${bad.length} not healthy.`
            : "Rule results on the devices where the pack runs."
        }
      />
      <ErrorText error={q.error} />
      {q.data && bad.length === 0 && <p className="muted">{rows.length ? "Everything is healthy." : "No results yet."}</p>}
      {bad.length > 0 && (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Device</th>
                <th>Rule</th>
                <th>State</th>
                <th>Message</th>
                <th>Since</th>
              </tr>
            </thead>
            <tbody>
              {bad.slice(0, 100).map((r) => (
                <tr
                  key={`${r.device_id}/${r.rule_id}/${r.instance}`}
                  data-pack-rule={`${r.pack_id}/${r.rule_id}`}
                  data-ai-context={`${pack.name} / ${ruleName.get(r.rule_id) ?? r.rule_id}${r.instance ? ` (${r.instance})` : ""} on device ${r.hostname} (device id ${r.device_id})`}
                >
                  <td>
                    <Link to={`/devices/${r.device_id}`}>{r.hostname}</Link>
                  </td>
                  <td>
                    {ruleName.get(r.rule_id) ?? r.rule_id}
                    {r.instance && <div className="muted cell-sub">{r.instance}</div>}
                  </td>
                  <td>
                    <StateBadge state={r.state} />
                  </td>
                  <td className="muted">{r.message || "—"}</td>
                  <td className="muted">{fmtRelative(r.state_since)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
