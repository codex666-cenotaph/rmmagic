import { ReactNode, useId, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import {
  IconActions,
  IconButton,
  DeviceStatusBadge,
  ErrorText,
  fmtBytes,
  fmtRelative,
  HealthBadge,
} from "../components/ui";
import { StatCard } from "../components/charts";
import { RemoteControlButton } from "../components/RemoteControl";
import { SoftwareTab } from "./DeviceSoftwareTab";
import { DeviceLogTab } from "./DeviceLogTab";
import { DeviceOSUpdatesTab } from "./DeviceOSUpdatesTab";
import { DeviceHealthTab } from "./DeviceHealthTab";
import { AlertKnowledgeButton } from "./AlertsPage";
import { AlertRuleCell, alertAIContext } from "../components/packs";
import { HardwareView } from "../components/HardwareView";
import { RebootButton, UpdateOSButton } from "../components/OSUpdate";
import { TrashIcon, CheckIcon } from "../components/icons";

type Tab = "stats" | "inventory" | "software" | "hardware" | "os-updates" | "health" | "alerts" | "log";

export function DeviceDetailPage() {
  const { id = "" } = useParams<{ id: string }>();
  const { can } = useAuth();
  const canManage = can("devices.manage");
  const qc = useQueryClient();
  const [tab, setTab] = useState<Tab>("stats");

  const device = useQuery({
    queryKey: ["devices", id],
    queryFn: () => api.getDevice(id),
    refetchInterval: 15_000,
  });
  const stats = useQuery({
    queryKey: ["device-stats", id],
    queryFn: () => api.getDeviceStats(id),
    refetchInterval: 30_000,
    enabled: tab === "stats",
  });
  const inventory = useQuery({
    queryKey: ["device-inventory", id],
    queryFn: () => api.getInventory(id),
    enabled: tab === "inventory",
  });
  const deviceAlerts = useQuery({
    queryKey: ["alerts", "device", id],
    queryFn: () => api.listAlerts({ device_id: id, limit: 100 }),
    enabled: tab === "alerts",
  });
  // Out-of-band hardware (BMC / iLO): the tab appears when a BMC is
  // linked to the device.
  const hardware = useQuery({
    queryKey: ["device-hardware", id],
    queryFn: () => api.getDeviceHardware(id),
    refetchInterval: tab === "hardware" ? 30_000 : false,
  });

  // Pending restart / in-flight state for the hero's Restart button
  // (shared with the OS Updates tab's query).
  const osStatus = useQuery({
    queryKey: ["device-os-updates", id],
    queryFn: () => api.getDeviceOSUpdates(id),
    refetchInterval: 30_000,
    enabled: can("osupdates.install"),
  });

  const decommissionMut = useMutation({
    mutationFn: () => api.decommissionDevice(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["devices"] });
      void qc.invalidateQueries({ queryKey: ["devices", id] });
    },
  });

  const refreshInvMut = useMutation({
    mutationFn: () => api.refreshInventory(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["device-inventory", id] });
      void qc.invalidateQueries({ queryKey: ["device-software", id] });
    },
  });

  const channelMut = useMutation({
    mutationFn: (channel: api.ReleaseChannel) => api.setUpdateChannel(id, channel),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["devices", id] }),
  });

  if (device.isLoading) return <p>Loading device…</p>;
  if (device.error)
    return (
      <p className="error">
        Failed to load device: {(device.error as Error).message}
      </p>
    );

  const d = device.data!;
  const decommissioned = d.status === "decommissioned";
  const dotClass = decommissioned ? "decom" : d.online ? "online" : "offline";

  return (
    <div className="device-page">
      <div className="hero-breadcrumb">
        <Link to="/devices">Devices</Link>
        <span aria-hidden="true">/</span>
        <span>{d.hostname}</span>
      </div>

      <div className="device-hero card">
        <div className="hero-main">
          <div className="hero-title">
            <span className={`status-dot ${dotClass}`} aria-hidden="true" />
            <h1>{d.hostname}</h1>
            <DeviceStatusBadge status={d.status} online={d.online} />
            {d.must_reenroll && <span className="badge badge-error">must re-enroll</span>}
            {d.away ? (
              <span className="last-known" title={`Last known health, as of ${fmtRelative(d.away.as_of)}`}>
                <HealthBadge status={d.health} reason={d.health_reason} />
              </span>
            ) : (
              <HealthBadge status={d.health} reason={d.health_reason} />
            )}
          </div>
          <div className="hero-meta">
            <MetaItem label="Customer" value={d.customer_name} />
            <MetaItem label="Site" value={d.site_name} />
            <MetaItem label="Operating system" value={`${d.os} (${d.arch})`} />
            <MetaItem label="Agent version" value={d.agent_version} mono />
            <MetaItem label="Update channel" value={d.update_channel} />
            <MetaItem label="Last seen" value={fmtRelative(d.last_seen_at)} />
            <MetaItem label="Enrolled" value={fmtRelative(d.created_at)} />
          </div>
        </div>
        {!decommissioned && (
          <div className="hero-actions">
            <RemoteControlButton device={d} />
            <UpdateOSButton device={d} />
            <RebootButton
              device={d}
              rebootPending={osStatus.data?.status.reboot_required}
              busy={osStatus.data?.status.reboot_in_flight || osStatus.data?.status.install_in_flight}
            />
            {canManage && (
              <>
                <label className="inline-label">
                  Channel
                  <select
                    value={d.update_channel}
                    disabled={channelMut.isPending}
                    onChange={(e) =>
                      channelMut.mutate(e.target.value as api.ReleaseChannel)
                    }
                  >
                    <option value="stable">stable</option>
                    <option value="beta">beta</option>
                  </select>
                </label>
                <button
                  type="button"
                  className="icon-btn icon-danger"
                  aria-label="Decommission device"
                  title="Decommission device"
                  disabled={decommissionMut.isPending}
                  onClick={() => {
                    if (
                      confirm(
                        `Decommission "${d.hostname}"? The agent will be disconnected and its identity revoked. This cannot be undone.`,
                      )
                    )
                      decommissionMut.mutate();
                  }}
                >
                  <TrashIcon />
                </button>
              </>
            )}
          </div>
        )}
      </div>
      <ErrorText error={decommissionMut.error} />

      {d.must_reenroll && (
        <div className="warning reenroll-banner" role="alert">
          <strong>Must re-enroll.</strong> This device's identity key is classical Ed25519 (enrolled before the switch
          to post-quantum signatures), so the server refuses its connection and uploads, and it receives no commands.
          Reinstall the current agent on the device and enroll it with a new enrollment token, then decommission this
          entry. See Settings → Post-quantum status.
        </div>
      )}

      <TagsEditor device={d} canManage={canManage} />

      <div className="tabs" role="tablist">
        {(["stats", "inventory", "software", ...(hardware.data?.target ? ["hardware"] : []), "os-updates", "health", "alerts", ...(can("scripts.read") ? ["log"] : [])] as Tab[]).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setTab(t)}
          >
            {t === "os-updates" ? "OS Updates" : t.charAt(0).toUpperCase() + t.slice(1)}
          </button>
        ))}
      </div>

      {tab === "stats" && (
        <StatsTab
          samples={stats.data?.samples ?? []}
          isLoading={stats.isLoading}
          error={stats.error}
        />
      )}

      {tab === "inventory" && (
        <InventoryTab
          canManage={canManage}
          data={inventory.data ?? null}
          isLoading={inventory.isLoading}
          error={inventory.error}
          onRefresh={() => refreshInvMut.mutate()}
          refreshing={refreshInvMut.isPending}
        />
      )}

      {tab === "software" && <SoftwareTab device={d} canManage={canManage} />}

      {tab === "hardware" && hardware.data?.target && <HardwareView target={hardware.data.target} />}

      {tab === "os-updates" && <DeviceOSUpdatesTab device={d} />}

      {tab === "health" && <DeviceHealthTab device={d} />}

      {tab === "alerts" && (
        <AlertsTab
          alerts={deviceAlerts.data?.alerts ?? []}
          isLoading={deviceAlerts.isLoading}
          error={deviceAlerts.error}
        />
      )}

      {tab === "log" && <DeviceLogTab deviceId={d.id} />}
    </div>
  );
}

const SERVER_TAG = "server";

function TagsEditor({
  device,
  canManage,
}: {
  device: api.Device;
  canManage: boolean;
}) {
  const qc = useQueryClient();
  const [input, setInput] = useState("");
  const tagsQ = useQuery({
    queryKey: ["devices", device.id, "tags"],
    queryFn: () => api.getDeviceTags(device.id),
  });
  const tags = tagsQ.data?.tags ?? device.tags ?? [];
  const details = tagsQ.data?.details ?? [];
  const detail = (t: string) => details.find((x) => x.tag === t);
  const isServer = tags.includes(SERVER_TAG);
  const serverDetail = detail(SERVER_TAG);

  const done = () => {
    void qc.invalidateQueries({ queryKey: ["devices"] });
    void qc.invalidateQueries({ queryKey: ["devices", device.id] });
    setInput("");
  };
  const mut = useMutation({ mutationFn: (next: string[]) => api.setDeviceTags(device.id, next), onSuccess: done });
  const action = useMutation({
    mutationFn: ({ kind, tag }: { kind: "suppress" | "restore" | "pin" | "unpin"; tag: string }) =>
      kind === "suppress"
        ? api.suppressDeviceTag(device.id, tag)
        : kind === "restore"
          ? api.restoreDeviceTag(device.id, tag)
          : kind === "pin"
            ? api.addManualTag(device.id, tag)
            : api.removeManualTag(device.id, tag),
    onSuccess: done,
  });
  const busy = mut.isPending || action.isPending;

  function save(next: string[]) {
    // De-dupe and normalize client-side; the server validates again.
    // Leaving out an automatic tag suppresses it on this device.
    const seen = new Set<string>();
    const cleaned = next
      .map((t) => t.trim().toLowerCase())
      .filter((t) => t && !seen.has(t) && (seen.add(t), true));
    mut.mutate(cleaned);
  }

  const autoOnly = (t: string) => {
    const d = detail(t);
    return !!d && d.automatic && !d.manual;
  };
  const sources = (d: api.TagDetail | undefined) =>
    (d?.grants ?? []).filter((g) => g.granted).map((g) => g.pack_name).join(", ");
  const suppressed = details.filter((d) => d.suppressed && d.grants.some((g) => g.granted));
  const pending = details.filter((d) => !d.applied && !d.suppressed && d.grants.some((g) => g.pending === "add"));
  const conflicts = details.filter((d) => d.blocked === "role_conflict");
  const automatic = details.filter((d) => d.applied && d.automatic);

  return (
    <div className="card">
      <div className="card-header">
        <strong>Tags</strong>
        {canManage && (
          <button
            type="button"
            className="btn-sm"
            disabled={busy}
            title={
              isServer && autoOnly(SERVER_TAG)
                ? "Remove the automatic server tag from this device; the OS pack will not add it again until you restore it."
                : "Servers run 24/7; the recommended Agent setup alerts on servers that drop off."
            }
            onClick={() =>
              save(isServer ? tags.filter((t) => t !== SERVER_TAG) : [...tags, SERVER_TAG])
            }
          >
            {isServer ? "Unmark as server" : "Mark as server"}
          </button>
        )}
      </div>
      <div className="card-body">
        <div className="tag-row">
          {tags.length === 0 && <span className="muted">No tags.</span>}
          {tags.map((t) => {
            const auto = autoOnly(t);
            const cls = auto ? "badge badge-auto" : t === SERVER_TAG ? "badge badge-ok" : "badge";
            return (
              <span
                key={t}
                className={cls}
                title={auto ? `Automatic: added by ${sources(detail(t))}` : "Set by a person"}
              >
                {t}
                {auto && <span className="auto-mark">auto</span>}
                {canManage && (
                  <button
                    type="button"
                    className="tag-remove"
                    aria-label={auto ? `Remove automatic tag ${t} from this device` : `Remove tag ${t}`}
                    title={auto ? "Remove from this device (stays off until restored)" : "Remove tag"}
                    disabled={busy}
                    onClick={() => save(tags.filter((x) => x !== t))}
                  >
                    ×
                  </button>
                )}
              </span>
            );
          })}
        </div>
        {(automatic.length > 0 || suppressed.length > 0 || pending.length > 0 || conflicts.length > 0) && (
          <ul className="tag-sources">
            {automatic.map((d) => (
              <li key={"a" + d.tag}>
                <span className="badge badge-auto">{d.tag}</span>
                <span className="muted">
                  {d.manual ? "also set by hand; " : ""}added by{" "}
                  {d.grants
                    .filter((g) => g.granted)
                    .map((g) => `${g.pack_name}: ${g.reason}`)
                    .join("; ")}{" "}
                  · since {fmtRelative(d.grants.find((g) => g.granted)?.since ?? null)}
                  {d.grants.some((g) => g.pending === "remove") && " · condition no longer holds, removal pending"}
                </span>
                {canManage && (
                  <span className="actions">
                    {d.manual ? (
                      <button type="button" className="btn-sm" disabled={busy} onClick={() => action.mutate({ kind: "unpin", tag: d.tag })}>
                        Drop manual tag
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="btn-sm"
                        disabled={busy}
                        title="Keep the tag even when no pack grants it any more"
                        onClick={() => action.mutate({ kind: "pin", tag: d.tag })}
                      >
                        Keep as manual tag
                      </button>
                    )}
                  </span>
                )}
              </li>
            ))}
            {suppressed.map((d) => (
              <li key={"s" + d.tag}>
                <span className="badge badge-suppressed">{d.tag}</span>
                <span className="muted">removed from this device by a person; {sources(d)} would add it</span>
                {canManage && (
                  <span className="actions">
                    <button type="button" className="btn-sm" disabled={busy} onClick={() => action.mutate({ kind: "restore", tag: d.tag })}>
                      Restore
                    </button>
                  </span>
                )}
              </li>
            ))}
            {pending.map((d) => (
              <li key={"p" + d.tag}>
                <span className="badge">{d.tag}</span>
                <span className="muted">
                  will be added by {d.grants.filter((g) => g.pending === "add").map((g) => g.pack_name).join(", ")} once its
                  condition holds a few minutes ({d.grants.find((g) => g.pending === "add")?.reason})
                </span>
              </li>
            ))}
            {conflicts.map((d) => (
              <li key={"c" + d.tag}>
                <span className="badge badge-suppressed">{d.tag}</span>
                <span className="muted">
                  not applied: a device is never tagged both server and workstation (the other role is set by hand or also
                  detected)
                </span>
              </li>
            ))}
          </ul>
        )}
        {canManage && (
          <form
            className="tag-add"
            onSubmit={(e) => {
              e.preventDefault();
              if (input.trim()) save([...tags, input]);
            }}
          >
            <input
              value={input}
              onChange={(e) => setInput(e.target.value)}
              placeholder="Add a tag…"
              maxLength={32}
            />
            <button type="submit" disabled={busy || !input.trim()}>
              Add
            </button>
          </form>
        )}
        <ErrorText error={mut.error ?? action.error} />
        {isServer && (
          <p className="muted">
            Tagged <code>server</code>
            {serverDetail && autoOnly(SERVER_TAG) ? " automatically by the OS pack" : ""}. With the Agent pack assigned to the{" "}
            <code>server</code> tag (the recommended setup on the Packs page), this device alerts when it goes offline.
          </p>
        )}
        {tagsQ.data && !tagsQ.data.auto_tagging && (
          <p className="muted">Automatic tagging is switched off for this tenant (Packs page).</p>
        )}
      </div>
    </div>
  );
}

function InventoryTab({
  canManage,
  data,
  isLoading,
  error,
  onRefresh,
  refreshing,
}: {
  canManage: boolean;
  data: api.Inventory | null;
  isLoading: boolean;
  error: unknown;
  onRefresh: () => void;
  refreshing: boolean;
}) {
  const [pkgFilter, setPkgFilter] = useState("");

  if (isLoading) return <p>Loading inventory…</p>;
  if (error) return <ErrorText error={error} />;

  const hw = data?.hw;
  const packages = data?.packages ?? [];
  const services = data?.services ?? [];
  const filteredPkgs = pkgFilter
    ? packages.filter((p) =>
        p.name.toLowerCase().includes(pkgFilter.toLowerCase()),
      )
    : packages;

  return (
    <div>
      <div className="toolbar">
        <span className="muted">
          {data?.hw_collected_at
            ? `Collected ${fmtRelative(data.hw_collected_at)}`
            : "No inventory collected yet"}
        </span>
        {canManage && (
          <button
            type="button"
            disabled={refreshing}
            onClick={onRefresh}
            title="Request the agent to re-collect inventory now"
          >
            {refreshing ? "Requesting…" : "Refresh now"}
          </button>
        )}
      </div>

      {hw && (
        <div className="card">
          <h3>Hardware</h3>
          <table className="kv-table">
            <tbody>
              <tr>
                <th>Hostname</th>
                <td>{hw.hostname}</td>
              </tr>
              <tr>
                <th>Platform</th>
                <td>
                  {hw.platform} {hw.platform_version}
                </td>
              </tr>
              <tr>
                <th>Kernel</th>
                <td>{hw.kernel_version}</td>
              </tr>
              {(hw.system_vendor || hw.system_model) && (
                <tr>
                  <th>System</th>
                  <td>
                    {hw.system_vendor} {hw.system_model}
                  </td>
                </tr>
              )}
              {hw.system_serial && (
                <tr>
                  <th>Serial number</th>
                  <td className="mono">{hw.system_serial}</td>
                </tr>
              )}
              {hw.virtualization && (
                <tr>
                  <th>Virtualization</th>
                  <td>{hw.virtualization}</td>
                </tr>
              )}
              <tr>
                <th>CPU</th>
                <td>
                  {hw.cpu_model} ({hw.cpu_cores} cores)
                </td>
              </tr>
              <tr>
                <th>Memory</th>
                <td>{fmtBytes(hw.mem_total)}</td>
              </tr>
            </tbody>
          </table>

          {hw.disks.length > 0 && (
            <>
              <h4>Disks</h4>
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Device</th>
                    <th>Mount</th>
                    <th>FS</th>
                    <th>Size</th>
                  </tr>
                </thead>
                <tbody>
                  {hw.disks.map((disk) => (
                    <tr key={disk.mount}>
                      <td className="muted">{disk.device}</td>
                      <td>{disk.mount}</td>
                      <td className="muted">{disk.fstype}</td>
                      <td>{fmtBytes(disk.total)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}

          {hw.nics.length > 0 && (
            <>
              <h4>Network interfaces</h4>
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>MAC</th>
                    <th>IPs</th>
                  </tr>
                </thead>
                <tbody>
                  {hw.nics.map((nic) => (
                    <tr key={nic.name}>
                      <td>{nic.name}</td>
                      <td className="muted mono">{nic.mac}</td>
                      <td className="muted">{nic.ips.join(", ")}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}
        </div>
      )}

      {packages.length > 0 && (
        <div className="card">
          <h3>
            Packages{" "}
            <span className="muted">
              ({packages.length})
              {data?.sw_collected_at
                ? ` — collected ${fmtRelative(data.sw_collected_at)}`
                : ""}
            </span>
          </h3>
          <input
            className="filter-input"
            placeholder="Filter packages…"
            value={pkgFilter}
            onChange={(e) => setPkgFilter(e.target.value)}
          />
          <table className="data-table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Version</th>
                <th>Arch</th>
              </tr>
            </thead>
            <tbody>
              {filteredPkgs.slice(0, 500).map((pkg) => (
                <tr key={pkg.name + "@" + pkg.version}>
                  <td>{pkg.name}</td>
                  <td className="muted">{pkg.version}</td>
                  <td className="muted">{pkg.arch ?? ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {filteredPkgs.length > 500 && (
            <p className="muted">
              Showing 500 of {filteredPkgs.length} packages. Narrow the filter
              to see more.
            </p>
          )}
        </div>
      )}

      {services.length > 0 && (
        <div className="card">
          <h3>
            Services{" "}
            <span className="muted">
              ({services.length})
              {data?.services_updated_at
                ? ` — updated ${fmtRelative(data.services_updated_at)}`
                : ""}
            </span>
          </h3>
          <table className="data-table">
            <thead>
              <tr>
                <th>Service</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {services.map((svc) => (
                <tr key={svc.name}>
                  <td>{svc.name}</td>
                  <td>
                    <span
                      className={
                        svc.state === "running"
                          ? "badge badge-ok"
                          : "badge badge-warn"
                      }
                    >
                      {svc.state}
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {!hw && packages.length === 0 && services.length === 0 && (
        <p className="muted">
          No inventory collected yet. The agent uploads on start and every 12
          hours.
        </p>
      )}
    </div>
  );
}

function AlertsTab({
  alerts,
  isLoading,
  error,
}: {
  alerts: api.Alert[];
  isLoading: boolean;
  error: unknown;
}) {
  const qc = useQueryClient();
  const ackMut = useMutation({
    mutationFn: (alertId: string) => api.ackAlert(alertId),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["alerts"] }),
  });

  if (isLoading) return <p>Loading alerts…</p>;
  if (error) return <ErrorText error={error} />;
  if (alerts.length === 0) return <p className="muted">No alerts for this device.</p>;

  return (
    <div className="card">
      <table className="data-table">
        <thead>
          <tr>
            <th>Rule</th>
            <th>Severity</th>
            <th>Message</th>
            <th>Status</th>
            <th>Fired</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          {alerts.map((a) => (
            <tr key={a.id} data-alert-id={a.id} data-ai-context={alertAIContext(a)}>
              <td>
                <AlertRuleCell alert={a} />
              </td>
              <td>
                <span
                  className={
                    a.severity === "critical"
                      ? "badge badge-error"
                      : "badge badge-warn"
                  }
                >
                  {a.severity}
                </span>
              </td>
              <td>{a.message}</td>
              <td>
                <span
                  className={
                    a.status === "firing"
                      ? "badge badge-error"
                      : "badge badge-ok"
                  }
                >
                  {a.status}
                </span>
              </td>
              <td className="muted">{fmtRelative(a.fired_at)}</td>
              <td>
                <IconActions>
                  <AlertKnowledgeButton alert={a} />
                  {a.status === "firing" && !a.acked_at && (
                    <IconButton
                      label="Acknowledge"
                      icon={<CheckIcon />}
                      tone="primary"
                      disabled={ackMut.isPending}
                      onClick={() => ackMut.mutate(a.id)}
                    />
                  )}
                </IconActions>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function MetaItem({
  label,
  value,
  mono,
}: {
  label: string;
  value: ReactNode;
  mono?: boolean;
}) {
  return (
    <div className="meta-item">
      <span className="meta-label">{label}</span>
      <span className={mono ? "meta-value mono" : "meta-value"}>{value}</span>
    </div>
  );
}

function StatsTab({
  samples,
  isLoading,
  error,
}: {
  samples: api.StatsSample[];
  isLoading: boolean;
  error: unknown;
}) {
  if (isLoading) return <p>Loading stats…</p>;
  if (error) return <ErrorText error={error} />;
  if (samples.length === 0) {
    return (
      <div className="panel">
        <p className="muted">
          No telemetry yet. Charts fill in as the agent reports (≈60s interval).
        </p>
      </div>
    );
  }

  const latest = samples[samples.length - 1];
  const memMax = samples.reduce((m, s) => Math.max(m, s.mem_total), 0);
  const memPct = latest.mem_total > 0 ? (latest.mem_used / latest.mem_total) * 100 : 0;
  const disks = latest.disks ?? [];
  const peakDisk = disks.reduce(
    (best, dk) => {
      const pct = dk.total > 0 ? (dk.used / dk.total) * 100 : 0;
      return pct > best.pct ? { pct, mount: dk.mount } : best;
    },
    { pct: 0, mount: "—" },
  );

  return (
    <div className="stats-tab">
      <div className="stat-grid">
        <StatCard
          label="CPU"
          value={`${Math.round(latest.cpu_pct)}%`}
          sub="current utilization"
          tone={latest.cpu_pct >= 90 ? "error" : latest.cpu_pct >= 70 ? "warn" : "ok"}
        />
        <StatCard
          label="Memory"
          value={`${Math.round(memPct)}%`}
          sub={`${fmtBytes(latest.mem_used)} / ${fmtBytes(latest.mem_total)}`}
          tone={memPct >= 90 ? "error" : memPct >= 75 ? "warn" : "ok"}
        />
        <StatCard
          label="Disk (peak)"
          value={`${Math.round(peakDisk.pct)}%`}
          sub={peakDisk.mount}
          tone={peakDisk.pct >= 90 ? "error" : peakDisk.pct >= 75 ? "warn" : "ok"}
        />
      </div>

      <div className="chart-grid">
        <MetricCard
          title="CPU utilization"
          current={`${Math.round(latest.cpu_pct)}%`}
          values={samples.map((s) => s.cpu_pct)}
          yMin={0}
          yMax={100}
          color="var(--accent)"
        />
        <MetricCard
          title="Memory used"
          current={fmtBytes(latest.mem_used)}
          values={samples.map((s) => s.mem_used)}
          yMin={0}
          yMax={memMax > 0 ? memMax : 1}
          color="var(--chart-4)"
        />
      </div>

      <div className="panel">
        <h2>Disk usage</h2>
        {disks.length === 0 ? (
          <p className="muted">No disk data yet.</p>
        ) : (
          disks.map((disk) => {
            const pct = disk.total > 0 ? (disk.used / disk.total) * 100 : 0;
            const color =
              pct >= 90 ? "var(--error)" : pct >= 75 ? "var(--warn)" : "var(--accent)";
            return (
              <div key={disk.mount} className="disk-row">
                <span className="disk-mount">{disk.mount}</span>
                <span className="disk-bar">
                  <span
                    className="disk-bar-fill"
                    style={{ width: `${Math.min(pct, 100)}%`, background: color }}
                  />
                </span>
                <span className="muted disk-figures">
                  {fmtBytes(disk.used)} / {fmtBytes(disk.total)} ({pct.toFixed(0)}%)
                </span>
              </div>
            );
          })
        )}
      </div>
      <p className="muted">Showing the last hour. Refreshes every 30s.</p>
    </div>
  );
}

export function MetricCard({
  title,
  current,
  values,
  yMin,
  yMax,
  color,
}: {
  title: string;
  current: string;
  values: number[];
  yMin: number;
  yMax: number;
  color: string;
}) {
  return (
    <div className="panel metric-card">
      <div className="metric-head">
        <h2>{title}</h2>
        <span className="metric-current" style={{ color }}>
          {current}
        </span>
      </div>
      <AreaSpark values={values} yMin={yMin} yMax={yMax} color={color} />
    </div>
  );
}

function AreaSpark({
  values,
  yMin,
  yMax,
  color,
}: {
  values: number[];
  yMin: number;
  yMax: number;
  color: string;
}) {
  const gradId = useId();
  const W = 320;
  const H = 84;
  if (values.length === 0) return <p className="muted">No data yet.</p>;
  const span = yMax - yMin || 1;
  const xy = (v: number, i: number) => {
    const x = values.length === 1 ? W / 2 : (i / (values.length - 1)) * W;
    const y = H - ((Math.min(Math.max(v, yMin), yMax) - yMin) / span) * H;
    return [x, y] as const;
  };
  const line = values.map((v, i) => xy(v, i).join(",")).join(" ");
  const [lastX, lastY] = xy(values[values.length - 1], values.length - 1);
  const area = `0,${H} ${line} ${W},${H}`;
  return (
    <svg
      className="area-spark"
      viewBox={`0 0 ${W} ${H}`}
      preserveAspectRatio="none"
      role="img"
    >
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stopColor={color} stopOpacity="0.28" />
          <stop offset="100%" stopColor={color} stopOpacity="0" />
        </linearGradient>
      </defs>
      <polygon points={area} fill={`url(#${gradId})`} />
      <polyline
        points={line}
        fill="none"
        stroke={color}
        strokeWidth="2"
        vectorEffect="non-scaling-stroke"
      />
      <circle cx={lastX} cy={lastY} r="3" fill={color} vectorEffect="non-scaling-stroke" />
    </svg>
  );
}
