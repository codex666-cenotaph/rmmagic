import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { fmtRelative, fmtTime } from "./ui";

/** Redfish health ("OK", "Warning", "Critical") as a badge. */
export function RedfishHealthBadge({ health }: { health?: string }) {
  const h = (health ?? "").toLowerCase();
  const cls = h === "ok" ? "badge-ok" : h === "warning" ? "badge-warn" : h === "critical" ? "badge-crit" : "";
  return <span className={`badge ${cls}`}>{health || "unknown"}</span>;
}

/** Splits a hex SHA-256 into colon-separated pairs for comparing by eye. */
export function fmtFingerprint(fp: string): string {
  return (fp.match(/.{1,2}/g) ?? []).join(":").toUpperCase();
}

export function CertificateBadge({ status }: { status: api.CertificateStatus }) {
  const label: Record<api.CertificateStatus, string> = {
    pinned: "pinned",
    unpinned: "not trusted yet",
    mismatch: "certificate changed",
    unknown: "pinned (not seen yet)",
  };
  const cls = status === "pinned" ? "badge-ok" : status === "mismatch" ? "badge-crit" : "badge-warn";
  return <span className={`badge ${cls}`}>{label[status]}</span>;
}

function healthRank(h?: string): number {
  const v = (h ?? "").toLowerCase();
  return v === "critical" ? 2 : v === "warning" ? 1 : 0;
}

function reading(c: api.HardwareComponent): string {
  if (c.reading === undefined || c.reading === null) return "";
  const units = c.units === "Cel" ? "°C" : c.units === "Percent" ? "%" : c.units ? ` ${c.units}` : "";
  let s = `${c.reading}${units}`;
  if (c.upper_critical !== undefined) s += ` (critical at ${c.upper_critical}${units})`;
  return s;
}

/** "iLO 5" + "iLO 5 v2.72" reads as "iLO 5 v2.72", not "iLO 5 iLO 5 v2.72". */
function bmcLabel(model?: string, firmware?: string): string {
  const m = (model ?? "").trim();
  const f = (firmware ?? "").trim();
  if (m && f.toLowerCase().startsWith(m.toLowerCase())) return f;
  return [m, f].filter(Boolean).join(" ");
}

/**
 * The BMC's view of one server: summary, components by kind (problems
 * first), the Integrated Management Log and firmware versions.
 */
export function HardwareView({ target }: { target: api.BMCTarget }) {
  const snap = target.data;
  const summary = target.snapshot;
  const [showOK, setShowOK] = useState(false);
  const components = useMemo(() => {
    const list = [...(snap?.components ?? [])];
    const order = new Map(api.HARDWARE_KINDS.map((k, i) => [k.kind, i]));
    list.sort(
      (a, b) =>
        healthRank(b.health) - healthRank(a.health) ||
        (order.get(a.kind) ?? 99) - (order.get(b.kind) ?? 99) ||
        a.name.localeCompare(b.name, undefined, { numeric: true }),
    );
    return list;
  }, [snap]);
  const problems = components.filter((c) => healthRank(c.health) > 0);
  const shown = showOK ? components : problems;
  const kindLabel = (k: string) => api.HARDWARE_KINDS.find((x) => x.kind === k)?.label ?? k;

  return (
    <div className="hardware-view">
      <div className="card">
        <h3>
          {snap?.system.manufacturer} {snap?.system.model || summary?.model || target.name}
        </h3>
        <table className="kv-table">
          <tbody>
            <tr>
              <th>Health</th>
              <td>
                <RedfishHealthBadge health={snap?.system.health_rollup || summary?.health} />
                {summary?.status === "error" && (
                  <span className="error" style={{ marginLeft: 8 }}>
                    Last poll failed: {summary.error}
                  </span>
                )}
              </td>
            </tr>
            <tr>
              <th>Power</th>
              <td>{snap?.system.power_state || summary?.power_state || "—"}</td>
            </tr>
            <tr>
              <th>Serial number</th>
              <td className="mono">{snap?.system.serial_number || summary?.serial_number || "—"}</td>
            </tr>
            {snap?.system.processor_count ? (
              <tr>
                <th>Processors</th>
                <td>
                  {snap.system.processor_count} × {snap.system.processor_model}
                </td>
              </tr>
            ) : null}
            {snap?.system.memory_gib ? (
              <tr>
                <th>Memory</th>
                <td>{snap.system.memory_gib} GiB</td>
              </tr>
            ) : null}
            {snap?.system.bios_version && (
              <tr>
                <th>System ROM</th>
                <td>{snap.system.bios_version}</td>
              </tr>
            )}
            <tr>
              <th>BMC</th>
              <td>
                {target.name} ({target.address})
                {snap && bmcLabel(snap.bmc.model, snap.bmc.firmware_version) && ` · ${bmcLabel(snap.bmc.model, snap.bmc.firmware_version)}`}
              </td>
            </tr>
            <tr>
              <th>Collector</th>
              <td>{target.collector_name ?? <span className="muted">none assigned</span>}</td>
            </tr>
            <tr>
              <th>Device</th>
              <td>
                {target.device_id ? (
                  <Link to={`/devices/${target.device_id}`}>{target.device_hostname ?? target.device_id}</Link>
                ) : (
                  <span className="muted">{target.match_note || "not linked"}</span>
                )}
                {target.device_pinned && <span className="muted"> (linked by hand)</span>}
              </td>
            </tr>
            <tr>
              <th>Last poll</th>
              <td title={fmtTime(summary?.collected_at)}>
                {summary ? fmtRelative(summary.collected_at) : "never"}
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      {snap && (
        <div className="card">
          <div className="toolbar">
            <h3 style={{ margin: 0 }}>
              Components{" "}
              <span className="muted">
                ({problems.length === 0 ? "all healthy" : `${problems.length} with problems`}, {components.length} total)
              </span>
            </h3>
            <label className="inline">
              <input type="checkbox" checked={showOK} onChange={(e) => setShowOK(e.target.checked)} /> Show healthy
              components
            </label>
          </div>
          {shown.length === 0 ? (
            <p className="muted">No component reports a problem.</p>
          ) : (
            <table className="data-table">
              <thead>
                <tr>
                  <th>Kind</th>
                  <th>Name</th>
                  <th>Health</th>
                  <th>Reading</th>
                  <th>Details</th>
                </tr>
              </thead>
              <tbody>
                {shown.map((c) => (
                  <tr key={`${c.kind}:${c.name}`}>
                    <td className="muted">{kindLabel(c.kind)}</td>
                    <td>{c.name}</td>
                    <td>
                      <RedfishHealthBadge health={c.health} />
                    </td>
                    <td>{reading(c)}</td>
                    <td className="muted">{c.detail}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}

      {snap?.events && snap.events.length > 0 && (
        <div className="card">
          <h3>Integrated Management Log (warnings and critical)</h3>
          <table className="data-table">
            <thead>
              <tr>
                <th>Time</th>
                <th>Severity</th>
                <th>Message</th>
                <th>Repaired</th>
              </tr>
            </thead>
            <tbody>
              {snap.events.map((e) => (
                <tr key={e.id}>
                  <td>{fmtTime(e.created)}</td>
                  <td>
                    <RedfishHealthBadge health={e.severity} />
                  </td>
                  <td>{e.message}</td>
                  <td>{e.repaired ? "yes" : ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {snap?.firmware && snap.firmware.length > 0 && (
        <details className="card">
          <summary>Firmware ({snap.firmware.length})</summary>
          <table className="data-table">
            <tbody>
              {snap.firmware.map((f) => (
                <tr key={f.name}>
                  <td>{f.name}</td>
                  <td className="mono">{f.version}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </details>
      )}
    </div>
  );
}
