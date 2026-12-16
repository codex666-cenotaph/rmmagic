import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { fmtRelative, fmtTime } from "./ui";

/**
 * Read-only post-quantum status of this server and its fleet. Every fact
 * comes from GET /settings/pqc-status, which measures it (keys held,
 * stored key encodings, what the TLS front negotiated and reports about
 * itself); "unknown" means it could not be observed.
 */

const ROW_BADGE: Record<api.PQCRowStatus, { label: string; cls: string }> = {
  hybrid: { label: "Hybrid PQ", cls: "badge badge-ok" },
  symmetric: { label: "Quantum-resistant", cls: "badge badge-info" },
  classical: { label: "Classical", cls: "badge badge-warn" },
  plaintext: { label: "Not encrypted", cls: "badge badge-error" },
  unknown: { label: "Unknown", cls: "badge" },
  missing: { label: "Not configured", cls: "badge badge-error" },
  not_used: { label: "Not used", cls: "badge" },
};

const FLEET_BADGE: Record<api.PQCFleetStatus, { label: string; cls: string }> = {
  hybrid: { label: "Fully hybrid", cls: "badge badge-ok" },
  classical_kex: { label: "Classical key exchange", cls: "badge badge-warn" },
  must_reenroll: { label: "Must re-enroll", cls: "badge badge-error" },
  unknown: { label: "Unknown", cls: "badge" },
};

type View = "server" | "fleet" | "outside";

export function PQCStatus() {
  const q = useQuery({ queryKey: ["pqc-status"], queryFn: api.getPQCStatus, staleTime: 30_000 });
  const [view, setView] = useState<View>("server");

  if (q.isLoading) return <p className="muted">Measuring…</p>;
  if (q.error) return <p className="error">Couldn't load the post-quantum status: {(q.error as Error).message}</p>;
  const st = q.data!;
  const rows = st.server.flatMap((s) => s.rows);
  const session = rows.find((r) => r.id === "this_session");
  const front = rows.find((r) => r.id === "front");
  const signing = rows.find((r) => r.id === "command_signing");
  const sum = st.fleet.summary;

  return (
    <div className="pqc">
      <div className="pqc-kpis card">
        <Kpi label="Signatures" value={signing?.status === "hybrid" ? "Hybrid" : (signing?.value ?? "unknown")}
          sub="Ed25519 + ML-DSA-65" status={signing?.status} />
        <Kpi label="TLS front" value={front?.status === "hybrid" ? "Hybrid available" : (front?.value ?? "unknown")}
          sub={front?.status === "hybrid" ? "X25519MLKEM768 offered first" : ROW_BADGE[front?.status ?? "unknown"].label} status={front?.status} />
        <Kpi label="This browser session" value={session?.value ?? "unknown"} sub={ROW_BADGE[session?.status ?? "unknown"].label}
          status={session?.status} />
        <Kpi label="Fleet fully hybrid" value={`${sum.hybrid} / ${sum.total}`}
          sub={sum.must_reenroll ? `${sum.must_reenroll} must re-enroll` : "none must re-enroll"}
          status={sum.total > 0 && sum.hybrid === sum.total ? "hybrid" : sum.must_reenroll ? "missing" : "classical"} />
      </div>

      <div className="pqc-toolbar">
        <div className="chip-filters" role="tablist" aria-label="Post-quantum status sections">
          {(
            [
              ["server", "Server"],
              ["fleet", `Fleet · ${sum.total}`],
              ["outside", "Outside our control"],
            ] as [View, string][]
          ).map(([v, label]) => (
            <button key={v} type="button" role="tab" aria-selected={view === v}
              className={`chip-filter${view === v ? " on" : ""}`} onClick={() => setView(v)}>
              {label}
            </button>
          ))}
        </div>
        <span className="muted pqc-generated">Measured {fmtTime(st.generated_at)}</span>
      </div>

      {view === "server" && (
        <>
          {st.server.map((s) => (
            <RowCard key={s.id} title={s.title} rows={s.rows} />
          ))}
          <Legend />
        </>
      )}
      {view === "fleet" && <Fleet st={st} />}
      {view === "outside" && (
        <>
          <RowCard title="Outside our control" rows={st.outside}
            intro="Cryptography decided by other software or other operators. Shown so the residual classical exposure is visible; nothing here can be switched from rmmagic." />
          <Legend />
        </>
      )}
    </div>
  );
}

function Kpi({ label, value, sub, status }: { label: string; value: string; sub: string; status?: api.PQCRowStatus }) {
  return (
    <div className={`pqc-kpi pqc-tone-${status ?? "unknown"}`}>
      <span className="pqc-kpi-label">{label}</span>
      <span className="pqc-kpi-value">{value}</span>
      <span className="pqc-kpi-sub">{sub}</span>
    </div>
  );
}

function RowCard({ title, rows, intro }: { title: string; rows: api.PQCRow[]; intro?: string }) {
  return (
    <section className="card pqc-card">
      <h3 className="pqc-card-title">{title}</h3>
      {intro && <p className="pqc-card-intro">{intro}</p>}
      <ul className="pqc-rows">
        {rows.map((r) => {
          const b = ROW_BADGE[r.status] ?? ROW_BADGE.unknown;
          return (
            <li key={r.id} className="pqc-row">
              <div className="pqc-row-head">
                <span className="pqc-row-label">{r.label}</span>
                <span className="pqc-row-value mono">{r.value}</span>
                <span className={b.cls}>{b.label}</span>
              </div>
              {r.detail && <p className="pqc-row-detail">{r.detail}</p>}
              {r.keys && (
                <p className="pqc-row-keys">
                  <span className="pqc-row-keys-label">Keys</span> {r.keys}
                </p>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function Fleet({ st }: { st: api.PQCStatus }) {
  const [status, setStatus] = useState<api.PQCFleetStatus | "">("");
  const [kind, setKind] = useState<"" | "agent" | "collector">("");
  const sum = st.fleet.summary;
  const items = useMemo(
    () => st.fleet.items.filter((i) => (!status || i.status === status) && (!kind || i.kind === kind)),
    [st, status, kind],
  );
  const agents = st.fleet.items.filter((i) => i.kind === "agent").length;
  const collectors = st.fleet.items.length - agents;
  const chips: [api.PQCFleetStatus | "", string, number][] = [
    ["", "All", sum.total],
    ["must_reenroll", "Must re-enroll", sum.must_reenroll],
    ["classical_kex", "Classical key exchange", sum.classical_kex],
    ["unknown", "Unknown", sum.unknown],
    ["hybrid", "Fully hybrid", sum.hybrid],
  ];

  return (
    <>
      <div className="pqc-fleet-filters">
        <div className="chip-filters" role="group" aria-label="Filter by status">
          {chips.map(([k, label, n]) => (
            <button key={k || "all"} type="button" aria-pressed={status === k}
              className={`chip-filter${status === k ? " on" : ""}`} onClick={() => setStatus(status === k && k ? "" : k)}>
              {label} <span className="chip-count">{n}</span>
            </button>
          ))}
        </div>
        <select className="filter-select" value={kind} aria-label="Filter by kind"
          onChange={(e) => setKind(e.target.value as "" | "agent" | "collector")}>
          <option value="">Agents and collectors</option>
          <option value="agent">Agents ({agents})</option>
          <option value="collector">Collectors ({collectors})</option>
        </select>
      </div>
      <div className="card table-card">
        <table className="data pqc-fleet">
          <thead>
            <tr>
              <th>Agent / collector</th>
              <th>Status</th>
              <th>Identity</th>
              <th>Key exchange (server view)</th>
              <th>Version</th>
              <th>Last seen</th>
            </tr>
          </thead>
          <tbody>
            {items.length === 0 && (
              <tr>
                <td colSpan={6} className="muted">Nothing matches.</td>
              </tr>
            )}
            {items.map((i) => {
              const b = FLEET_BADGE[i.status];
              return (
                <tr key={i.kind + i.id}>
                  <td>
                    {i.kind === "agent" ? (
                      <Link to={`/devices/${i.id}`} className="device-link">{i.name}</Link>
                    ) : (
                      <span>{i.name}</span>
                    )}
                    <div className="cell-sub">
                      {i.kind === "agent" ? "Agent" : "Collector"}
                      {i.location ? ` · ${i.location}` : ""}
                    </div>
                  </td>
                  <td className="pqc-status-cell">
                    <span className={b.cls}>{b.label}</span>
                    <div className="cell-sub pqc-reason">{i.reason}</div>
                  </td>
                  <td>
                    <span className={`nowrap ${i.identity_status === "hybrid" ? "" : "text-error"}`}>{i.identity}</span>
                    {i.sealing && <div className="cell-sub nowrap">Sealing: {i.sealing}</div>}
                  </td>
                  <td>
                    {i.tls_protocol ? (
                      <>
                        <span className="mono">{i.tls_protocol === "none" ? "plain HTTP" : `${i.tls_group || "?"}`}</span>
                        <div className="cell-sub">
                          {i.tls_protocol !== "none" && i.tls_protocol}
                          {i.tls_seen_at ? ` · ${fmtRelative(i.tls_seen_at)}` : ""}
                          {i.client_tls ? ` · client says ${i.client_tls}` : ""}
                        </div>
                      </>
                    ) : (
                      <span className="muted">not observed</span>
                    )}
                  </td>
                  <td className="mono nowrap">{i.version || "—"}</td>
                  <td className="nowrap">{fmtRelative(i.last_seen_at)}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <p className="pqc-foot muted">
        Key exchange is what the server's TLS front negotiated with each agent or collector on its current or
        last connection; what a client reports about itself is shown for comparison only. A device that must
        re-enroll is refused until it is enrolled again with a current agent (docs/CRYPTO.md, “Re-enrolling”).
      </p>
    </>
  );
}

function Legend() {
  return (
    <section className="card pqc-card pqc-legend">
      <h3 className="pqc-card-title">What the labels mean</h3>
      <dl>
        <div>
          <dt><span className="badge badge-ok">Hybrid PQ</span></dt>
          <dd>
            A classical algorithm and a post-quantum one combined (Ed25519 + ML-DSA-65 signatures, X25519 + ML-KEM-768
            key exchange); secure as long as either holds. <strong>Record now, decrypt later:</strong> traffic recorded
            today stays confidential even against a future quantum computer.
          </dd>
        </div>
        <div>
          <dt><span className="badge badge-info">Quantum-resistant</span></dt>
          <dd>
            Symmetric ciphers and hashes at sizes a quantum computer cannot break in practice (AES-256, SHA-256,
            Argon2id; Grover's algorithm at most halves their strength). <strong>Record now, decrypt later:</strong> not
            a concern.
          </dd>
        </div>
        <div>
          <dt><span className="badge badge-warn">Classical</span></dt>
          <dd>
            RSA, elliptic curves (X25519, P-256, Ed25519, ECDSA) only. A large quantum computer could break them.
            For <em>key exchange</em> that means <strong>record now, decrypt later</strong>: someone who stores the
            traffic today could read it then. For <em>signatures and certificates</em> the risk starts only once such
            a computer exists: past signatures cannot be forged retroactively into anything we accept.
          </dd>
        </div>
        <div>
          <dt><span className="badge badge-error">Not encrypted</span> <span className="badge">Unknown</span></dt>
          <dd>
            Plain text on that link, or not observable from here (for example when TLS ends at a proxy in front of the
            bundled one). Unknown is never a guess in either direction.
          </dd>
        </div>
      </dl>
    </section>
  );
}
