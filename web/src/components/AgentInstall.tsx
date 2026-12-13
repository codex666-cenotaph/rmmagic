import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { CopyButton, fmtBytes } from "./ui";

export type Platform = "linux" | "windows";
const ARCHES = ["amd64", "arm64"] as const;
const TOKEN_PLACEHOLDER = "rmme_YOUR_TOKEN";

/** Installer-facing file name served by GET /releases/latest/{file}. */
function agentFile(os: Platform, arch: string) {
  return `rmmagent-${os}-${arch}${os === "windows" ? ".exe" : ""}`;
}

/**
 * Agents only talk to a remote server over https:// (plain http only to a
 * loopback host, or with --allow-insecure), so a command built from a
 * plain-HTTP dashboard address would be refused on the device.
 */
export function insecureOrigin(origin: string) {
  try {
    const u = new URL(origin);
    if (u.protocol !== "http:") return false;
    const h = u.hostname.replace(/^\[|\]$/g, "").toLowerCase();
    return !(h === "localhost" || h === "::1" || /^127\.\d+\.\d+\.\d+$/.test(h));
  } catch {
    return false;
  }
}

export function installCommand(os: Platform, origin: string, token: string) {
  if (os === "linux") {
    return (
      `curl -fsSL ${origin}/install/install-agent.sh \\\n` +
      `  | sudo RMM_ENROLL_TOKEN=${token} bash -s -- --server ${origin} --service --yes`
    );
  }
  return (
    `irm ${origin}/install/install-agent.ps1 -OutFile install-agent.ps1\n` +
    `$env:RMM_ENROLL_TOKEN = "${token}"\n` +
    `powershell -ExecutionPolicy Bypass -File .\\install-agent.ps1 -Server ${origin} -Service -Yes`
  );
}

/**
 * How to get the agent onto a device: a one-command install per platform
 * (downloads the latest registered release from this server, verifies its
 * sha256, enrolls, installs the service) plus direct binary downloads.
 * Pass `token` to fill the freshly created enrollment token into the command.
 */
export function AgentInstall({ token, platform }: { token?: string; platform?: Platform }) {
  const { can } = useAuth();
  const [chosen, setOs] = useState<Platform>("linux");
  // A fixed platform (the enrollment wizard asked for it) hides the switch.
  const os = platform ?? chosen;
  const origin = window.location.origin;

  // Needs devices.read; without it we still show the commands, just not
  // which releases are available.
  const releases = useQuery({
    queryKey: ["agent-releases", "stable"],
    queryFn: () => api.listReleases("stable"),
    enabled: can("devices.read"),
    staleTime: 60_000,
  });

  // Newest downloadable stable release per os/arch (list is newest-first).
  const latest = useMemo(() => {
    const out = new Map<string, api.AgentRelease>();
    for (const r of releases.data?.releases ?? []) {
      const key = `${r.os}/${r.arch}`;
      if (r.has_binary && !out.has(key)) out.set(key, r);
    }
    return out;
  }, [releases.data]);

  const known = releases.isSuccess;
  const available = ARCHES.filter((a) => latest.has(`${os}/${a}`));
  const command = installCommand(os, origin, token ?? TOKEN_PLACEHOLDER);
  const label = os === "linux" ? "Linux" : "Windows";

  return (
    <div className="agent-install">
      <div className="agent-install-head">
        {!platform && (
        <div className="tabs segmented" role="tablist" aria-label="Platform">
          {(["linux", "windows"] as Platform[]).map((p) => (
            <button
              key={p}
              type="button"
              role="tab"
              aria-selected={os === p}
              className={os === p ? "tab active" : "tab"}
              onClick={() => setOs(p)}
            >
              {p === "linux" ? "Linux" : "Windows"}
            </button>
          ))}
        </div>
        )}
        {!platform && (
        <span className="muted agent-install-note">
          {os === "linux"
            ? "Run as a user with sudo. Installs a systemd service."
            : "Run in PowerShell as Administrator. Installs a Windows service."}
        </span>
        )}
      </div>

      {known && available.length === 0 && (
        <div className="warning">
          No stable {label} agent release is registered yet, so this command
          can't download the agent.{" "}
          {can("agent.update") ? (
            <>
              Deploy with <code>./deploy.sh --build</code> so the server builds and
              registers its agents, or register one under{" "}
              <Link to="/updates">Agent Updates</Link>.
            </>
          ) : (
            <>Ask an administrator to register one under Agent Updates.</>
          )}
        </div>
      )}

      {insecureOrigin(origin) && (
        <div className="warning">
          This dashboard is open over plain HTTP. Agents refuse a plain-HTTP server, so the
          command below fails on the device. Serve the dashboard over HTTPS (see{" "}
          <code>deploy/tls/README.md</code>) and copy the command from the https:// address.
          On an isolated test network only, add <code>--allow-insecure</code> (Linux) or{" "}
          <code>-AllowInsecure</code> (Windows).
        </div>
      )}

      <div className="cmd-block">
        <pre>{command}</pre>
        <CopyButton text={command} label="Copy" />
      </div>
      {!token && (
        <p className="hint">
          Replace <code>{TOKEN_PLACEHOLDER}</code> with an enrollment token — create one with
          “New token” above; the command is filled in for you when you do.
        </p>
      )}

      <div className="dl-list">
        <div className="dl-title">Or download the {label} binary</div>
        {ARCHES.map((arch) => {
          const rel = latest.get(`${os}/${arch}`);
          const file = agentFile(os, arch);
          const href = `/releases/latest/${file}`;
          return (
            <div className="dl-row" key={arch}>
              <div className="dl-main">
                <span className="mono dl-file">{file}</span>
                <span className="dl-meta">
                  {rel ? (
                    <>
                      v{rel.version} · {fmtBytes(rel.size_bytes)} ·{" "}
                      <span className="mono" title={rel.sha256}>
                        sha256 {rel.sha256.slice(0, 12)}…
                      </span>
                    </>
                  ) : known ? (
                    "not registered"
                  ) : (
                    "latest stable release"
                  )}
                </span>
              </div>
              {rel || !known ? (
                <a className="btn btn-sm" href={href} download={file}>
                  Download
                </a>
              ) : (
                <span className="badge">unavailable</span>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
