import { Fragment, useEffect, useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { EmptyState, ErrorText, fmtRelative, PageHeader, Pagination, usePageSize } from "../components/ui";

type SoftwareTab = "installed" | "discovered";

// Software: everything installed on the devices (packages, programs,
// Store and macOS apps), and the software agent discovery monitors
// (Docker, Kubernetes, ...). The open tab lives in the URL (?tab=).
export function SoftwarePage() {
  const [params, setParams] = useSearchParams();
  const tab: SoftwareTab = params.get("tab") === "discovered" ? "discovered" : "installed";
  return (
    <div>
      <PageHeader
        title="Software"
        description="Everything installed on your devices, and the services discovery watches. Agents report installed software at start and every 12 hours."
      />
      <div className="tabs" role="tablist" aria-label="Software views">
        {(
          [
            ["installed", "Installed software"],
            ["discovered", "Discovered services"],
          ] as [SoftwareTab, string][]
        ).map(([t, label]) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? "tab active" : "tab"}
            onClick={() => setParams(t === "installed" ? {} : { tab: t }, { replace: true })}
          >
            {label}
          </button>
        ))}
      </div>
      {tab === "installed" ? <InstalledSoftware /> : <DiscoveredSoftware />}
    </div>
  );
}

const SOURCE_LABEL: Record<string, string> = {
  dpkg: "dpkg (Debian/Ubuntu)",
  rpm: "rpm (RHEL/SUSE)",
  snap: "Snap",
  flatpak: "Flatpak",
  registry: "Windows programs",
  "registry-user": "Windows per-user programs",
  msix: "Windows Store / MSIX",
  app: "macOS applications",
  brew: "Homebrew",
};
const sourceLabel = (s: string) => SOURCE_LABEL[s] ?? s;

/** "15 Mar 2024": install dates have no time of day. */
function fmtDate(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric", timeZone: "UTC" });
}

const OS_NAMES: Record<string, string> = { windows: "Windows", linux: "Linux", darwin: "macOS" };

/** Debounced copy of a value, so typing doesn't query on every key. */
function useDebounced<T>(value: T, ms = 300): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms);
    return () => clearTimeout(t);
  }, [value, ms]);
  return v;
}

function InstalledSoftware() {
  const [text, setText] = useState("");
  const [vendor, setVendor] = useState("");
  const [customerId, setCustomerId] = useState("");
  const [os, setOs] = useState("");
  const [source, setSource] = useState("");
  const [system, setSystem] = useState(false);
  const [sort, setSort] = useState("devices");
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = usePageSize("software-installed", 50);
  const [open, setOpen] = useState<string | null>(null);
  const q = useDebounced(text);
  const vendorQ = useDebounced(vendor);

  // Any filter change starts again at the first page.
  useEffect(() => setPage(0), [q, vendorQ, customerId, os, source, system, sort, pageSize]);

  const filter: api.PackageQuery = {
    q,
    vendor: vendorQ,
    customer_id: customerId,
    os,
    source,
    system,
    sort,
    limit: pageSize,
    offset: page * pageSize,
  };
  const list = useQuery({
    queryKey: ["software-packages", filter],
    queryFn: () => api.listPackages(filter),
    placeholderData: keepPreviousData,
  });
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers });

  const data = list.data;
  const filtered = !!(text || vendor || customerId || os || source || system);
  const sortHeader = (key: string, label: string) => (
    <th>
      <button
        type="button"
        className={sort === key ? "th-sort on" : "th-sort"}
        onClick={() => setSort(key)}
        aria-pressed={sort === key}
      >
        {label}
        {sort === key && " ↓"}
      </button>
    </th>
  );

  return (
    <div>
      <div className="toolbar">
        <input
          type="search"
          className="filter-input"
          placeholder="Search name or vendor…"
          aria-label="Search software"
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
        <input
          className="filter-select"
          list="software-vendor-list"
          placeholder="Any vendor"
          aria-label="Vendor"
          value={vendor}
          onChange={(e) => setVendor(e.target.value)}
        />
        <datalist id="software-vendor-list">
          {(data?.vendors ?? []).map((v) => (
            <option key={v.value} value={v.value}>
              {v.devices} device{v.devices === 1 ? "" : "s"}
            </option>
          ))}
        </datalist>
        <select className="filter-select" aria-label="Customer" value={customerId} onChange={(e) => setCustomerId(e.target.value)}>
          <option value="">All customers</option>
          {(customers.data?.customers ?? []).map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}
            </option>
          ))}
        </select>
        <select className="filter-select" aria-label="Operating system" value={os} onChange={(e) => setOs(e.target.value)}>
          <option value="">All platforms</option>
          <option value="windows">Windows</option>
          <option value="linux">Linux</option>
          <option value="darwin">macOS</option>
        </select>
        <select className="filter-select" aria-label="Source" value={source} onChange={(e) => setSource(e.target.value)}>
          <option value="">All sources</option>
          {(data?.sources ?? []).map((s) => (
            <option key={s.value} value={s.value}>
              {sourceLabel(s.value)} ({s.devices})
            </option>
          ))}
          {source && !(data?.sources ?? []).some((s) => s.value === source) && (
            <option value={source}>{sourceLabel(source)}</option>
          )}
        </select>
        <label className="toolbar-check">
          <input type="checkbox" checked={system} onChange={(e) => setSystem(e.target.checked)} /> Include libraries &amp;
          system packages
        </label>
        {filtered && (
          <button
            type="button"
            onClick={() => {
              setText("");
              setVendor("");
              setCustomerId("");
              setOs("");
              setSource("");
              setSystem(false);
            }}
          >
            Clear filters
          </button>
        )}
      </div>

      <ErrorText error={list.error} />
      {list.isLoading && <p>Loading…</p>}
      {data && (
        <p className="muted" style={{ marginTop: 0 }}>
          {data.devices_reporting} of {data.devices} device{data.devices === 1 ? "" : "s"} reported installed software.
          {!system && " Libraries, runtimes and OS components are hidden."}
        </p>
      )}

      {data && data.total === 0 && (
        <EmptyState title={filtered ? "No software matches" : "No software reported yet"}>
          {filtered
            ? "Try a shorter search, another vendor, or include libraries and system packages."
            : "Agents report installed software when they start and every 12 hours."}
        </EmptyState>
      )}

      {data && data.total > 0 && (
        <div className="card table-card">
          <table className="data-table">
            <thead>
              <tr>
                {sortHeader("name", "Software")}
                {sortHeader("vendor", "Vendor")}
                {sortHeader("versions", "Versions")}
                {sortHeader("devices", "Devices")}
                <th>Source</th>
                {sortHeader("installed", "Last installed")}
              </tr>
            </thead>
            <tbody>
              {data.packages.map((p) => {
                const key = p.name.toLowerCase();
                const isOpen = open === key;
                return (
                  <Fragment key={key}>
                    <tr
                      className="row-clickable"
                      onClick={() => setOpen(isOpen ? null : key)}
                      aria-expanded={isOpen}
                    >
                      <td>
                        <button
                          type="button"
                          className="link"
                          aria-expanded={isOpen}
                          onClick={(e) => {
                            e.stopPropagation();
                            setOpen(isOpen ? null : key);
                          }}
                        >
                          {isOpen ? "▾" : "▸"} {p.name}
                        </button>
                        {p.is_system && (
                          <span className="badge" style={{ marginLeft: 6 }}>
                            system
                          </span>
                        )}
                      </td>
                      <td>
                        {p.vendor || <span className="muted">—</span>}
                        {p.vendors.length > 1 && (
                          <span className="muted" title={p.vendors.join(", ")}>
                            {" "}
                            +{p.vendors.length - 1}
                          </span>
                        )}
                      </td>
                      <td className="mono" style={{ fontSize: 12.5 }}>
                        {p.version_count === 1 ? (
                          p.versions[0] || "—"
                        ) : (
                          <span title={p.versions.join("\n")}>
                            {p.version_count} versions
                          </span>
                        )}
                      </td>
                      <td>{p.devices}</td>
                      <td className="muted" style={{ fontSize: 12.5 }}>
                        {p.sources.map(sourceLabel).join(", ") || "—"}
                      </td>
                      <td className="muted">{p.last_installed ? fmtDate(p.last_installed) : "—"}</td>
                    </tr>
                    {isOpen && (
                      <tr className="package-detail">
                        <td colSpan={6}>
                          <PackageDevices name={p.name} filter={filter} />
                        </td>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
          <Pagination
            page={page}
            pageSize={pageSize}
            total={data.total}
            onPage={setPage}
            onPageSize={setPageSize}
            noun="programs"
          />
        </div>
      )}
    </div>
  );
}

/** The devices that have one piece of software, grouped by version. */
function PackageDevices({ name, filter }: { name: string; filter: api.PackageQuery }) {
  const q = useQuery({
    queryKey: ["software-package-devices", name, filter.vendor, filter.source, filter.customer_id, filter.os],
    queryFn: () => api.listPackageDevices(name, filter),
  });
  if (q.isLoading) return <p className="muted">Loading devices…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const rows = q.data?.devices ?? [];
  const versions = new Map<string, number>();
  for (const r of rows) versions.set(r.version, (versions.get(r.version) ?? 0) + 1);
  return (
    <div className="package-devices">
      {versions.size > 1 && (
        <p className="muted" style={{ margin: "4px 0 8px" }}>
          {[...versions.entries()].map(([v, n]) => `${v || "no version"} on ${n}`).join(" · ")}
        </p>
      )}
      <table className="data-table">
        <thead>
          <tr>
            <th>Device</th>
            <th>Customer / site</th>
            <th>OS</th>
            <th>Version</th>
            <th>Vendor</th>
            <th>Source</th>
            <th>Installed</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={`${r.device_id}:${r.source}:${r.version}:${r.arch}`}>
              <td>
                <Link to={`/devices/${r.device_id}`}>{r.hostname}</Link>
                {!r.online && <span className="muted"> (offline)</span>}
              </td>
              <td className="muted">
                {r.customer_name} / {r.site_name}
              </td>
              <td>{OS_NAMES[r.os] ?? r.os}</td>
              <td className="mono" style={{ fontSize: 12.5 }}>
                {r.version || "—"}
                {r.arch && <span className="muted"> {r.arch}</span>}
              </td>
              <td>{r.vendor || <span className="muted">—</span>}</td>
              <td className="muted">{sourceLabel(r.source)}</td>
              <td className="muted">{r.installed_at ? fmtDate(r.installed_at) : "—"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// Fleet view of software found by agent discovery (Docker, Kubernetes,
// ...): which hosts run it, whether it's active, and the health of its
// monitor. Hosts appear here automatically as agents discover them.
function DiscoveredSoftware() {
  const [name, setName] = useState("");
  const all = useQuery({
    queryKey: ["software"],
    queryFn: () => api.listSoftware(),
    refetchInterval: 60_000,
  });

  const rows = all.data?.software ?? [];
  const groups = new Map<string, { label: string; hosts: number; active: number; errors: number }>();
  for (const r of rows) {
    const g = groups.get(r.name) ?? { label: r.display_name || r.name, hosts: 0, active: 0, errors: 0 };
    g.hosts++;
    if (r.active) g.active++;
    if (r.monitor_status === "error") g.errors++;
    groups.set(r.name, g);
  }
  const shown = name ? rows.filter((r) => r.name === name) : rows;

  return (
    <div>
      <p className="muted" style={{ marginTop: 0 }}>
        Software the agents detect and watch. Detection runs at agent start and every few hours; active Docker and
        Kubernetes hosts are monitored every minute.
      </p>
      <ErrorText error={all.error} />
      {all.isLoading && <p>Loading…</p>}

      {groups.size > 0 && (
        <div className="software-summary">
          <button
            type="button"
            className={name === "" ? "chip active" : "chip"}
            onClick={() => setName("")}
          >
            All <span className="muted">{rows.length}</span>
          </button>
          {[...groups.entries()].map(([key, g]) => (
            <button
              key={key}
              type="button"
              className={name === key ? "chip active" : "chip"}
              onClick={() => setName(key)}
              title={`${g.active} active · ${g.errors} with monitor errors`}
            >
              {g.label} <span className="muted">{g.hosts}</span>
              {g.errors > 0 && <span className="badge badge-crit">{g.errors} down</span>}
            </button>
          ))}
        </div>
      )}

      {!all.isLoading && rows.length === 0 && (
        <EmptyState title="Nothing discovered yet">
          Agents report Docker, Kubernetes and other known software as soon as
          they start. Devices running an older agent show up after they update.
        </EmptyState>
      )}

      {shown.length > 0 && (
        <div className="card table-card">
          <table className="data-table">
            <thead>
              <tr>
                <th>Device</th>
                <th>Software</th>
                <th>State</th>
                <th>Version</th>
                <th>Monitor</th>
                <th>Last discovered</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((r) => (
                <tr key={`${r.device_id}:${r.name}`}>
                  <td>
                    <Link to={`/devices/${r.device_id}`}>{r.hostname}</Link>
                  </td>
                  <td>
                    {r.display_name || r.name}
                    {r.variants && r.variants.length > 0 && (
                      <span className="muted"> ({r.variants.join(", ")})</span>
                    )}
                  </td>
                  <td>
                    <span className={`badge ${r.active ? "badge-ok" : "badge-warn"}`}>
                      {r.active ? "active" : "installed"}
                    </span>
                  </td>
                  <td className="mono">{r.version || "—"}</td>
                  <td>
                    {r.monitor_status === "ok" ? (
                      <span className="badge badge-ok">ok</span>
                    ) : r.monitor_status === "error" ? (
                      <span className="badge badge-crit" title={r.monitor_error}>
                        error
                      </span>
                    ) : (
                      <span className="muted">{r.monitor ? "—" : "detection only"}</span>
                    )}
                    {r.monitor_collected_at && (
                      <span className="muted"> {fmtRelative(r.monitor_collected_at)}</span>
                    )}
                  </td>
                  <td className="muted">{fmtRelative(r.updated_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
