import { FormEvent, useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import {
  CopyButton,
  EmptyState,
  ErrorText,
  IconActions,
  IconButton,
  Modal,
  PageHeader,
  SectionHeader,
  fmtRelative,
  fmtTime,
} from "../components/ui";
import { CertificateBadge, HardwareView, RedfishHealthBadge, fmtFingerprint } from "../components/HardwareView";
import { EditIcon, EyeIcon, ShieldCheckIcon, TrashIcon, UnlinkIcon } from "../components/icons";
import { CreateEnrollmentTokenDialog, tokenStatus } from "./EnrollPage";

/**
 * Out-of-band hardware monitoring: BMCs (HPE iLO) polled over Redfish by
 * rmmcollector, a separate unprivileged program in the management
 * network. The collector only reads; BMC accounts need the Login
 * privilege only.
 */
export function HardwarePage() {
  const { can } = useAuth();
  const canManage = can("devices.manage");
  const canEnroll = can("devices.enroll");
  const qc = useQueryClient();
  const targets = useQuery({ queryKey: ["bmc-targets"], queryFn: api.listBMCTargets, refetchInterval: 30_000 });
  const collectors = useQuery({ queryKey: ["collectors"], queryFn: api.listCollectors, refetchInterval: 30_000 });
  const tokens = useQuery({ queryKey: ["enrollment-tokens"], queryFn: api.listEnrollmentTokens, enabled: canEnroll });

  const [editing, setEditing] = useState<api.BMCTarget | "new" | null>(null);
  const [trusting, setTrusting] = useState<api.BMCTarget | null>(null);
  const [viewing, setViewing] = useState<string | null>(null);
  const [newToken, setNewToken] = useState<"form" | string | null>(null);

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["bmc-targets"] });
    void qc.invalidateQueries({ queryKey: ["collectors"] });
  };
  const deleteTarget = useMutation({ mutationFn: api.deleteBMCTarget, onSuccess: refresh });
  const revokeColl = useMutation({ mutationFn: api.revokeCollector, onSuccess: refresh });
  const deleteColl = useMutation({ mutationFn: api.deleteCollector, onSuccess: refresh });
  const renameColl = useMutation({
    mutationFn: ({ id, name }: { id: string; name: string }) => api.renameCollector(id, name),
    onSuccess: refresh,
  });
  const revokeToken = useMutation({
    mutationFn: api.revokeEnrollmentToken,
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["enrollment-tokens"] }),
  });

  const targetList = targets.data?.targets ?? [];
  const collList = collectors.data?.collectors ?? [];
  const activeColls = collList.filter((c) => c.status === "active");
  const collTokens = (tokens.data?.tokens ?? []).filter((t) => t.kind === "collector");

  return (
    <div>
      <PageHeader
        title="Hardware"
        description="Out-of-band hardware health from server BMCs (HPE iLO via Redfish), polled read-only by rmmcollector in the management network."
        actions={
          <>
            {canEnroll && (
              <button type="button" onClick={() => setNewToken("form")}>
                Add collector
              </button>
            )}
            {canManage && (
              <button type="button" className="primary" onClick={() => setEditing("new")} disabled={activeColls.length === 0}
                title={activeColls.length === 0 ? "Enroll a collector first" : undefined}>
                Add BMC
              </button>
            )}
          </>
        }
      />

      <section className="page-section">
        <SectionHeader title="BMCs" description="Each BMC is linked to the agent device of the same server by serial number." />
        {targets.isLoading && <p>Loading…</p>}
        <ErrorText error={targets.error} />
        {!targets.isLoading && targetList.length === 0 && (
          <EmptyState title="No BMCs yet">
            Enroll a collector, then add each server's iLO with a read-only account (Login privilege only).
          </EmptyState>
        )}
        {targetList.length > 0 && (
          <table className="data">
            <thead>
              <tr>
                <th>Name</th>
                <th>Address</th>
                <th>Device</th>
                <th>Health</th>
                <th>Certificate</th>
                <th>Collector</th>
                <th>Last poll</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {targetList.map((t) => (
                <tr key={t.id} className={t.enabled ? undefined : "muted"}>
                  <td>
                    <button type="button" className="link" onClick={() => setViewing(t.id)}>
                      {t.name}
                    </button>
                    {!t.enabled && <span className="badge off" style={{ marginLeft: 6 }}>disabled</span>}
                  </td>
                  <td className="mono">{t.address}</td>
                  <td>
                    {t.device_id ? (
                      <Link to={`/devices/${t.device_id}`}>{t.device_hostname}</Link>
                    ) : (
                      <span className="muted" title={t.match_note}>
                        {t.match_note ? "no match" : "—"}
                      </span>
                    )}
                  </td>
                  <td>
                    {t.snapshot?.status === "error" ? (
                      <span className="badge badge-crit" title={t.snapshot.error}>
                        poll failed
                      </span>
                    ) : t.snapshot ? (
                      <RedfishHealthBadge health={t.snapshot.health} />
                    ) : (
                      <span className="muted">—</span>
                    )}
                  </td>
                  <td>
                    <CertificateBadge status={t.certificate_status} />
                  </td>
                  <td>{t.collector_name ?? <span className="muted">none</span>}</td>
                  <td title={fmtTime(t.snapshot?.collected_at)}>
                    {t.snapshot ? fmtRelative(t.snapshot.collected_at) : <span className="muted">never</span>}
                  </td>
                  <td>
                    <IconActions>
                      <IconButton label="Details" name={t.name} icon={<EyeIcon />} onClick={() => setViewing(t.id)} />
                      {canManage && t.observed_fingerprint && t.certificate_status !== "pinned" && (
                        <IconButton
                          label="Trust certificate"
                          name={t.name}
                          icon={<ShieldCheckIcon />}
                          tone="primary"
                          onClick={() => setTrusting(t)}
                        />
                      )}
                      {canManage && (
                        <IconButton label="Edit" name={t.name} icon={<EditIcon />} onClick={() => setEditing(t)} />
                      )}
                      {canManage && (
                        <IconButton
                          label="Delete"
                          name={t.name}
                          icon={<TrashIcon />}
                          tone="danger"
                          onClick={() => {
                            if (confirm(`Delete BMC "${t.name}"? Its credentials and hardware data are removed.`))
                              deleteTarget.mutate(t.id);
                          }}
                        />
                      )}
                    </IconActions>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <ErrorText error={deleteTarget.error} />
      </section>

      <section className="page-section">
        <SectionHeader
          title="Collectors"
          description="Install rmmcollector on a dedicated host in the management network — never on a monitored server or a cloud server."
        />
        <ErrorText error={collectors.error} />
        {!collectors.isLoading && collList.length === 0 && (
          <EmptyState title="No collectors enrolled">Use “Add collector” to create a collector enrollment token.</EmptyState>
        )}
        {collList.length > 0 && (
          <table className="data">
            <thead>
              <tr>
                <th>Name</th>
                <th>Host</th>
                <th>Site</th>
                <th>Status</th>
                <th>Version</th>
                <th>BMCs</th>
                <th>Last seen</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {collList.map((c) => (
                <tr key={c.id}>
                  <td>{c.name}</td>
                  <td>
                    {c.hostname} <span className="muted">{c.last_ip}</span>
                  </td>
                  <td>{c.site_name}</td>
                  <td>
                    {c.status === "revoked" ? (
                      <span className="badge off">revoked</span>
                    ) : (
                      <span className={`badge ${c.online ? "on" : ""}`}>{c.online ? "online" : "offline"}</span>
                    )}
                    {c.must_reenroll && (
                      <span className="badge badge-error" style={{ marginLeft: 6 }}
                        title="Classical identity or sealing key: the server refuses this collector and sends it no BMC passwords until it is enrolled again with the current rmmcollector.">
                        must re-enroll
                      </span>
                    )}
                  </td>
                  <td className="mono">{c.version}</td>
                  <td>{c.targets}</td>
                  <td title={fmtTime(c.last_seen_at)}>{fmtRelative(c.last_seen_at)}</td>
                  <td>
                    {canManage && (
                      <IconActions>
                        <IconButton
                          label="Rename"
                          name={c.name}
                          icon={<EditIcon />}
                          onClick={() => {
                            const name = prompt("Collector name", c.name);
                            if (name && name.trim() && name !== c.name) renameColl.mutate({ id: c.id, name: name.trim() });
                          }}
                        />
                        {c.status === "active" && (
                          <IconButton
                            label="Revoke"
                            name={c.name}
                            icon={<UnlinkIcon />}
                            tone="danger"
                            onClick={() => {
                              if (
                                confirm(
                                  `Revoke collector "${c.name}"? It can no longer authenticate, and its BMCs are unassigned. Consider changing the BMC passwords if the host may be compromised.`,
                                )
                              )
                                revokeColl.mutate(c.id);
                            }}
                          />
                        )}
                        <IconButton
                          label="Delete"
                          name={c.name}
                          icon={<TrashIcon />}
                          tone="danger"
                          onClick={() => {
                            if (confirm(`Delete collector "${c.name}"?`)) deleteColl.mutate(c.id);
                          }}
                        />
                      </IconActions>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <ErrorText error={revokeColl.error ?? deleteColl.error ?? renameColl.error} />
      </section>

      {canEnroll && collTokens.length > 0 && (
        <section className="page-section">
          <SectionHeader title="Collector enrollment tokens" />
          <table className="data">
            <thead>
              <tr>
                <th>Site</th>
                <th>Expires</th>
                <th>Uses</th>
                <th>Status</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {collTokens.map((t) => {
                const st = tokenStatus(t);
                return (
                  <tr key={t.id}>
                    <td>{t.site_name}</td>
                    <td>{fmtTime(t.expires_at)}</td>
                    <td>
                      {t.use_count} / {t.max_uses}
                    </td>
                    <td>
                      <span className={`badge ${st === "active" ? "on" : "off"}`}>{st}</span>
                    </td>
                    <td>
                      {st === "active" && (
                        <IconActions>
                          <IconButton
                            label="Revoke"
                            name="collector token"
                            icon={<UnlinkIcon />}
                            tone="danger"
                            onClick={() => revokeToken.mutate(t.id)}
                          />
                        </IconActions>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </section>
      )}

      {newToken === "form" && (
        <CreateEnrollmentTokenDialog
          kind="collector"
          onClose={() => setNewToken(null)}
          onCreated={(tok) => {
            setNewToken(tok);
            void qc.invalidateQueries({ queryKey: ["enrollment-tokens"] });
          }}
        />
      )}
      {newToken && newToken !== "form" && <CollectorInstall token={newToken} onClose={() => setNewToken(null)} />}
      {editing && (
        <BMCTargetDialog
          target={editing === "new" ? null : editing}
          collectors={activeColls}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
          }}
        />
      )}
      {trusting && (
        <TrustDialog
          target={trusting}
          onClose={() => setTrusting(null)}
          onTrusted={() => {
            setTrusting(null);
            refresh();
          }}
        />
      )}
      {viewing && <TargetDetail id={viewing} onClose={() => setViewing(null)} />}
    </div>
  );
}

function CollectorInstall({ token, onClose }: { token: string; onClose: () => void }) {
  const server = window.location.origin;
  const install =
    `curl -fsSL ${server}/install/install-collector.sh \\\n` +
    `  | sudo RMM_ENROLL_TOKEN=${token} bash -s -- --server ${server}`;
  return (
    <Modal title="Collector enrollment token created" onClose={onClose}>
      <div className="warning">This is the only time the token will be shown. It enrolls a collector, never a device.</div>
      <div className="secret-box">{token}</div>
      <div className="row-actions">
        <CopyButton text={token} label="Copy token" />
      </div>
      <p className="modal-step">
        On a dedicated Linux host in the management network (not a monitored server or a cloud server), run:
      </p>
      <div className="cmd-block">
        <pre>{install}</pre>
        <CopyButton text={install} label="Copy" />
      </div>
      <p className="hint">
        It downloads rmmcollector from this server, checks its checksum, creates the rmmcollector service user and
        systemd unit, enrolls with the token and starts the service. Running it again upgrades the collector.
      </p>
      <p className="muted">
        The collector runs as the unprivileged rmmcollector user and only needs outbound HTTPS to this server and to
        the iLOs.
      </p>
      <div className="form-actions modal-foot">
        <button type="button" className="primary" onClick={onClose}>
          Done
        </button>
      </div>
    </Modal>
  );
}

function BMCTargetDialog({
  target,
  collectors,
  onClose,
  onSaved,
}: {
  target: api.BMCTarget | null;
  collectors: api.Collector[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices });
  const [name, setName] = useState(target?.name ?? "");
  const [address, setAddress] = useState(target?.address ?? "");
  const [username, setUsername] = useState(target?.username ?? "");
  const [password, setPassword] = useState("");
  const [collectorId, setCollectorId] = useState(target?.collector_id ?? collectors[0]?.id ?? "");
  const [fingerprint, setFingerprint] = useState(target?.tls_fingerprint ?? "");
  const [interval, setInterval] = useState(target?.poll_interval_s ?? 60);
  const [enabled, setEnabled] = useState(target?.enabled ?? true);
  // "" = match automatically by serial number.
  const [deviceId, setDeviceId] = useState(target?.device_pinned ? (target.device_id ?? "") : "");

  const save = useMutation({
    mutationFn: async () => {
      const body: api.BMCTargetBody = {
        name,
        address,
        username,
        collector_id: collectorId || api.NIL_UUID,
        tls_fingerprint: fingerprint,
        poll_interval_s: interval,
        enabled,
      };
      if (password) body.password = password;
      if (deviceId) body.device_id = deviceId;
      else if (!target || target.device_pinned) body.device_id = api.NIL_UUID;
      if (target) await api.updateBMCTarget(target.id, body);
      else await api.createBMCTarget(body);
    },
    onSuccess: onSaved,
  });

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    save.mutate();
  }

  return (
    <Modal title={target ? `Edit ${target.name}` : "Add BMC"} onClose={onClose}>
      <form style={{ display: "grid", gap: 12 }} onSubmit={onSubmit}>
        <label>
          Name
          <input value={name} onChange={(e) => setName(e.target.value)} required placeholder="dl380-01-ilo" />
        </label>
        <label>
          Address
          <input
            value={address}
            onChange={(e) => setAddress(e.target.value)}
            required
            placeholder="10.99.0.11 or ilo-dl380-01.mgmt.example"
          />
          <span className="field-hint">Host name or IP in the management network, optionally :port. HTTPS is used.</span>
        </label>
        <label>
          iLO account
          <input value={username} onChange={(e) => setUsername(e.target.value)} required placeholder="rmm-monitor" />
          <span className="field-hint">A dedicated account with only the Login privilege (read-only).</span>
        </label>
        <label>
          Password
          <input
            type="password"
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            required={!target}
            placeholder={target ? "unchanged" : ""}
          />
          <span className="field-hint">Stored encrypted; sent to the collector only, sealed to its key.</span>
        </label>
        <label>
          Collector
          <select value={collectorId} onChange={(e) => setCollectorId(e.target.value)}>
            <option value="">— none (not polled) —</option>
            {collectors.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name} ({c.hostname})
              </option>
            ))}
          </select>
        </label>
        <label>
          Certificate fingerprint (SHA-256)
          <input
            value={fingerprint}
            onChange={(e) => setFingerprint(e.target.value)}
            placeholder="optional — leave empty to trust what the collector sees after a manual check"
            className="mono"
          />
          <span className="field-hint">
            The password is never sent to a BMC whose certificate isn't pinned. Leave empty and use “Trust certificate”
            once the collector has reported it.
          </span>
        </label>
        <label>
          Device
          <select value={deviceId} onChange={(e) => setDeviceId(e.target.value)}>
            <option value="">Match automatically by serial number</option>
            {(devices.data?.devices ?? []).map((d) => (
              <option key={d.id} value={d.id}>
                {d.hostname}
              </option>
            ))}
          </select>
        </label>
        <label>
          Poll interval (seconds)
          <input type="number" min={30} max={3600} value={interval} onChange={(e) => setInterval(Number(e.target.value))} />
        </label>
        <label className="inline">
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled
        </label>
        <ErrorText error={save.error} />
        <div className="row-actions">
          <button type="submit" className="primary" disabled={save.isPending}>
            {target ? "Save" : "Add"}
          </button>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </form>
    </Modal>
  );
}

function TrustDialog({
  target,
  onClose,
  onTrusted,
}: {
  target: api.BMCTarget;
  onClose: () => void;
  onTrusted: () => void;
}) {
  const [confirmed, setConfirmed] = useState(false);
  const trust = useMutation({
    mutationFn: () => api.trustBMCCertificate(target.id, target.observed_fingerprint),
    onSuccess: onTrusted,
  });
  return (
    <Modal title={`Trust the certificate of ${target.name}`} onClose={onClose}>
      {target.certificate_status === "mismatch" && (
        <div className="warning">
          The BMC now presents a different certificate than the pinned one. This is expected after replacing the
          certificate or the system board — and is what an attacker in the management network would cause. Check before
          trusting it.
        </div>
      )}
      <p>The collector saw this certificate at {target.address}:</p>
      <div className="secret-box mono">{fmtFingerprint(target.observed_fingerprint)}</div>
      <p className="muted">
        Compare it with the iLO itself (Security › SSL Certificate › SHA-256 fingerprint) or run{" "}
        <code>rmmcollector fingerprint {target.address}</code> on the collector host. Only after it is trusted does the
        collector receive the iLO password.
      </p>
      <label className="inline">
        <input type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} /> I compared the
        fingerprint and it matches
      </label>
      <ErrorText error={trust.error} />
      <div className="row-actions">
        <button type="button" className="primary" disabled={!confirmed || trust.isPending} onClick={() => trust.mutate()}>
          Trust certificate
        </button>
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
    </Modal>
  );
}

function TargetDetail({ id, onClose }: { id: string; onClose: () => void }) {
  const q = useQuery({ queryKey: ["bmc-target", id], queryFn: () => api.getBMCTarget(id), refetchInterval: 30_000 });
  return (
    <Modal title={q.data?.name ?? "BMC"} onClose={onClose} resizable>
      {q.isLoading && <p>Loading…</p>}
      <ErrorText error={q.error} />
      {q.data && <HardwareView target={q.data} />}
    </Modal>
  );
}
