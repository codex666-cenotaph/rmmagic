import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { IconLink } from "./ui";
import { ScreenIcon as ScreenIconSm } from "./icons";

const PLACEHOLDER = "{$INVENTORY_NUMBER}";

/** The tenant's ScreenConnect URL template ("" = feature off). */
export function useRemoteAccess() {
  return useQuery({
    queryKey: ["remote-access"],
    queryFn: api.getRemoteAccess,
    staleTime: 5 * 60_000,
  });
}

/** ScreenConnect host URL for a device: its name there is its hostname. */
export function screenConnectURL(template: string, hostname: string): string {
  return template.split(PLACEHOLDER).join(encodeURIComponent(hostname));
}

const ScreenIcon = () => (
  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <rect x="2" y="4" width="20" height="13" rx="2" />
    <path d="M8 21h8M12 17v4" />
    <path d="m10 8 4 2.5-4 2.5z" />
  </svg>
);

/**
 * Remote control button for a device. Opens the device in ScreenConnect
 * when the ScreenConnect client service is in the device's inventory;
 * otherwise points to App Deployment to push the client. Renders nothing
 * when the feature is off (empty URL) or the device is decommissioned.
 */
export function RemoteControlButton({
  device,
  compact = false,
}: {
  device: api.Device;
  compact?: boolean;
}) {
  const settings = useRemoteAccess();
  const template = settings.data?.screenconnect_url ?? "";
  if (!template || device.status === "decommissioned") return null;
  const cls = "btn";

  // In tables: an icon with a tooltip, no text.
  if (compact) {
    if (device.screenconnect === "installed")
      return (
        <a
          href={screenConnectURL(template, device.hostname)}
          target="_blank"
          rel="noopener noreferrer"
          className="icon-btn icon-primary"
          title="Remote control (ScreenConnect)"
          aria-label={`Remote control ${device.hostname}`}
        >
          <ScreenIconSm />
        </a>
      );
    if (device.screenconnect === "missing")
      return (
        <IconLink
          to="/deployments"
          label="Install ScreenConnect"
          name={`on ${device.hostname}`}
          title="ScreenConnect isn't installed: deploy the client from App Deployment"
          icon={<ScreenOffIcon />}
        />
      );
    return null;
  }

  if (device.screenconnect === "installed") {
    return (
      <a
        href={screenConnectURL(template, device.hostname)}
        target="_blank"
        rel="noopener noreferrer"
        className={`${cls} primary remote-control-btn`}
        title={`Open ${device.hostname} in ScreenConnect`}
      >
        <ScreenIcon />
        Remote control
      </a>
    );
  }
  if (device.screenconnect === "missing") {
    return (
      <Link
        to="/deployments"
        className={`${cls} remote-control-btn`}
        title="ScreenConnect isn't installed on this device — deploy the client from App Deployment"
      >
        <ScreenIcon />
        Install ScreenConnect
      </Link>
    );
  }
  // unknown: no services inventory yet (or an OS that reports none).
  return (
    <span className="muted remote-control-hint" title="Detected from the device's services inventory">
      ScreenConnect: waiting for services inventory
    </span>
  );
}

/** A monitor with a slash: remote control not available yet. */
const ScreenOffIcon = () => (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <rect x="2" y="4" width="20" height="13" rx="2" />
    <path d="M8 21h8M12 17v4" />
    <path d="m3 3 18 18" />
  </svg>
);
