// API client for rmmagic M1 surface. See docs/API.md.

const BASE = "/api/v1";

export class ApiError extends Error {
  status: number;
  // Structured error payload, e.g. the 409 blast-radius confirmation.
  data: unknown;

  constructor(status: number, message: string, data?: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.data = data;
  }
}

async function request<T>(
  method: string,
  path: string,
  body?: unknown,
): Promise<T> {
  const res = await fetch(BASE + path, {
    method,
    credentials: "include",
    headers:
      body !== undefined ? { "Content-Type": "application/json" } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  if (!res.ok) throw await apiErrorFrom(res);
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

// apiErrorFrom builds an ApiError from a failed response, preferring the
// server's {"error": "..."} message over the HTTP status text.
async function apiErrorFrom(res: Response): Promise<ApiError> {
  let message = res.statusText || `Request failed (${res.status})`;
  let data: unknown;
  try {
    data = await res.json();
    const err = data as { error?: string };
    if (err && typeof err.error === "string") message = err.error;
  } catch {
    // body wasn't JSON; keep default message
  }
  return new ApiError(res.status, message, data);
}

// ---- Types ----

export type ScopeType = "tenant" | "customer" | "site";

export interface Grant {
  scope_type: ScopeType;
  scope_id: string | null;
  permissions: string[];
}

export interface Me {
  user: { id: string; email: string; mfa_enabled: boolean };
  tenant: { id: string; name: string; slug: string };
  grants: Grant[];
}

export interface LoginResponse {
  mfa_required: boolean;
}

export interface MfaSetupResponse {
  secret: string;
  otpauth_url: string;
}

export interface MfaEnableResponse {
  recovery_codes: string[];
}

export interface Customer {
  id: string;
  name: string;
  created_at: string;
}

export interface Site {
  id: string;
  customer_id: string;
  name: string;
  timezone: string;
}

export interface RoleAssignment {
  id: string;
  role_id: string;
  role_name: string;
  scope_type: ScopeType;
  scope_id: string | null;
}

export interface User {
  id: string;
  email: string;
  status: "active" | "disabled";
  mfa_enabled: boolean;
  assignments: RoleAssignment[];
}

export interface Role {
  id: string;
  name: string;
  permissions: string[];
  is_builtin: boolean;
}

export interface ApiToken {
  id: string;
  name: string;
  permissions: string[];
  scope_type: ScopeType | null;
  scope_id: string | null;
  last_used_at: string | null;
  expires_at: string | null;
  revoked_at: string | null;
  created_at: string;
}

export type DeviceStatus = "active" | "decommissioned";

export interface Device {
  id: string;
  site_id: string;
  site_name: string;
  customer_id: string;
  customer_name: string;
  hostname: string;
  os: string;
  arch: string;
  agent_version: string;
  status: DeviceStatus;
  /** Effective tags: manual and automatic (what every targeting feature reads). */
  tags: string[];
  /** The tags in `tags` that no person set: granted by monitoring packs. */
  auto_tags?: string[];
  update_channel: ReleaseChannel;
  online: boolean;
  health: HealthStatus;
  // The one cause behind the health state, when there is one:
  // "pending_reboot" when the only warnings are pending reboots.
  health_reason?: HealthReason;
  // From the services inventory; "unknown" until services are reported.
  screenconnect: "installed" | "missing" | "unknown";
  last_seen_at: string | null;
  created_at: string;
  /** Offline and allowed to be (does not run the Agent pack's offline
   * rule): `health` is the last known state, as of `as_of`. */
  away?: AwayInfo | null;
  /** Scheme of the device's identity key: "ed25519+ml-dsa-65" (hybrid
   * post-quantum), "ed25519" (enrolled before the switch). */
  identity_scheme?: string;
  /** The identity key is classical: the server refuses the device until
   * it is enrolled again with a current agent. */
  must_reenroll?: boolean;
}

export interface AwayInfo {
  /** Last seen. */
  since: string;
  /** When the kept health tree was computed. */
  as_of: string;
}

export type HealthStatus = "healthy" | "warning" | "critical" | "unknown";
export type HealthReason = "pending_reboot" | "";

export type CheckType = "none" | "exit_code" | "output";

export interface DeviceHealthCheck {
  schedule_id: string;
  name: string;
  status: HealthStatus;
  message: string;
  job_id: string | null;
  checked_at: string;
}

export interface DiskSample {
  mount: string;
  used: number;
  total: number;
}

export interface StatsSample {
  ts: string;
  cpu_pct: number;
  mem_used: number;
  mem_total: number;
  disks: DiskSample[];
  net: { rx_bytes: number; tx_bytes: number };
}

export interface EnrollmentToken {
  id: string;
  site_id: string;
  site_name: string;
  expires_at: string | null;
  max_uses: number;
  use_count: number;
  revoked_at: string | null;
  created_at: string;
  /** agent: enrolls a device; collector: enrolls an rmmcollector. */
  kind: "agent" | "collector";
}

export interface AuditEntry {
  id: string;
  actor_type: string;
  actor_id: string;
  // The user's email, API token's name or device's hostname; "" when the
  // actor no longer exists or is the system.
  actor_name: string;
  // "assistant" when the AI assistant acted on the user's behalf.
  via: string;
  action: string;
  target_type: string;
  target_id: string;
  ip: string;
  details: unknown;
  created_at: string;
}

// ---- Auth ----

export const login = (email: string, password: string) =>
  request<LoginResponse>("POST", "/auth/login", { email, password });

export const mfaVerify = (code: string) =>
  request<Record<string, never>>("POST", "/auth/mfa/verify", { code });

export const logout = () => request<void>("POST", "/auth/logout");

export const getMe = () => request<Me>("GET", "/auth/me");

// The build this server runs (docs/RELEASING.md).
export interface ServerVersion {
  version: string;
  commit: string;
  channel: "release" | "beta" | "nightly" | "dev";
  protocol: number;
}
export const getVersion = () => request<ServerVersion>("GET", "/version");

/** One change in the running build: a commit, newest first. */
export interface VersionChange {
  hash: string;
  short: string;
  date: string;
  author: string;
  subject: string;
  body: string;
  /** Release tags of the first release with this change; empty when it
   * is in this build but in no release yet. */
  releases: string[];
}

export interface VersionChanges extends Omit<ServerVersion, "protocol"> {
  /** False when the build carries no change list (scripts/changelog.sh). */
  available: boolean;
  head?: string;
  generated_at?: string;
  commits: VersionChange[];
}
export const getVersionChanges = () => request<VersionChanges>("GET", "/version/changes");

export const mfaSetup = () =>
  request<MfaSetupResponse>("POST", "/auth/mfa/setup");

export const mfaEnable = (code: string) =>
  request<MfaEnableResponse>("POST", "/auth/mfa/enable", { code });

// ---- Organization ----

export const listCustomers = () =>
  request<{ customers: Customer[] }>("GET", "/customers");

export const createCustomer = (name: string) =>
  request<Customer>("POST", "/customers", { name });

export const renameCustomer = (id: string, name: string) =>
  request<unknown>("PATCH", `/customers/${id}`, { name });

export const deleteCustomer = (id: string) =>
  request<void>("DELETE", `/customers/${id}`);

export const listSites = (customerId: string) =>
  request<{ sites: Site[] }>("GET", `/customers/${customerId}/sites`);

export const createSite = (
  customerId: string,
  name: string,
  timezone?: string,
) =>
  request<Site>(
    "POST",
    `/customers/${customerId}/sites`,
    timezone ? { name, timezone } : { name },
  );

export const updateSite = (
  id: string,
  patch: { name?: string; timezone?: string },
) => request<unknown>("PATCH", `/sites/${id}`, patch);

export const deleteSite = (id: string) =>
  request<void>("DELETE", `/sites/${id}`);

// ---- Users & roles ----

export const listUsers = () => request<{ users: User[] }>("GET", "/users");

export const createUser = (email: string, password: string) =>
  request<{ id: string; email: string }>("POST", "/users", { email, password });

export const setUserStatus = (id: string, status: "active" | "disabled") =>
  request<unknown>("PATCH", `/users/${id}`, { status });

export const listRoles = () => request<{ roles: Role[] }>("GET", "/roles");

export const createAssignment = (
  userId: string,
  body: { role_id: string; scope_type: ScopeType; scope_id?: string },
) => request<{ id: string }>("POST", `/users/${userId}/assignments`, body);

export const deleteAssignment = (id: string) =>
  request<void>("DELETE", `/assignments/${id}`);

// ---- API tokens ----

export const listTokens = () =>
  request<{ tokens: ApiToken[] }>("GET", "/api-tokens");

export const createToken = (body: {
  name: string;
  permissions: string[];
  scope_type?: ScopeType;
  scope_id?: string;
  expires_at?: string;
}) => request<{ id: string; token: string }>("POST", "/api-tokens", body);

export const revokeToken = (id: string) =>
  request<void>("DELETE", `/api-tokens/${id}`);

// ---- Devices ----

/** Every device, decommissioned ones included: for exports and for
 *  looking up the name of a device that may be gone. Cache it under
 *  ["devices", "all"], not ["devices"]. */
export const listAllDevices = () =>
  request<{ devices: Device[] }>("GET", "/devices");

/** The devices lists, pickers and counts work with: decommissioned
 *  devices are left out. They stay reachable through the Devices page's
 *  "Decommissioned" filter and their own page. */
export const listDevices = async () => {
  const r = await listAllDevices();
  return { devices: r.devices.filter((d) => d.status !== "decommissioned") };
};

export const getDevice = (id: string) =>
  request<Device>("GET", `/devices/${id}`);

export const getDeviceStats = (id: string, since?: string, until?: string) => {
  const q = new URLSearchParams();
  if (since) q.set("since", since);
  if (until) q.set("until", until);
  const qs = q.toString();
  return request<{ samples: StatsSample[] }>(
    "GET",
    `/devices/${id}/stats${qs ? `?${qs}` : ""}`,
  );
};

/* Paged, filtered device list (GET /devices/search). */
export type DeviceState =
  | "online"
  | "offline"
  | "stale"
  | "never"
  | "critical"
  | "warning"
  | "outdated"
  | "decommissioned"
  | "away";

export type DeviceSort = "hostname" | "customer" | "os" | "agent" | "status" | "health" | "last_seen";

export interface DeviceSearchParams {
  q?: string;
  state?: DeviceState | "";
  customer_id?: string;
  os?: string;
  /** Exact tag, manual or automatic. */
  tag?: string;
  sort?: DeviceSort | `-${DeviceSort}`;
  page?: number; // 0-based
  limit?: number; // max 250
}

export interface DeviceSearchResult {
  devices: Device[];
  total: number;
  page: number;
  limit: number;
  newest_agent: string;
  counts: Record<DeviceState | "all", number>;
}

export const searchDevices = (p: DeviceSearchParams) => {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(p)) if (v !== undefined && v !== "") q.set(k, String(v));
  const qs = q.toString();
  return request<DeviceSearchResult>("GET", `/devices/search${qs ? `?${qs}` : ""}`);
};

/* Fleet dashboard: aggregates the server computes over every visible
   device and every job in the window (no client-side sampling). */
export type FleetRange = "1h" | "6h" | "24h";

export interface FleetMetric {
  device_id: string;
  ts: string;
  cpu: number;
  mem: number | null;
  disk: number | null; // fullest volume, % used
}

export interface FleetBucket {
  i: number;
  cpu: number;
  mem: number | null;
  reporting: number;
}

export interface FleetScript {
  name: string;
  kind: Job["kind"];
  runs: number;
  succeeded: number;
  failed: number;
  devices: number;
  failed_devices: number;
  last_run_at: string;
  last_failed_at: string | null;
}

export interface FleetFailure {
  id: string;
  name: string;
  kind: Job["kind"];
  device_id: string;
  hostname: string;
  status: Job["status"];
  created_at: string;
}

export interface FleetJobs {
  since: string;
  total: number;
  truncated: boolean;
  by_status: Partial<Record<Job["status"], number>>;
  hourly: number[];
  range_counts: number[];
  scripts: FleetScript[];
  devices: { device_id: string; runs: number; failed: number }[];
  failures: FleetFailure[];
}

export interface FleetSummary {
  generated_at: string;
  range: FleetRange;
  since: string;
  bucket_seconds: number;
  buckets: number;
  metrics: FleetMetric[];
  series: FleetBucket[];
  jobs: FleetJobs | null;
}

export const getFleetSummary = (range: FleetRange, customerId?: string) => {
  const q = new URLSearchParams({ range });
  if (customerId) q.set("customer", customerId);
  return request<FleetSummary>("GET", `/dashboard/fleet?${q}`);
};

export interface TagGrant {
  pack_id: string;
  pack_name: string;
  reason: string;
  since: string;
  granted: boolean;
  observed: "positive" | "negative" | "unknown";
  streak: number;
  /** A streak towards a change (hysteresis). */
  pending?: "add" | "remove";
}

export interface TagDetail {
  tag: string;
  /** In the device's effective tags. */
  applied: boolean;
  manual: boolean;
  /** At least one pack grants it now. */
  automatic: boolean;
  suppressed: boolean;
  blocked?: "suppressed" | "role_conflict";
  grants: TagGrant[];
}

export interface DeviceTags {
  tags: string[];
  manual_tags: string[];
  auto_tagging: boolean;
  details: TagDetail[];
}

export const getDeviceTags = (id: string) => request<DeviceTags>("GET", `/devices/${id}/tags`);

/** Set the tags the device should show: left-out automatic tags are
 * suppressed on the device, new tags become manual. */
export const setDeviceTags = (id: string, tags: string[]) =>
  request<DeviceTags>("PUT", `/devices/${id}/tags`, { tags });

const tagPath = (id: string, tag: string, what: string) =>
  `/devices/${id}/tags/${encodeURIComponent(tag)}/${what}`;
export const suppressDeviceTag = (id: string, tag: string) => request<DeviceTags>("POST", tagPath(id, tag, "suppress"));
export const restoreDeviceTag = (id: string, tag: string) => request<DeviceTags>("DELETE", tagPath(id, tag, "suppress"));
export const addManualTag = (id: string, tag: string) => request<DeviceTags>("POST", tagPath(id, tag, "manual"));
export const removeManualTag = (id: string, tag: string) => request<DeviceTags>("DELETE", tagPath(id, tag, "manual"));

export const decommissionDevice = (id: string) =>
  request<Record<string, never>>("POST", `/devices/${id}/decommission`);

// ---- Enrollment tokens ----

export const listEnrollmentTokens = () =>
  request<{ tokens: EnrollmentToken[] }>("GET", "/enrollment-tokens");

export const createEnrollmentToken = (body: {
  site_id: string;
  expires_at?: string;
  max_uses?: number;
  kind?: "agent" | "collector";
}) =>
  request<{ id: string; token: string }>("POST", "/enrollment-tokens", body);

export const revokeEnrollmentToken = (id: string) =>
  request<void>("DELETE", `/enrollment-tokens/${id}`);

// ---- Scripts, jobs, schedules ----

export type ScriptLanguage = "bash" | "powershell" | "python" | "batch";

export interface ScriptParameterDef {
  name: string;
  description?: string;
  default?: string;
  required?: boolean;
}

export interface Script {
  id: string;
  name: string;
  description: string;
  // Free-text group shown on the Scripts page ("" = uncategorized).
  category: string;
  // Lower-case labels used to filter the Scripts page.
  tags: string[];
  language: ScriptLanguage;
  body: string;
  parameters: ScriptParameterDef[];
  version: number;
  // Cleared for AI: a person approved this script version for use by the
  // AI assistant / MCP server. Changing body, language or parameters
  // revokes it.
  ai_cleared: boolean;
  ai_cleared_by?: string;
  ai_cleared_at?: string;
  archived: boolean;
  created_at: string;
  updated_at: string;
}

export interface JobTarget {
  device_ids?: string[];
  site_id?: string;
  customer_id?: string;
  os?: string;
  tag?: string;
}

export type JobStatus =
  | "pending"
  | "sent"
  | "running"
  | "succeeded"
  | "failed"
  | "timed_out"
  | "expired";

export type JobKind =
  | "script"
  | "package_install"
  | "package_remove"
  | "agent_upgrade"
  | "cloud_task"
  | "os_update";

export interface Job {
  id: string;
  kind: JobKind;
  script_id?: string;
  script_name?: string;
  device_id: string;
  hostname: string;
  command_id: string;
  status: JobStatus;
  timeout_s: number;
  language?: ScriptLanguage;
  parameters: Record<string, string>;
  spec?: { packages?: string[] };
  schedule_id?: string;
  created_at: string;
  expires_at: string;
  sent_at?: string;
  started_at?: string;
  finished_at?: string;
}

export interface Schedule {
  id: string;
  script_id: string;
  script_name: string;
  name: string;
  cron: string;
  target: JobTarget;
  parameters: Record<string, string>;
  timeout_s: number;
  expires_in_s: number;
  enabled: boolean;
  check_type: CheckType;
  warning_exit_codes: number[];
  // Set up by the AI assistant: only fires while its script is cleared
  // for AI. paused_not_cleared: skipped right now for that reason.
  requires_ai_clearance: boolean;
  paused_not_cleared: boolean;
  next_run_at: string;
  last_run_at: string | null;
  created_at: string;
}

// Thrown payload of a 409 blast-radius response.
export interface DispatchConfirmation {
  confirmation_required: true;
  device_count: number;
  confirm_token: string;
}

export function confirmationFrom(err: unknown): DispatchConfirmation | null {
  if (err instanceof ApiError && err.status === 409) {
    const d = err.data as Partial<DispatchConfirmation> | undefined;
    if (d?.confirmation_required && typeof d.confirm_token === "string") {
      return d as DispatchConfirmation;
    }
  }
  return null;
}

export const listScripts = (archived = false) =>
  request<{ scripts: Script[] }>(
    "GET",
    `/scripts${archived ? "?archived=true" : ""}`,
  );

export const getScript = (id: string) =>
  request<Script>("GET", `/scripts/${id}`);

export const createScript = (body: {
  name: string;
  description: string;
  category?: string;
  tags?: string[];
  language: ScriptLanguage;
  body: string;
  parameters: ScriptParameterDef[];
}) => request<{ id: string }>("POST", "/scripts", body);

export const updateScript = (
  id: string,
  body: {
    name: string;
    description: string;
    category?: string;
    tags?: string[];
    language: ScriptLanguage;
    body: string;
    parameters: ScriptParameterDef[];
  },
) => request<unknown>("PATCH", `/scripts/${id}`, body);

// setScriptAIClearance approves (cleared=true) or revokes a script for AI
// use. Only works from a signed-in dashboard session.
export const setScriptAIClearance = (id: string, cleared: boolean) =>
  request<Script>("PUT", `/scripts/${id}/ai-clearance`, { cleared });

export const archiveScript = (id: string) =>
  request<unknown>("DELETE", `/scripts/${id}`);

export const dispatchScript = (
  scriptId: string,
  body: {
    target: JobTarget;
    parameters?: Record<string, string>;
    timeout_s?: number;
    expires_in_s?: number;
    confirm_token?: string;
  },
) =>
  request<{ job_ids: string[]; device_count: number }>(
    "POST",
    `/scripts/${scriptId}/dispatch`,
    body,
  );

export const listJobs = (deviceId?: string) =>
  request<{ jobs: Job[] }>(
    "GET",
    `/jobs${deviceId ? `?device_id=${deviceId}` : ""}`,
  );

export const getJob = (id: string) => request<Job>("GET", `/jobs/${id}`);

export const getJobOutput = (id: string) =>
  request<{ output: string; exit_code: number | null }>(
    "GET",
    `/jobs/${id}/output`,
  );

export const listSchedules = () =>
  request<{ schedules: Schedule[] }>("GET", "/schedules");

export interface ScheduleBody {
  script_id: string;
  name: string;
  cron: string;
  target: JobTarget;
  parameters?: Record<string, string>;
  timeout_s?: number;
  expires_in_s?: number;
  enabled?: boolean;
  check_type?: CheckType;
  warning_exit_codes?: number[];
  confirm_token?: string;
}

export const createSchedule = (body: ScheduleBody) =>
  request<{ id: string; next_run_at: string }>("POST", "/schedules", body);

export const updateSchedule = (id: string, body: ScheduleBody) =>
  request<{ id: string; next_run_at: string }>("PUT", `/schedules/${id}`, body);

export const deleteSchedule = (id: string) =>
  request<void>("DELETE", `/schedules/${id}`);

export interface DeviceHealth {
  /** Worst of the pack tree and the script health checks. */
  health: HealthStatus;
  health_reason: HealthReason;
  checks: DeviceHealthCheck[];
  /** The monitoring-pack health tree; null before the first evaluation. */
  tree: HealthNode | null;
  tree_state: PackState | null;
  evaluated_at: string | null;
  /** The tree is the last known one of a device that is offline (or
   * just back and not refreshed yet). */
  away?: AwayInfo | null;
}

export const getDeviceHealth = (deviceId: string) =>
  request<DeviceHealth>("GET", `/devices/${deviceId}/health`);

// ---- Inventory ----

export interface HardwareDisk {
  device: string;
  mount: string;
  fstype: string;
  total: number;
}

export interface HardwareNIC {
  name: string;
  mac: string;
  ips: string[];
}

export interface Hardware {
  hostname: string;
  platform: string;
  platform_version: string;
  kernel_version: string;
  virtualization?: string;
  cpu_model: string;
  cpu_cores: number;
  mem_total: number;
  disks: HardwareDisk[];
  nics: HardwareNIC[];
  /** DMI identity (newer agents): links the device to its BMC. */
  system_vendor?: string;
  system_model?: string;
  system_serial?: string;
  system_uuid?: string;
  machine_id?: string;
}

export interface Package {
  name: string;
  version: string;
  arch?: string;
}

export interface ServiceState {
  name: string;
  state: string;
}

export interface Inventory {
  hw: Hardware | null;
  hw_collected_at: string | null;
  packages: Package[];
  sw_collected_at: string | null;
  services: ServiceState[];
  services_updated_at: string | null;
}

export const getInventory = (deviceId: string) =>
  request<Inventory>("GET", `/devices/${deviceId}/inventory`);

export const refreshInventory = (deviceId: string) =>
  request<{ requested: boolean }>(
    "POST",
    `/devices/${deviceId}/inventory/refresh`,
  );

// ---- Software discovery ----
//
// Agents detect well-known software (Docker, Kubernetes, ...) at start
// and every few hours; software seen active is monitored every minute.

export interface DetectedSoftware {
  device_id: string;
  name: string;
  display_name: string;
  category: string;
  installed: boolean;
  active: boolean;
  version?: string;
  variants?: string[];
  evidence?: string[];
  monitor?: string;
  first_seen_at: string;
  updated_at: string;
}

export interface MonitorSnapshot<T = unknown> {
  status: "ok" | "error";
  error?: string;
  data: T | null;
  collected_at: string;
}

export interface DockerContainer {
  id: string;
  name: string;
  image: string;
  state: string;
  status: string;
  health?: string;
  exit_code: number;
  oom_killed?: boolean;
  restart_count: number;
  restart_policy?: string;
  compose_project?: string;
  compose_service?: string;
  started_at?: string;
  cpu_pct?: number;
  mem_used?: number;
  mem_limit?: number;
}

export interface DockerSnapshot {
  daemon: {
    version: string;
    api_version: string;
    storage_driver?: string;
    containers_total: number;
    containers_running: number;
    containers_paused: number;
    containers_stopped: number;
    images: number;
    swarm_state?: string;
  };
  containers: DockerContainer[];
  truncated?: boolean;
}

export interface KubeNode {
  name: string;
  ready: boolean;
  roles?: string[];
  kubelet_version?: string;
  pressure?: string[];
  unschedulable?: boolean;
  local?: boolean;
}

export interface KubePod {
  namespace: string;
  name: string;
  phase: string;
  reason?: string;
  ready: string;
  restarts: number;
  node?: string;
}

export interface KubeSnapshot {
  distribution?: string;
  kubelet_healthy?: boolean;
  kubelet_error?: string;
  cluster_access: boolean;
  cluster_error?: string;
  nodes?: KubeNode[];
  pods: {
    total: number;
    running: number;
    pending: number;
    succeeded: number;
    failed: number;
    unknown: number;
  };
  problem_pods?: KubePod[];
  truncated?: boolean;
}

export interface DeviceSoftware {
  discovered_at: string | null;
  rules: string[];
  interval_s: number;
  software: DetectedSoftware[];
  monitors: Record<string, MonitorSnapshot>;
  // Newer agent release available for this device, if any.
  agent_update: { release_id: string; version: string } | null;
}

export const getDeviceSoftware = (deviceId: string) =>
  request<DeviceSoftware>("GET", `/devices/${deviceId}/software`);

export interface SoftwareRefresh {
  // false: the agent isn't connected right now.
  requested: boolean;
  // Last report before this request; poll until it changes.
  discovered_at: string | null;
  // false: the device never reported discovery (agent predates it).
  ever_discovered: boolean;
  agent_version: string;
  agent_update: { release_id: string; version: string } | null;
}

export const refreshSoftware = (deviceId: string) =>
  request<SoftwareRefresh>("POST", `/devices/${deviceId}/software/refresh`);

export interface FleetSoftware extends DetectedSoftware {
  hostname: string;
  site_id: string;
  customer_id: string;
  monitor_status?: "ok" | "error" | "";
  monitor_error?: string;
  monitor_collected_at?: string | null;
}

// Installed software across devices (Software → Installed software).
export interface PackageGroup {
  name: string;
  vendor: string;
  vendors: string[];
  sources: string[];
  devices: number;
  version_count: number;
  versions: string[];
  is_system: boolean;
  last_installed: string | null;
}

export interface PackageFacet {
  value: string;
  devices: number;
}

export interface PackageQuery {
  name?: string;
  q?: string;
  vendor?: string;
  source?: string;
  customer_id?: string;
  os?: string;
  system?: boolean;
  sort?: string;
  limit?: number;
  offset?: number;
}

function packageParams(f: PackageQuery): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) {
    if (v === undefined || v === "" || v === false) continue;
    q.set(k, v === true ? "1" : String(v));
  }
  const s = q.toString();
  return s ? `?${s}` : "";
}

export const listPackages = (f: PackageQuery) =>
  request<{
    packages: PackageGroup[];
    total: number;
    vendors: PackageFacet[];
    sources: PackageFacet[];
    devices: number;
    devices_reporting: number;
  }>("GET", `/software/packages${packageParams(f)}`);

export interface PackageDevice {
  device_id: string;
  name: string;
  version: string;
  arch: string;
  vendor: string;
  source: string;
  installed_at: string | null;
  hostname: string;
  os: string;
  customer_id: string;
  customer_name: string;
  site_name: string;
  online: boolean;
}

// The devices that have this software, within the list's device filters.
export const listPackageDevices = (name: string, f: PackageQuery) =>
  request<{ devices: PackageDevice[] }>(
    "GET",
    `/software/packages/devices${packageParams({
      name,
      vendor: f.vendor,
      source: f.source,
      customer_id: f.customer_id,
      os: f.os,
    } as PackageQuery)}`,
  );

export const listSoftware = (name?: string) =>
  request<{ software: FleetSoftware[] }>(
    "GET",
    name ? `/software?name=${encodeURIComponent(name)}` : "/software",
  );

// ---- Monitoring packs (docs/PACKS.md) ----
//
// A pack describes one part of a device (agent, OS, CPU, memory, disks, BMC
// hardware) or an application (Docker, Kubernetes, ...): detection, monitors,
// rules and per-rule knowledge. Assignments enable a pack for a scope with
// per-rule overrides and notification channels (the successor of policies).

export type AssignmentScopeType = "tenant" | "customer" | "site" | "device" | "tag";
export type PackKind = "agent" | "os" | "hardware" | "app";
export type PackSource = "builtin" | "imported";
export type PackApproval = "not_required" | "pending" | "approved" | "rejected";
/** A rule's or tree node's state; "" only on a device root with no packs. */
export type PackState = "healthy" | "warning" | "critical" | "unknown";
export type Detection = "positive" | "negative" | "unknown";
export type ThresholdValue = number | string;

export interface PackScript {
  os: "linux" | "windows" | "darwin";
  language: string;
  body: string;
}

export interface PackProbe {
  type:
    | "always"
    | "os"
    | "software"
    | "bmc"
    | "service"
    | "file"
    | "registry"
    | "process"
    | "script"
    | "os_name"
    | "chassis"
    | "device_role";
  os?: string[];
  name?: string;
  path?: string;
  key?: string;
  value?: string;
  /** registry: regular expression the value's data must match; os_name: on the OS product name. */
  match?: string;
  scripts?: PackScript[];
  chassis?: string[];
  role?: "server" | "workstation";
}

/** A tag a pack grants automatically. */
export interface PackTagGrant {
  tag: string;
  description?: string;
  /** Own condition; absent = the pack's detection. */
  condition?: PackDetection | null;
}

export interface PackDetection {
  match?: "any" | "all";
  probes: PackProbe[];
}

export interface PackValueSpec {
  name: string;
  type: "number" | "string";
  unit?: string | null;
  decimals?: number | null;
  format?: string | null;
}

export interface PackMonitor {
  id: string;
  name: string;
  source: "builtin" | "server" | "script";
  builtin?: string | null;
  /** Set when the monitor reports instances (mounts, containers, ...). */
  instances_label?: string | null;
  interval_s?: number | null;
  values: PackValueSpec[] | null;
}

export interface PackRule {
  id: string;
  name: string;
  kind: "threshold" | "builtin";
  monitor: string;
  enabled: boolean;
  // threshold rules
  value?: string | null;
  operator?: ">=" | ">" | "<=" | "<" | "==" | "!=" | null;
  warning?: ThresholdValue | null;
  critical?: ThresholdValue | null;
  min?: number | null;
  max?: number | null;
  // builtin rules
  evaluator?: "service_state" | "docker" | "kubernetes" | "hardware" | string | null;
  params?: Record<string, unknown> | null;
  has_knowledge: boolean;
}

// ---- Pack reports (docs/PACKS.md "Reports") ----

export type ReportSectionType = "state_summary" | "availability" | "top_instances" | "timeseries" | "alerts" | "current_state";

/** One section of a report definition (manifest form). */
export interface PackReportSection {
  type: ReportSectionType;
  title?: string;
  rules?: string[];
  rule?: string;
  monitor?: string;
  value?: string;
  by?: "bad_time" | "value";
  stat?: "max" | "avg" | "min" | "last";
  limit?: number;
}

/** A report definition of a pack. */
export interface PackReport {
  id: string;
  name: string;
  description?: string;
  sections: PackReportSection[];
}

export interface PackReportsEntry {
  pack_id: string;
  pack_name: string;
  kind: PackKind;
  source: PackSource;
  reports: PackReport[];
  invalid_reports: string[];
  usable: boolean;
  rules: { id: string; name: string }[];
}

export const listPackReports = () => request<{ packs: PackReportsEntry[] }>("GET", "/pack-reports");

export type ReportScopeType = "tenant" | "customer" | "site" | "device";

/** Time per state in seconds (time without a result is not counted). */
export interface StateSeconds {
  healthy: number;
  warning: number;
  critical: number;
  unknown: number;
  /** Offline time of end-user devices: no data, not counted. */
  offline?: number;
}

export interface StateSummaryRow {
  rule_id: string;
  rule_name: string;
  devices: number;
  seconds: StateSeconds;
  healthy_pct: number | null;
  incidents: number;
}

export interface AvailabilityData {
  pct: number | null;
  monitored_s: number;
  seconds: StateSeconds;
  incidents: number;
  daily: { day: string; pct: number | null; seconds: StateSeconds }[];
  devices: { device_id: string; hostname: string; pct: number | null; seconds: StateSeconds; down_s: number; incidents: number }[];
  unmonitored_devices: number;
}

export interface TopInstanceRow {
  device_id: string;
  hostname: string;
  instance: string;
  bad_s: number;
  seconds?: StateSeconds;
  incidents: number;
  state?: string;
  value?: number;
  min?: number;
  avg?: number;
  max?: number;
  last?: number;
}

export interface SeriesPoint {
  t: string;
  min: number;
  avg: number;
  max: number;
}

export interface ValueSeries {
  device_id: string | null;
  hostname: string;
  instance: string;
  label: string;
  points: SeriesPoint[];
}

export interface ThresholdSet {
  operator: string;
  warning: number | null;
  critical: number | null;
  source: "effective" | "default";
}

export interface SeriesData {
  bucket_s: number;
  series: ValueSeries[];
  aggregate: ValueSeries | null;
  thresholds: ThresholdSet | null;
  total_series: number;
}

export interface ReportAlertRow {
  id: string;
  device_id: string;
  hostname: string;
  rule_id: string;
  rule_name: string;
  instance: string;
  severity: Severity;
  message: string;
  status: string;
  fired_at: string;
  acked_at: string | null;
  resolved_at: string | null;
  ack_s: number | null;
  resolve_s: number | null;
}

export interface AlertsData {
  total: number;
  critical: number;
  warning: number;
  open: number;
  acknowledged: number;
  mean_ack_s: number | null;
  mean_resolve_s: number | null;
  median_resolve_s: number | null;
  by_rule: { rule_id: string; rule_name: string; count: number; critical: number }[];
  rows: ReportAlertRow[];
}

export interface CurrentRow {
  device_id: string;
  hostname: string;
  rule_id: string;
  rule_name: string;
  instance: string;
  state: PackState;
  message: string;
  value: number | string | null;
  since: string;
}

/** A computed section; which fields are set depends on type. */
export interface ReportSectionResult {
  type: ReportSectionType;
  title: string;
  rule_id?: string;
  rule_name?: string;
  monitor_id?: string;
  value?: string;
  unit?: string;
  format?: string;
  decimals?: number;
  by?: "bad_time" | "value";
  stat?: string;
  instance_label?: string;
  truncated: boolean;
  note?: string;
  empty: boolean;
  period_s: number;
  states?: StateSummaryRow[];
  availability?: AvailabilityData;
  instances?: TopInstanceRow[];
  series?: SeriesData;
  alerts?: AlertsData;
  current?: CurrentRow[];
}

export interface PackReportResult {
  pack_id: string;
  pack_name: string;
  pack_version: string;
  report: PackReport;
  scope: { type: ReportScopeType; id: string | null; name: string };
  from: string;
  to: string;
  generated_at: string;
  devices: number;
  history_days: number;
  truncated: boolean;
  sections: ReportSectionResult[];
}

export const runPackReport = (
  packId: string,
  reportId: string,
  p: { scope: ReportScopeType; scope_id?: string; from: string; to: string },
) => {
  const q = new URLSearchParams({ scope: p.scope, from: p.from, to: p.to });
  if (p.scope_id) q.set("scope_id", p.scope_id);
  return request<PackReportResult>(
    "GET",
    `/packs/${encodeURIComponent(packId)}/reports/${encodeURIComponent(reportId)}?${q}`,
  );
};

export interface StateInterval {
  from: string;
  to: string;
  state: PackState | "none";
}

export interface RuleHistory {
  device_id: string;
  pack_id: string;
  rule_id: string;
  rule_name: string;
  instance: string;
  from: string;
  to: string;
  intervals: StateInterval[];
  seconds: StateSeconds;
  changes: { at: string; from: string; to: string }[];
  series: {
    monitor_id: string;
    value: string;
    unit: string;
    format: string;
    bucket_s: number;
    points: SeriesPoint[];
    operator: string;
    warning: number | null;
    critical: number | null;
  } | null;
}

export const getRuleHistory = (deviceId: string, p: { pack_id: string; rule_id: string; instance?: string; from?: string; to?: string }) => {
  const q = new URLSearchParams({ pack_id: p.pack_id, rule_id: p.rule_id });
  if (p.instance) q.set("instance", p.instance);
  if (p.from) q.set("from", p.from);
  if (p.to) q.set("to", p.to);
  return request<RuleHistory>("GET", `/devices/${deviceId}/rule-history?${q}`);
};

export interface Pack {
  id: string;
  name: string;
  version: string;
  kind: PackKind;
  parent: "device" | "os";
  description: string;
  vendor: string;
  source: PackSource;
  digest: string;
  has_scripts: boolean;
  approval: PackApproval;
  approved_by: string | null;
  approved_at: string | null;
  imported_at: string | null;
  assignment_count: number;
  detection: PackDetection;
  monitors: PackMonitor[];
  rules: PackRule[];
  reports: PackReport[] | null;
  /** Report entries of a stored manifest that do not match the report format (ignored). */
  invalid_reports?: string[] | null;
  /** Tags the pack grants automatically. */
  tags?: PackTagGrant[] | null;
  grants_tags?: boolean;
  /** Imported pack with scripts or tags: used only at an approved digest. */
  needs_approval?: boolean;
}

export interface TagCoverage {
  tag: string;
  granted: number;
  applied: number;
  suppressed: number;
  role_conflict: number;
  pending: number;
  manual: number;
}

export interface TagTarget {
  kind: "pack_assignment" | "schedule" | "deployment_rule" | "os_update_policy";
  id: string;
  name: string;
  enabled: boolean;
  detail?: string;
}

export interface PackTags {
  pack_id: string;
  auto_tagging: boolean;
  active: boolean;
  tags: (PackTagGrant & { coverage: TagCoverage; targeted_by: TagTarget[] })[];
}

export const getPackTags = (packId: string) =>
  request<PackTags>("GET", `/packs/${encodeURIComponent(packId)}/tags`);

export interface PackSettings {
  auto_tagging: boolean;
  updated_at: string | null;
}
export const getPackSettings = () => request<PackSettings>("GET", "/settings/packs");
export const updatePackSettings = (s: { auto_tagging: boolean }) =>
  request<PackSettings>("PUT", "/settings/packs", s);

export interface RecommendedSetup {
  applied: boolean;
  auto_tagging: boolean;
  devices: { server: number; workstation: number; untagged: number };
  steps: {
    key: string;
    name: string;
    pack_id: string;
    scope_type: "tag";
    scope_tag: string;
    overrides: Record<string, RuleOverride>;
    description: string;
    existing_assignment_id: string | null;
  }[];
  effects: { key: string; devices: number; text: string }[];
  created?: string[];
}
export const getRecommendedSetup = () => request<RecommendedSetup>("GET", "/packs/recommended-setup");
export const applyRecommendedSetup = (channelIds: string[] = []) =>
  request<RecommendedSetup>("POST", "/packs/recommended-setup", { channel_ids: channelIds });

/** Built-in and imported packs, in tree order. */
export const listPacks = () => request<{ packs: Pack[] }>("GET", "/packs");

/** One pack plus its full manifest (script bodies included). */
export const getPack = (packId: string) =>
  request<{ pack: Pack; manifest: unknown }>("GET", `/packs/${encodeURIComponent(packId)}`);

/** Download URL of a pack's manifest (Content-Disposition: attachment). */
export const packExportUrl = (packId: string) => `${BASE}/packs/${encodeURIComponent(packId)}/export`;

/** The result of an import or update: the pack as stored (or, for a dry
 * run, as it would be) and what the change does to existing configuration. */
export interface PackWriteResult {
  pack: Pack;
  /** Update and dry runs only: approval resets, removed rules, assignments
   * whose overrides no longer validate (kept, rule held). */
  warnings?: string[];
}

// Manifests are sent as the text the user gave (file or paste), not
// re-serialized: the server validates exactly that document.
async function sendManifest<T>(method: string, path: string, manifest: string): Promise<T> {
  const res = await fetch(BASE + path, {
    method,
    credentials: "include",
    headers: { "Content-Type": "application/json" },
    body: manifest,
  });
  if (!res.ok) throw await apiErrorFrom(res);
  return (await res.json()) as T;
}

/** Import a new pack (policies.manage tenant-wide). dryRun validates only. */
export const importPack = (manifest: string, dryRun = false) =>
  sendManifest<PackWriteResult>("POST", `/packs${dryRun ? "?dry_run=true" : ""}`, manifest);

/** Replace an imported pack's manifest (same id). dryRun validates only and returns the warnings. */
export const updatePack = (packId: string, manifest: string, dryRun = false) =>
  sendManifest<PackWriteResult>(
    "PUT",
    `/packs/${encodeURIComponent(packId)}${dryRun ? "?dry_run=true" : ""}`,
    manifest,
  );

/** Approve the pack's scripts at the digest that was reviewed (dashboard sessions only). */
export const approvePack = (packId: string, digest: string) =>
  request<{ pack: Pack }>("POST", `/packs/${encodeURIComponent(packId)}/approve`, { digest });

/** Reject a pack's scripts, or revoke an approval. */
export const rejectPack = (packId: string) =>
  request<{ pack: Pack }>("POST", `/packs/${encodeURIComponent(packId)}/reject`, {});

/** Delete an imported pack; force also deletes its assignments (409 otherwise). */
export const deletePack = (packId: string, force = false) =>
  request<void>("DELETE", `/packs/${encodeURIComponent(packId)}${force ? "?force=true" : ""}`);

export interface PackKnowledge {
  pack_id: string;
  pack_name: string;
  version: string;
  rules: { rule_id: string; name: string; knowledge: string }[];
}

/** Knowledge of every rule of a pack (alerts.read). */
export const getPackKnowledge = (packId: string) =>
  request<PackKnowledge>("GET", `/packs/${encodeURIComponent(packId)}/knowledge`);

// Params of the built-in evaluators (PACKS.md "builtin" rules).
export type Severity = "warning" | "critical";

export interface ServiceStateParams {
  services?: string[];
  severity?: Severity;
}

export interface DockerParams {
  /** Container name globs that must exist and be running. */
  containers?: string[];
  /** Container name globs never alerted on. */
  ignore?: string[];
  severity?: Severity;
}

export interface KubernetesParams {
  namespaces?: string[];
  ignore_namespaces?: string[];
  /** 0 = off; otherwise alert on pods restarted at least n times. */
  restart_threshold?: number;
  severity?: Severity;
}

export type HardwareKind =
  | "system"
  | "fan"
  | "temperature"
  | "power_supply"
  | "drive"
  | "storage_controller"
  | "volume"
  | "memory"
  | "processor";

export const HARDWARE_KINDS: { kind: HardwareKind; label: string }[] = [
  { kind: "system", label: "System" },
  { kind: "fan", label: "Fans" },
  { kind: "temperature", label: "Temperatures" },
  { kind: "power_supply", label: "Power supplies" },
  { kind: "drive", label: "Drives" },
  { kind: "storage_controller", label: "Storage controllers" },
  { kind: "volume", label: "Volumes" },
  { kind: "memory", label: "Memory" },
  { kind: "processor", label: "Processors" },
];

/** Out-of-band hardware health from the device's BMC (iLO). */
export interface HardwareParams {
  /** Lowest component health that alerts; "" = warning. */
  min_health?: "" | Severity;
  /** Component kinds to watch; empty = all. */
  kinds?: HardwareKind[];
  /** Component name globs never alerted on. */
  ignore?: string[];
  /** Also alert on unrepaired IML entries. */
  iml?: boolean;
  /** Alert when no data arrived for this long; 0 = 1800. */
  stale_after_s?: number;
  /** Fixed severity; "" follows the component health. */
  severity?: "" | Severity;
}

/** params of a threshold rule on a monitor with instances. */
export interface InstanceParams {
  /** Exact instance names (mounts, ...); empty = all. */
  instances?: string[];
}

export interface Thresholds {
  warning?: ThresholdValue;
  critical?: ThresholdValue;
}

/**
 * Override of one rule in an assignment. Every field is optional: absent =
 * the pack's default. `thresholds` replaces both levels as a unit (a level
 * left out is off); `params` is shallow-merged over the pack's params.
 * An entry that is present (even {}) claims the rule at its scope.
 */
export interface RuleOverride {
  enabled?: boolean;
  thresholds?: Thresholds;
  params?: Record<string, unknown>;
}

export interface PackAssignment {
  id: string;
  name: string;
  pack_id: string;
  pack_name: string;
  scope_type: AssignmentScopeType;
  scope_id: string | null;
  scope_tag: string | null;
  enabled: boolean;
  overrides: Record<string, RuleOverride>;
  channel_ids: string[];
  created_at: string;
  updated_at: string;
}

export interface PackAssignmentBody {
  name?: string;
  pack_id: string;
  scope_type: AssignmentScopeType;
  scope_id?: string;
  scope_tag?: string;
  enabled: boolean;
  overrides?: Record<string, RuleOverride>;
  channel_ids?: string[];
}

/** Assignments, oldest first; optionally of one pack. */
export const listPackAssignments = (packId?: string) =>
  request<{ assignments: PackAssignment[] }>(
    "GET",
    `/pack-assignments${packId ? `?pack_id=${encodeURIComponent(packId)}` : ""}`,
  );

export const getPackAssignment = (id: string) =>
  request<PackAssignment>("GET", `/pack-assignments/${id}`);

export const createPackAssignment = (body: PackAssignmentBody) =>
  request<{ id: string }>("POST", "/pack-assignments", body);

/** pack_id cannot change (400). */
export const updatePackAssignment = (id: string, body: PackAssignmentBody) =>
  request<void>("PUT", `/pack-assignments/${id}`, body);

export const deletePackAssignment = (id: string) =>
  request<void>("DELETE", `/pack-assignments/${id}`);

export interface EffectivePackRule {
  rule_id: string;
  name: string;
  kind: "threshold" | "builtin";
  thresholds: { warning?: ThresholdValue | null; critical?: ThresholdValue | null } | null;
  params: Record<string, unknown> | null;
  /** The winning override's assignment, or the pack's nearest assignment. */
  assignment_id: string;
  assignment_name: string | null;
  scope_type: AssignmentScopeType | null;
  /** Set when an override no longer validates: the rule is held (unknown). */
  error: string | null;
}

export interface EffectivePack {
  pack_id: string;
  pack_name: string;
  assignment_id: string;
  /** From the last stored tree; null when the device was not evaluated yet. */
  detection: Detection | null;
  /**
   * For packs with agent-side probes or script monitors: whether the
   * device's agent runs them. "not_fetched": the agent never fetched a
   * pack bundle (built before 0.1.1); null for packs that need nothing
   * from the agent.
   */
  agent_status: "delivered" | "not_delivered" | "not_fetched" | null;
  agent_reason: string | null;
  rules: EffectivePackRule[];
}

/** The packs that apply to a device after merging its assignments. */
export const getEffectivePacks = (deviceId: string) =>
  request<{ packs: EffectivePack[] }>("GET", `/devices/${deviceId}/effective-packs`);

/** One agent-side detection probe result (file, registry, process, script). */
export interface PackDetectionResult {
  pack_id: string;
  probe_index: number;
  /** "" when the pack changed since (current false). */
  probe_type: string;
  state: Detection;
  reason: string;
  reported_at: string;
  /** Reported for the pack's approved digest. */
  current: boolean;
}

/** The last run of a pack's script monitor on the device (agent phase). */
export interface PackMonitorResult {
  pack_id: string;
  monitor_id: string;
  monitor_name: string;
  interval_s: number | null;
  started_at: string;
  finished_at: string;
  /** When the server counts it as collected (freshness: 3 × interval). */
  collected_at: string;
  exit_code: number | null;
  timed_out: boolean;
  /** Why the run counts as failed (rules unknown); "" when it succeeded. */
  error: string;
  /** Parsed script output; null when the run failed. */
  output: { values?: Record<string, number | string>; instances?: { name: string; values: Record<string, number | string> }[] } | null;
  output_bytes: number;
  truncated: boolean;
  current: boolean;
  stale: boolean;
}

export interface DevicePackResults {
  /** The bundle the agent last fetched; null when it never did (agent too old). */
  bundle: { fetched_at: string; issued_at: string; pack_ids: string[] } | null;
  detections: PackDetectionResult[];
  monitors: PackMonitorResult[];
}

export const getDevicePackResults = (deviceId: string) =>
  request<DevicePackResults>("GET", `/devices/${deviceId}/pack-results`);

/** Raw stdout/stderr of a script monitor's last run (needs scripts.read). */
export const getDevicePackResultOutput = (deviceId: string, packId: string, monitorId: string) =>
  request<{ pack_id: string; monitor_id: string; finished_at: string; exit_code: number | null; stdout: string; stderr: string; truncated: boolean }>(
    "GET",
    `/devices/${deviceId}/pack-results/${encodeURIComponent(packId)}/${encodeURIComponent(monitorId)}/output`,
  );

/** One rule result in the health tree (instance absent = rule summary). */
export interface RuleResult {
  pack_id: string;
  rule_id: string;
  /** The rule's display name. */
  rule_name: string;
  instance?: string;
  state: PackState;
  message: string;
  value?: number | string | null;
  details?: Record<string, unknown> | null;
  assignment_id?: string | null;
  evaluated: boolean;
}

/** A node of the device's health tree (docs/PACKS.md "Health tree"). */
export interface HealthNode {
  /** "device", the pack id, or "<pack id>:<instance>". */
  id: string;
  kind: "device" | "pack" | "instance";
  pack_id?: string;
  instance?: string;
  name: string;
  /** Instance nodes: what the instance is (Mount, Container, ...). */
  label?: string;
  state: PackState | "";
  assignment_id?: string | null;
  rules?: RuleResult[] | null;
  children?: HealthNode[] | null;
}

export interface FleetRuleState {
  device_id: string;
  hostname: string;
  pack_id: string;
  rule_id: string;
  instance: string;
  state: PackState;
  message: string;
  value: number | string | null;
  state_since: string;
}

/** Fleet view of rule states, worst first (at most 1000 rows). */
export const listRuleStates = (params?: { pack_id?: string; rule_id?: string; state?: PackState }) => {
  const q = new URLSearchParams();
  if (params?.pack_id) q.set("pack_id", params.pack_id);
  if (params?.rule_id) q.set("rule_id", params.rule_id);
  if (params?.state) q.set("state", params.state);
  const qs = q.toString();
  return request<{ rules: FleetRuleState[] }>("GET", `/health/rules${qs ? `?${qs}` : ""}`);
};

// ---- Alerts ----

export type AlertStatus = "firing" | "resolved";

export interface Alert {
  id: string;
  device_id: string;
  hostname: string;
  site_id: string;
  customer_id: string;
  /** "pack" for pack rules, "cloud_vip" for CloudManager system alerts. */
  rule_type: "pack" | "cloud_vip" | string;
  // Pack attribution; null for cloud_vip alerts.
  pack_id: string | null;
  rule_id: string | null;
  /** Mount, container, component, ... ("" for the rule as a whole). */
  instance: string;
  pack_name: string | null;
  rule_name: string | null;
  assignment_id: string | null;
  dedup_key: string;
  severity: "warning" | "critical";
  message: string;
  details: Record<string, unknown>;
  channel_ids: string[];
  status: AlertStatus;
  fired_at: string;
  resolved_at: string | null;
  acked_by: string | null;
  acked_at: string | null;
}

export const listAlerts = (params?: {
  status?: string;
  device_id?: string;
  limit?: number;
}) => {
  const q = new URLSearchParams();
  if (params?.status) q.set("status", params.status);
  if (params?.device_id) q.set("device_id", params.device_id);
  if (params?.limit) q.set("limit", String(params.limit));
  const qs = q.toString();
  return request<{ alerts: Alert[] }>("GET", `/alerts${qs ? `?${qs}` : ""}`);
};

/** One alert, with the knowledge of its rule ("" when none). */
export const getAlert = (id: string) => request<Alert & { knowledge: string }>("GET", `/alerts/${id}`);

export interface AlertKnowledge {
  alert_id: string;
  pack_id: string | null;
  pack_name: string | null;
  pack_version: string | null;
  rule_id: string | null;
  rule_name: string | null;
  knowledge: string;
}

/** What the alert means and what to do (cloud_vip: a short built-in text). */
export const getAlertKnowledge = (id: string) =>
  request<AlertKnowledge>("GET", `/alerts/${id}/knowledge`);

export const ackAlert = (id: string) =>
  request<void>("POST", `/alerts/${id}/ack`);

// ---- Notification Channels ----

export type ChannelType = "email" | "webhook";

export interface Channel {
  id: string;
  name: string;
  type: ChannelType;
  config: Record<string, unknown>;
  created_at: string;
}

export interface ChannelBody {
  name: string;
  type: ChannelType;
  config: Record<string, unknown>;
  secret?: string;
}

export const listChannels = () =>
  request<{ channels: Channel[] }>("GET", "/channels");

export const createChannel = (body: ChannelBody) =>
  request<{ id: string }>("POST", "/channels", body);

export const updateChannel = (id: string, body: ChannelBody) =>
  request<void>("PUT", `/channels/${id}`, body);

export const deleteChannel = (id: string) =>
  request<void>("DELETE", `/channels/${id}`);

// ---- AI Assistant ----

export interface AssistantMessage {
  role: "user" | "assistant";
  content: string;
}

export interface AssistantToolCall {
  name: string;
  input: unknown;
  // Set on a propose_script_run call that created a run proposal.
  proposal_id?: string;
}

// RunProposal is one run of a script the assistant proposed in the chat;
// the user approves (runs it once, as themselves) or rejects it there.
export interface RunProposal {
  id: string;
  conversation_id?: string;
  status: "pending" | "approved" | "rejected" | "expired" | "outdated";
  script: {
    id: string;
    name: string;
    language: string;
    // Omitted once the script changed after the proposal.
    body?: string;
    version: number;
    current_version: number;
    ai_cleared: boolean;
  };
  device_id: string;
  device_hostname: string;
  parameters: Record<string, unknown>;
  timeout_s: number;
  reason: string;
  job_id?: string;
  created_at: string;
  expires_at: string;
  decided_at?: string;
}

export const getRunProposal = (id: string) =>
  request<RunProposal>("GET", `/assistant/proposals/${id}`);

export const approveRunProposal = (id: string) =>
  request<RunProposal>("POST", `/assistant/proposals/${id}/approve`);

export const rejectRunProposal = (id: string) =>
  request<RunProposal>("POST", `/assistant/proposals/${id}/reject`);

export interface AssistantReply {
  reply: string;
  tool_calls: AssistantToolCall[] | null;
  // Set when the server stores the conversation (chat history).
  conversation_id?: string | null;
}

export interface AssistantConversation {
  id: string;
  title: string;
  created_at: string;
  updated_at: string;
}

export interface AssistantStoredMessage {
  id: number;
  role: "user" | "assistant";
  content: string;
  tool_calls: AssistantToolCall[] | null;
  is_error: boolean;
  created_at: string;
}

export interface AssistantConversationDetail {
  conversation: AssistantConversation;
  messages: AssistantStoredMessage[];
  // The last message is still being answered (e.g. after a page refresh).
  pending: boolean;
}

export const listAssistantConversations = () =>
  request<{ conversations: AssistantConversation[] }>("GET", "/assistant/conversations");

export const getAssistantConversation = (id: string) =>
  request<AssistantConversationDetail>("GET", `/assistant/conversations/${id}`);

export const deleteAssistantConversation = (id: string) =>
  request<void>("DELETE", `/assistant/conversations/${id}`);

// chatAssistant sends the running conversation and returns the assistant's
// next reply plus the tools it invoked. The server is stateless — pass the
// full message history each call.
export const chatAssistant = (messages: AssistantMessage[]) =>
  request<AssistantReply>("POST", "/assistant/chat", { messages });

// AssistantProgress is one live progress event while the assistant works.
export type AssistantProgress =
  | { type: "step"; step: number }
  | { type: "tool_start"; name: string; input?: unknown }
  | { type: "tool_end"; name: string; is_error?: boolean };

type AssistantStreamEvent =
  | AssistantProgress
  | { type: "ping" }
  | { type: "conversation"; conversation_id: string }
  | {
      type: "done";
      reply: string;
      tool_calls?: AssistantToolCall[] | null;
      conversation_id?: string;
    }
  | { type: "error"; status?: number; error: string; conversation_id?: string };

// chatAssistantStream sends one message in a stored conversation (omit
// conversation_id to start a new one) with live progress: the server
// streams newline-delimited JSON events (model steps, tool runs) and ends
// with the final reply, which carries the conversation_id. onProgress is
// called for each progress event. onConversation gets the conversation's ID
// as soon as the turn starts, so a dropped stream can still find the reply.
// Falls back to a plain JSON reply if the server doesn't stream.
export async function chatAssistantStream(
  req: { message: string; conversation_id?: string | null },
  onProgress: (ev: AssistantProgress) => void,
  signal?: AbortSignal,
  onConversation?: (id: string) => void,
): Promise<AssistantReply> {
  const res = await fetch(BASE + "/assistant/chat", {
    method: "POST",
    credentials: "include",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/x-ndjson",
    },
    body: JSON.stringify({
      message: req.message,
      ...(req.conversation_id ? { conversation_id: req.conversation_id } : {}),
    }),
    signal,
  });
  if (!res.ok) throw await apiErrorFrom(res);
  const ct = res.headers.get("Content-Type") ?? "";
  if (!ct.includes("application/x-ndjson") || !res.body) {
    return (await res.json()) as AssistantReply;
  }

  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  const handle = (line: string): AssistantReply | undefined => {
    if (!line.trim()) return undefined;
    const ev = JSON.parse(line) as AssistantStreamEvent;
    switch (ev.type) {
      case "done":
        return {
          reply: ev.reply ?? "",
          tool_calls: ev.tool_calls ?? null,
          conversation_id: ev.conversation_id ?? null,
        };
      case "error":
        throw new ApiError(ev.status ?? 502, ev.error, ev);
      case "ping":
        return undefined;
      case "conversation":
        onConversation?.(ev.conversation_id);
        return undefined;
      default:
        onProgress(ev);
        return undefined;
    }
  };
  for (;;) {
    const { value, done } = await reader.read();
    buf += decoder.decode(value, { stream: !done });
    let nl: number;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl);
      buf = buf.slice(nl + 1);
      const result = handle(line);
      if (result) {
        void reader.cancel();
        return result;
      }
    }
    if (done) {
      const result = handle(buf);
      if (result) return result;
      // Not an ApiError: the turn may still be running (or have died with
      // the server), so the caller treats this like any dropped connection.
      throw new Error("the assistant connection closed before replying");
    }
  }
}

export type AssistantProvider = "anthropic" | "mistral";

export interface AssistantSettings {
  enabled: boolean;
  provider: AssistantProvider;
  model: string;
  key_set: boolean;
  // The tenant's own instructions ("way of working"), appended to the
  // built-in instructions in default_prompt (read-only).
  custom_prompt: string;
  default_prompt: string;
}

export interface AssistantSettingsBody {
  enabled: boolean;
  provider: AssistantProvider;
  model: string;
  // Omit to keep the stored key; send a non-empty string to replace it.
  api_key?: string;
  // Omit to keep; empty string clears.
  custom_prompt?: string;
}

export const getAssistantSettings = () =>
  request<AssistantSettings>("GET", "/assistant/settings");

export const updateAssistantSettings = (body: AssistantSettingsBody) =>
  request<void>("PUT", "/assistant/settings", body);

// ---- App deployment (apt/dnf package jobs) ----

export type PackageOperation = "install" | "remove";

export const deployApp = (body: {
  operation: PackageOperation;
  packages: string[];
  target: JobTarget;
  timeout_s?: number;
  expires_in_s?: number;
  confirm_token?: string;
}) =>
  request<{ job_ids: string[]; device_count: number }>(
    "POST",
    "/apps/deploy",
    body,
  );

// ---- App packages & deployment rules (rule-based deployment) ----

export type PackageOS = "linux" | "windows" | "darwin";

export type AppInstallMethod = "packages" | "script" | "winget";

// WingetSpec is the winget package an install_method "winget" package
// deploys. version "" installs the latest; scope "machine" installs for all
// users, "any" lets winget pick.
export interface WingetSpec {
  id: string;
  name: string;
  version?: string;
  scope?: "machine" | "any";
}

export interface WingetPackage {
  id: string;
  name: string;
  publisher: string;
  moniker?: string;
  version: string;
  tags?: string[];
}

export interface WingetSearchResult {
  packages: WingetPackage[];
  catalog: { packages: number; loaded_at: string | null };
}

export const searchWinget = (q: string, limit = 25) =>
  request<WingetSearchResult>(
    "GET",
    `/winget/search?q=${encodeURIComponent(q)}&limit=${limit}`,
  );
export type AppDetectionMethod = "package_name" | "package_contains" | "service_contains";

export interface AppPackage {
  id: string;
  name: string;
  description: string;
  os: PackageOS;
  // method is absent on packages created before script installs existed
  // (= "packages").
  install: {
    method?: AppInstallMethod;
    packages?: string[];
    script_id?: string;
    parameters?: Record<string, string>;
    // Winget installs: the package and the generated scripts (script_id
    // is the install script).
    winget?: WingetSpec;
    update_script_id?: string;
    uninstall_script_id?: string;
  };
  detection: { method: AppDetectionMethod; names: string[] };
  // Script installs: the library script's name.
  script_name?: string;
  timeout_s: number;
  archived: boolean;
  created_at: string;
  updated_at: string;
}

export interface AppPackageBody {
  name: string;
  description: string;
  os: PackageOS;
  install_method: AppInstallMethod;
  packages?: string[];
  script_id?: string;
  script_parameters?: Record<string, string>;
  winget?: WingetSpec;
  detection_method: AppDetectionMethod;
  // What proves the app is installed. Empty (package installs only) means
  // "detect by the install package names".
  detection_names: string[];
  timeout_s?: number;
}

export const listAppPackages = (archived = false) =>
  request<{ packages: AppPackage[] }>(
    "GET",
    `/app-packages${archived ? "?archived=true" : ""}`,
  );

export const getAppPackage = (id: string) =>
  request<AppPackage>("GET", `/app-packages/${id}`);

export type PackageDeployState = "installed" | "installing" | "succeeded" | "failed" | "pending";

export interface PackageDeviceStatus {
  device_id: string;
  hostname: string;
  customer_id: string;
  customer_name: string;
  site_name: string;
  online: boolean;
  rules: string[];
  state: PackageDeployState;
  job_id: string | null;
  job_status: string;
  job_at: string | null;
  exit_code: number | null;
  // Output tail of a failed install.
  error: string;
}

// Per-device deployment status of a package across its enabled rules.
export const getAppPackageStatus = (id: string) =>
  request<{ devices: PackageDeviceStatus[]; summary: Partial<Record<PackageDeployState, number>> }>(
    "GET",
    `/app-packages/${id}/status`,
  );

export const createAppPackage = (body: AppPackageBody) =>
  request<{ id: string }>("POST", "/app-packages", body);

export const updateAppPackage = (id: string, body: AppPackageBody) =>
  request<void>("PUT", `/app-packages/${id}`, body);

export const archiveAppPackage = (id: string) =>
  request<void>("DELETE", `/app-packages/${id}`);

export type DeployScopeType = "tenant" | "customer" | "site" | "device";

export interface DeploymentRuleFilters {
  tags?: string[];
  tags_match?: "any" | "all";
  hostname_regex?: string;
}

export interface DeploymentRule {
  id: string;
  package_id: string;
  package_name: string;
  package_os: PackageOS;
  name: string;
  scope_type: DeployScopeType;
  scope_id: string | null;
  filters: DeploymentRuleFilters;
  enabled: boolean;
  last_run_at: string | null;
  created_at: string;
  updated_at: string;
}

export interface DeploymentRuleBody {
  package_id: string;
  name: string;
  scope_type: DeployScopeType;
  scope_id?: string;
  filters: DeploymentRuleFilters;
  enabled: boolean;
}

export const listDeploymentRules = () =>
  request<{ rules: DeploymentRule[] }>("GET", "/deployment-rules");

export const getDeploymentRule = (id: string) =>
  request<DeploymentRule>("GET", `/deployment-rules/${id}`);

export const createDeploymentRule = (body: DeploymentRuleBody) =>
  request<{ id: string }>("POST", "/deployment-rules", body);

export const updateDeploymentRule = (id: string, body: DeploymentRuleBody) =>
  request<void>("PUT", `/deployment-rules/${id}`, body);

export const deleteDeploymentRule = (id: string) =>
  request<void>("DELETE", `/deployment-rules/${id}`);

// ---- OS updates & upgrades ----

export type OSUpdateState =
  | "unsupported"
  | "not_scanned"
  | "error"
  | "security_updates"
  | "reboot_required"
  | "updates_available"
  | "up_to_date";

export type DeviceClass = "server" | "workstation" | "";

export interface DeviceOSStatus {
  device_id: string;
  hostname: string;
  os: string;
  arch: string;
  customer_name: string;
  site_name: string;
  tags: string[];
  online: boolean;
  last_seen_at: string | null;
  supported: boolean;
  // The class policies use: the server/workstation tag, else detected.
  class: DeviceClass;
  detected_class: DeviceClass;
  os_name: string;
  os_version: string;
  os_build: string;
  source: string;
  // Newest version the device's own update source offers ("" = none newer).
  latest_version: string;
  upgrade_available: boolean;
  // Newest build any visible device on the same OS version reports.
  fleet_latest_build: string;
  behind_fleet: boolean;
  pending_count: number;
  security_count: number;
  reboot_required: boolean;
  error: string;
  scanned_at: string | null;
  last_install_at: string | null;
  last_install_status: string;
  last_install_count: number;
  scan_in_flight: boolean;
  install_in_flight: boolean;
  reboot_in_flight: boolean;
  last_reboot_at: string | null;
  state: OSUpdateState;
}

export interface OSUpdateItem {
  id: string;
  title: string;
  version?: string;
  current?: string;
  security: boolean;
  category: string;
  reboot: boolean;
}

export interface OSVersionSummary {
  os_name: string;
  os_version: string;
  latest_build: string;
  devices: number;
  behind: number;
}

export interface OSUpdatesFleet {
  devices: DeviceOSStatus[];
  os_versions: OSVersionSummary[];
  summary: Partial<Record<OSUpdateState | "devices" | "upgrade_available", number>>;
}

export const listOSUpdates = () => request<OSUpdatesFleet>("GET", "/os-updates");

export const getDeviceOSUpdates = (deviceId: string) =>
  request<{ status: DeviceOSStatus; updates: OSUpdateItem[]; jobs: Job[] }>(
    "GET",
    `/devices/${deviceId}/os-updates`,
  );

export type OSUpdateInclude = "all" | "security";
export type OSUpdateReboot = "never" | "if_required" | "always";

export interface OSUpdateRunResult {
  device_id: string;
  hostname: string;
  job_id?: string;
  skipped?: string;
}

export const scanOSUpdates = (body: { device_ids: string[]; confirm_token?: string }) =>
  request<{ results: OSUpdateRunResult[]; queued: number }>("POST", "/os-updates/scan", body);

export const installOSUpdates = (body: {
  device_ids: string[];
  include: OSUpdateInclude;
  allow_upgrade: boolean;
  reboot: OSUpdateReboot;
  confirm_token?: string;
}) =>
  request<{ results: OSUpdateRunResult[]; queued: number }>("POST", "/os-updates/install", body);

// Restart devices now (only online ones; never one that is installing).
export const rebootDevices = (body: { device_ids: string[]; confirm_token?: string }) =>
  request<{ results: OSUpdateRunResult[]; queued: number }>("POST", "/os-updates/reboot", body);

export type OSPolicyScheduleKind = "maintenance_window" | "daily";
export type OSPolicyClass = "all" | "server" | "workstation";

export interface OSUpdatePolicyBody {
  name: string;
  enabled: boolean;
  scope_type: DeployScopeType;
  scope_id?: string | null;
  device_class: OSPolicyClass;
  os_filter: PackageOS[];
  schedule_kind: OSPolicyScheduleKind;
  // 0 = Sunday .. 6 = Saturday
  days_of_week: number[];
  start_time: string;
  duration_minutes: number;
  timezone: string;
  include: OSUpdateInclude;
  allow_upgrades: boolean;
  reboot: OSUpdateReboot;
}

export interface OSUpdatePolicy extends OSUpdatePolicyBody {
  id: string;
  scope_id: string | null;
  last_window_at: string | null;
  last_run_at: string | null;
  last_job_count: number;
  next_window_at: string | null;
  window_open: boolean;
  created_at: string;
  updated_at: string;
}

export const listOSUpdatePolicies = () =>
  request<{ policies: OSUpdatePolicy[] }>("GET", "/os-update-policies");

export const createOSUpdatePolicy = (body: OSUpdatePolicyBody) =>
  request<{ id: string }>("POST", "/os-update-policies", body);

export const updateOSUpdatePolicy = (id: string, body: OSUpdatePolicyBody) =>
  request<void>("PUT", `/os-update-policies/${id}`, body);

export const deleteOSUpdatePolicy = (id: string) =>
  request<void>("DELETE", `/os-update-policies/${id}`);

// ---- Agent releases & auto-update ----

export type ReleaseChannel = "stable" | "beta";

export interface AgentRelease {
  id: string;
  channel: ReleaseChannel;
  version: string;
  os: string;
  arch: string;
  url?: string;
  has_binary: boolean;
  sha256: string;
  signature: string;
  size_bytes: number;
  notes: string;
  created_at: string;
}

// ---- Code signing (read-only status of the Windows agent's Authenticode signature) ----

export interface CodesignCert {
  subject: string;
  issuer: string;
  common_name: string;
  organization?: string;
  thumbprint: string;
  serial_number: string;
  not_before: string;
  not_after: string;
  code_signing: boolean;
}

export interface CodesignInfo {
  signed: boolean;
  digest_algorithm?: string;
  program_name?: string;
  integrity_ok: boolean;
  integrity_error?: string;
  signer?: CodesignCert;
  chain?: CodesignCert[];
  timestamp?: { time: string; kind: string; authority?: string; matches: boolean };
}

export interface CodesignRelease {
  release_id: string;
  version: string;
  channel: ReleaseChannel;
  os: string;
  arch: string;
  created_at: string;
  sha256: string;
  status: "signed" | "unsigned" | "invalid" | "external" | "error";
  error?: string;
  authenticode?: CodesignInfo;
}

export const getCodesignStatus = () =>
  request<{ releases: CodesignRelease[] }>("GET", "/codesign");

/** Post-quantum status (Settings → Post-quantum status). */
export type PQCRowStatus =
  | "hybrid"
  | "symmetric"
  | "classical"
  | "plaintext"
  | "unknown"
  | "missing"
  | "not_used";

export interface PQCRow {
  id: string;
  label: string;
  value: string;
  detail?: string;
  /** Where the keys live (signature / encryption rows). */
  keys?: string;
  status: PQCRowStatus;
}

export interface PQCSection {
  id: string;
  title: string;
  rows: PQCRow[];
}

export type PQCFleetStatus = "hybrid" | "classical_kex" | "must_reenroll" | "unknown";

export interface PQCFleetItem {
  kind: "agent" | "collector";
  id: string;
  name: string;
  location?: string;
  version: string;
  last_seen_at: string | null;
  identity: string;
  identity_status: "hybrid" | "classical" | "missing";
  sealing?: string;
  tls_protocol?: string;
  tls_cipher?: string;
  tls_group?: string;
  tls_seen_at?: string | null;
  /** What the agent or collector says it negotiated (informational). */
  client_tls?: string;
  kex_status: "hybrid" | "classical" | "plaintext" | "unknown";
  status: PQCFleetStatus;
  reason: string;
}

export interface PQCStatus {
  generated_at: string;
  server: PQCSection[];
  fleet: {
    summary: { total: number; hybrid: number; classical_kex: number; must_reenroll: number; unknown: number };
    items: PQCFleetItem[];
  };
  outside: PQCRow[];
}

export const getPQCStatus = () => request<PQCStatus>("GET", "/settings/pqc-status");

export interface DeviceUpdate {
  device_id: string;
  version: string;
  phase:
    | "offered"
    | "downloading"
    | "verified"
    | "applied"
    | "rolled_back"
    | "failed";
  error?: string;
  offered_at: string;
  updated_at: string;
}

/** The agent refuses signed updates because it was built without trusted keys. */
export const NO_TRUSTED_KEYS_ERROR = "no trusted update keys embedded";

export interface AgentUpgradeResult {
  device_id: string;
  hostname: string;
  job_id?: string;
  version?: string;
  skipped?: string;
}

// upgradeAgents replaces agents that can't take signed updates with the
// newest release for their platform, once, through a built-in script job.
export const upgradeAgents = (body: { device_ids: string[]; confirm_token?: string }) =>
  request<{ results: AgentUpgradeResult[]; queued: number }>("POST", "/agent-upgrades", body);

// Registration outcome of the agent built into the running server image.
export interface BundledAgentStatus {
  version: string;
  status: "registered" | "registering" | "untrusted" | "no_signing_key" | "error";
  message?: string;
}

export const listReleases = (channel?: ReleaseChannel) =>
  request<{ releases: AgentRelease[]; bundled: BundledAgentStatus | null }>(
    "GET",
    `/agent-releases${channel ? `?channel=${channel}` : ""}`,
  );

export const createRelease = (body: {
  channel: ReleaseChannel;
  version: string;
  os: string;
  arch: string;
  url?: string;
  sha256: string;
  signature: string;
  size_bytes?: number;
  notes?: string;
}) => request<{ id: string }>("POST", "/agent-releases", body);

// uploadReleaseBinary streams the signed binary to the server, which stores
// it and serves it to agents behind device auth. Multipart, so it bypasses
// the JSON `request` helper.
export const uploadReleaseBinary = async (id: string, file: File) => {
  const form = new FormData();
  form.append("file", file);
  const res = await fetch(`${BASE}/agent-releases/${id}/binary`, {
    method: "POST",
    credentials: "include",
    body: form,
  });
  if (!res.ok) {
    let message = res.statusText || `Upload failed (${res.status})`;
    try {
      const data = (await res.json()) as { error?: string };
      if (data?.error) message = data.error;
    } catch {
      /* keep default */
    }
    throw new ApiError(res.status, message);
  }
  return (await res.json()) as { size_bytes: number };
};

export const rolloutRelease = (
  id: string,
  body: { target: JobTarget; confirm_token?: string },
) =>
  request<{ version: string; matched: number; online_offered: number }>(
    "POST",
    `/agent-releases/${id}/rollout`,
    body,
  );

export const listDeviceUpdates = () =>
  request<{ updates: DeviceUpdate[] }>("GET", "/device-updates");

// Rolling update: walks every outdated agent one at a time; pauses when
// one fails. Offline agents are updated when they reconnect.
export type AgentRollout = {
  id: string;
  status: "running" | "paused" | "completed" | "cancelled";
  current_device_id: string | null;
  current_version?: string;
  current_started_at: string | null;
  paused_device_id: string | null;
  paused_reason?: string;
  skipped_device_ids: string[];
  updated_count: number;
  created_at: string;
  updated_at: string;
  finished_at: string | null;
};

export type OutdatedAgent = {
  device_id: string;
  hostname: string;
  platform: string;
  agent_version: string;
  target_version: string;
  online: boolean;
  phase?: DeviceUpdate["phase"];
};

export const getAgentRollout = () =>
  request<{ rollout: AgentRollout | null; outdated: OutdatedAgent[]; up_to_date: number }>(
    "GET",
    "/agent-rollout",
  );

export const startAgentRollout = () =>
  request<{ rollout: AgentRollout }>("POST", "/agent-rollout", {});

export const agentRolloutAction = (
  id: string,
  action: "pause" | "resume" | "cancel",
  body: { skip_failed?: boolean } = {},
) => request<{ rollout: AgentRollout }>("POST", `/agent-rollout/${id}/${action}`, body);

export const setUpdateChannel = (deviceId: string, channel: ReleaseChannel) =>
  request<unknown>("POST", `/devices/${deviceId}/update-channel`, { channel });

// ---- Audit ----

export const listAudit = (params: { limit?: number; before?: string }) => {
  const q = new URLSearchParams();
  if (params.limit) q.set("limit", String(params.limit));
  if (params.before) q.set("before", params.before);
  const qs = q.toString();
  return request<{ entries: AuditEntry[] }>(
    "GET",
    `/audit${qs ? `?${qs}` : ""}`,
  );
};

// ---- Reports ----
// GET /reports/service: a customer's (or the visible fleet's) history over
// a period, for the Reports page and its PDF / Excel / CSV exports.

export interface ReportPatch {
  state: OSUpdateState;
  pending: number;
  security: number;
  reboot_required: boolean;
  upgrade_available: boolean;
  latest_version: string;
  scanned_at: string | null;
  last_install_at: string | null;
  last_install_status: string;
  last_install_count: number;
}

export interface ReportDevice {
  id: string;
  hostname: string;
  customer_name: string;
  site_name: string;
  os: string;
  os_name: string;
  os_version: string;
  class: DeviceClass;
  arch: string;
  agent_version: string;
  status: DeviceStatus;
  online: boolean;
  health: HealthStatus;
  tags: string[];
  enrolled_at: string;
  last_seen_at: string | null;
  vendor: string;
  model: string;
  serial: string;
  cpu_model: string;
  cpu_cores: number;
  mem_total: number;
  disk_total: number;
  apps: number;
  uptime_pct: number | null;
  cpu_avg: number | null;
  cpu_max: number | null;
  mem_avg: number | null;
  mem_max: number | null;
  disk_pct: number | null;
  alerts: number;
  critical_alerts: number;
  jobs: number;
  jobs_failed: number;
  patch: ReportPatch;
}

export interface ReportAlert {
  id: string;
  device_id: string;
  hostname: string;
  rule_type: "pack" | "cloud_vip" | string;
  pack_id?: string | null;
  rule_id?: string | null;
  instance?: string;
  /** Names from the tenant's packs; null for cloud_vip and for packs or rules that no longer exist. */
  pack_name?: string | null;
  rule_name?: string | null;
  severity: "warning" | "critical";
  message: string;
  status: AlertStatus;
  fired_at: string;
  resolved_at: string | null;
  acked_at: string | null;
  acked_by: string;
  duration_s: number;
}

export interface ReportJob {
  id: string;
  kind: JobKind;
  name: string;
  device_id: string;
  hostname: string;
  status: JobStatus;
  scheduled: boolean;
  exit_code: number | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface ReportDay {
  day: string; // YYYY-MM-DD (UTC)
  cpu_avg: number | null;
  mem_avg: number | null;
  reporting: number;
  alerts: number;
  critical: number;
  jobs: number;
  jobs_failed: number;
}

export interface ReportSoftware {
  name: string;
  vendor: string;
  versions: string[];
  devices: number;
}

export interface ReportActivity {
  at: string;
  actor: string;
  via: string;
  action: string;
  target_type: string;
  target: string;
  details: Record<string, unknown>;
}

export interface ServiceReport {
  generated_at: string;
  from: string;
  to: string;
  load_since: string;
  customer: { id: string; name: string; created_at: string } | null;
  sites: { id: string; name: string; customer_name: string; timezone: string; devices: number }[];
  devices: ReportDevice[];
  alerts: ReportAlert[];
  jobs: ReportJob[];
  daily: ReportDay[];
  software: ReportSoftware[];
  activity: ReportActivity[] | null;
  /** Monitoring pack health over the period (packs with history only). */
  pack_health?: { pack_id: string; pack_name: string; rules: StateSummaryRow[] }[] | null;
  alerts_truncated: boolean;
  jobs_truncated: boolean;
  activity_truncated: boolean;
}

export const getServiceReport = (p: { customer?: string; from: string; to: string }) => {
  const q = new URLSearchParams({ from: p.from, to: p.to });
  if (p.customer) q.set("customer", p.customer);
  return request<ServiceReport>("GET", `/reports/service?${q}`);
};

// ---- CloudManager ----
// Customer environments (deployed from environment templates) hosted on
// RMM-managed servers. Every host-side operation is a cloud task: a job
// run by the server's agent.

export type CloudServerStatus = "online" | "offline" | "decommissioned";

export interface CloudServer {
  id: string;
  device_id: string;
  name: string;
  hostname: string;
  public_host: string;
  data_root: string | null;
  effective_data_root: string;
  notes: string;
  tags: string[];
  cpu_cores: number | null;
  ram_gb: number | null;
  disk_gb: number | null;
  disk_used_gb: number | null;
  os_info: string | null;
  kernel: string | null;
  docker_version: string | null;
  docker_containers: number | null;
  probed_at: string | null;
  last_error: string | null;
  status: CloudServerStatus;
  last_seen: string | null;
  site_name: string;
  customer_name: string;
  tenant_count: number;
  /** Cluster (shared proxy + public IP) the server belongs to. */
  cluster_id: string | null;
  cluster_name: string | null;
  /** Address the cluster's proxy reaches this server at ("" = public_host). */
  private_address: string;
  /** Host firewall (cluster setting) state on this server. */
  firewall_status: "off" | "in_sync" | "pending" | "error";
  firewall_error: string | null;
  firewall_applied_at: string | null;
  created_at: string;
}

export interface CloudServerBody {
  device_id?: string;
  name: string;
  public_host: string;
  data_root: string | null;
  notes: string;
  tags: string[];
  /** Omit to keep; "" removes the server from its cluster. */
  cluster_id?: string;
  private_address?: string;
}

export type CloudTenantStatus =
  | "pending"
  | "provisioning"
  | "running"
  | "starting"
  | "stopping"
  | "stopped"
  | "deprovisioning"
  | "deprovisioned"
  | "error"
  | "migrating"
  | "restoring";

export interface CloudHealthCheck {
  time: string;
  /** Every HTTP check answered 200 and no container is down. */
  healthy: boolean;
  /** HTTP checks by template port key. */
  checks: Record<string, { ok: boolean; ms: number | null }>;
  containers_status: Record<string, string> | null;
}

export interface CloudTenantPort {
  key: string;
  label: string;
  port: number;
  public: boolean;
  url?: string;
}

export interface CloudTenant {
  id: string;
  server_id: string;
  server_name: string;
  /** RMM customer the tenant belongs to (null: unassigned). */
  customer_id: string | null;
  customer_name: string | null;
  /** Capabilities the tenant's template offers the customer's other tenants. */
  provides: string[];
  /** The template's uses, each with the tenant linked to it. */
  links: CloudTenantLink[];
  name: string;
  display_name: string;
  admin_email: string;
  template_id: string | null;
  template_name: string | null;
  /** Template version of the last successful deploy. */
  template_version: number | null;
  /** The template's current version (an upgrade moves the tenant to it). */
  template_current_version: number | null;
  /** The template changed since the last deploy (redeploy to apply). */
  template_outdated: boolean;
  /** Non-secret input values. */
  variables: Record<string, string>;
  ports: CloudTenantPort[];
  /** Main URL: the template's first public port. */
  url: string | null;
  data_path: string;
  status: CloudTenantStatus;
  provision_log: string;
  last_error: string | null;
  max_users: number;
  storage_gb: number;
  active_task_id: string | null;
  active_task_status: JobStatus | null;
  health: CloudHealthCheck | null;
  backup_policy_id: string | null;
  /** Pinned images (what redeploy/move/restore use) and their digests. */
  images: TenantImages;
  manifest_at: string | null;
  last_backup: CloudBackup | null;
  migration_id: string | null;
  migration_stage: CloudMigrationStage | null;
  created_at: string;
  updated_at: string;
}

// Environment templates: compose stack + ports + variables + hook.
export type CloudVarKind = "input" | "constant" | "generated";
export type CloudVarType = "text" | "email" | "password" | "number" | "image";

export interface CloudTemplateVar {
  key: string;
  label: string;
  kind: CloudVarKind;
  type?: CloudVarType;
  default?: string;
  required?: boolean;
  /** Generated secret length. */
  length?: number;
  /** Secret also written to .env for ${KEY} use. */
  env?: boolean;
  help?: string;
}

export interface CloudTemplatePort {
  key: string;
  label: string;
  base: number;
  public?: boolean;
  health_path?: string;
  /** Label in generated host names: <tenant>-<subdomain>.<cluster domain>. */
  subdomain?: string;
}

/** Something a template's stack offers a customer's other tenants. */
export interface CloudTemplateProvide {
  /** Capability name, e.g. oidc or smtp. */
  name: string;
  label?: string;
  /** Port keys linked tenants may reach directly (opened in the host firewall). */
  ports?: string[];
  /** Non-secret variable keys linked tenants are told. */
  values?: string[];
}

/** Something a template's stack can use from another tenant of the customer. */
export interface CloudTemplateUse {
  /** LINK_<KEY>_* in .env. */
  key: string;
  label?: string;
  /** The capability the linked tenant must provide. */
  provides: string;
  required?: boolean;
  help?: string;
}

export interface CloudTemplateDef {
  slug: string;
  name: string;
  description: string;
  compose: string;
  /** Hooks (bash, run in the tenant folder): before `up`, after `up`,
   * before / after a snapshot of a running stack. */
  pre_start: string;
  post_install: string;
  pre_backup: string;
  post_backup: string;
  /** Run after single files are restored into a live stack, with
   * RESTORED_PATHS (one per line) set: e.g. tell the app to rescan. */
  post_file_restore: string;
  /** Folder the snapshot browser opens in, relative to the tenant folder. */
  file_root: string;
  /** Folders left out of a running stack's snapshot (dumped by pre_backup). */
  backup_excludes: string[];
  /** Services a move stops before the rest of the stack. */
  freeze_first: string[];
  variables: CloudTemplateVar[];
  ports: CloudTemplatePort[];
  data_dirs: string[];
  provides?: CloudTemplateProvide[];
  uses?: CloudTemplateUse[];
}

export interface CloudTemplate extends CloudTemplateDef {
  id: string;
  builtin_key: string | null;
  version: number;
  tenant_count: number;
  created_at: string;
  updated_at: string;
}

export interface CloudBuiltinTemplate extends CloudTemplateDef {
  key: string;
}

export type CloudTaskAction =
  | "probe"
  | "browse"
  | "health"
  | "cleanup"
  | "provision"
  | "start"
  | "stop"
  | "deprovision"
  | "migrate_prepare"
  | "migrate_sync"
  | "migrate_final"
  | "migrate_finalize"
  | "migrate_rollback"
  | "migrate_revoke"
  | "migrate_remove_source"
  | "backup"
  | "backup_check"
  | "restore"
  | "upgrade"
  | "manifest"
  | "discover"
  | "snapshot_ls"
  | "snapshot_find"
  | "file_restore"
  | "proxy_sync"
  | "proxy_remove"
  | "reconfigure";

export interface CloudTask {
  id: string;
  server_id: string;
  cloud_tenant_id: string | null;
  action: CloudTaskAction;
  status: JobStatus;
  applied: boolean;
  // Parsed result for probe / browse / cleanup.
  result: Record<string, unknown> | null;
  output?: string | null;
  exit_code: number | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface CloudSettings {
  tenant_data_root: string;
  health_interval_s: number;
  default_backup_policy_id: string | null;
  migration_parallel: number;
  updated_at?: string;
}

export interface CloudSummary {
  servers: { total: number; online: number; offline: number; decommissioned: number };
  tenants: {
    total: number;
    running: number;
    stopped: number;
    provisioning: number;
    error: number;
    healthy: number;
    unhealthy: number;
  };
  server_metrics: {
    server_id: string;
    server_name: string;
    status: CloudServerStatus;
    cpu_percent: number | null;
    ram_percent: number | null;
    disk_percent: number | null;
    docker_containers: number | null;
    tenant_count: number;
    /** Agent stats over the last hour, oldest first. */
    history: CloudLoadPoint[];
  }[];
}

export interface CloudLoadPoint {
  ts: string;
  cpu: number;
  mem: number | null;
  disk: number | null;
}

export const getCloudSummary = () => request<CloudSummary>("GET", "/cloud/summary");

export const listCloudServers = () =>
  request<{ servers: CloudServer[] }>("GET", "/cloud/servers");
export const getCloudServer = (id: string) =>
  request<CloudServer>("GET", `/cloud/servers/${id}`);
export const createCloudServer = (body: CloudServerBody) =>
  request<{ id: string }>("POST", "/cloud/servers", body);
export const updateCloudServer = (id: string, body: CloudServerBody) =>
  request<{ ok: true }>("PATCH", `/cloud/servers/${id}`, body);
export const deleteCloudServer = (id: string) =>
  request<{ ok: true }>("DELETE", `/cloud/servers/${id}`);
export const probeCloudServer = (id: string) =>
  request<{ task_id: string }>("POST", `/cloud/servers/${id}/probe`, {});
export const cleanupCloudServer = (id: string) =>
  request<{ task_id: string }>("POST", `/cloud/servers/${id}/cleanup`, {});
export const browseCloudServer = (id: string, path: string) =>
  request<{ task_id: string }>("POST", `/cloud/servers/${id}/browse`, { path });
export const listCloudServerTasks = (id: string, includeHealth = false) =>
  request<{ tasks: CloudTask[] }>(
    "GET",
    `/cloud/servers/${id}/tasks${includeHealth ? "?include_health=true" : ""}`,
  );
export const getCloudTask = (id: string) => request<CloudTask>("GET", `/cloud/tasks/${id}`);

export const listCloudTenants = (serverId?: string) =>
  request<{ tenants: CloudTenant[] }>(
    "GET",
    `/cloud/tenants${serverId ? `?server_id=${encodeURIComponent(serverId)}` : ""}`,
  );
export const getCloudTenant = (id: string) =>
  request<CloudTenant>("GET", `/cloud/tenants/${id}`);
export const createCloudTenant = (body: {
  customer_id?: string | null;
  name: string;
  display_name: string;
  admin_email: string;
  template_id: string;
  /** Values for the template's input variables. */
  variables: Record<string, string>;
  server_id: string;
  max_users: number;
  storage_gb: number;
}) => request<{ id: string; task_id: string }>("POST", "/cloud/tenants", body);
export type CloudTenantAction = "start" | "stop" | "redeploy" | "upgrade" | "deprovision";
export const cloudTenantAction = (id: string, action: CloudTenantAction) =>
  request<{ task_id: string; warning?: string }>("POST", `/cloud/tenants/${id}/action`, { action });
export const deleteCloudTenant = (id: string, force = false) =>
  request<{ ok: true }>("DELETE", `/cloud/tenants/${id}${force ? "?force=true" : ""}`);
export const getCloudTenantHealth = (id: string, hours = 6) =>
  request<{ checks: CloudHealthCheck[] }>("GET", `/cloud/tenants/${id}/health?hours=${hours}`);

export const listCloudTemplates = () =>
  request<{ templates: CloudTemplate[]; builtins: CloudBuiltinTemplate[] }>("GET", "/cloud/templates");
export const getCloudTemplate = (id: string) =>
  request<CloudTemplate>("GET", `/cloud/templates/${id}`);
export const createCloudTemplate = (body: CloudTemplateDef | { from_builtin: string; slug?: string; name?: string }) =>
  request<{ id: string }>("POST", "/cloud/templates", body);
export const updateCloudTemplate = (id: string, body: CloudTemplateDef) =>
  request<{ ok: true; version: number }>("PUT", `/cloud/templates/${id}`, body);
export const deleteCloudTemplate = (id: string) =>
  request<{ ok: true }>("DELETE", `/cloud/templates/${id}`);

export const getCloudSettings = () =>
  request<{ settings: CloudSettings; defaults: CloudSettings }>("GET", "/cloud/settings");
export const updateCloudSettings = (body: CloudSettings) =>
  request<{ ok: true }>("PUT", "/cloud/settings", body);

// ---- Remote access (ScreenConnect) ----

export interface RemoteAccessSettings {
  // "" disables the remote control buttons.
  screenconnect_url: string;
  screenconnect_url_default: string;
  placeholder: string;
}

export const getRemoteAccess = () =>
  request<RemoteAccessSettings>("GET", "/settings/remote-access");
export const updateRemoteAccess = (screenconnect_url: string) =>
  request<{ ok: true }>("PUT", "/settings/remote-access", { screenconnect_url });

// Log retention: how long finished job history (RMM jobs and CloudManager
// tasks, with output) is kept. 0 = keep everything.
export interface LogRetentionSettings {
  job_log_days: number;
  min_days: number;
  max_days: number;
  /** Monitoring pack history (rule state changes, hourly values) for pack reports. */
  pack_history_days: number;
  pack_history_min_days: number;
  pack_history_max_days: number;
}

export const getLogRetention = () =>
  request<LogRetentionSettings>("GET", "/settings/log-retention");
export const updateLogRetention = (body: { job_log_days?: number; pack_history_days?: number }) =>
  request<LogRetentionSettings>("PUT", "/settings/log-retention", body);

// Maintenance (Settings → Maintenance): agent versions kept in the global
// release catalog (0 = all) and days offline before a device is
// decommissioned (0 = off).
export interface MaintenanceSettings {
  keep_agent_versions: number;
  max_keep_versions: number;
  agent_releases: number;
  agent_versions: number;
  can_edit_releases: boolean;
  decommission_offline_days: number;
  min_offline_days: number;
  max_offline_days: number;
  offline_devices_past_limit: number;
}

export const getMaintenance = () => request<MaintenanceSettings>("GET", "/settings/maintenance");
export const updateMaintenance = (body: { keep_agent_versions?: number; decommission_offline_days?: number }) =>
  request<MaintenanceSettings>("PUT", "/settings/maintenance", body);

// Script version history: how many earlier versions of each script are
// kept (1-100).
export interface ScriptVersionSettings {
  keep_versions: number;
  min: number;
  max: number;
}

export const getScriptVersionSettings = () =>
  request<ScriptVersionSettings>("GET", "/settings/script-versions");
export const updateScriptVersionSettings = (keep_versions: number) =>
  request<ScriptVersionSettings>("PUT", "/settings/script-versions", { keep_versions });

export interface ScriptVersion {
  version: number;
  name: string;
  description: string;
  category: string;
  tags: string[];
  language: ScriptLanguage;
  body: string;
  parameters: ScriptParameterDef[];
  author: string;
  written_at: string;
  // When a later edit replaced it (absent on the current version).
  replaced_at?: string;
}

export interface ScriptHistory {
  current: ScriptVersion;
  versions: ScriptVersion[];
  keep_versions: number;
}

export const getScriptHistory = (id: string) =>
  request<ScriptHistory>("GET", `/scripts/${id}/versions`);
export const restoreScriptVersion = (id: string, version: number) =>
  request<{ version: number }>("POST", `/scripts/${id}/versions/${version}/restore`);

// ---- CloudManager: migration (move / copy) ----

export type CloudMigrationStage =
  | "queued"
  | "prepare"
  | "sync"
  | "ready"
  | "final"
  | "finalize"
  | "rollback"
  | "revoke"
  | "remove_source"
  | "done";

export interface MigrationCheck {
  id: string;
  status: "ok" | "warn" | "fail";
  label: string;
  detail: string;
}

export interface CloudMigration {
  id: string;
  kind: "move" | "copy" | "preflight";
  cloud_tenant_id: string | null;
  target_tenant_id: string | null;
  tenant_name: string;
  target_name: string;
  source_server_id: string;
  source_server_name: string;
  target_server_id: string;
  target_server_name: string;
  target_path: string;
  /** Ports reserved on the target, by template port key. */
  target_ports: Record<string, number>;
  transfer_host: string;
  auto_cutover: boolean;
  remove_source: boolean;
  start_target: boolean;
  backup_policy_id: string | null;
  backup_reachable: boolean | null;
  status: "queued" | "running" | "succeeded" | "failed" | "cancelled";
  stage: CloudMigrationStage;
  failed_stage: string | null;
  live_passes: number;
  last_pass_seconds: number | null;
  transferred_bytes: number;
  cancel_requested: boolean;
  frozen_at: string | null;
  unfrozen_at: string | null;
  downtime_seconds: number | null;
  error: string | null;
  warnings: string[];
  log?: string;
  active_task_id: string | null;
  active_task_status: JobStatus | null;
  checks: MigrationCheck[];
  /** Why the current step may be aborted; "" while it progresses. */
  stuck_reason: string;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface CreateMigrationBody {
  tenant_ids: string[];
  target_server_id: string;
  mode: "move" | "copy";
  auto_cutover?: boolean;
  remove_source?: boolean;
  start_copy?: boolean;
  target_names?: Record<string, string>;
  name_suffix?: string;
  transfer_host?: string;
}

export const createCloudMigrations = (body: CreateMigrationBody) =>
  request<{ migration_ids: string[] }>("POST", "/cloud/migrations", body);
/** Test the transfer path (prepare, SSH, test copy, verify, clean up)
 * for the same request without touching the tenants. */
export const preflightCloudMigrations = (body: CreateMigrationBody) =>
  request<{ migration_ids: string[] }>("POST", "/cloud/migrations/preflight", body);
export const listCloudMigrations = (tenantId?: string) =>
  request<{ migrations: CloudMigration[] }>(
    "GET",
    `/cloud/migrations${tenantId ? `?tenant_id=${encodeURIComponent(tenantId)}` : ""}`,
  );
export const getCloudMigration = (id: string) =>
  request<CloudMigration>("GET", `/cloud/migrations/${id}`);
export const cancelCloudMigration = (id: string) =>
  request<{ ok: true }>("POST", `/cloud/migrations/${id}/cancel`, {});
export const abortCloudMigration = (id: string) =>
  request<{ ok: true }>("POST", `/cloud/migrations/${id}/abort`, {});
export const cutoverCloudMigration = (id: string) =>
  request<{ ok: true }>("POST", `/cloud/migrations/${id}/cutover`, {});

// ---- CloudManager: backups ----

export type BackupDestinationKind = "local" | "sftp" | "s3";

export interface BackupDestinationConfig {
  path?: string;
  host?: string;
  port?: number;
  user?: string;
  endpoint?: string;
  bucket?: string;
  prefix?: string;
  region?: string;
  public_key?: string;
  /** s3: "sts" sends servers only temporary keys (AssumeRole, minted per
   *  task by the RMM server); "static" (or absent) the access key itself. */
  credentials?: "static" | "sts";
  sts_endpoint?: string;
  role_arn?: string;
  /** How long a temporary key is valid, 1-12 h. */
  session_hours?: number;
}

export interface BackupReachability {
  destination_id: string;
  server_id: string;
  server_name: string;
  ok: boolean;
  error: string | null;
  checked_at: string;
}

export interface BackupDestination {
  id: string;
  name: string;
  kind: BackupDestinationKind;
  config: BackupDestinationConfig;
  location: string;
  has_ssh_key: boolean;
  has_s3_keys: boolean;
  /** Where temporary keys are requested (s3 with sts credentials). */
  sts_url?: string;
  policy_count: number;
  reachability: BackupReachability[];
  created_at: string;
  updated_at: string;
}

export interface BackupDestinationBody {
  name: string;
  kind: BackupDestinationKind;
  config: BackupDestinationConfig;
  repo_password?: string;
  ssh_private_key?: string;
  s3_access_key?: string;
  s3_secret_key?: string;
}

export interface BackupPolicy {
  id: string;
  name: string;
  destination_id: string;
  destination_name: string;
  interval_hours: number;
  run_at_hour: number | null;
  keep_last: number;
  keep_daily: number;
  keep_weekly: number;
  keep_monthly: number;
  enabled: boolean;
  tenant_count: number;
  created_at: string;
  updated_at: string;
}

export type BackupPolicyBody = Omit<
  BackupPolicy,
  "id" | "destination_name" | "tenant_count" | "created_at" | "updated_at"
>;

export interface CloudBackup {
  id: string;
  cloud_tenant_id: string | null;
  tenant_name: string;
  policy_id: string | null;
  destination_id: string | null;
  destination_name: string | null;
  server_id: string | null;
  server_name: string | null;
  task_id: string | null;
  kind: "backup" | "restore" | "file_restore";
  trigger: "schedule" | "manual";
  status: "running" | "succeeded" | "failed";
  snapshot_id: string | null;
  snapshot_time: string | null;
  source_snapshot: string | null;
  /** file_restore: what was restored (final paths, relative to the tenant folder). */
  paths: string[] | null;
  restore_mode: "beside" | "overwrite" | null;
  added_bytes: number | null;
  total_bytes: number | null;
  pruned: boolean;
  error: string | null;
  started_at: string;
  finished_at: string | null;
}

export const listBackupDestinations = () =>
  request<{ destinations: BackupDestination[] }>("GET", "/cloud/backup/destinations");
export const createBackupDestination = (body: BackupDestinationBody) =>
  request<{ id: string; public_key: string }>("POST", "/cloud/backup/destinations", body);
export const updateBackupDestination = (id: string, body: BackupDestinationBody) =>
  request<{ ok: true }>("PATCH", `/cloud/backup/destinations/${id}`, body);
export const deleteBackupDestination = (id: string) =>
  request<{ ok: true }>("DELETE", `/cloud/backup/destinations/${id}`);
export const testBackupDestination = (id: string, serverId: string) =>
  request<{ task_id: string }>("POST", `/cloud/backup/destinations/${id}/test`, { server_id: serverId });
export const revealBackupPassword = (id: string) =>
  request<{ repo_password: string }>("POST", `/cloud/backup/destinations/${id}/reveal-password`, {});
export const listBackupPolicies = () =>
  request<{ policies: BackupPolicy[] }>("GET", "/cloud/backup/policies");
export const createBackupPolicy = (body: BackupPolicyBody) =>
  request<{ id: string }>("POST", "/cloud/backup/policies", body);
export const updateBackupPolicy = (id: string, body: BackupPolicyBody) =>
  request<{ id: string }>("PATCH", `/cloud/backup/policies/${id}`, body);
export const deleteBackupPolicy = (id: string) =>
  request<{ ok: true }>("DELETE", `/cloud/backup/policies/${id}`);
export interface CloudTenantLink {
  key: string;
  label: string;
  provides: string;
  required: boolean;
  help?: string;
  target_id: string | null;
  target_name: string | null;
}
export const setCloudTenantLinks = (id: string, links: Record<string, string | null>) =>
  request<{ ok: true }>("PUT", `/cloud/tenants/${id}/links`, { links });

/** What a customer's CloudManager tenants share. */
export interface CloudCustomerSettings {
  customer_id: string;
  customer_name: string;
  domain: string;
  admin_email: string;
}
export const listCloudCustomerSettings = () =>
  request<{ customers: CloudCustomerSettings[] }>("GET", "/cloud/customers");
export const getCloudCustomerSettings = (id: string) =>
  request<CloudCustomerSettings>("GET", `/cloud/customers/${id}`);
export const setCloudCustomerSettings = (id: string, body: { domain: string; admin_email: string }) =>
  request<{ ok: true }>("PUT", `/cloud/customers/${id}`, body);

export const setCloudTenantCustomer = (id: string, customerId: string | null) =>
  request<{ ok: true }>("PUT", `/cloud/tenants/${id}/customer`, { customer_id: customerId });
export const setCloudTenantBackupPolicy = (id: string, policyId: string | null) =>
  request<{ ok: true }>("PUT", `/cloud/tenants/${id}/backup-policy`, { policy_id: policyId });
export const listCloudTenantBackups = (id: string) =>
  request<{ backups: CloudBackup[]; schedule?: BackupScheduleInfo }>("GET", `/cloud/tenants/${id}/backups`);

/** When the scheduler runs the tenant's next backup, or what holds it up.
 *  next_at is null when nothing is scheduled (no policy, paused). */
export interface BackupScheduleInfo {
  next_at: string | null;
  waiting?: string;
}
export const runCloudTenantBackup = (id: string) =>
  request<{ task_id: string }>("POST", `/cloud/tenants/${id}/backup`, {});
export const restoreCloudTenant = (id: string, backupId: string) =>
  request<{ task_id: string }>("POST", `/cloud/tenants/${id}/restore`, { backup_id: backupId });

/** A file or folder in a snapshot; path is relative to the tenant folder. */
export interface SnapshotEntry {
  name: string;
  path: string;
  type: "dir" | "file" | "symlink" | string;
  size: number;
  mtime?: string;
}
export interface SnapshotListResult {
  ok: boolean;
  path: string;
  entries: SnapshotEntry[];
  truncated: boolean;
  error: string | null;
}
export interface SnapshotFindResult {
  ok: boolean;
  query: string;
  matches: SnapshotEntry[];
  truncated: boolean;
  error: string | null;
}
/** List a snapshot folder; null opens the template's file root. */
export const listSnapshotFolder = (id: string, backupId: string, path: string | null) =>
  request<{ task_id: string }>("POST", `/cloud/tenants/${id}/backups/${backupId}/ls`, { path });
export const findInSnapshot = (id: string, backupId: string, query: string) =>
  request<{ task_id: string }>("POST", `/cloud/tenants/${id}/backups/${backupId}/find`, { query });
export const restoreSnapshotFiles = (
  id: string,
  backupId: string,
  body: { paths: string[]; mode: "beside" | "overwrite"; stamp?: string },
) => request<{ task_id: string }>("POST", `/cloud/tenants/${id}/backups/${backupId}/restore-files`, body);

// ---- CloudManager: pinned images, discovery / import ----

/** A tenant's pinned images by template image variable (e.g. NC_IMAGE). */
export type TenantImages = Record<string, { ref: string; digest?: string | null }>;

export type DiscoveredStatus = "known" | "reattach" | "elsewhere" | "importable" | "conflict" | "invalid";

export interface DiscoveredStack {
  folder: string;
  running: boolean;
  status: DiscoveredStatus;
  detail: string;
  existing_tenant_id?: string;
  manifest: {
    format: number;
    tenant_id: string;
    name: string;
    display_name: string;
    admin_email: string;
    /** Template the stack was deployed from (format 1: the built-in Nextcloud one). */
    template_slug?: string;
    template_version?: number;
    images: TenantImages;
    ports: Record<string, number>;
    updated_at: string;
  };
}

export interface DiscoverResult {
  ok: boolean;
  error: string | null;
  data_root: string;
  stacks: DiscoveredStack[];
  legacy: string[];
}

export const discoverCloudServer = (id: string) =>
  request<{ task_id: string }>("POST", `/cloud/servers/${id}/discover`, {});
export const importCloudStacks = (id: string, taskId: string, folders: string[]) =>
  request<{ results: Record<string, string> }>("POST", `/cloud/servers/${id}/import`, {
    task_id: taskId,
    folders,
  });

// --- Cloud clusters & tenant domains ---
// A cluster groups servers behind one public IP and a Caddy reverse proxy
// that serves tenants on https://<host name> with Let's Encrypt
// certificates.

export type CloudProxyStatus = "in_sync" | "pending" | "error" | "no_proxy";

/** keepalived's state on a proxy: MASTER holds the floating IP. */
export type CloudVRRPState = "MASTER" | "BACKUP" | "FAULT" | "STOPPED" | string;

export interface CloudClusterProxy {
  server_id: string;
  server_name: string;
  /** 0 = primary; standbys follow in order. */
  position: number;
  priority: number;
  status: Exclude<CloudProxyStatus, "no_proxy">;
  error: string | null;
  applied_at: string | null;
  sync_at: string | null;
  caddy_version: string | null;
  /** null without a floating IP or before the first report. */
  vrrp_state: CloudVRRPState | null;
  vrrp_state_at: string | null;
  /** Whether the floating IP was on one of its interfaces at the last check. */
  vip_held: boolean | null;
  vip_checked_at: string | null;
}

export interface CloudCertStorage {
  endpoint?: string;
  bucket?: string;
  prefix?: string;
  region?: string;
}

export interface CloudCluster {
  id: string;
  name: string;
  public_ip: string;
  base_domain: string;
  /** The primary proxy (first of proxies). */
  proxy_server_id: string | null;
  proxy_server_name: string | null;
  /** Proxies in priority order. */
  proxies: CloudClusterProxy[];
  /** Floating IP the proxies share; "" = none. */
  proxy_vip: string;
  vrrp_id: number | null;
  /** Shared S3 certificate storage ({} = each proxy keeps its own). */
  cert_storage: CloudCertStorage;
  cert_storage_keys_set: boolean;
  /** The proxy holding the floating IP, as last reported. */
  active_proxy_id: string | null;
  /** Floating IP monitor: since when no proxy holds the VIP (null: one does). */
  vip_lost_since: string | null;
  /** The last automatic keepalived restart, and how many this outage. */
  vip_remediated_at: string | null;
  vip_remediations: number;
  default_backup_policy_id: string | null;
  acme_email: string;
  /** ACME directory; "" = Let's Encrypt production. */
  acme_ca: string;
  notes: string;
  /** nftables on every member: tenant ports only from the proxies. */
  host_firewall: boolean;
  /** Extra sources (IPs/CIDRs) allowed to reach tenant ports. */
  firewall_allow: string[];
  /** The segmentation wizard's saved plan (null: none). */
  network_plan: NetworkPlan | null;
  server_count: number;
  proxy_status: CloudProxyStatus;
  proxy_error: string | null;
  applied_at: string | null;
  sync_at: string | null;
  caddy_version: string | null;
  created_at: string;
  updated_at: string;
}

export interface CloudClusterBody {
  name: string;
  public_ip: string;
  base_domain: string;
  /** Priority order; more than one needs proxy_vip and cert_storage. */
  proxy_server_ids: string[];
  proxy_vip: string;
  cert_storage: CloudCertStorage;
  /** Both empty keeps the stored keys. */
  cert_storage_access_key?: string;
  cert_storage_secret_key?: string;
  default_backup_policy_id: string | null;
  acme_email: string;
  acme_ca: string;
  notes: string;
  /** Omit to keep. */
  host_firewall?: boolean;
  firewall_allow?: string[];
}

export interface CloudDNSInstruction {
  name: string;
  type: string;
  value: string;
  note?: string;
}

export type CloudDomainStatus = "pending_dns" | "verified" | "active";

export interface CloudDomain {
  id: string;
  port_key: string;
  hostname: string;
  url: string;
  kind: "generated" | "custom";
  validation: "http01" | "dns01";
  status: CloudDomainStatus;
  last_checked_at: string | null;
  last_error: string | null;
  verified_at: string | null;
  active_at: string | null;
  dns: CloudDNSInstruction[];
  created_at: string;
}

export const listCloudClusters = () =>
  request<{ clusters: CloudCluster[]; dns01_available: boolean }>("GET", "/cloud/clusters");
/** A host name the cluster's proxy serves, with the tenant and server it routes to. */
export interface CloudClusterDomain extends CloudDomain {
  tenant_id: string;
  tenant_name: string;
  server_id: string;
  server_name: string;
}

export const getCloudCluster = (id: string) =>
  request<{
    cluster: CloudCluster;
    servers: CloudServer[];
    domains: CloudClusterDomain[];
    dns01_available: boolean;
  }>("GET", `/cloud/clusters/${id}`);
/** Proxy syncs and tenant reconfigures on the cluster's servers, newest first. */
export const listCloudClusterTasks = (id: string) =>
  request<{ tasks: CloudTask[] }>("GET", `/cloud/clusters/${id}/tasks`);
/**
 * Put a server in the cluster (moving it out of another one), or update the
 * private address of a member. Omit private_address to keep the current one.
 */
export const addCloudClusterServer = (id: string, body: { server_id: string; private_address?: string }) =>
  request<{ ok: true }>("POST", `/cloud/clusters/${id}/servers`, body);
export const removeCloudClusterServer = (id: string, serverId: string) =>
  request<{ ok: true }>("DELETE", `/cloud/clusters/${id}/servers/${serverId}`);
export const createCloudCluster = (body: CloudClusterBody) =>
  request<{ id: string }>("POST", "/cloud/clusters", body);
export const updateCloudCluster = (id: string, body: CloudClusterBody) =>
  request<{ ok: true }>("PATCH", `/cloud/clusters/${id}`, body);
export const deleteCloudCluster = (id: string) =>
  request<{ ok: true }>("DELETE", `/cloud/clusters/${id}`);
export const syncCloudCluster = (id: string) =>
  request<{ task_ids: string[] }>("POST", `/cloud/clusters/${id}/sync`, {});

// ---- Segmentation wizard ----

export interface NetworkSegment {
  vlan: number;
  cidr: string;
  /** The firewall's address in the segment. */
  gateway?: string;
}

export interface NetworkPlanServer {
  backup_address?: string;
  /** Incus instance name (lab). */
  instance?: string;
}

/** A cluster's network plan: VLANs and subnets, and how servers attach. */
export interface NetworkPlan {
  environment: "incus" | "physical";
  dmz: NetworkSegment;
  backend: NetworkSegment;
  backup?: NetworkSegment | null;
  mgmt?: NetworkSegment | null;
  dns?: string[];
  incus_parent?: string;
  data_ports?: string[];
  backup_ports?: string[];
  backup_target?: string;
  rmm_address?: string;
  /** Keyed by server id. */
  servers?: Record<string, NetworkPlanServer>;
}

export interface SegmentationIssue {
  level: "error" | "warning";
  server_id?: string;
  field?: string;
  message: string;
}

export interface SegmentationServerStatus {
  server_id: string;
  /** NIC carrying the proposed address ("" = not on the server). */
  address_nic: string;
  backup_address_nic: string;
  no_inventory: boolean;
  /** Plan segments the server has an address in: dmz, backend, backup, mgmt. */
  segments: string[];
}

export interface SegmentationCheck {
  issues: SegmentationIssue[];
  servers: SegmentationServerStatus[];
}

export interface SegmentationBody {
  plan: NetworkPlan;
  /** Private address per member (DMZ for proxies, backend for nodes). */
  addresses: Record<string, string>;
  proxy_vip?: string;
  host_firewall?: boolean;
  firewall_allow?: string[];
  acknowledge_warnings?: boolean;
}

export interface SegmentationResult {
  plan: NetworkPlan;
  check: SegmentationCheck;
  applied: boolean;
  error?: string;
}

/** Dry run: the plan, normalised, and what the check finds. */
export const checkCloudSegmentation = (id: string, body: SegmentationBody) =>
  request<SegmentationResult>("POST", `/cloud/clusters/${id}/segmentation/check`, body);
/**
 * Store the plan and apply addresses, floating IP and host firewall. A 422
 * ApiError carries the SegmentationResult (errors, or unacknowledged warnings).
 */
export const applyCloudSegmentation = (id: string, body: SegmentationBody) =>
  request<SegmentationResult>("POST", `/cloud/clusters/${id}/segmentation`, body);

export const listCloudTenantDomains = (id: string) =>
  request<{ domains: CloudDomain[]; cluster: CloudCluster | null; dns01_available: boolean }>(
    "GET",
    `/cloud/tenants/${id}/domains`,
  );
export const addCloudTenantDomain = (
  id: string,
  body: { hostname: string; port_key?: string; validation: "http01" | "dns01" },
) => request<CloudDomain>("POST", `/cloud/tenants/${id}/domains`, body);
export const verifyCloudTenantDomain = (id: string, domainId: string) =>
  request<CloudDomain>("POST", `/cloud/tenants/${id}/domains/${domainId}/verify`, {});
export const deleteCloudTenantDomain = (id: string, domainId: string) =>
  request<{ ok: true }>("DELETE", `/cloud/tenants/${id}/domains/${domainId}`);

// ---- Hardware monitoring (BMC / iLO via rmmcollector) ----

export interface Collector {
  id: string;
  site_id: string;
  site_name: string;
  name: string;
  hostname: string;
  machine_id: string;
  os: string;
  arch: string;
  version: string;
  status: "active" | "revoked";
  online: boolean;
  last_seen_at: string | null;
  last_ip: string | null;
  created_at: string;
  revoked_at: string | null;
  targets: number;
  key_scheme?: string;
  box_scheme?: string;
  /** Classical identity or sealing key: refused until re-enrolled. */
  must_reenroll?: boolean;
}

export interface BMCSnapshotSummary {
  status: "ok" | "error";
  error: string;
  serial_number: string;
  system_uuid: string;
  model: string;
  health: string;
  power_state: string;
  collected_at: string;
  collector_id: string | null;
}

export interface HardwareComponent {
  kind: HardwareKind;
  name: string;
  health?: string;
  state?: string;
  reading?: number;
  units?: string;
  upper_critical?: number;
  upper_fatal?: number;
  detail?: string;
}

export interface HardwareSnapshot {
  target_id: string;
  collected_at: string;
  error?: string;
  observed_fingerprint?: string;
  system: {
    manufacturer?: string;
    model?: string;
    serial_number?: string;
    uuid?: string;
    sku?: string;
    host_name?: string;
    bios_version?: string;
    power_state?: string;
    health?: string;
    health_rollup?: string;
    memory_gib?: number;
    processor_count?: number;
    processor_model?: string;
  };
  bmc: { model?: string; firmware_version?: string };
  components?: HardwareComponent[];
  events?: { id: string; created: string; severity: string; message: string; repaired?: boolean }[];
  firmware?: { name: string; version: string }[];
}

export type CertificateStatus = "pinned" | "unpinned" | "mismatch" | "unknown";

export interface BMCTarget {
  id: string;
  name: string;
  address: string;
  username: string;
  collector_id: string | null;
  collector_name: string | null;
  tls_fingerprint: string;
  observed_fingerprint: string;
  certificate_status: CertificateStatus;
  device_id: string | null;
  device_hostname: string | null;
  device_pinned: boolean;
  match_note: string;
  enabled: boolean;
  poll_interval_s: number;
  created_at: string;
  updated_at: string;
  snapshot: BMCSnapshotSummary | null;
  /** Full latest snapshot (single-target reads only). */
  data?: HardwareSnapshot;
}

export interface BMCTargetBody {
  name?: string;
  address?: string;
  username?: string;
  /** Required on create; omit on update to keep. */
  password?: string;
  /** "" (nil UUID handled by caller) unassigns. */
  collector_id?: string;
  tls_fingerprint?: string;
  /** NIL_UUID unlinks and re-enables serial matching. */
  device_id?: string;
  enabled?: boolean;
  poll_interval_s?: number;
}

export const NIL_UUID = "00000000-0000-0000-0000-000000000000";

export const listCollectors = () =>
  request<{ collectors: Collector[] }>("GET", "/collectors");
export const renameCollector = (id: string, name: string) =>
  request<void>("PATCH", `/collectors/${id}`, { name });
export const revokeCollector = (id: string) =>
  request<void>("POST", `/collectors/${id}/revoke`);
export const deleteCollector = (id: string) =>
  request<void>("DELETE", `/collectors/${id}`);

export const listBMCTargets = () =>
  request<{ targets: BMCTarget[] }>("GET", "/bmc-targets");
export const getBMCTarget = (id: string) =>
  request<BMCTarget>("GET", `/bmc-targets/${id}`);
export const createBMCTarget = (body: BMCTargetBody) =>
  request<{ id: string }>("POST", "/bmc-targets", body);
export const updateBMCTarget = (id: string, body: BMCTargetBody) =>
  request<void>("PATCH", `/bmc-targets/${id}`, body);
export const deleteBMCTarget = (id: string) =>
  request<void>("DELETE", `/bmc-targets/${id}`);
export const trustBMCCertificate = (id: string, fingerprint: string) =>
  request<void>("POST", `/bmc-targets/${id}/trust`, { fingerprint });

export const getDeviceHardware = (deviceId: string) =>
  request<{ target: BMCTarget | null }>("GET", `/devices/${deviceId}/hardware`);
