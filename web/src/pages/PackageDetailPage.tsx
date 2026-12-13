import { Fragment, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, PageHeader, SectionHeader, fmtRelative } from "../components/ui";
import { CHART, Donut } from "../components/charts";
import { OS_LABEL, PackageCard, PackageForm, RuleCard, RuleForm, SOURCE_LABEL, pkgSource } from "./DeploymentsPage";

const STATE_LABEL: Record<api.PackageDeployState, string> = {
  installed: "Installed",
  succeeded: "Installed, awaiting inventory",
  installing: "Installing",
  pending: "Waiting for next run",
  failed: "Failed",
};
const STATE_COLOR: Record<api.PackageDeployState, string> = {
  installed: CHART.online,
  succeeded: CHART.series[2],
  installing: CHART.accent,
  pending: CHART.decommissioned,
  failed: CHART.critical,
};
const STATE_BADGE: Record<api.PackageDeployState, string> = {
  installed: "badge badge-ok",
  succeeded: "badge badge-ok",
  installing: "badge",
  pending: "badge",
  failed: "badge badge-error",
};
const STATE_ORDER: api.PackageDeployState[] = ["failed", "installing", "pending", "succeeded", "installed"];

// PackageDetailPage shows one app package: its definition, the rules that
// deploy it, and per-device deployment status with install errors.
export function PackageDetailPage() {
  const { id = "" } = useParams();
  const { hasTenantWide } = useAuth();
  const canManage = hasTenantWide("apps.manage");
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [editing, setEditing] = useState(false);
  const [showNewRule, setShowNewRule] = useState(false);
  const [editingRule, setEditingRule] = useState<api.DeploymentRule | null>(null);
  const [stateFilter, setStateFilter] = useState<api.PackageDeployState | "">("");
  const [openError, setOpenError] = useState<string | null>(null);

  const pkgQ = useQuery({ queryKey: ["app-package", id], queryFn: () => api.getAppPackage(id) });
  const statusQ = useQuery({
    queryKey: ["app-package-status", id],
    queryFn: () => api.getAppPackageStatus(id),
    refetchInterval: 30_000,
  });
  const rulesQ = useQuery({ queryKey: ["deployment-rules"], queryFn: api.listDeploymentRules });

  const archiveMut = useMutation({
    mutationFn: () => api.archiveAppPackage(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["app-packages"] });
      navigate("/deployments");
    },
  });
  const deleteRuleMut = useMutation({
    mutationFn: (ruleId: string) => api.deleteDeploymentRule(ruleId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["deployment-rules"] });
      void qc.invalidateQueries({ queryKey: ["app-package-status", id] });
    },
  });

  if (pkgQ.isLoading) return <p>Loading package…</p>;
  if (pkgQ.error || !pkgQ.data)
    return (
      <div>
        <p>
          <Link to="/deployments">← App Deployment</Link>
        </p>
        <ErrorText error={pkgQ.error ?? new Error("Package not found")} />
      </div>
    );
  const pkg = pkgQ.data;
  const rules = (rulesQ.data?.rules ?? []).filter((r) => r.package_id === pkg.id);
  const devices = statusQ.data?.devices ?? [];
  const summary = statusQ.data?.summary ?? {};
  const shown = devices
    .filter((d) => !stateFilter || d.state === stateFilter)
    .sort((a, b) => STATE_ORDER.indexOf(a.state) - STATE_ORDER.indexOf(b.state) || a.hostname.localeCompare(b.hostname));
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["app-package", id] });
    void qc.invalidateQueries({ queryKey: ["app-packages"] });
    void qc.invalidateQueries({ queryKey: ["app-package-status", id] });
  };

  return (
    <div>
      <p className="breadcrumb">
        <Link to="/deployments">← App Deployment</Link>
      </p>
      <PageHeader
        title={pkg.name}
        description={`${OS_LABEL[pkg.os]} · ${SOURCE_LABEL[pkgSource(pkg)]}${pkg.archived ? " · archived" : ""}`}
        actions={
          canManage &&
          !pkg.archived && (
            <>
              <button type="button" className="primary" onClick={() => setEditing(true)}>
                Edit package
              </button>
              <button
                type="button"
                className="danger"
                onClick={() => {
                  if (confirm(`Archive package "${pkg.name}"?`)) archiveMut.mutate();
                }}
              >
                Archive
              </button>
            </>
          )
        }
      />
      {editing && (
        <PackageForm
          pkg={pkg}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false);
            refresh();
          }}
        />
      )}

      <div className="package-detail-grid">
        <section>
          <SectionHeader title="Package details" />
          <PackageCard pkg={pkg} canManage={false} onEdit={() => setEditing(true)} onArchive={() => {}} />
        </section>
        <section>
          <SectionHeader title="Deployment status" />
          <div className="panel">
            {statusQ.isLoading ? (
              <p className="muted">Loading…</p>
            ) : devices.length === 0 ? (
              <p className="muted">No devices are targeted. Add an enabled deployment rule to deploy this package.</p>
            ) : (
              <Donut
                size={132}
                thickness={16}
                centerLabel="devices"
                segments={STATE_ORDER.filter((s) => (summary[s] ?? 0) > 0).map((s) => ({
                  label: STATE_LABEL[s],
                  value: summary[s] ?? 0,
                  color: STATE_COLOR[s],
                }))}
                onSegmentClick={(seg) => {
                  const s = STATE_ORDER.find((k) => STATE_LABEL[k] === seg.label) ?? "";
                  setStateFilter((cur) => (cur === s ? "" : s));
                }}
              />
            )}
            <ErrorText error={statusQ.error} />
          </div>
        </section>
      </div>

      <section className="page-section">
        <SectionHeader
          title="Deployment rules"
          description="Rules reconcile hourly: in-scope devices without the app get an install job."
          actions={
            canManage &&
            !pkg.archived && (
              <button type="button" onClick={() => setShowNewRule(true)}>
                New rule
              </button>
            )
          }
        />
        {(showNewRule || editingRule) && (
          <RuleForm
            rule={editingRule ?? undefined}
            packages={[pkg]}
            onClose={() => {
              setShowNewRule(false);
              setEditingRule(null);
            }}
            onSaved={() => {
              setShowNewRule(false);
              setEditingRule(null);
              void qc.invalidateQueries({ queryKey: ["deployment-rules"] });
              void qc.invalidateQueries({ queryKey: ["app-package-status", id] });
            }}
          />
        )}
        {rules.length === 0 && !rulesQ.isLoading && <p className="muted">No rules deploy this package yet.</p>}
        {rules.map((rule) => (
          <RuleCard
            key={rule.id}
            rule={rule}
            canManage={canManage}
            onEdit={() => setEditingRule(rule)}
            onDelete={() => {
              if (confirm(`Delete rule "${rule.name}"?`)) deleteRuleMut.mutate(rule.id);
            }}
          />
        ))}
      </section>

      <section className="page-section">
        <SectionHeader title="Devices" description="Every device an enabled rule targets, with its newest install attempt." />
        {devices.length > 0 && (
          <div className="chip-filters" role="group" aria-label="Deployment state" style={{ marginBottom: 12 }}>
            <button
              type="button"
              className={`chip-filter${!stateFilter ? " on" : ""}`}
              aria-pressed={!stateFilter}
              onClick={() => setStateFilter("")}
            >
              All <span className="chip-count">{devices.length}</span>
            </button>
            {STATE_ORDER.filter((s) => (summary[s] ?? 0) > 0).map((s) => (
              <button
                key={s}
                type="button"
                className={`chip-filter${stateFilter === s ? " on" : ""}`}
                aria-pressed={stateFilter === s}
                onClick={() => setStateFilter(stateFilter === s ? "" : s)}
              >
                {STATE_LABEL[s]} <span className="chip-count">{summary[s]}</span>
              </button>
            ))}
          </div>
        )}
        {devices.length > 0 && (
          <div className="card table-card">
            <table className="data">
              <thead>
                <tr>
                  <th>Device</th>
                  <th>Customer / Site</th>
                  <th>Status</th>
                  <th>Last attempt</th>
                  <th>Rules</th>
                </tr>
              </thead>
              <tbody>
                {shown.map((d) => (
                  <Fragment key={d.device_id}>
                    <tr>
                      <td>
                        <span className={`status-dot ${d.online ? "online" : "offline"}`} aria-hidden="true" />{" "}
                        <Link to={`/devices/${d.device_id}`} className="device-link">
                          {d.hostname}
                        </Link>
                      </td>
                      <td>
                        {d.customer_name} <span className="muted">/ {d.site_name}</span>
                      </td>
                      <td>
                        <span className={STATE_BADGE[d.state]}>{STATE_LABEL[d.state]}</span>
                        {d.state === "failed" && d.error && (
                          <button
                            type="button"
                            className="link-btn"
                            style={{ marginLeft: 8 }}
                            aria-expanded={openError === d.device_id}
                            onClick={() => setOpenError(openError === d.device_id ? null : d.device_id)}
                          >
                            {openError === d.device_id ? "Hide error" : "Show error"}
                          </button>
                        )}
                      </td>
                      <td className="muted nowrap">
                        {d.job_at ? (
                          <>
                            {d.job_status.replace("_", " ")} {fmtRelative(d.job_at)}
                            {d.exit_code != null && d.exit_code !== 0 && ` (exit ${d.exit_code})`}
                          </>
                        ) : (
                          "—"
                        )}
                      </td>
                      <td className="muted">{d.rules.join(", ")}</td>
                    </tr>
                    {openError === d.device_id && (
                      <tr className="detail-row">
                        <td colSpan={5}>
                          <pre className="output-pre package-error">{d.error}</pre>
                        </td>
                      </tr>
                    )}
                  </Fragment>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}
