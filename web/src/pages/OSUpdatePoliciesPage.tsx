import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { EmptyState, ErrorText, fmtTime, IconActions, IconButton, IconLink, PageHeader } from "../components/ui";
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
  never: "Never restart",
  if_required: "Restart if required",
  always: "Always restart",
};

const BASE = "/os-update-automation";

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
// daily slot for workstations and other endpoints. Policies are listed in a
// table; creating and editing happen on OSUpdatePolicyEditPage.
export function OSUpdatePoliciesPage() {
  const { can } = useAuth();
  const canManage = can("osupdates.manage");
  const qc = useQueryClient();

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
  const needCustomers = list.some((p) => p.scope_type === "customer");
  const needDevices = list.some((p) => p.scope_type === "device");
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers, enabled: needCustomers });
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices, enabled: needDevices });

  function scopeText(p: api.OSUpdatePolicy): string {
    switch (p.scope_type) {
      case "tenant":
        return "All customers";
      case "customer":
        return `Customer: ${customers.data?.customers.find((c) => c.id === p.scope_id)?.name ?? "…"}`;
      case "site":
        return "One site";
      case "device":
        return `Device: ${devices.data?.devices.find((d) => d.id === p.scope_id)?.hostname ?? "…"}`;
      default:
        return p.scope_type;
    }
  }

  return (
    <div>
      <PageHeader
        title="OS Update Automation"
        description="Install operating system updates on a schedule. Servers patch in a maintenance window on the days you choose; workstations and other endpoints patch daily. Each window runs once: devices offline for the whole window are skipped until the next one, so nothing patches outside its window."
        actions={
          canManage && (
            <>
              <Link to={`${BASE}/new?preset=workstation`} className="btn">
                New daily policy
              </Link>
              <Link to={`${BASE}/new?preset=server`} className="btn primary">
                New maintenance window
              </Link>
            </>
          )
        }
      />
      <ErrorText error={policies.error} />
      <ErrorText error={deleteMut.error} />
      {policies.isLoading && <p>Loading…</p>}

      {!policies.isLoading && list.length === 0 && (
        <EmptyState
          title="No OS update policies yet"
          action={
            canManage && (
              <Link to={`${BASE}/new?preset=server`} className="btn primary">
                Create a maintenance window
              </Link>
            )
          }
        >
          A typical setup is two policies: servers on a weekly maintenance window (e.g. Sunday
          02:00 for 4 hours) and all other endpoints daily at lunchtime.
        </EmptyState>
      )}

      {list.length > 0 && (
        <div className="card table-card">
          <table className="data">
            <thead>
              <tr>
                <th>Policy</th>
                <th>Devices</th>
                <th>Schedule</th>
                <th>Installs</th>
                <th>Next window</th>
                <th>Last window</th>
                <th>Status</th>
                {canManage && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {list.map((p) => (
                <tr key={p.id}>
                  <td>
                    {canManage ? <Link to={`${BASE}/${p.id}`}>{p.name}</Link> : <strong>{p.name}</strong>}
                  </td>
                  <td style={{ fontSize: 12.5 }}>
                    <div>{CLASS_LABEL[p.device_class]}</div>
                    <div className="muted">
                      {scopeText(p)} ·{" "}
                      {p.os_filter.length > 0 ? p.os_filter.map((o) => OS_LABEL[o] ?? o).join(", ") : "all platforms"}
                    </div>
                  </td>
                  <td style={{ fontSize: 12.5 }}>
                    <div>{p.schedule_kind === "daily" ? "Daily" : "Maintenance window"}</div>
                    <div className="muted">{scheduleText(p)}</div>
                  </td>
                  <td style={{ fontSize: 12.5 }}>
                    <div>
                      {p.include === "security" ? "Security updates" : "All updates"}
                      {p.allow_upgrades ? " + upgrades" : ""}
                    </div>
                    <div className="muted">{REBOOT_LABEL[p.reboot]}</div>
                  </td>
                  <td className="muted">{p.enabled && p.next_window_at ? fmtTime(p.next_window_at) : "—"}</td>
                  <td className="muted">
                    {p.last_window_at ? (
                      <>
                        {fmtTime(p.last_window_at)}
                        <div style={{ fontSize: 12 }}>
                          {p.last_job_count} device{p.last_job_count === 1 ? "" : "s"} queued
                        </div>
                      </>
                    ) : (
                      "Hasn't run yet"
                    )}
                  </td>
                  <td>
                    <span className={p.enabled ? "badge badge-ok" : "badge"}>{p.enabled ? "enabled" : "disabled"}</span>
                    {p.enabled && p.window_open && (
                      <span className="badge badge-warn" style={{ marginLeft: 6 }}>
                        window open
                      </span>
                    )}
                  </td>
                  {canManage && (
                    <td>
                      <IconActions>
                        <IconLink label="Edit" name={p.name} icon={<EditIcon />} to={`${BASE}/${p.id}`} />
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
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <p className="muted">
        Devices count as servers when tagged <code>server</code> (Mark as server on the device page)
        or when the OS reports itself as one (Windows Server, Linux without a desktop); tag a device{" "}
        <code>workstation</code> to override. Devices not scanned yet only match &quot;All devices&quot;
        policies. Devices whose latest scan found nothing to install are skipped.
      </p>
    </div>
  );
}

// OSUpdatePolicyEditPage creates (/os-update-automation/new?preset=server|workstation)
// or edits (/os-update-automation/:id) one policy, on a page with tabs.
export function OSUpdatePolicyEditPage() {
  const { id } = useParams();
  const isNew = !id || id === "new";
  const [params] = useSearchParams();
  const preset = params.get("preset") === "workstation" ? "workstation" : "server";
  const policies = useQuery({
    queryKey: ["os-update-policies"],
    queryFn: api.listOSUpdatePolicies,
    enabled: !isNew,
  });

  if (!isNew) {
    if (policies.isLoading) return <p>Loading policy…</p>;
    if (policies.error) return <ErrorText error={policies.error} />;
    const policy = policies.data?.policies.find((p) => p.id === id);
    if (!policy) {
      return (
        <div>
          <PageHeader eyebrow={<Link to={BASE}>OS Update Automation</Link>} title="Policy not found" />
          <p className="muted">This policy no longer exists.</p>
        </div>
      );
    }
    return <PolicyEditor key={policy.id} policy={policy} preset={policy.device_class === "server" ? "server" : "workstation"} />;
  }
  return <PolicyEditor key={`new-${preset}`} preset={preset} />;
}

type Tab = "general" | "devices" | "schedule" | "updates";
const TAB_LABEL: Record<Tab, string> = {
  general: "General",
  devices: "Devices",
  schedule: "Schedule",
  updates: "Updates",
};

function PolicyEditor({ policy, preset }: { policy?: api.OSUpdatePolicy; preset: "server" | "workstation" }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const { can } = useAuth();
  const canManage = can("osupdates.manage");
  const isEditing = !!policy;
  const isServer = preset === "server";
  const [tab, setTab] = useState<Tab>("general");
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
      navigate(BASE);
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

  // Fields on tabs that aren't shown get no browser validation, so every
  // check is done here and opens the tab with the problem.
  function fail(t: Tab, msg: string) {
    setTab(t);
    setErr(msg);
  }

  function submit(ev: React.FormEvent) {
    ev.preventDefault();
    setErr("");
    const id = scopeID();
    if (!name.trim()) return fail("general", "Give the policy a name");
    if (scopeType !== "tenant" && !id) return fail("devices", `Select a ${scopeType} for this policy`);
    if (!start) return fail("schedule", "Set the time the window starts");
    if (kind === "maintenance_window" && days.length === 0) {
      return fail("schedule", "Pick at least one day for the maintenance window");
    }
    mut.mutate({
      name: name.trim(),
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

  const title = isEditing ? policy!.name : kind === "daily" ? "New daily OS update policy" : "New maintenance window";
  const summary = scheduleText({
    schedule_kind: kind,
    days_of_week: kind === "daily" ? [] : days,
    start_time: start,
    duration_minutes: Number(duration),
    timezone,
  });

  return (
    <div>
      <PageHeader
        eyebrow={<Link to={BASE}>OS Update Automation</Link>}
        title={title}
        description={
          isEditing
            ? policy!.last_window_at
              ? `Last window ${fmtTime(policy!.last_window_at)}: ${policy!.last_job_count} device${policy!.last_job_count === 1 ? "" : "s"} queued.${policy!.next_window_at ? ` Next window ${fmtTime(policy!.next_window_at)}.` : ""}`
              : `Hasn't run yet.${policy!.next_window_at ? ` Next window ${fmtTime(policy!.next_window_at)}.` : ""}`
            : "Choose the devices, the schedule and what to install."
        }
      />

      <form onSubmit={submit}>
        <fieldset disabled={!canManage} style={{ border: 0, padding: 0, margin: 0 }}>
          <div className="tabs" role="tablist">
            {(Object.keys(TAB_LABEL) as Tab[]).map((t) => (
              <button
                key={t}
                type="button"
                role="tab"
                aria-selected={tab === t}
                className={tab === t ? "tab active" : "tab"}
                onClick={() => setTab(t)}
              >
                {TAB_LABEL[t]}
              </button>
            ))}
          </div>

          <div className="card form" role="tabpanel">
            {tab === "general" && (
              <>
                <label>
                  Name
                  <input value={name} onChange={(e) => setName(e.target.value)} maxLength={120} />
                </label>
                <label>
                  <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled
                </label>
                <p className="muted">
                  {CLASS_LABEL[deviceClass]} · {summary} ·{" "}
                  {include === "security" ? "security updates only" : "all updates"}
                  {allowUpgrades ? " and upgrades" : ""} · {REBOOT_LABEL[reboot].toLowerCase()}
                </p>
              </>
            )}

            {tab === "devices" && (
              <>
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
                    <select value={scopeDeviceId} onChange={(e) => setScopeDeviceId(e.target.value)}>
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
              </>
            )}

            {tab === "schedule" && (
              <>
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
                    <input type="time" value={start} onChange={(e) => setStart(e.target.value)} />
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
              </>
            )}

            {tab === "updates" && (
              <>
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
              </>
            )}

            {err && <p className="error">{err}</p>}
            <div className="form-actions">
              {canManage && (
                <button type="submit" className="primary" disabled={mut.isPending}>
                  {isEditing ? "Save" : "Create"}
                </button>
              )}
              <Link to={BASE} className="btn">
                Cancel
              </Link>
            </div>
          </div>
        </fieldset>
      </form>
    </div>
  );
}
