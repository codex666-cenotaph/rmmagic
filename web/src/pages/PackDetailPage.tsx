import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { EmptyState, ErrorText, fmtRelative, fmtTime, PageHeader, SectionHeader } from "../components/ui";
import { DownloadIcon } from "../components/icons";
import { ImportPackDialog } from "../components/PackImport";
import {
  KIND_LABEL,
  KnowledgeBox,
  OPERATOR_TEXT,
  paramsText,
  probeText,
  ruleDefaultText,
  ruleMonitor,
  StateBadge,
  tagConditionText,
} from "../components/packs";
import { AssignmentGroups, newAssignmentUrl, PACKS_BASE, SourceBadge } from "./PacksPage";
import { PackReports, SECTION_LABEL } from "../components/packReport";

// PackDetailPage shows one pack: what it detects, its monitors, its rules
// with their defaults and knowledge, where it is assigned and how its rules
// stand across the fleet.
export function PackDetailPage() {
  const { packId = "" } = useParams<{ packId: string }>();
  const { can, hasTenantWide } = useAuth();
  const canManage = hasTenantWide("policies.manage");
  const [params, setParams] = useSearchParams();
  const tab = params.get("tab") === "reports" ? "reports" : "overview";
  const setTab = (t: string) => {
    const next = new URLSearchParams(params);
    if (t === "overview") next.delete("tab");
    else next.set("tab", t);
    setParams(next, { replace: true });
  };
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [updating, setUpdating] = useState(false);
  // Once deleted, the pack's own queries must not refetch (they would 404).
  const [deleted, setDeleted] = useState(false);
  const q = useQuery({ queryKey: ["pack", packId], queryFn: () => api.getPack(packId), enabled: !deleted });
  const del = useMutation({
    mutationFn: (force: boolean) => api.deletePack(packId, force),
    onSuccess: () => {
      setDeleted(true);
      qc.removeQueries({ queryKey: ["pack", packId] });
      qc.removeQueries({ queryKey: ["rule-states", packId] });
      void qc.invalidateQueries({ queryKey: ["packs"] });
      void qc.invalidateQueries({ queryKey: ["pack-assignments"] });
      navigate(`${PACKS_BASE}?tab=catalogue`);
    },
  });
  const packs = useQuery({ queryKey: ["packs"], queryFn: api.listPacks });
  const assignments = useQuery({
    queryKey: ["pack-assignments", packId],
    queryFn: () => api.listPackAssignments(packId),
  });

  if (q.isLoading || (!q.data && !q.error)) return <p>Loading pack…</p>;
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
            <a className="btn" href={api.packExportUrl(pack.id)} download>
              <DownloadIcon size={14} /> Export
            </a>
            {canManage && pack.source === "imported" && (
              <>
                <button type="button" onClick={() => setUpdating(true)}>
                  Update
                </button>
                <button
                  type="button"
                  className="danger"
                  disabled={del.isPending}
                  onClick={() => {
                    const n = pack.assignment_count;
                    const msg =
                      n > 0
                        ? `Delete ${pack.name}? Its ${n} assignment${n === 1 ? "" : "s"} will be deleted too, and its open alerts close on the next evaluation.`
                        : `Delete ${pack.name}? Its open alerts close on the next evaluation.`;
                    if (confirm(msg)) del.mutate(n > 0);
                  }}
                >
                  Delete
                </button>
              </>
            )}
            {canManage && (
              <Link className="btn primary" to={newAssignmentUrl({ pack_id: pack.id })}>
                Assign
              </Link>
            )}
          </>
        }
      />

      <ErrorText error={del.error} />
      {updating && (
        <ImportPackDialog
          updateOf={pack}
          onClose={() => setUpdating(false)}
          onDone={() => setUpdating(false)}
        />
      )}
      {pack.source === "imported" && (pack.needs_approval ?? pack.has_scripts) && (
        <PackApproval pack={pack} manifest={q.data!.manifest} />
      )}

      <div className="tabs" role="tablist" aria-label="Pack views">
        {(
          [
            ["overview", "Overview"],
            ["reports", `Reports${(pack.reports ?? []).length ? ` (${(pack.reports ?? []).length})` : ""}`],
          ] as [string, string][]
        ).map(([t, label]) => (
          <button key={t} type="button" role="tab" aria-selected={tab === t} className={tab === t ? "tab active" : "tab"} onClick={() => setTab(t)}>
            {label}
          </button>
        ))}
      </div>

      {tab === "reports" &&
        (can("devices.read") ? (
          <PackReports packId={pack.id} />
        ) : (
          <p className="muted">Running reports needs permission to read devices.</p>
        ))}
      {tab === "overview" && (
        <PackOverview
          pack={pack}
          knowledge={knowledge}
          canManage={canManage}
          canDevices={can("devices.read")}
          assignments={assignments}
          packs={packs.data?.packs}
          onReports={() => setTab("reports")}
        />
      )}
    </div>
  );
}

function PackOverview({
  pack,
  knowledge,
  canManage,
  canDevices,
  assignments,
  packs,
  onReports,
}: {
  pack: api.Pack;
  knowledge: Map<string, string>;
  canManage: boolean;
  canDevices: boolean;
  assignments: { data?: { assignments: api.PackAssignment[] }; error: unknown; isLoading: boolean };
  packs?: api.Pack[];
  onReports: () => void;
}) {
  return (
    <>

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

      {(pack.tags ?? []).length > 0 && <PackTagsSection pack={pack} canDevices={canDevices} />}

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

      {((pack.reports ?? []).length > 0 || (pack.invalid_reports ?? []).length > 0) && (
        <section className="page-section">
          <SectionHeader title="Reports" description="Report definitions of the pack, run over the recorded monitoring history on the Reports tab." />
          <ul className="rule-list">
            {(pack.reports ?? []).map((r) => (
              <li key={r.id}>
                <button type="button" className="link" onClick={onReports}>
                  {r.name}
                </button>
                <span className="muted"> — {r.sections.map((x) => x.title || SECTION_LABEL[x.type]).join(" · ")}</span>
              </li>
            ))}
          </ul>
          {(pack.invalid_reports ?? []).length > 0 && (
            <p className="warn-text">
              Ignored report entries (written before the report format existed; update the pack to fix them):{" "}
              {(pack.invalid_reports ?? []).join("; ")}
            </p>
          )}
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
            packs={packs ?? [pack]}
            canManage={canManage}
            showPack={false}
          />
        )}
      </section>

      {canDevices && <FleetStates pack={pack} />}
    </>
  );
}

const TARGET_LABEL: Record<api.TagTarget["kind"], string> = {
  pack_assignment: "Pack assignment",
  schedule: "Script schedule",
  deployment_rule: "Deployment rule",
  os_update_policy: "OS update policy",
};

/**
 * The tags a pack grants automatically, with the fleet view: on how many
 * devices each is applied, pending, suppressed, and what targets devices
 * by that tag (what a new automatic tag widens).
 */
function PackTagsSection({ pack, canDevices }: { pack: api.Pack; canDevices: boolean }) {
  const q = useQuery({ queryKey: ["pack-tags", pack.id], queryFn: () => api.getPackTags(pack.id), refetchInterval: 30_000 });
  const byTag = new Map((q.data?.tags ?? []).map((t) => [t.tag, t]));
  return (
    <section className="page-section">
      <SectionHeader
        title="Automatic tags"
        description="Tags this pack adds to devices where their condition holds — on every device, whether or not the pack is assigned there. A change needs the condition to hold for a few minutes; a person can remove a tag from one device and it stays off."
      />
      {q.data && !q.data.auto_tagging && (
        <p className="warn-text">Automatic tagging is switched off for this organization (Packs page): no tags are added.</p>
      )}
      {q.data && q.data.auto_tagging && !q.data.active && (
        <p className="warn-text">The pack is not approved: it adds no tags until a person approves it.</p>
      )}
      <ErrorText error={q.error} />
      <div className="card table-card">
        <table className="data">
          <thead>
            <tr>
              <th>Tag</th>
              <th>Condition</th>
              {canDevices && <th>Devices</th>}
              <th>Targeted by</th>
            </tr>
          </thead>
          <tbody>
            {(pack.tags ?? []).map((t) => {
              const row = byTag.get(t.tag);
              const c = row?.coverage;
              return (
                <tr key={t.tag}>
                  <td>
                    <span className="badge badge-auto">
                      {t.tag}
                      <span className="auto-mark">auto</span>
                    </span>
                    {t.description && <div className="muted cell-sub">{t.description}</div>}
                  </td>
                  <td>{tagConditionText(t)}</td>
                  {canDevices && (
                    <td>
                      {c ? (
                        <>
                          <Link to={`/devices?tag=${encodeURIComponent(t.tag)}`}>
                            <strong>{c.applied}</strong> tagged
                          </Link>
                          <div className="muted cell-sub">
                            {[
                              c.manual ? `${c.manual} also by hand` : "",
                              c.pending ? `${c.pending} pending` : "",
                              c.suppressed ? `${c.suppressed} removed by a person` : "",
                              c.role_conflict ? `${c.role_conflict} role conflict` : "",
                            ]
                              .filter(Boolean)
                              .join(" · ") || "—"}
                          </div>
                        </>
                      ) : (
                        "…"
                      )}
                    </td>
                  )}
                  <td>
                    {(row?.targeted_by ?? []).length === 0 ? (
                      <span className="muted">Nothing targets this tag yet</span>
                    ) : (
                      <ul className="plain-list">
                        {row!.targeted_by.map((x) => (
                          <li key={x.kind + x.id}>
                            <span className="muted">{TARGET_LABEL[x.kind]}:</span> {x.name}
                            {x.kind === "pack_assignment" && x.detail ? <span className="muted"> ({x.detail})</span> : null}
                            {!x.enabled && <span className="muted"> · disabled</span>}
                          </li>
                        ))}
                      </ul>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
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

interface ReviewScript {
  where: string;
  os: string;
  language: string;
  body: string;
  schedule?: string;
}

/** Every script of the manifest, as the agent would receive it. */
function manifestScripts(manifest: unknown): ReviewScript[] {
  const out: ReviewScript[] = [];
  const m = manifest as {
    detection?: { probes?: api.PackProbe[] };
    monitors?: { id?: string; name?: string; source?: string; interval_s?: number; timeout_s?: number; scripts?: api.PackScript[] }[];
  } | null;
  (m?.detection?.probes ?? []).forEach((p, i) => {
    if (p.type !== "script") return;
    for (const sc of p.scripts ?? []) out.push({ where: `Detection probe ${i + 1}`, ...sc });
  });
  for (const mon of m?.monitors ?? []) {
    if (mon.source !== "script") continue;
    for (const sc of mon.scripts ?? []) {
      out.push({
        where: `Monitor ${mon.name || mon.id}`,
        schedule: `every ${mon.interval_s ?? "?"} s, timeout ${mon.timeout_s ?? "?"} s`,
        ...sc,
      });
    }
  }
  return out;
}

const OS_NAME: Record<string, string> = { linux: "Linux", windows: "Windows", darwin: "macOS" };

/**
 * Script review and approval of an imported pack. The scripts run as root
 * / SYSTEM on every device the pack is assigned to, so they are shown in
 * full, and the approval is bound to the digest of exactly what is shown:
 * if the pack changed in the meantime the server refuses it (409).
 */
function PackApproval({ pack, manifest }: { pack: api.Pack; manifest: unknown }) {
  const { hasTenantWide, can } = useAuth();
  const qc = useQueryClient();
  const canDecide = hasTenantWide("policies.manage") && hasTenantWide("scripts.manage");
  const [reviewed, setReviewed] = useState(false);
  const scripts = manifestScripts(manifest);
  const tags = pack.tags ?? [];
  const what =
    scripts.length > 0 && tags.length > 0 ? "scripts and tags" : tags.length > 0 ? "tags" : "scripts";
  const users = useQuery({
    queryKey: ["users"],
    queryFn: api.listUsers,
    enabled: !!pack.approved_by && can("users.read"),
  });
  const decidedBy = users.data?.users.find((u) => u.id === pack.approved_by)?.email;
  const done = () => {
    setReviewed(false);
    void qc.invalidateQueries({ queryKey: ["pack", pack.id] });
    void qc.invalidateQueries({ queryKey: ["packs"] });
  };
  const approve = useMutation({ mutationFn: () => api.approvePack(pack.id, pack.digest), onSuccess: done });
  const reject = useMutation({ mutationFn: () => api.rejectPack(pack.id), onSuccess: done });
  const busy = approve.isPending || reject.isPending;

  const state =
    pack.approval === "approved" ? (
      <span className="badge badge-ok">approved</span>
    ) : pack.approval === "rejected" ? (
      <span className="badge badge-crit">rejected</span>
    ) : (
      <span className="badge badge-warn">approval pending</span>
    );

  return (
    <div className={`card pack-approval pack-approval-${pack.approval}`}>
      <div className="card-header">
        <strong>{tags.length > 0 ? (scripts.length > 0 ? "Script and tag approval" : "Tag approval") : "Script approval"}</strong>
        {state}
        {pack.approved_at && (
          <span className="muted">
            {pack.approval === "approved" ? "approved" : "decided"} {fmtTime(pack.approved_at)}
            {decidedBy ? ` by ${decidedBy}` : ""}
          </span>
        )}
      </div>
      <p className="card-desc">
        {pack.approval === "approved"
          ? `These ${what} are approved at this exact version. Any change to the pack needs a new approval.`
          : pack.approval === "rejected"
            ? `The ${what} were rejected: the pack does nothing on any device. Approve to turn it on, or delete the pack.`
            : tags.length > 0 && scripts.length === 0
              ? "This pack adds tags to devices automatically. Tags decide what tag-scoped assignments, script schedules, OS update policies and deployments target, so a person approves them first. Until then the pack does nothing."
              : tags.length > 0
                ? "This pack runs the scripts below on devices, as root or SYSTEM, and adds tags to devices automatically (tags decide what tag-scoped assignments, schedules, OS update policies and deployments target). Until a person approves both, the pack does nothing — not even its rules without scripts."
                : "This pack runs the scripts below on devices, as root or SYSTEM. Until a person approves them, the pack does nothing — not even its rules without scripts."}
      </p>
      {tags.length > 0 && (
        <div className="pack-approval-tags">
          <h3>Automatic tags</h3>
          <p className="muted">
            Evaluated on <strong>every device</strong> of the organization, assigned or not; agent-side probes of these
            conditions are sent to every agent.
          </p>
          <ul className="tag-sources">
            {tags.map((t) => (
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
      <div className="pack-approval-scripts">
        {scripts.map((sc, i) => (
          <div key={i} className="pack-approval-script">
            <div className="pack-approval-script-head">
              <strong>{sc.where}</strong>
              <span className="badge">{OS_NAME[sc.os] ?? sc.os}</span>
              <span className="badge">{sc.language}</span>
              {sc.schedule && <span className="muted">{sc.schedule}</span>}
            </div>
            <pre className="details script-body">{sc.body}</pre>
          </div>
        ))}
      </div>
      <p className="muted pack-approval-digest">
        Digest <span className="mono">{pack.digest}</span>
      </p>
      <ErrorText error={approve.error || reject.error} />
      {canDecide ? (
        <div className="row-actions pack-approval-actions">
          {pack.approval !== "approved" && (
            <>
              <label className="checkbox-inline">
                <input type="checkbox" checked={reviewed} onChange={(e) => setReviewed(e.target.checked)} />
                I have reviewed{" "}
                {[
                  scripts.length === 0 ? "" : scripts.length === 1 ? "this script" : `all ${scripts.length} scripts`,
                  tags.length === 0 ? "" : tags.length === 1 ? "the tag it grants" : `the ${tags.length} tags it grants`,
                ]
                  .filter(Boolean)
                  .join(" and ")}
              </label>
              <button type="button" className="primary" disabled={!reviewed || busy} onClick={() => approve.mutate()}>
                Approve {what}
              </button>
            </>
          )}
          {pack.approval !== "rejected" && (
            <button
              type="button"
              className="danger"
              disabled={busy}
              onClick={() => {
                if (pack.approval !== "approved" || confirm(`Revoke the approval of ${pack.name}? The pack stops running on every device.`))
                  reject.mutate();
              }}
            >
              {pack.approval === "approved" ? "Revoke approval" : "Reject"}
            </button>
          )}
        </div>
      ) : (
        <p className="muted">Approving needs policies.manage and scripts.manage for the whole organization.</p>
      )}
    </div>
  );
}
