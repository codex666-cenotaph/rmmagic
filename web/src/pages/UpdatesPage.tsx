import { FormEvent, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import {
  ErrorText,
  Modal,
  PageHeader,
  Pagination,
  SectionHeader,
  fmtBytes,
  fmtRelative,
  IconActions,
  IconButton,
  compareVersions,
  usePageSize,
} from "../components/ui";
import { TargetPicker } from "../components/TargetPicker";
import { RocketIcon, UpgradeIcon } from "../components/icons";

const PHASE_CLASS: Record<api.DeviceUpdate["phase"], string> = {
  offered: "",
  downloading: "",
  verified: "",
  applied: "on",
  rolled_back: "off",
  failed: "off",
};

// UpdatesPage manages the signed agent-release catalog: register releases,
// roll one out to a target, and watch each device's update phase.
export function UpdatesPage() {
  const { can, hasTenantWide } = useAuth();
  const canManage = can("agent.update");
  const isTenantWide = hasTenantWide("agent.update");
  const qc = useQueryClient();

  const releases = useQuery({ queryKey: ["agent-releases"], queryFn: () => api.listReleases() });
  const updates = useQuery({
    queryKey: ["device-updates"],
    queryFn: api.listDeviceUpdates,
    refetchInterval: 5_000,
  });
  const devices = useQuery({ queryKey: ["devices"], queryFn: api.listDevices });
  // Upgrade jobs still in flight, so a device isn't upgraded twice.
  const jobs = useQuery({
    queryKey: ["jobs"],
    queryFn: () => api.listJobs(),
    enabled: canManage && can("scripts.read"),
    refetchInterval: 5_000,
  });

  const [creating, setCreating] = useState(false);
  const [rolling, setRolling] = useState<api.AgentRelease | null>(null);
  const [upgrading, setUpgrading] = useState<api.Device[] | null>(null);
  const updatesPaging = usePaging("agent-rollout-status");

  const hostByID = useMemo(() => {
    const m = new Map<string, api.Device>();
    for (const d of devices.data?.devices ?? []) m.set(d.id, d);
    return m;
  }, [devices.data]);

  const upgradeInFlight = useMemo(() => {
    const s = new Set<string>();
    for (const j of jobs.data?.jobs ?? []) {
      if (j.kind === "agent_upgrade" && ["pending", "sent", "running"].includes(j.status)) {
        s.add(j.device_id);
      }
    }
    return s;
  }, [jobs.data]);

  if (releases.isLoading) return <p>Loading releases…</p>;
  if (releases.error)
    return <p className="error">Failed to load releases: {(releases.error as Error).message}</p>;

  const list = releases.data?.releases ?? [];
  const updateList = updates.data?.updates ?? [];
  const updatePage = paged(updateList, updatesPaging.page, updatesPaging.size);
  // Agents built before update signing was set up refuse every offer; they
  // need replacing once before signed updates work.
  const needsUpgrade = (u: api.DeviceUpdate) =>
    u.phase === "failed" && !!u.error?.includes(api.NO_TRUSTED_KEYS_ERROR);
  const stuck = updateList
    .filter((u) => needsUpgrade(u) && !upgradeInFlight.has(u.device_id))
    .map((u) => hostByID.get(u.device_id))
    .filter((d): d is api.Device => !!d);

  return (
    <div>
      <PageHeader
        title="Agent Updates"
        description="Releases are signed binaries agents verify (sha256 + a hybrid Ed25519 + ML-DSA-65 signature) before swapping. Agents built by your server are registered here automatically on deploy; roll one out to upgrade agents."
        actions={
          isTenantWide && (
            <button type="button" className="primary" onClick={() => setCreating(true)}>
              Register release
            </button>
          )
        }
      />

      <SectionHeader title="Release catalog" description="Signed agent builds available to roll out." />
      {(() => {
        // The agent compiled into this server image wasn't added to the
        // catalog — without this, devices silently stay on an old agent.
        const b = releases.data?.bundled;
        if (!b || b.status === "registered" || b.status === "registering") return null;
        return (
          <div className="upgrade-banner">
            <span>
              <strong>This server's agent build ({b.version}) isn't available to devices.</strong>{" "}
              {b.message}
            </span>
          </div>
        );
      })()}
      <ReleaseCatalog releases={list} canManage={canManage} onRollOut={setRolling} />

      <RollingUpdatePanel canManage={canManage && isTenantWide} hostByID={hostByID} />

      <SectionHeader title="Rollout status" description="Devices currently being offered an update." />
      {canManage && stuck.length > 0 && (
        <div className="upgrade-banner">
          <div>
            <strong>
              {stuck.length === 1
                ? "1 agent can't take signed updates."
                : `${stuck.length} agents can't take signed updates.`}
            </strong>{" "}
            {stuck.length === 1 ? "It was" : "They were"} installed before update signing was
            set up, so {stuck.length === 1 ? "it refuses" : "they refuse"} every update. Upgrade
            once to the latest release; after that, updates work normally.
          </div>
          <button type="button" className="primary" onClick={() => setUpgrading(stuck)}>
            {stuck.length === 1 ? "Upgrade agent" : `Upgrade ${stuck.length} agents`}
          </button>
        </div>
      )}
      {updateList.length === 0 && <p className="muted">No rollouts in progress.</p>}
      {updateList.length > 0 && (
        <table className="data">
          <thead>
            <tr>
              <th>Device</th>
              <th>Version</th>
              <th>Phase</th>
              <th>Updated</th>
              {canManage && <th>Actions</th>}
            </tr>
          </thead>
          <tbody>
            {updatePage.map((u) => {
              const dev = hostByID.get(u.device_id);
              const inFlight = upgradeInFlight.has(u.device_id);
              return (
                <tr key={u.device_id} data-ai-context={`agent upgrade of device ${dev?.hostname ?? ""} (device id ${u.device_id})`}>
                  <td>{dev?.hostname ?? u.device_id}</td>
                  <td>{u.version}</td>
                  <td>
                    <span className={`badge ${PHASE_CLASS[u.phase] ?? ""}`}>
                      {u.phase.replace("_", " ")}
                    </span>
                    {u.error && (
                      <div className="error">
                        {needsUpgrade(u)
                          ? "Installed before update signing — needs a one-time upgrade"
                          : u.error}
                      </div>
                    )}
                  </td>
                  <td>{fmtRelative(u.updated_at)}</td>
                  {canManage && (
                    <td>
                      {needsUpgrade(u) &&
                        dev &&
                        (inFlight ? (
                          <span className="badge">upgrading…</span>
                        ) : (
                          <IconActions>
                            <IconButton
                              label="Upgrade once"
                              name={dev.hostname}
                              icon={<UpgradeIcon />}
                              tone="primary"
                              onClick={() => setUpgrading([dev])}
                            />
                          </IconActions>
                        ))}
                    </td>
                  )}
                </tr>
              );
            })}
          </tbody>
        </table>
      )}

      <PagingControls paging={updatesPaging} total={updateList.length} noun="devices" />

      {creating && (
        <CreateReleaseDialog
          onClose={() => setCreating(false)}
          onSaved={() => {
            setCreating(false);
            void qc.invalidateQueries({ queryKey: ["agent-releases"] });
          }}
        />
      )}
      {rolling && <RolloutDialog release={rolling} onClose={() => setRolling(null)} />}
      {upgrading && <UpgradeDialog devices={upgrading} onClose={() => setUpgrading(null)} />}
    </div>
  );
}

async function sha256Hex(file: File): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", await file.arrayBuffer());
  return [...new Uint8Array(digest)]
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("");
}

function CreateReleaseDialog({
  onClose,
  onSaved,
}: {
  onClose: () => void;
  onSaved: () => void;
}) {
  const [channel, setChannel] = useState<api.ReleaseChannel>("stable");
  const [version, setVersion] = useState("");
  const [os, setOS] = useState("linux");
  const [arch, setArch] = useState("amd64");
  const [file, setFile] = useState<File | null>(null);
  const [sha256, setSHA256] = useState("");
  const [signature, setSignature] = useState("");
  const [notes, setNotes] = useState("");
  const [hashing, setHashing] = useState(false);

  async function onPickFile(f: File | null) {
    setFile(f);
    if (!f) return;
    setHashing(true);
    try {
      // Auto-fill sha256 from the chosen file so it matches the bytes the
      // server will store; the server rejects a mismatch.
      setSHA256(await sha256Hex(f));
    } finally {
      setHashing(false);
    }
  }

  const saveMut = useMutation({
    mutationFn: async () => {
      const { id } = await api.createRelease({
        channel,
        version: version.trim(),
        os: os.trim(),
        arch: arch.trim(),
        sha256: sha256.trim().toLowerCase(),
        signature: signature.trim(),
        notes,
      });
      if (file) await api.uploadReleaseBinary(id, file);
    },
    onSuccess: onSaved,
  });

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    saveMut.mutate();
  }

  const ready =
    version.trim() && sha256.trim() && signature.trim() && file && !hashing;

  return (
    <Modal title="Register agent release" onClose={onClose}>
      <form style={{ display: "grid", gap: 12 }} onSubmit={onSubmit}>
        <p className="muted">
          Pick the signed binary from the release; paste its signature from
          the pipeline's <code>agent_releases.json</code> manifest. The server
          stores the binary and serves it to agents behind device auth.
        </p>
        <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
          <label>
            Channel
            <select value={channel} onChange={(e) => setChannel(e.target.value as api.ReleaseChannel)}>
              <option value="stable">stable</option>
              <option value="beta">beta</option>
            </select>
          </label>
          <label>
            Version
            <input value={version} onChange={(e) => setVersion(e.target.value)} placeholder="1.4.0" required />
          </label>
          <label>
            OS
            <select value={os} onChange={(e) => setOS(e.target.value)}>
              <option value="linux">linux</option>
              <option value="windows">windows</option>
              <option value="darwin">darwin</option>
            </select>
          </label>
          <label>
            Arch
            <select value={arch} onChange={(e) => setArch(e.target.value)}>
              <option value="amd64">amd64</option>
              <option value="arm64">arm64</option>
            </select>
          </label>
        </div>
        <label>
          Binary
          <input
            type="file"
            onChange={(e) => void onPickFile(e.target.files?.[0] ?? null)}
            required
          />
        </label>
        <label>
          SHA-256 (hex){hashing ? " — computing…" : ""}
          <input value={sha256} onChange={(e) => setSHA256(e.target.value)} style={{ fontFamily: "monospace" }} required readOnly={!!file} />
        </label>
        <label>
          Signature (base64 hybrid Ed25519 + ML-DSA-65, rmmkey sign)
          <input value={signature} onChange={(e) => setSignature(e.target.value)} style={{ fontFamily: "monospace" }} required />
        </label>
        <label>
          Notes
          <input value={notes} onChange={(e) => setNotes(e.target.value)} />
        </label>
        <ErrorText error={saveMut.error} />
        <div className="row-actions">
          <button type="submit" className="primary" disabled={!ready || saveMut.isPending}>
            {saveMut.isPending ? "Uploading…" : "Register & upload"}
          </button>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </form>
    </Modal>
  );
}

function RolloutDialog({
  release,
  onClose,
}: {
  release: api.AgentRelease;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const [target, setTarget] = useState<api.JobTarget | null>(null);
  const [confirmation, setConfirmation] = useState<api.DispatchConfirmation | null>(null);
  const [result, setResult] = useState<{ matched: number; online_offered: number } | null>(null);

  const rollMut = useMutation({
    mutationFn: (confirmToken?: string) =>
      api.rolloutRelease(release.id, { target: target!, confirm_token: confirmToken }),
    onSuccess: (res) => {
      setResult(res);
      void qc.invalidateQueries({ queryKey: ["device-updates"] });
    },
    onError: (err) => {
      const c = api.confirmationFrom(err);
      if (c) setConfirmation(c);
    },
  });

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (target) {
      setConfirmation(null);
      rollMut.mutate(undefined);
    }
  }

  return (
    <Modal title={`Roll out ${release.version} (${release.os}/${release.arch})`} onClose={onClose}>
      {result ? (
        <div style={{ display: "grid", gap: 12 }}>
          <p>
            Offered to <strong>{result.matched}</strong> matching device(s);{" "}
            {result.online_offered} were online and received it immediately.
          </p>
          <p className="muted">
            Offline devices and the rest of the fleet pick up the offer when
            they reconnect. Track progress on this page.
          </p>
          <div className="row-actions">
            <button type="button" className="primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      ) : (
        <form style={{ display: "grid", gap: 12 }} onSubmit={onSubmit}>
          <p className="muted">
            Only devices on {release.os}/{release.arch} are offered this build.
          </p>
          <TargetPicker onChange={setTarget} />
          {confirmation ? (
            <div className="warning">
              This targets <strong>{confirmation.device_count} devices</strong>.
              Confirm to proceed.
            </div>
          ) : (
            <ErrorText error={rollMut.error} />
          )}
          <div className="row-actions">
            {confirmation ? (
              <button
                type="button"
                className="danger"
                disabled={rollMut.isPending}
                onClick={() => rollMut.mutate(confirmation.confirm_token)}
              >
                Roll out to {confirmation.device_count} devices
              </button>
            ) : (
              <button type="submit" className="primary" disabled={!target || rollMut.isPending}>
                Roll out
              </button>
            )}
            <button type="button" onClick={onClose}>
              Cancel
            </button>
          </div>
        </form>
      )}
    </Modal>
  );
}

export function UpgradeDialog({ devices, onClose }: { devices: api.Device[]; onClose: () => void }) {
  const qc = useQueryClient();
  const [confirmation, setConfirmation] = useState<api.DispatchConfirmation | null>(null);
  const [results, setResults] = useState<api.AgentUpgradeResult[] | null>(null);

  const mut = useMutation({
    mutationFn: (confirmToken?: string) =>
      api.upgradeAgents({ device_ids: devices.map((d) => d.id), confirm_token: confirmToken }),
    onSuccess: (res) => {
      setResults(res.results);
      void qc.invalidateQueries({ queryKey: ["jobs"] });
    },
    onError: (err) => {
      const c = api.confirmationFrom(err);
      if (c) setConfirmation(c);
    },
  });

  const n = devices.length;
  const title = n === 1 ? `Upgrade ${devices[0].hostname}` : `Upgrade ${n} agents`;

  if (results) {
    const queued = results.filter((r) => r.job_id);
    const skipped = results.filter((r) => r.skipped);
    return (
      <Modal title={title} onClose={onClose}>
        <div style={{ display: "grid", gap: 12 }}>
          <p>
            {queued.length === 0
              ? "No upgrades were queued."
              : `Upgrade queued for ${queued.length} device${queued.length === 1 ? "" : "s"}.`}{" "}
            {queued.length > 0 &&
              "Each device downloads and verifies the new agent, then restarts on it within a minute; offline devices upgrade when they reconnect."}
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
            Follow the upgrade jobs on the <Link to="/jobs">Jobs</Link> page. A device whose job
            fails can be reinstalled with the install command on the{" "}
            <Link to="/enroll">Enrollment</Link> page; it keeps its identity.
          </p>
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
        <p>
          The server sends {n === 1 ? "this device" : "each device"} a one-time job that
          downloads the newest agent release for its platform, checks its sha256 against the
          release catalog, swaps the binary and restarts the service. If the new agent doesn't
          come up, the previous one is restored.
        </p>
        <ul className="upgrade-list">
          {devices.map((d) => (
            <li key={d.id}>
              <strong>{d.hostname}</strong>{" "}
              <span className="muted">
                {d.os}/{d.arch} · v{d.agent_version || "unknown"}
              </span>
            </li>
          ))}
        </ul>
        <p className="muted">
          Linux agents must run as root under systemd; others are reported as failed jobs and
          need reinstalling.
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
            className={confirmation ? "danger" : "primary"}
            disabled={mut.isPending}
            onClick={() => mut.mutate(confirmation?.confirm_token)}
          >
            {mut.isPending
              ? "Queuing…"
              : confirmation
                ? `Upgrade ${confirmation.device_count} devices`
                : n === 1
                  ? "Upgrade agent"
                  : `Upgrade ${n} agents`}
          </button>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
        </div>
      </div>
    </Modal>
  );
}

const ROLLOUT_CLASS: Record<api.AgentRollout["status"], string> = {
  running: "on",
  paused: "badge-warn",
  completed: "",
  cancelled: "",
};

// RollingUpdatePanel runs the rolling update job: every outdated agent
// gets the newest release for its OS, one at a time. A failure pauses the
// job; resuming continues with the agents that are still outdated.
function RollingUpdatePanel({
  canManage,
  hostByID,
}: {
  canManage: boolean;
  hostByID: Map<string, api.Device>;
}) {
  const qc = useQueryClient();
  const outdatedPaging = usePaging("agent-outdated");
  const q = useQuery({
    queryKey: ["agent-rollout"],
    queryFn: api.getAgentRollout,
    refetchInterval: 5_000,
  });
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ["agent-rollout"] });
    void qc.invalidateQueries({ queryKey: ["device-updates"] });
  };
  const startMut = useMutation({ mutationFn: api.startAgentRollout, onSuccess: refresh });
  const actMut = useMutation({
    mutationFn: (v: { id: string; action: "pause" | "resume" | "cancel"; skip?: boolean }) =>
      api.agentRolloutAction(v.id, v.action, { skip_failed: v.skip }),
    onSuccess: refresh,
  });

  const ro = q.data?.rollout ?? null;
  const outdated = q.data?.outdated ?? [];
  const offline = outdated.filter((d) => !d.online).length;
  const active = ro && (ro.status === "running" || ro.status === "paused");
  const skipped = new Set(ro && active ? ro.skipped_device_ids : []);
  const host = (id: string | null) =>
    (id && (hostByID.get(id)?.hostname ?? outdated.find((d) => d.device_id === id)?.hostname)) ||
    id ||
    "";
  const busy = startMut.isPending || actMut.isPending;

  return (
    <>
      <SectionHeader
        title="Rolling update"
        description="Updates every outdated agent to the newest release for its OS, one at a time. A failed update pauses the job; offline agents are updated when they come back online."
        actions={
          canManage &&
          !active && (
            <button
              type="button"
              className="primary"
              disabled={busy || outdated.length === 0}
              title={outdated.length === 0 ? "All agents are up to date" : undefined}
              onClick={() => {
                if (
                  confirm(
                    `Start a rolling update of ${outdated.length} outdated agent${outdated.length === 1 ? "" : "s"}?`,
                  )
                )
                  startMut.mutate();
              }}
            >
              Start rolling update
            </button>
          )
        }
      />
      {q.error && <ErrorText error={q.error} />}
      <ErrorText error={startMut.error ?? actMut.error} />
      {ro && (
        <div className="card">
          <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
            <span className={`badge ${ROLLOUT_CLASS[ro.status]}`}>{ro.status}</span>
            <span>
              {ro.updated_count} updated · {outdated.length} outdated
              {offline > 0 && ` (${offline} offline)`} · {q.data?.up_to_date ?? 0} up to date
            </span>
            <span className="muted">
              {ro.finished_at
                ? `ended ${fmtRelative(ro.finished_at)}`
                : `started ${fmtRelative(ro.created_at)}`}
            </span>
            {canManage && active && (
              <span style={{ marginLeft: "auto", display: "flex", gap: 8 }}>
                {ro.status === "running" && (
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => actMut.mutate({ id: ro.id, action: "pause" })}
                  >
                    Pause
                  </button>
                )}
                {ro.status === "paused" && (
                  <>
                    <button
                      type="button"
                      className="primary"
                      disabled={busy}
                      onClick={() => actMut.mutate({ id: ro.id, action: "resume" })}
                    >
                      Resume
                    </button>
                    {ro.paused_device_id && (
                      <button
                        type="button"
                        disabled={busy}
                        title="Resume, leaving this agent out of the rolling update"
                        onClick={() => actMut.mutate({ id: ro.id, action: "resume", skip: true })}
                      >
                        Resume, skip {host(ro.paused_device_id)}
                      </button>
                    )}
                  </>
                )}
                <button
                  type="button"
                  className="danger"
                  disabled={busy}
                  onClick={() => {
                    if (confirm("Cancel the rolling update?")) actMut.mutate({ id: ro.id, action: "cancel" });
                  }}
                >
                  Cancel
                </button>
              </span>
            )}
          </div>
          {ro.status === "running" && ro.current_device_id && (
            <p style={{ margin: "8px 0 0" }}>
              Updating <strong>{host(ro.current_device_id)}</strong> to {ro.current_version}
              {ro.current_started_at && ` (since ${fmtRelative(ro.current_started_at)})`}
            </p>
          )}
          {ro.status === "running" && !ro.current_device_id && offline > 0 && (
            <p className="muted" style={{ margin: "8px 0 0" }}>
              Waiting for {offline} offline agent{offline === 1 ? "" : "s"} to come back online.
            </p>
          )}
          {ro.status === "paused" && ro.paused_reason && (
            <p className="error" style={{ margin: "8px 0 0" }}>
              {ro.paused_reason}
            </p>
          )}
        </div>
      )}
      {outdated.length === 0 ? (
        <p className="muted">All agents run the newest release for their platform.</p>
      ) : (
        <table className="data">
          <thead>
            <tr>
              <th>Device</th>
              <th>Platform</th>
              <th>Running</th>
              <th>Newest</th>
              <th>Status</th>
            </tr>
          </thead>
          <tbody>
            {paged(outdated, outdatedPaging.page, outdatedPaging.size).map((d) => (
              <tr key={d.device_id}>
                <td>{d.hostname}</td>
                <td>{d.platform}</td>
                <td>{d.agent_version || "unknown"}</td>
                <td>{d.target_version}</td>
                <td>
                  {ro?.status === "running" && ro.current_device_id === d.device_id ? (
                    <span className="badge on">updating{d.phase ? ` · ${d.phase.replace("_", " ")}` : ""}</span>
                  ) : skipped.has(d.device_id) ? (
                    <span className="badge">skipped</span>
                  ) : d.online ? (
                    <span className="badge">online</span>
                  ) : (
                    <span className="badge off">offline</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <PagingControls paging={outdatedPaging} total={outdated.length} noun="agents" />
    </>
  );
}

// ---- Long lists: newest first, paginated past PAGE_LIMIT rows ----

const PAGE_LIMIT = 25;

type Paging = ReturnType<typeof usePaging>;

/** Page number plus the remembered rows-per-page for one table. */
function usePaging(key: string) {
  const [page, setPage] = useState(0);
  const [size, setSize] = usePageSize(key, PAGE_LIMIT);
  return { page, setPage, size, setSize };
}

/** The rows of the current page; everything when the list is short. */
function paged<T>(list: T[], page: number, size: number): T[] {
  if (list.length <= PAGE_LIMIT) return list;
  const pages = Math.max(1, Math.ceil(list.length / size));
  const cur = Math.min(page, pages - 1);
  return list.slice(cur * size, (cur + 1) * size);
}

/** Pagination under a table, shown only past PAGE_LIMIT rows. */
function PagingControls({ paging, total, noun }: { paging: Paging; total: number; noun: string }) {
  if (total <= PAGE_LIMIT) return null;
  return (
    <Pagination
      page={paging.page}
      pageSize={paging.size}
      total={total}
      noun={noun}
      onPage={paging.setPage}
      onPageSize={(n) => {
        paging.setSize(n);
        paging.setPage(0);
      }}
    />
  );
}

/**
 * The release catalog. Every deploy registers new builds, so by default only
 * the newest release of each platform and channel is listed; "Show all"
 * lists the rest, highest version first and paginated.
 */
function ReleaseCatalog({
  releases,
  canManage,
  onRollOut,
}: {
  releases: api.AgentRelease[];
  canManage: boolean;
  onRollOut: (r: api.AgentRelease) => void;
}) {
  const [showAll, setShowAll] = useState(false);
  const paging = usePaging("agent-releases");

  const sorted = useMemo(
    () =>
      [...releases].sort(
        (a, b) =>
          compareVersions(b.version, a.version) ||
          b.created_at.localeCompare(a.created_at) ||
          `${a.os}/${a.arch}/${a.channel}`.localeCompare(`${b.os}/${b.arch}/${b.channel}`),
      ),
    [releases],
  );
  const latest = useMemo(() => {
    const seen = new Set<string>();
    return sorted.filter((r) => {
      const k = `${r.os}/${r.arch}/${r.channel}`;
      if (seen.has(k)) return false;
      seen.add(k);
      return true;
    });
  }, [sorted]);

  if (sorted.length === 0) return <p className="muted">No releases registered yet.</p>;

  const older = sorted.length - latest.length;
  const rows = showAll ? paged(sorted, paging.page, paging.size) : latest;

  return (
    <>
      <table className="data">
        <thead>
          <tr>
            <th>Version</th>
            <th>Channel</th>
            <th>Platform</th>
            <th>Binary</th>
            <th>Registered</th>
            <th>Actions</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.id}>
              <td>
                {r.version}
                {r.notes && <div className="muted">{r.notes}</div>}
              </td>
              <td>
                <span className="badge">{r.channel}</span>
              </td>
              <td>
                {r.os}/{r.arch}
              </td>
              <td>
                {r.has_binary ? (
                  r.size_bytes ? fmtBytes(r.size_bytes) : "ready"
                ) : (
                  <span className="badge off">no binary</span>
                )}
              </td>
              <td>{fmtRelative(r.created_at)}</td>
              <td>
                {canManage && (
                  <IconActions>
                    <IconButton
                      label="Roll out"
                      name={r.version}
                      icon={<RocketIcon size={15} />}
                      tone="primary"
                      disabled={!r.has_binary}
                      title={r.has_binary ? "Roll out" : "Upload a binary before rolling out"}
                      onClick={() => onRollOut(r)}
                    />
                  </IconActions>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {showAll && <PagingControls paging={paging} total={sorted.length} noun="releases" />}
      {older > 0 && (
        <div className="show-more">
          <span className="muted">
            {showAll
              ? `Showing all ${sorted.length} releases.`
              : `Showing the latest release per platform. ${older} older release${older === 1 ? "" : "s"} hidden.`}
          </span>
          <button
            type="button"
            onClick={() => {
              setShowAll(!showAll);
              paging.setPage(0);
            }}
          >
            {showAll ? "Show latest only" : `Show all ${sorted.length} releases`}
          </button>
        </div>
      )}
    </>
  );
}
