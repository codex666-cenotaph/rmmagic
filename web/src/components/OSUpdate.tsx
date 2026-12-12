import { useState } from "react";
import { createPortal } from "react-dom";
import { Link } from "react-router-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, Modal } from "./ui";
import { OSUpdateIcon, RestartIcon } from "./icons";
import { IssueAction, issueActionAttr } from "./askAI";

const STATE_LABEL: Record<api.OSUpdateState, string> = {
  unsupported: "unsupported",
  not_scanned: "not scanned",
  error: "scan error",
  security_updates: "security updates",
  reboot_required: "reboot pending",
  updates_available: "updates available",
  up_to_date: "up to date",
};

const STATE_CLASS: Record<api.OSUpdateState, string> = {
  unsupported: "",
  not_scanned: "",
  error: "badge-crit",
  security_updates: "badge-crit",
  reboot_required: "badge-warn",
  updates_available: "badge-warn",
  up_to_date: "badge-ok",
};

/** A device's OS update state. With the device, pending updates and a
 * pending restart are update tags: clicking one offers to install. */
export function OSStateBadge({
  state,
  device,
}: {
  state: api.OSUpdateState;
  device?: Pick<api.DeviceOSStatus, "device_id" | "hostname" | "os" | "online">;
}) {
  let action: IssueAction | null = null;
  if (device) {
    const d = { id: device.device_id, hostname: device.hostname, os: device.os, online: device.online };
    if (state === "security_updates" || state === "updates_available") action = { kind: "os", device: d };
    else if (state === "reboot_required") action = { kind: "reboot", device: d };
  }
  return (
    <span
      className={`badge ${STATE_CLASS[state] ?? ""}`}
      data-issue-action={action ? issueActionAttr(action) : undefined}
    >
      {STATE_LABEL[state] ?? state}
    </span>
  );
}

export const OS_LABEL: Record<string, string> = {
  windows: "Windows",
  linux: "Linux",
  darwin: "macOS",
};

/** "Windows 11 Pro 23H2", falling back to the agent's OS when not scanned. */
export function osTitle(s: Pick<api.DeviceOSStatus, "os_name" | "os_version" | "os">): string {
  if (!s.os_name) return OS_LABEL[s.os] ?? s.os;
  return [s.os_name, s.os_version].filter(Boolean).join(" ");
}

/** What an OS update run installs on each platform, for the dialogs. */
export const INCLUDE_HELP =
  "Security: Windows security, critical and definition updates; Linux packages from the security repositories (apt, dnf/yum, zypper); macOS point releases and security responses.";
export const UPGRADE_HELP =
  "Feature/major upgrades: Windows feature updates (e.g. 24H2), new major macOS versions, and Ubuntu release upgrades. Other Linux distributions get their updates only.";

/**
 * The device page's "Update OS" icon: opens the install dialog for one
 * device. Hidden without the osupdates.install permission.
 */
export function UpdateOSButton({
  device,
}: {
  device: { id: string; hostname: string; os: string };
}) {
  const { can } = useAuth();
  const [open, setOpen] = useState(false);
  if (!can("osupdates.install")) return null;
  const supported = ["windows", "linux", "darwin"].includes(device.os);
  return (
    <>
      <button
        type="button"
        className="icon-btn icon-primary"
        aria-label={`Update OS on ${device.hostname}`}
        title={supported ? "Update OS" : `OS updates aren't supported on ${device.os}`}
        disabled={!supported}
        onClick={() => setOpen(true)}
      >
        <OSUpdateIcon />
      </button>
      {open && createPortal(<OSUpdateDialog devices={[device]} onClose={() => setOpen(false)} />, document.body)}
    </>
  );
}

/** Install OS updates on one or more devices, now. */
export function OSUpdateDialog({
  devices,
  onClose,
}: {
  devices: { id: string; hostname: string; os: string }[];
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const [include, setInclude] = useState<api.OSUpdateInclude>("all");
  const [allowUpgrade, setAllowUpgrade] = useState(false);
  const [reboot, setReboot] = useState<api.OSUpdateReboot>("if_required");
  const [confirmation, setConfirmation] = useState<api.DispatchConfirmation | null>(null);
  const [results, setResults] = useState<api.OSUpdateRunResult[] | null>(null);

  const mut = useMutation({
    mutationFn: (confirmToken?: string) =>
      api.installOSUpdates({
        device_ids: devices.map((d) => d.id),
        include,
        allow_upgrade: allowUpgrade,
        reboot,
        confirm_token: confirmToken,
      }),
    onSuccess: (res) => {
      setResults(res.results);
      void qc.invalidateQueries({ queryKey: ["os-updates"] });
      void qc.invalidateQueries({ queryKey: ["device-os-updates"] });
      void qc.invalidateQueries({ queryKey: ["jobs"] });
    },
    onError: (err) => {
      const c = api.confirmationFrom(err);
      if (c) setConfirmation(c);
    },
  });

  const n = devices.length;
  const title = n === 1 ? `Update OS on ${devices[0].hostname}` : `Update OS on ${n} devices`;

  if (results) {
    return (
      <Modal title={title} onClose={onClose}>
        <RunResults results={results} what="OS update" />
        <div className="row-actions">
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        </div>
      </Modal>
    );
  }

  return (
    <Modal title={title} onClose={onClose}>
      <div style={{ display: "grid", gap: 12 }}>
        <p>
          Installs operating system updates now through the device&apos;s own update source
          (Windows Update, apt / dnf / yum / zypper, or softwareupdate), then scans again so the
          build and pending updates shown here are current.
        </p>
        {n > 1 && (
          <ul className="upgrade-list">
            {devices.map((d) => (
              <li key={d.id}>
                <strong>{d.hostname}</strong> <span className="muted">{OS_LABEL[d.os] ?? d.os}</span>
              </li>
            ))}
          </ul>
        )}
        <label>
          Updates
          <select value={include} onChange={(e) => setInclude(e.target.value as api.OSUpdateInclude)}>
            <option value="all">All available updates</option>
            <option value="security">Security updates only</option>
          </select>
        </label>
        <p className="muted">{INCLUDE_HELP}</p>
        <label>
          <input type="checkbox" checked={allowUpgrade} onChange={(e) => setAllowUpgrade(e.target.checked)} />{" "}
          Also install feature / major version upgrades
        </label>
        <p className="muted">{UPGRADE_HELP}</p>
        <label>
          Restart
          <select value={reboot} onChange={(e) => setReboot(e.target.value as api.OSUpdateReboot)}>
            <option value="if_required">Restart if the updates require it</option>
            <option value="never">Never restart (leave it to the user)</option>
            <option value="always">Always restart afterwards</option>
          </select>
        </label>
        {reboot !== "never" && (
          <p className="muted">
            The restart happens one to two minutes after the run finishes, so its result reaches the
            server first. Users on the device are not asked.
          </p>
        )}
        {confirmation ? (
          <div className="warning">
            This targets <strong>{confirmation.device_count} devices</strong>. Confirm to proceed.
          </div>
        ) : (
          <ErrorText error={mut.error} />
        )}
        <div className="row-actions">
          <button
            type="button"
            className={confirmation ? "danger" : "primary"}
            disabled={mut.isPending}
            onClick={() => mut.mutate(confirmation?.confirm_token)}
          >
            {mut.isPending
              ? "Queuing…"
              : confirmation
                ? `Update ${confirmation.device_count} devices`
                : "Install updates"}
          </button>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </div>
    </Modal>
  );
}

/** Outcome list shared by the scan and install dialogs. */
export function RunResults({ results, what }: { results: api.OSUpdateRunResult[]; what: string }) {
  const queued = results.filter((r) => r.job_id);
  const skipped = results.filter((r) => r.skipped);
  return (
    <div style={{ display: "grid", gap: 12 }}>
      <p>
        {queued.length === 0
          ? `No ${what} was queued.`
          : `${what} queued for ${queued.length} device${queued.length === 1 ? "" : "s"}.`}{" "}
        {queued.length > 0 && "Offline devices run it when they reconnect."}
      </p>
      {skipped.length > 0 && (
        <div className="warning">
          <strong>Skipped:</strong>
          <ul className="upgrade-list">
            {skipped.map((r) => (
              <li key={r.device_id}>
                {r.hostname}: {r.skipped}
              </li>
            ))}
          </ul>
        </div>
      )}
      <p className="muted">
        Follow the runs on the <Link to="/jobs">Jobs</Link> page or the device&apos;s OS Updates tab.
      </p>
    </div>
  );
}

type RebootTarget = { id: string; hostname: string; os: string; online: boolean };

/**
 * Restart icon for the device page and the OS Updates list. Opens a
 * confirmation dialog; nothing restarts without it. Highlighted when the
 * device reports a pending restart. Hidden without osupdates.install.
 */
export function RebootButton({
  device,
  rebootPending = false,
  busy = false,
}: {
  device: RebootTarget;
  rebootPending?: boolean;
  /** A restart or an install is already queued or running. */
  busy?: boolean;
}) {
  const { can } = useAuth();
  const [open, setOpen] = useState(false);
  if (!can("osupdates.install")) return null;
  const supported = ["windows", "linux", "darwin"].includes(device.os);
  const why = !supported
    ? `Restarting isn't supported on ${device.os}`
    : !device.online
      ? "The device is offline"
      : busy
        ? "A restart or update is already in progress"
        : rebootPending
          ? "Restart (a restart is pending to finish updates)"
          : "Restart";
  return (
    <>
      <button
        type="button"
        className={`icon-btn ${rebootPending ? "icon-warn" : "icon-danger"}`}
        aria-label={`Restart ${device.hostname}`}
        title={why}
        disabled={!supported || !device.online || busy}
        onClick={() => setOpen(true)}
      >
        <RestartIcon />
      </button>
      {/* Portaled: in a table row the dialog would inherit the cell's styles. */}
      {open &&
        createPortal(
          <RebootDialog devices={[device]} rebootPending={rebootPending} onClose={() => setOpen(false)} />,
          document.body,
        )}
    </>
  );
}

/** Confirm, then restart one or more devices. */
export function RebootDialog({
  devices,
  rebootPending = false,
  onClose,
}: {
  devices: RebootTarget[];
  rebootPending?: boolean;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const [confirmation, setConfirmation] = useState<api.DispatchConfirmation | null>(null);
  const [results, setResults] = useState<api.OSUpdateRunResult[] | null>(null);
  const mut = useMutation({
    mutationFn: (confirmToken?: string) =>
      api.rebootDevices({ device_ids: devices.map((d) => d.id), confirm_token: confirmToken }),
    onSuccess: (res) => {
      setResults(res.results);
      void qc.invalidateQueries({ queryKey: ["os-updates"] });
      void qc.invalidateQueries({ queryKey: ["device-os-updates"] });
      void qc.invalidateQueries({ queryKey: ["jobs"] });
    },
    onError: (err) => {
      const c = api.confirmationFrom(err);
      if (c) setConfirmation(c);
    },
  });

  const n = devices.length;
  const title = n === 1 ? `Restart ${devices[0].hostname}?` : `Restart ${n} devices?`;

  if (results) {
    const queued = results.filter((r) => r.job_id);
    const skipped = results.filter((r) => r.skipped);
    return (
      <Modal title={n === 1 ? `Restart ${devices[0].hostname}` : "Restart devices"} onClose={onClose}>
        <div style={{ display: "grid", gap: 12 }}>
          {queued.length > 0 && (
            <p>
              Restart requested for {queued.map((r) => r.hostname).join(", ")}. The device
              {queued.length === 1 ? " restarts" : "s restart"} about a minute after receiving it and
              {queued.length === 1 ? " is" : " are"} scanned again once back online.
            </p>
          )}
          {skipped.length > 0 && (
            <div className="warning">
              <strong>Not restarted:</strong>
              <ul className="upgrade-list">
                {skipped.map((r) => (
                  <li key={r.device_id}>
                    {r.hostname}: {r.skipped}
                  </li>
                ))}
              </ul>
            </div>
          )}
          <div className="row-actions">
            <button type="button" className="primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      </Modal>
    );
  }

  return (
    <Modal title={title} onClose={onClose}>
      <div style={{ display: "grid", gap: 12 }}>
        {rebootPending && n === 1 && <p>A restart is pending to finish installing updates.</p>}
        {n > 1 && (
          <ul className="upgrade-list">
            {devices.map((d) => (
              <li key={d.id}>
                <strong>{d.hostname}</strong> <span className="muted">{OS_LABEL[d.os] ?? d.os}</span>
              </li>
            ))}
          </ul>
        )}
        <div className="warning">
          {n === 1 ? <strong>{devices[0].hostname}</strong> : "These devices"} will restart about a
          minute after receiving the request. Users signed in are not asked, and unsaved work and
          running programs are closed. The device is unavailable until it has started again.
        </div>
        <p className="muted">
          Offline devices and devices that are installing updates are not restarted.
        </p>
        {confirmation ? (
          <div className="warning">
            This targets <strong>{confirmation.device_count} devices</strong>. Confirm to proceed.
          </div>
        ) : (
          <ErrorText error={mut.error} />
        )}
        <div className="row-actions">
          <button
            type="button"
            className="danger"
            disabled={mut.isPending}
            onClick={() => mut.mutate(confirmation?.confirm_token)}
          >
            {mut.isPending
              ? "Requesting…"
              : confirmation
                ? `Restart ${confirmation.device_count} devices`
                : n === 1
                  ? "Restart now"
                  : `Restart ${n} devices`}
          </button>
          <button type="button" onClick={onClose} autoFocus>
            Cancel
          </button>
        </div>
      </div>
    </Modal>
  );
}
