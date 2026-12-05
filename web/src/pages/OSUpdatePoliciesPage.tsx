import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { EmptyState, ErrorText, fmtTime, IconActions, IconButton, PageHeader } from "../components/ui";
import { SiteSelect } from "../components/SiteSelect";
import { EditIcon, TrashIcon } from "../components/icons";
import { INCLUDE_HELP, OS_LABEL, UPGRADE_HELP } from "../components/OSUpdate";

const DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const DAY_ORDER = [1, 2, 3, 4, 5, 6, 0]; // Monday first

const CLASS_LABEL: Record<api.OSPolicyClass, string> = {
  all: "All devices",
  server: "Servers",
  workstation: "Workstations & other endpoints",
};

const REBOOT_LABEL: Record<api.OSUpdateReboot, string> = {
  never: "never restart",
  if_required: "restart if required",
  always: "always restart",
};

function browserTimezone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

function timezones(): string[] {
  try {
    const intl = Intl as unknown as { supportedValuesOf?: (k: string) => string[] };
    const list = intl.supportedValuesOf?.("timeZone");
    if (list && list.length > 0) return list.includes("UTC") ? list : ["UTC", ...list];
  } catch {
    /* older browsers: free text below */
  }
  return [];
}

function fmtDuration(min: number): string {
  const h = Math.floor(min / 60);
  const m = min % 60;
  if (h === 0) return `${m} min`;
  return m === 0 ? `${h} h` : `${h} h ${m} min`;
}

/** "Sat, Sun 22:00 (4 h)" / "Daily 12:30 (2 h)", in the policy's zone. */
export function scheduleText(p: Pick<api.OSUpdatePolicy, "schedule_kind" | "days_of_week" | "start_time" | "duration_minutes" | "timezone">): string {
  const when =
    p.schedule_kind === "daily"
      ? "Daily"
      : DAY_ORDER.filter((d) => p.days_of_week.includes(d))
          .map((d) => DAYS[d])
          .join(", ");
  return `${when} ${p.start_time} (${fmtDuration(p.duration_minutes)}) ${p.timezone}`;
}

// OSUpdatePoliciesPage is the OS update automation: policies that install
// OS updates on a schedule — weekly maintenance windows for servers, a
// daily slot for workstations and other endpoints.
export function OSUpdatePoliciesPage() {
  const { can } = useAuth();
  const canManage = can("osupdates.manage");
  const qc = useQueryClient();
  const [editing, setEditing] = useState<api.OSUpdatePolicy | null>(null);
  const [creating, setCreating] = useState<"server" | "workstation" | null>(null);

  const policies = useQuery({
    queryKey: ["os-update-policies"],
    queryFn: api.listOSUpdatePolicies,
    refetchInterval: 60_000,
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) => api.deleteOSUpdatePolicy(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["os-update-policies"] }),
  });

  const list = policies.data?.policies ?? [];
  const formOpen = creating !== null || editing !== null;

  return (
    <div>
      <PageHeader
        title="OS Update Automation"
        description="Install operating system updates on a schedule. Servers patch in a maintenance window on the days you choose; workstations and other endpoints patch daily. Each window runs once: devices offline for the whole window are skipped until the next one, so nothing patches outside its window."
        actions={
          canManage &&
          !formOpen && (
            <>
              <button type="button" onClick={() => setCreating("workstation")}>
                New daily policy
              </button>
              <button type="button" className="primary" onClick={() => setCreating("server")}>
                New maintenance window
              </button>
            </>
          )
        }
      />
      <ErrorText error={policies.error} />
      <ErrorText error={deleteMut.error} />
      {policies.isLoading && <p>Loading…</p>}

      {formOpen && (
        <PolicyForm
          policy={editing ?? undefined}
          preset={creating ?? "server"}
          onClose={() => {
            setCreating(null);
            setEditing(null);
          }}
        />
      )}

      {!policies.isLoading && list.length === 0 && !formOpen && (
        <EmptyState
          title="No OS update policies yet"
          action={
            canManage && (
              <button type="button" className="primary" onClick={() => setCreating("server")}>
                Create a maintenance window
              </button>
            )
          }
        >
          A typical setup is two policies: servers on a weekly maintenance window (e.g. Sunday
          02:00 for 4 hours) and all other endpoints daily at lunchtime.
        </EmptyState>
      )}

      {list.map((p) => (
        <div className="card" key={p.id}>
          <div className="card-header">
            <strong>{p.name}</strong>
            <span className="muted">{CLASS_LABEL[p.device_class]}</span>
            <span className={p.enabled ? "badge badge-ok" : "badge"}>{p.enabled ? "enabled" : "disabled"}</span>
            {p.enabled && p.window_open && <span className="badge badge-warn">window open</span>}
            {canManage && (
              <IconActions>
                <IconButton
                  label="Edit"
                  name={p.name}
                  icon={<EditIcon />}
                  onClick={() => {
                    setCreating(null);
                    setEditing(p);
                  }}
                />
                <IconButton
                  label="Delete"
                  name={p.name}
                  icon={<TrashIcon />}
                  tone="danger"
                  onClick={() => {
                    if (confirm(`Delete OS update policy "${p.name}"?`)) deleteMut.mutate(p.id);
                  }}
                />
              </IconActions>
            )}
          </div>
          <div className="card-body">
            <ul className="rule-list">
              <li>
                {p.schedule_kind === "daily" ? scheduleText(p) : `Maintenance window: ${scheduleText(p)}`}
              </li>
              <li>
                Scope: {p.scope_type}
                {p.scope_id ? ` (${p.scope_id})` : ""}
                {p.os_filter.length > 0 ? ` · ${p.os_filter.map((o) => OS_LABEL[o] ?? o).join(", ")} only` : " · Windows, Linux and macOS"}
              </li>
              <li>
                Installs {p.include === "security" ? "security updates only" : "all updates"}
                {p.allow_upgrades ? " and feature / major upgrades" : ""} · {REBOOT_LABEL[p.reboot]}
              </li>
            </ul>
            <p className="card-foot">
              {p.next_window_at && `Next window ${fmtTime(p.next_window_at)}. `}
              {p.last_window_at
                ? `Last window ${fmtTime(p.last_window_at)}: ${p.last_job_count} device${p.last_job_count === 1 ? "" : "s"} queued.`
                : "Hasn't run yet."}
            </p>
          </div>
        </div>
      ))}

      <p className="muted">
        Devices count as servers when tagged <code>server</code> (Mark as server on the device page)
        or when the OS reports itself as one (Windows Server, Linux without a desktop); tag a device{" "}
        <code>workstation</code> to override. Devices not scanned yet only match &quot;All devices&quot;
        policies. Devices whose latest scan found nothing to install are skipped.
      </p>
    </div>
  );
}

function PolicyForm({
  policy,
  preset,
  onClose,
}: {
  policy?: api.OSUpdatePolicy;
  preset: "server" | "workstation";
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const isEditing = !!policy;
  const isServer = preset === "server";
  const [name, setName] = useState(policy?.name ?? (isServer ? "Servers – maintenance window" : "Workstations – daily"));
  const [enabled, setEnabled] = useState(policy?.enabled ?? true);
  const [deviceClass, setDeviceClass] = useState<api.OSPolicyClass>(policy?.device_class ?? preset);
  const [scopeType, setScopeType] = useState<api.DeployScopeType>(policy?.scope_type ?? "tenant");
  const [scopeCustomerId, setScopeCustomerId] = useState("");
  const [scopeSiteId, setScopeSiteId] = useState(policy?.scope_type === "site" ? (policy.scope_id ?? "") : "");
  const [scopeDeviceId, setScopeDeviceId] = useState(policy?.scope_type === "device" ? (policy.scope_id ?? "") : "");
  const [scopeCustomerFixed] = useState(policy?.scope_type === "customer" ? (policy.scope_id ?? "") : "");
  const [osFilter, setOsFilter] = useState<api.PackageOS[]>(policy?.os_filter ?? []);
  const [kind, setKind] = useState<api.OSPolicyScheduleKind>(
    policy?.schedule_kind ?? (isServer ? "maintenance_window" : "daily"),
  );
  const [days, setDays] = useState<number[]>(policy?.days_of_week?.length ? policy.days_of_week : [0]);
  const [start, setStart] = useState(policy?.start_time ?? (isServer ? "02:00" : "12:30"));
  const [duration, setDuration] = useState(String(policy?.duration_minutes ?? (isServer ? 240 : 120)));
  const [timezone, setTimezone] = useState(policy?.timezone ?? browserTimezone());
  const [include, setInclude] = useState<api.OSUpdateInclude>(policy?.include ?? "all");
  const [allowUpgrades, setAllowUpgrades] = useState(policy?.allow_upgrades ?? false);
  const [reboot, setReboot] = useState<api.OSUpdateReboot>(policy?.reboot ?? "if_required");
  const [err, setErr] = useState("");
  const zones = timezones();

  const customers = useQuery({
    queryKey: ["customers"],
    queryFn: api.listCustomers,
    enabled: scopeType === "customer" || scopeType === "site",
  });
  const devices = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    enabled: scopeType === "device",
  });

  const mut = useMutation({
    mutationFn: async (body: api.OSUpdatePolicyBody) => {
      if (isEditing) await api.updateOSUpdatePolicy(policy!.id, body);
      else await api.createOSUpdatePolicy(body);
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["os-update-policies"] });
      onClose();
    },
    onError: (e) => setErr((e as Error).message),
  });

  function scopeID(): string {
    switch (scopeType) {
      case "customer":
        return scopeCustomerId || scopeCustomerFixed;
      case "site":
        return scopeSiteId;
      case "device":
        return scopeDeviceId;
      default:
        return "";
    }
  }

  function submit(ev: React.FormEvent) {
    ev.preventDefault();
    setErr("");
    const id = scopeID();
    if (scopeType !== "tenant" && !id) {
      setErr(`Select a ${scopeType} for this policy`);
      return;
    }
    if (kind === "maintenance_window" && days.length === 0) {
      setErr("Pick at least one day for the maintenance window");
      return;
    }
    mut.mutate({
      name,
      enabled,
      scope_type: scopeType,
      scope_id: scopeType === "tenant" ? undefined : id,
      device_class: deviceClass,
      os_filter: osFilter,
      schedule_kind: kind,
      days_of_week: kind === "daily" ? [] : days,
      start_time: start,
      duration_minutes: Number(duration),
      timezone,
      include,
      allow_upgrades: allowUpgrades,
      reboot,
    });
  }

  const toggleDay = (d: number) =>
    setDays((prev) => (prev.includes(d) ? prev.filter((x) => x !== d) : [...prev, d]));
  const toggleOS = (o: api.PackageOS) =>
    setOsFilter((prev) => (prev.includes(o) ? prev.filter((x) => x !== o) : [...prev, o]));

  return (
    <form className="card form" onSubmit={submit}>
      <h3>{isEditing ? "Edit OS update policy" : kind === "daily" ? "New daily OS update policy" : "New maintenance window"}</h3>
      <label>
        Name
        <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={120} />
      </label>

      <fieldset>
        <legend>Which devices</legend>
        <label>
          Device class
          <select value={deviceClass} onChange={(e) => setDeviceClass(e.target.value as api.OSPolicyClass)}>
            <option value="server">Servers</option>
            <option value="workstation">Workstations &amp; other endpoints</option>
            <option value="all">All devices</option>
          </select>
        </label>
        <label>
          Scope
          <select
            value={scopeType}
            onChange={(e) => {
              setScopeType(e.target.value as api.DeployScopeType);
              setScopeCustomerId("");
              setScopeSiteId("");
              setScopeDeviceId("");
            }}
          >
            <option value="tenant">Tenant (all customers)</option>
            <option value="customer">Customer</option>
            <option value="site">Site</option>
            <option value="device">Device</option>
          </select>
        </label>
        {(scopeType === "customer" || scopeType === "site") && (
          <label>
            Customer
            <select
              value={scopeCustomerId || (scopeType === "customer" ? scopeCustomerFixed : "")}
              onChange={(e) => {
                setScopeCustomerId(e.target.value);
                setScopeSiteId("");
              }}
              required={scopeType === "customer" || !scopeSiteId}
            >
              <option value="">Select…</option>
              {(customers.data?.customers ?? []).map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </select>
          </label>
        )}
        {scopeType === "site" && (
          <SiteSelect customerId={scopeCustomerId} value={scopeSiteId} onChange={setScopeSiteId} />
        )}
        {scopeType === "device" && (
          <label>
            Device
            <select value={scopeDeviceId} onChange={(e) => setScopeDeviceId(e.target.value)} required>
              <option value="">Select…</option>
              {(devices.data?.devices ?? []).map((d) => (
                <option key={d.id} value={d.id}>
                  {d.hostname}
                </option>
              ))}
            </select>
          </label>
        )}
        <div className="form-field">
          <span className="form-field-label">Platforms</span>
          <div className="chip-filters">
            {(["windows", "linux", "darwin"] as api.PackageOS[]).map((o) => (
              <button
                key={o}
                type="button"
                className={osFilter.length === 0 || osFilter.includes(o) ? "chip-filter on" : "chip-filter"}
                onClick={() => toggleOS(o)}
              >
                {OS_LABEL[o]}
              </button>
            ))}
          </div>
          <span className="muted">
            {osFilter.length === 0 ? "All platforms." : "Only the highlighted platforms."}
          </span>
        </div>
      </fieldset>

      <fieldset>
        <legend>When</legend>
        <label>
          Schedule
          <select value={kind} onChange={(e) => setKind(e.target.value as api.OSPolicyScheduleKind)}>
            <option value="maintenance_window">Maintenance window (chosen days)</option>
            <option value="daily">Daily</option>
          </select>
        </label>
        {kind === "maintenance_window" && (
          <div className="form-field">
            <span className="form-field-label">Days</span>
            <div className="chip-filters">
              {DAY_ORDER.map((d) => (
                <button
                  key={d}
                  type="button"
                  className={days.includes(d) ? "chip-filter on" : "chip-filter"}
                  onClick={() => toggleDay(d)}
                  aria-pressed={days.includes(d)}
                >
                  {DAYS[d]}
                </button>
              ))}
            </div>
          </div>
        )}
        <div className="form-pair">
          <label>
            Starts at
            <input type="time" value={start} onChange={(e) => setStart(e.target.value)} required />
          </label>
          <label>
            Window length
            <select value={duration} onChange={(e) => setDuration(e.target.value)}>
              {[30, 60, 90, 120, 180, 240, 360, 480, 720, 1440].map((m) => (
                <option key={m} value={m}>
                  {fmtDuration(m)}
                </option>
              ))}
            </select>
          </label>
        </div>
        <label>
          Time zone
          {zones.length > 0 ? (
            <select value={timezone} onChange={(e) => setTimezone(e.target.value)}>
              {!zones.includes(timezone) && <option value={timezone}>{timezone}</option>}
              {zones.map((z) => (
                <option key={z} value={z}>
                  {z}
                </option>
              ))}
            </select>
          ) : (
            <input value={timezone} onChange={(e) => setTimezone(e.target.value)} placeholder="Europe/Amsterdam" />
          )}
        </label>
        <p className="muted">
          Updates start when the window opens. A device that is offline then gets them when it
          reconnects, as long as the window is still open.
        </p>
      </fieldset>

      <fieldset>
        <legend>What</legend>
        <label>
          Updates
          <select value={include} onChange={(e) => setInclude(e.target.value as api.OSUpdateInclude)}>
            <option value="all">All available updates</option>
            <option value="security">Security updates only</option>
          </select>
        </label>
        <p className="muted">{INCLUDE_HELP}</p>
        <label>
          <input type="checkbox" checked={allowUpgrades} onChange={(e) => setAllowUpgrades(e.target.checked)} />{" "}
          Also install feature / major version upgrades
        </label>
        <p className="muted">{UPGRADE_HELP}</p>
        <label>
          Restart
          <select value={reboot} onChange={(e) => setReboot(e.target.value as api.OSUpdateReboot)}>
            <option value="if_required">Restart if the updates require it</option>
            <option value="never">Never restart</option>
            <option value="always">Always restart afterwards</option>
          </select>
        </label>
      </fieldset>

      <label>
        <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled
      </label>

      {err && <p className="error">{err}</p>}
      <div className="form-actions">
        <button type="submit" className="primary" disabled={mut.isPending}>
          {isEditing ? "Save" : "Create"}
        </button>
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
    </form>
  );
}
