import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import {
  EmptyState,
  ErrorText,
  fmtRelative,
  IconActions,
  IconButton,
  Modal,
  PageHeader,
  Pagination,
  SectionHeader,
  usePageSize,
} from "../components/ui";
import { StatCard } from "../components/charts";
import { OSStateBadge, OSUpdateDialog, RebootButton, RebootDialog, osTitle, OS_LABEL, RunResults } from "../components/OSUpdate";
import { OSUpdateIcon, RedoIcon } from "../components/icons";

type Filter = "all" | "attention" | api.OSUpdateState | "upgrade" | "behind" | "pending" | "no_data";

const FILTERS: { id: Filter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "attention", label: "Needs attention" },
  { id: "security_updates", label: "Security updates" },
  { id: "updates_available", label: "Updates available" },
  { id: "reboot_required", label: "Reboot pending" },
  { id: "upgrade", label: "Upgrade available" },
  { id: "behind", label: "Behind fleet build" },
  { id: "up_to_date", label: "Up to date" },
  { id: "not_scanned", label: "Not scanned" },
  { id: "error", label: "Scan errors" },
];

// Filters reachable by link (?filter=) that have no chip of their own:
// they show as an extra active chip.
const LINK_FILTERS: { id: Filter; label: string }[] = [
  { id: "pending", label: "Pending updates" },
  { id: "no_data", label: "No scan data" },
];
const ALL_FILTERS = [...FILTERS, ...LINK_FILTERS];

function matches(d: api.DeviceOSStatus, f: Filter): boolean {
  switch (f) {
    case "all":
      return true;
    case "attention":
      return ["security_updates", "reboot_required", "updates_available", "error"].includes(d.state);
    case "upgrade":
      return d.upgrade_available;
    case "behind":
      return d.behind_fleet;
    case "pending":
      return d.pending_count > 0 || d.upgrade_available;
    case "no_data":
      return d.state === "not_scanned" || d.state === "error";
    default:
      return d.state === f;
  }
}

// OSUpdatesPage is the fleet view of operating systems: each device's OS
// name, version and build, the newest version its update source offers,
// pending (security) updates and reboots. Manual scans and installs start
// here; scheduled installs are the OS Update Automation page.
export function OSUpdatesPage() {
  const { can } = useAuth();
  const canInstall = can("osupdates.install");
  const qc = useQueryClient();
  // Links (e.g. from the Updates overview) can preselect ?filter=, ?os=
  // and ?q=.
  const [params] = useSearchParams();
  const [filter, setFilter] = useState<Filter>(() => {
    const f = params.get("filter");
    return (ALL_FILTERS.find((x) => x.id === f)?.id ?? "all") as Filter;
  });
  const [osFilter, setOsFilter] = useState(params.get("os") ?? "");
  const [search, setSearch] = useState(params.get("q") ?? "");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [installFor, setInstallFor] = useState<api.DeviceOSStatus[] | null>(null);
  const [restartFor, setRestartFor] = useState<api.DeviceOSStatus[] | null>(null);
  const [scanResults, setScanResults] = useState<api.OSUpdateRunResult[] | null>(null);
  const [scanConfirm, setScanConfirm] = useState<api.DispatchConfirmation | null>(null);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("os-updates", 50);

  const fleet = useQuery({
    queryKey: ["os-updates"],
    queryFn: api.listOSUpdates,
    refetchInterval: 30_000,
  });

  const scanMut = useMutation({
    mutationFn: (args: { ids: string[]; token?: string; quiet?: boolean }) =>
      api.scanOSUpdates({ device_ids: args.ids, confirm_token: args.token }),
    onSuccess: (res, args) => {
      setScanConfirm(null);
      // A row's own scan button just shows "scanning…" in the row.
      if (!args.quiet) setScanResults(res.results);
      void qc.invalidateQueries({ queryKey: ["os-updates"] });
    },
    onError: (err) => {
      const c = api.confirmationFrom(err);
      if (c) setScanConfirm(c);
    },
  });

  const devices = fleet.data?.devices ?? [];
  const summary = fleet.data?.summary ?? {};
  const shown = useMemo(() => {
    const q = search.trim().toLowerCase();
    return devices
      .filter((d) => matches(d, filter))
      .filter((d) => !osFilter || d.os === osFilter)
      .filter(
        (d) =>
          !q ||
          d.hostname.toLowerCase().includes(q) ||
          d.customer_name.toLowerCase().includes(q) ||
          `${d.os_name} ${d.os_version} ${d.os_build}`.toLowerCase().includes(q),
      )
      .sort((a, b) => a.hostname.localeCompare(b.hostname));
  }, [devices, filter, osFilter, search]);
  const pageRows = shown.slice(page * pageSize, (page + 1) * pageSize);
  const selectedRows = devices.filter((d) => selected.has(d.device_id) && d.supported);
  const scanIds = selectedRows.length > 0 ? selectedRows.map((d) => d.device_id) : shown.filter((d) => d.supported).map((d) => d.device_id);

  const toggle = (id: string) =>
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  const allOnPage = pageRows.filter((d) => d.supported).every((d) => selected.has(d.device_id));

  return (
    <div>
      <PageHeader
        title="OS Updates"
        description="Operating system version and build of every device, the newest version available to it, and pending OS updates for Windows, Linux and macOS. Devices are scanned automatically every 12 hours; schedule installs on the OS Update Automation page."
        actions={
          canInstall && (
            <>
              <button
                type="button"
                disabled={scanMut.isPending || scanIds.length === 0}
                onClick={() => scanMut.mutate({ ids: scanIds })}
                title="Check the selected devices (or all shown) for updates now"
              >
                {scanMut.isPending
                  ? "Queuing…"
                  : selectedRows.length > 0
                    ? `Scan ${selectedRows.length} selected`
                    : "Scan shown devices"}
              </button>
              {selectedRows.length > 0 && (
                <button
                  type="button"
                  className="danger"
                  title="Restart the selected devices (asks for confirmation)"
                  onClick={() => setRestartFor(selectedRows)}
                >
                  Restart {selectedRows.length} selected
                </button>
              )}
              <button
                type="button"
                className="primary"
                disabled={selectedRows.length === 0}
                title={selectedRows.length === 0 ? "Select devices first" : "Install OS updates on the selected devices"}
                onClick={() => setInstallFor(selectedRows)}
              >
                Update {selectedRows.length > 0 ? `${selectedRows.length} selected` : "selected"}
              </button>
            </>
          )
        }
      />
      <ErrorText error={fleet.error} />
      <ErrorText error={scanConfirm ? null : scanMut.error} />
      {fleet.isLoading && <p>Loading…</p>}

      {devices.length > 0 && (
        <div className="stat-grid" style={{ marginBottom: 28 }}>
          <StatCard label="Devices" value={summary.devices ?? 0} sub="active, all platforms" />
          <StatCard
            label="Up to date"
            value={summary.up_to_date ?? 0}
            tone="ok"
            sub={`${summary.not_scanned ?? 0} not scanned yet`}
          />
          <StatCard
            label="Security updates"
            value={summary.security_updates ?? 0}
            tone={(summary.security_updates ?? 0) > 0 ? "error" : "ok"}
            sub="devices with security updates pending"
          />
          <StatCard
            label="Other updates"
            value={(summary.updates_available ?? 0) + (summary.reboot_required ?? 0)}
            tone={(summary.updates_available ?? 0) + (summary.reboot_required ?? 0) > 0 ? "warn" : "ok"}
            sub={`${summary.reboot_required ?? 0} waiting for a reboot`}
          />
          <StatCard
            label="Upgrades available"
            value={summary.upgrade_available ?? 0}
            tone="accent"
            sub="feature / major OS versions"
          />
        </div>
      )}

      {(fleet.data?.os_versions ?? []).length > 0 && (
        <section className="page-section">
          <SectionHeader
            title="Versions in the fleet"
            description="Newest build reported per OS version. Devices on an older build of the same version are behind on cumulative updates."
          />
          <div className="card table-card">
            <table className="data-table">
              <thead>
                <tr>
                  <th>Operating system</th>
                  <th>Version</th>
                  <th>Newest build in fleet</th>
                  <th>Devices</th>
                  <th>Behind</th>
                </tr>
              </thead>
              <tbody>
                {fleet.data!.os_versions.map((v) => (
                  <tr key={`${v.os_name}|${v.os_version}`}>
                    <td>{v.os_name || "—"}</td>
                    <td>{v.os_version || "—"}</td>
                    <td className="mono">{v.latest_build}</td>
                    <td>{v.devices}</td>
                    <td>
                      {v.behind > 0 ? (
                        <button
                          type="button"
                          className="link-btn"
                          onClick={() => {
                            setFilter("behind");
                            setSearch(v.os_version);
                            setPage(0);
                          }}
                        >
                          {v.behind}
                        </button>
                      ) : (
                        <span className="muted">0</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}

      <section className="page-section">
        <SectionHeader title="Devices" />
        <div className="toolbar">
          <div className="chip-filters">
            {FILTERS.map((f) => (
              <button
                key={f.id}
                type="button"
                className={filter === f.id ? "chip-filter on" : "chip-filter"}
                onClick={() => {
                  setFilter(f.id);
                  setPage(0);
                }}
              >
                {f.label}
                <span className="chip-count">{devices.filter((d) => matches(d, f.id)).length}</span>
              </button>
            ))}
            {LINK_FILTERS.filter((f) => f.id === filter).map((f) => (
              <button
                key={f.id}
                type="button"
                className="chip-filter on"
                title="Clear this filter"
                onClick={() => {
                  setFilter("all");
                  setPage(0);
                }}
              >
                {f.label}
                <span className="chip-count">{devices.filter((d) => matches(d, f.id)).length}</span>
                <span aria-hidden="true">×</span>
              </button>
            ))}
          </div>
          <select
            className="filter-select"
            value={osFilter}
            onChange={(e) => {
              setOsFilter(e.target.value);
              setPage(0);
            }}
            aria-label="Platform"
          >
            <option value="">All platforms</option>
            <option value="windows">Windows</option>
            <option value="linux">Linux</option>
            <option value="darwin">macOS</option>
          </select>
          <input
            className="filter-input"
            placeholder="Search host, customer, version…"
            value={search}
            onChange={(e) => {
              setSearch(e.target.value);
              setPage(0);
            }}
          />
        </div>

        {!fleet.isLoading && devices.length === 0 && (
          <EmptyState title="No devices yet">Enroll devices to see their operating systems here.</EmptyState>
        )}

        {shown.length > 0 && (
          <div className="card table-card">
            <table className="data-table">
              <thead>
                <tr>
                  {canInstall && (
                    <th>
                      <input
                        type="checkbox"
                        aria-label="Select all on this page"
                        checked={pageRows.length > 0 && allOnPage}
                        onChange={() =>
                          setSelected((prev) => {
                            const next = new Set(prev);
                            for (const d of pageRows) {
                              if (!d.supported) continue;
                              if (allOnPage) next.delete(d.device_id);
                              else next.add(d.device_id);
                            }
                            return next;
                          })
                        }
                      />
                    </th>
                  )}
                  <th>Device</th>
                  <th>Class</th>
                  <th>Operating system</th>
                  <th>Build</th>
                  <th>Latest available</th>
                  <th>Pending</th>
                  <th>Status</th>
                  <th>Last scan</th>
                  {canInstall && <th />}
                </tr>
              </thead>
              <tbody>
                {pageRows.map((d) => (
                  <tr key={d.device_id} data-ai-context={`device ${d.hostname} (device id ${d.device_id})`}>
                    {canInstall && (
                      <td>
                        <input
                          type="checkbox"
                          aria-label={`Select ${d.hostname}`}
                          disabled={!d.supported}
                          checked={selected.has(d.device_id)}
                          onChange={() => toggle(d.device_id)}
                        />
                      </td>
                    )}
                    <td>
                      <span className={`status-dot ${d.online ? "online" : "offline"}`} aria-hidden="true" />{" "}
                      <Link to={`/devices/${d.device_id}`}>{d.hostname}</Link>
                      <div className="muted">{d.customer_name}</div>
                    </td>
                    <td className="muted">{d.class || "—"}</td>
                    <td>
                      {osTitle(d)}
                      {d.os_name && <div className="muted">{OS_LABEL[d.os] ?? d.os}</div>}
                    </td>
                    <td className="mono">
                      {d.os_build || "—"}
                      {d.behind_fleet && (
                        <div className="muted" title="Newest build of this version in your fleet">
                          fleet: {d.fleet_latest_build}
                        </div>
                      )}
                    </td>
                    <td>
                      {d.latest_version ? (
                        <>
                          {d.latest_version}{" "}
                          {d.upgrade_available && <span className="badge">upgrade</span>}
                        </>
                      ) : d.scanned_at ? (
                        <span className="muted">current</span>
                      ) : (
                        "—"
                      )}
                    </td>
                    <td>
                      {d.scanned_at ? (
                        <>
                          {d.pending_count}
                          {d.security_count > 0 && (
                            <span className="badge badge-crit" title="Security updates">
                              {d.security_count} security
                            </span>
                          )}
                        </>
                      ) : (
                        "—"
                      )}
                    </td>
                    <td>
                      <OSStateBadge state={d.state} device={d} />
                      {d.install_in_flight && <div className="muted">installing…</div>}
                      {!d.install_in_flight && d.reboot_in_flight && <div className="muted">restarting…</div>}
                      {!d.install_in_flight && d.scan_in_flight && <div className="muted">scanning…</div>}
                      {d.error && (
                        <div className="muted" title={d.error}>
                          {d.error.length > 60 ? d.error.slice(0, 60) + "…" : d.error}
                        </div>
                      )}
                    </td>
                    <td className="muted">{d.scanned_at ? fmtRelative(d.scanned_at) : "never"}</td>
                    {canInstall && (
                      <td>
                        {d.supported && (
                          <IconActions>
                            <IconButton
                              label="Scan now"
                              name={d.hostname}
                              icon={<RedoIcon />}
                              disabled={d.scan_in_flight || scanMut.isPending}
                              onClick={() => scanMut.mutate({ ids: [d.device_id], quiet: true })}
                            />
                            <IconButton
                              label="Update OS"
                              name={d.hostname}
                              icon={<OSUpdateIcon />}
                              tone="primary"
                              disabled={d.install_in_flight}
                              title={d.install_in_flight ? "An OS update is already running" : "Update OS"}
                              onClick={() => setInstallFor([d])}
                            />
                            <RebootButton
                              device={{ id: d.device_id, hostname: d.hostname, os: d.os, online: d.online }}
                              rebootPending={d.reboot_required}
                              busy={d.reboot_in_flight || d.install_in_flight}
                            />
                          </IconActions>
                        )}
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
            <Pagination
              page={page}
              pageSize={pageSize}
              total={shown.length}
              onPage={setPage}
              onPageSize={(n) => {
                setPageSize(n);
                setPage(0);
              }}
              noun="devices"
            />
          </div>
        )}
        {!fleet.isLoading && devices.length > 0 && shown.length === 0 && (
          <p className="muted">No devices match the filter.</p>
        )}
      </section>

      {installFor && (
        <OSUpdateDialog
          devices={installFor.map((d) => ({ id: d.device_id, hostname: d.hostname, os: d.os }))}
          onClose={() => {
            setInstallFor(null);
            setSelected(new Set());
          }}
        />
      )}
      {restartFor && (
        <RebootDialog
          devices={restartFor.map((d) => ({ id: d.device_id, hostname: d.hostname, os: d.os, online: d.online }))}
          rebootPending={restartFor.length === 1 && restartFor[0].reboot_required}
          onClose={() => {
            setRestartFor(null);
            setSelected(new Set());
          }}
        />
      )}
      {scanConfirm && (
        <Modal title="Scan devices" onClose={() => setScanConfirm(null)}>
          <div className="warning">
            This scans <strong>{scanConfirm.device_count} devices</strong>. Confirm to proceed.
          </div>
          <div className="row-actions">
            <button
              type="button"
              className="danger"
              disabled={scanMut.isPending}
              onClick={() => scanMut.mutate({ ids: scanIds, token: scanConfirm.confirm_token })}
            >
              Scan {scanConfirm.device_count} devices
            </button>
            <button type="button" onClick={() => setScanConfirm(null)}>
              Cancel
            </button>
          </div>
        </Modal>
      )}
      {scanResults && (
        <Modal title="Scan queued" onClose={() => setScanResults(null)}>
          <RunResults results={scanResults} what="Scan" />
          <div className="row-actions">
            <button type="button" className="primary" onClick={() => setScanResults(null)}>
              Done
            </button>
          </div>
        </Modal>
      )}
    </div>
  );
}
