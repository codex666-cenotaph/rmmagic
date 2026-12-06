import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, PageHeader, SectionHeader, fmtTime, IconActions, IconButton } from "../components/ui";
import { SiteSelect } from "../components/SiteSelect";
import { WingetPicker } from "../components/WingetPicker";
import { ArchiveIcon, EditIcon, TrashIcon } from "../components/icons";

// DeploymentsPage is the central, rule-based app deployment surface:
// reusable App Packages (what to install + how to detect it) and
// Deployment Rules that bind a package to a scope with tag/hostname
// filters. The worker reconciles enabled rules hourly, pushing installs
// to in-scope devices that don't already have the app.
export function DeploymentsPage() {
  const { can } = useAuth();
  const canManage = can("apps.manage");
  const qc = useQueryClient();
  const [showNewPkg, setShowNewPkg] = useState(false);
  const [editingPkg, setEditingPkg] = useState<api.AppPackage | null>(null);
  const [showNewRule, setShowNewRule] = useState(false);
  const [editingRule, setEditingRule] = useState<api.DeploymentRule | null>(
    null,
  );

  const packages = useQuery({
    queryKey: ["app-packages"],
    queryFn: () => api.listAppPackages(),
  });
  const rules = useQuery({
    queryKey: ["deployment-rules"],
    queryFn: api.listDeploymentRules,
  });

  const archivePkgMut = useMutation({
    mutationFn: (id: string) => api.archiveAppPackage(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["app-packages"] }),
  });
  const deleteRuleMut = useMutation({
    mutationFn: (id: string) => api.deleteDeploymentRule(id),
    onSuccess: () =>
      void qc.invalidateQueries({ queryKey: ["deployment-rules"] }),
  });

  const pkgList = packages.data?.packages ?? [];

  return (
    <div>
      <PageHeader
        title="App Deployment"
        description="Manage app packages centrally and connect them to devices with deployment rules. Rules reconcile hourly: each in-scope device without the app gets an install job automatically."
      />

      <section className="page-section">
        <SectionHeader
          title="Packages"
          description="What to install, and how to detect it's already there."
          actions={
            canManage && (
              <button type="button" onClick={() => setShowNewPkg(true)}>
                New package
              </button>
            )
          }
        />
        <ErrorText error={packages.error} />
        {packages.isLoading && <p>Loading…</p>}
        {(showNewPkg || editingPkg) && (
          <PackageForm
            pkg={editingPkg ?? undefined}
            onClose={() => {
              setShowNewPkg(false);
              setEditingPkg(null);
            }}
            onSaved={() => {
              setShowNewPkg(false);
              setEditingPkg(null);
              void qc.invalidateQueries({ queryKey: ["app-packages"] });
            }}
          />
        )}
        {pkgList.length === 0 && !packages.isLoading && (
          <p className="muted">No packages yet.</p>
        )}
        {pkgList.map((pkg) => (
          <PackageCard
            key={pkg.id}
            pkg={pkg}
            canManage={canManage}
            onEdit={() => setEditingPkg(pkg)}
            onArchive={() => {
              if (confirm(`Archive package "${pkg.name}"?`))
                archivePkgMut.mutate(pkg.id);
            }}
          />
        ))}
      </section>

      <section className="page-section">
        <SectionHeader
          title="Deployment rules"
          description="Which devices should have each package."
          actions={
            canManage && (
              <button
                type="button"
                disabled={pkgList.length === 0}
                title={pkgList.length === 0 ? "Create a package first" : ""}
                onClick={() => setShowNewRule(true)}
              >
                New rule
              </button>
            )
          }
        />
        <ErrorText error={rules.error} />
        {rules.isLoading && <p>Loading…</p>}
        {(showNewRule || editingRule) && (
          <RuleForm
            rule={editingRule ?? undefined}
            packages={pkgList}
            onClose={() => {
              setShowNewRule(false);
              setEditingRule(null);
            }}
            onSaved={() => {
              setShowNewRule(false);
              setEditingRule(null);
              void qc.invalidateQueries({ queryKey: ["deployment-rules"] });
            }}
          />
        )}
        {(rules.data?.rules ?? []).length === 0 && !rules.isLoading && (
          <p className="muted">No deployment rules yet.</p>
        )}
        {(rules.data?.rules ?? []).map((rule) => (
          <RuleCard
            key={rule.id}
            rule={rule}
            canManage={canManage}
            onEdit={() => setEditingRule(rule)}
            onDelete={() => {
              if (confirm(`Delete rule "${rule.name}"?`))
                deleteRuleMut.mutate(rule.id);
            }}
          />
        ))}
      </section>
    </div>
  );
}

const DETECTION_LABEL: Record<api.AppDetectionMethod, string> = {
  package_name: "Installed package (exact name)",
  package_contains: "Installed software name contains",
  service_contains: "Service name contains",
};

function PackageCard({
  pkg,
  canManage,
  onEdit,
  onArchive,
}: {
  pkg: api.AppPackage;
  canManage: boolean;
  onEdit: () => void;
  onArchive: () => void;
}) {
  const isScript = pkg.install?.method === "script";
  const wg = pkg.install?.method === "winget" ? pkg.install.winget : undefined;
  const installPkgs = pkg.install?.packages ?? [];
  const params = Object.entries(pkg.install?.parameters ?? {});
  const detectNames = pkg.detection?.names ?? [];
  const detectMethod = pkg.detection?.method ?? "package_name";
  return (
    <div className="card">
      <div className="card-header">
        <strong>{pkg.name}</strong>
        <span className="badge">{pkg.os}</span>
        <span className="badge">{pkg.install?.method ?? "packages"}</span>
        {canManage && (
          <IconActions>
            <IconButton label="Edit" name={pkg.name} icon={<EditIcon />} onClick={onEdit} />
            <IconButton label="Archive" name={pkg.name} icon={<ArchiveIcon />} tone="danger" onClick={onArchive} />
          </IconActions>
        )}
      </div>
      <div className="card-body">
        {pkg.description && <p className="card-desc">{pkg.description}</p>}
        <dl className="meta-grid">
          <div>
            <dt>Installs</dt>
            {wg ? (
              <dd>
                winget <strong className="mono">{wg.id}</strong>
                <span className="muted">
                  {" "}
                  · {wg.version ? `version ${wg.version}` : "latest version"} ·{" "}
                  {wg.scope === "any" ? "any scope" : "machine-wide"}
                </span>
                <div className="winget-scripts">
                  {pkg.install.script_id && (
                    <Link to={`/scripts?tag=winget&script=${pkg.install.script_id}`}>Install script</Link>
                  )}
                  {pkg.install.update_script_id && (
                    <Link to={`/scripts?tag=winget&script=${pkg.install.update_script_id}`}>Update script</Link>
                  )}
                  {pkg.install.uninstall_script_id && (
                    <Link to={`/scripts?tag=winget&script=${pkg.install.uninstall_script_id}`}>
                      Uninstall script
                    </Link>
                  )}
                </div>
              </dd>
            ) : isScript ? (
              <dd>
                Script <strong>{pkg.script_name ?? "—"}</strong>
                {params.length > 0 && (
                  <div className="mono muted" style={{ fontSize: 12 }}>
                    {params.map(([k, v]) => `${k}=${v}`).join("  ")}
                  </div>
                )}
              </dd>
            ) : (
              <dd className="mono">{installPkgs.join(", ") || "—"}</dd>
            )}
          </div>
          <div>
            <dt>Detected by</dt>
            <dd>
              {detectNames.length > 0 ? (
                <>
                  <span className="muted">{DETECTION_LABEL[detectMethod]}:</span>{" "}
                  <span className="mono">{detectNames.join(", ")}</span>
                </>
              ) : (
                "install packages"
              )}
            </dd>
          </div>
          <div>
            <dt>Timeout</dt>
            <dd>{Math.round(pkg.timeout_s / 60)} min</dd>
          </div>
        </dl>
      </div>
    </div>
  );
}

function RuleCard({
  rule,
  canManage,
  onEdit,
  onDelete,
}: {
  rule: api.DeploymentRule;
  canManage: boolean;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const f = rule.filters ?? {};
  const filterLines: string[] = [];
  if (f.tags && f.tags.length > 0)
    filterLines.push(`tags ${f.tags_match ?? "any"}: ${f.tags.join(", ")}`);
  if (f.hostname_regex) filterLines.push(`hostname ~ /${f.hostname_regex}/`);
  return (
    <div className="card">
      <div className="card-header">
        <strong>{rule.name}</strong>
        <span className="muted">
          {rule.package_name} → {rule.scope_type}
          {rule.scope_id ? ` (${rule.scope_id})` : ""}
        </span>
        <span className={rule.enabled ? "badge badge-ok" : "badge"}>
          {rule.enabled ? "enabled" : "disabled"}
        </span>
        {canManage && (
          <IconActions>
            <IconButton label="Edit" name={rule.name} icon={<EditIcon />} onClick={onEdit} />
            <IconButton label="Delete" name={rule.name} icon={<TrashIcon />} tone="danger" onClick={onDelete} />
          </IconActions>
        )}
      </div>
      <div className="card-body">
        {filterLines.length > 0 ? (
          <ul className="rule-list">
            {filterLines.map((l) => (
              <li key={l}>{l}</li>
            ))}
          </ul>
        ) : (
          <ul className="rule-list">
            <li>All {rule.package_os} devices in scope</li>
          </ul>
        )}
        <p className="card-foot">
          {rule.last_run_at
            ? `Last reconciled ${fmtTime(rule.last_run_at)}`
            : "Not reconciled yet"}
        </p>
      </div>
    </div>
  );
}

// Script languages the agent can run on each platform.
const LANGS_FOR_OS: Record<api.PackageOS, api.ScriptLanguage[]> = {
  windows: ["powershell", "batch", "python"],
  linux: ["bash", "python"],
  darwin: ["bash", "python"],
};

function PackageForm({
  pkg,
  onClose,
  onSaved,
}: {
  pkg?: api.AppPackage;
  onClose: () => void;
  onSaved: () => void;
}) {
  const qc = useQueryClient();
  const { can } = useAuth();
  const isEditing = !!pkg;
  const [name, setName] = useState(pkg?.name ?? "");
  const [description, setDescription] = useState(pkg?.description ?? "");
  const [os, setOs] = useState<api.PackageOS>(pkg?.os ?? "linux");
  const [method, setMethod] = useState<api.AppInstallMethod>(
    pkg?.install?.method ?? "packages",
  );
  const [packagesText, setPackagesText] = useState(
    (pkg?.install?.packages ?? []).join(" "),
  );
  const [scriptId, setScriptId] = useState(pkg?.install?.script_id ?? "");
  const [params, setParams] = useState<Record<string, string>>(
    pkg?.install?.parameters ?? {},
  );
  const [detectMethod, setDetectMethod] = useState<api.AppDetectionMethod>(
    pkg?.detection?.method ?? "package_name",
  );
  const [detectText, setDetectText] = useState(
    (pkg?.detection?.names ?? []).join(
      pkg?.detection?.method && pkg.detection.method !== "package_name" ? ", " : " ",
    ),
  );
  const [timeoutS, setTimeoutS] = useState(String(pkg?.timeout_s ?? 600));
  const [err, setErr] = useState("");
  // winget installs
  const prevWinget = pkg?.install?.method === "winget" ? pkg.install.winget : undefined;
  const [wingetPkg, setWingetPkg] = useState<api.WingetPackage | null>(
    prevWinget ? { id: prevWinget.id, name: prevWinget.name, publisher: prevWinget.id.split(".")[0], version: "" } : null,
  );
  const [wingetVersion, setWingetVersion] = useState(prevWinget?.version ?? "");
  const [wingetScope, setWingetScope] = useState<"machine" | "any">(prevWinget?.scope ?? "machine");
  const canWinget = can("scripts.manage") && can("scripts.execute");
  const methods: api.AppInstallMethod[] =
    os === "windows" ? ["packages", "script", "winget"] : ["packages", "script"];

  function chooseOS(next: api.PackageOS) {
    setOs(next);
    if (next !== "windows" && method === "winget") setMethod("packages");
  }

  // Picking a package fills in what the rest of the form needs: the
  // package name and detection by the name the app installs under.
  function chooseWinget(p: api.WingetPackage) {
    const prevName = wingetPkg?.name ?? "";
    setWingetPkg(p);
    setWingetVersion("");
    if (!name.trim() || name === prevName) setName(p.name);
    if (!description.trim() || description.startsWith("Installed with winget")) {
      setDescription(`Installed with winget (${p.id})`);
    }
    setDetectMethod("package_contains");
    setDetectText(p.name);
  }

  const scripts = useQuery({
    queryKey: ["scripts"],
    queryFn: () => api.listScripts(),
    enabled: method === "script" && can("scripts.read"),
  });
  const usableScripts = (scripts.data?.scripts ?? []).filter((sc) =>
    LANGS_FOR_OS[os].includes(sc.language),
  );
  const script = usableScripts.find((sc) => sc.id === scriptId);

  const mut = useMutation({
    mutationFn: async (body: api.AppPackageBody) => {
      if (isEditing) {
        await api.updateAppPackage(pkg!.id, body);
      } else {
        await api.createAppPackage(body);
      }
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["app-packages"] });
      onSaved();
    },
    onError: (e) => setErr((e as Error).message),
  });

  // Package names never contain spaces; software/service names often do
  // ("ScreenConnect Client"), so those split on commas/newlines only.
  function tokenize(s: string, allowSpaces: boolean): string[] {
    return s
      .split(allowSpaces ? /[,\n]+/ : /[\s,]+/)
      .map((p) => p.trim())
      .filter(Boolean);
  }

  function submit(ev: React.FormEvent) {
    ev.preventDefault();
    setErr("");
    const detection_names = tokenize(detectText, detectMethod !== "package_name");
    const base = {
      name,
      description,
      os,
      install_method: method,
      detection_method: detectMethod,
      detection_names,
      timeout_s: Number(timeoutS) || 600,
    };
    if (method === "winget") {
      if (!wingetPkg) {
        setErr("Search for and choose a winget package");
        return;
      }
      mut.mutate({
        ...base,
        winget: {
          id: wingetPkg.id,
          name: wingetPkg.name,
          version: wingetVersion.trim(),
          scope: wingetScope,
        },
      });
      return;
    }
    if (method === "packages") {
      const packages = tokenize(packagesText, false);
      if (packages.length === 0) {
        setErr("At least one package is required");
        return;
      }
      mut.mutate({ ...base, packages });
      return;
    }
    if (!scriptId) {
      setErr("Choose the install script");
      return;
    }
    if (detection_names.length === 0) {
      setErr("Script installs need detection names, or the installer would rerun every hour");
      return;
    }
    // Only send values for the chosen script's parameters.
    const known = new Set((script?.parameters ?? []).map((d) => d.name));
    const script_parameters = Object.fromEntries(
      Object.entries(params).filter(([k, v]) => known.has(k) && v !== ""),
    );
    mut.mutate({ ...base, script_id: scriptId, script_parameters });
  }

  return (
    <form className="card form" onSubmit={submit}>
      <h3>{isEditing ? "Edit package" : "New package"}</h3>
      <label>
        Name
        <input
          value={name}
          onChange={(e) => setName(e.target.value)}
          required
        />
      </label>
      <label>
        Description
        <input
          value={description}
          onChange={(e) => setDescription(e.target.value)}
        />
      </label>
      <label>
        Platform
        <select
          value={os}
          onChange={(e) => chooseOS(e.target.value as api.PackageOS)}
        >
          <option value="linux">Linux</option>
          <option value="windows">Windows</option>
          <option value="darwin">macOS</option>
        </select>
      </label>
      <div>
        <span className="field-label">Install with</span>
        <div className="tabs segmented" role="group" aria-label="Install method">
          {methods.map((m) => (
            <button
              key={m}
              type="button"
              className={method === m ? "tab active" : "tab"}
              aria-pressed={method === m}
              onClick={() => setMethod(m)}
            >
              {m === "packages" ? "OS packages" : m === "script" ? "Script" : "winget"}
            </button>
          ))}
        </div>
      </div>

      {method === "winget" ? (
        <>
          <div>
            <span className="field-label">winget package</span>
            <WingetPicker selected={wingetPkg} onSelect={chooseWinget} />
          </div>
          <div className="form-row">
            <label>
              Version
              <input
                value={wingetVersion}
                onChange={(e) => setWingetVersion(e.target.value)}
                placeholder={wingetPkg?.version ? `latest (${wingetPkg.version})` : "latest"}
              />
              <span className="muted">Leave blank to always install the latest version.</span>
            </label>
            <label>
              Scope
              <select
                value={wingetScope}
                onChange={(e) => setWingetScope(e.target.value as "machine" | "any")}
              >
                <option value="machine">Machine-wide (all users)</option>
                <option value="any">Any (let winget choose)</option>
              </select>
              <span className="muted">Falls back to any scope when there's no machine-wide installer.</span>
            </label>
          </div>
          <p className="muted">
            Saving generates three PowerShell scripts in the script library:{" "}
            <strong>Install</strong>, <strong>Update</strong> and <strong>Uninstall</strong>{" "}
            {wingetPkg ? wingetPkg.name : "the package"} (winget). Deployment rules run the install
            script; run the update and uninstall scripts from Scripts or a schedule. Editing this
            package regenerates them. winget needs Windows 10 1809+, Windows 11 or Server 2022+; the
            scripts install it if it's missing.
          </p>
          {!canWinget && (
            <p className="error">winget packages need the scripts.manage and scripts.execute permissions.</p>
          )}
        </>
      ) : method === "packages" ? (
        <label>
          Install packages
          <input
            value={packagesText}
            onChange={(e) => setPackagesText(e.target.value)}
            placeholder="nginx curl"
            required
          />
          <span className="muted">
            Space- or comma-separated names for the host package manager (apt/dnf).
          </span>
        </label>
      ) : (
        <>
          <label>
            Install script
            <select
              value={scriptId}
              onChange={(e) => setScriptId(e.target.value)}
              required
              disabled={!can("scripts.read")}
            >
              <option value="">
                {scripts.isLoading ? "Loading scripts…" : "Choose a script from the library…"}
              </option>
              {usableScripts.map((sc) => (
                <option key={sc.id} value={sc.id}>
                  {sc.name} ({sc.language})
                </option>
              ))}
            </select>
            <span className="muted">
              Runs on each target device like a script job (as SYSTEM / root). Only{" "}
              {LANGS_FOR_OS[os].join(", ")} scripts can run on {os}.{" "}
              {scripts.isSuccess && usableScripts.length === 0 && (
                <>
                  No matching scripts — <Link to="/scripts">add one in Scripts</Link>.
                </>
              )}
              {!can("scripts.read") && "You need scripts.read to pick a script."}
            </span>
          </label>
          {script && script.parameters.length > 0 && (
            <fieldset>
              <legend>Script parameters</legend>
              {script.parameters.map((d) => (
                <label key={d.name}>
                  <span>
                    <span className="mono">{d.name}</span>
                    {d.required && !d.default && " *"}
                  </span>
                  <input
                    value={params[d.name] ?? ""}
                    placeholder={d.default ? `default: ${d.default}` : ""}
                    required={!!d.required && !d.default}
                    onChange={(e) =>
                      setParams((p) => ({ ...p, [d.name]: e.target.value }))
                    }
                  />
                  {d.description && <span className="muted">{d.description}</span>}
                </label>
              ))}
            </fieldset>
          )}
        </>
      )}

      <label>
        Detect installed by
        <select
          value={detectMethod}
          onChange={(e) => setDetectMethod(e.target.value as api.AppDetectionMethod)}
        >
          {(Object.keys(DETECTION_LABEL) as api.AppDetectionMethod[]).map((m) => (
            <option key={m} value={m}>
              {DETECTION_LABEL[m]}
            </option>
          ))}
        </select>
      </label>
      <label>
        {method !== "packages" ? "Detection names" : "Detection names (optional)"}
        <input
          value={detectText}
          onChange={(e) => setDetectText(e.target.value)}
          required={method === "script"}
          placeholder={
            detectMethod === "service_contains"
              ? "ScreenConnect Client"
              : detectMethod === "package_contains"
                ? "ScreenConnect"
                : "leave blank to detect by install packages"
          }
        />
        <span className="muted">
          {detectMethod === "package_name"
            ? "Space- or comma-separated package names; every one must be installed."
            : "Comma-separated; every one must match (case-insensitive) a name in the device's inventory."}{" "}
          Devices that match are skipped.
        </span>
      </label>
      <label>
        Timeout (seconds)
        <input
          type="number"
          min={1}
          max={86400}
          value={timeoutS}
          onChange={(e) => setTimeoutS(e.target.value)}
        />
      </label>
      {err && <p className="error">{err}</p>}
      <div className="form-actions">
        <button
          type="submit"
          className="primary"
          disabled={mut.isPending || (method === "winget" && (!wingetPkg || !canWinget))}
        >
          {isEditing ? "Save" : "Create"}
        </button>
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
    </form>
  );
}

function RuleForm({
  rule,
  packages,
  onClose,
  onSaved,
}: {
  rule?: api.DeploymentRule;
  packages: api.AppPackage[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const qc = useQueryClient();
  const isEditing = !!rule;
  const [packageId, setPackageId] = useState(
    rule?.package_id ?? packages[0]?.id ?? "",
  );
  const [name, setName] = useState(rule?.name ?? "");
  const [scopeType, setScopeType] = useState<api.DeployScopeType>(
    rule?.scope_type ?? "tenant",
  );
  const [scopeCustomerId, setScopeCustomerId] = useState("");
  const [scopeSiteId, setScopeSiteId] = useState("");
  const [scopeDeviceId, setScopeDeviceId] = useState("");
  const [tagsText, setTagsText] = useState(
    (rule?.filters?.tags ?? []).join(" "),
  );
  const [tagsMatch, setTagsMatch] = useState<"any" | "all">(
    rule?.filters?.tags_match ?? "any",
  );
  const [hostnameRegex, setHostnameRegex] = useState(
    rule?.filters?.hostname_regex ?? "",
  );
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  const [err, setErr] = useState("");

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
    mutationFn: async (body: api.DeploymentRuleBody) => {
      if (isEditing) {
        await api.updateDeploymentRule(rule!.id, body);
      } else {
        await api.createDeploymentRule(body);
      }
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["deployment-rules"] });
      onSaved();
    },
    onError: (e) => setErr((e as Error).message),
  });

  function scopeID(): string {
    switch (scopeType) {
      case "customer":
        return scopeCustomerId;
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
    if (!packageId) {
      setErr("Select a package");
      return;
    }
    const id = scopeID();
    if (scopeType !== "tenant" && !id) {
      setErr(`Select a ${scopeType} for this rule`);
      return;
    }
    const tags = tagsText
      .split(/[\s,]+/)
      .map((t) => t.trim().toLowerCase())
      .filter(Boolean);
    mut.mutate({
      package_id: packageId,
      name,
      scope_type: scopeType,
      scope_id: scopeType === "tenant" ? undefined : id,
      filters: {
        tags: tags.length > 0 ? tags : undefined,
        tags_match: tags.length > 0 ? tagsMatch : undefined,
        hostname_regex: hostnameRegex.trim() || undefined,
      },
      enabled,
    });
  }

  return (
    <form className="card form" onSubmit={submit}>
      <h3>{isEditing ? "Edit rule" : "New rule"}</h3>
      <label>
        Package
        <select
          value={packageId}
          onChange={(e) => setPackageId(e.target.value)}
          required
        >
          {packages.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name} ({p.os})
            </option>
          ))}
        </select>
      </label>
      <label>
        Name
        <input
          value={name}
          onChange={(e) => setName(e.target.value)}
          required
        />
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
          <option value="tenant">Tenant (all devices)</option>
          <option value="customer">Customer</option>
          <option value="site">Site</option>
          <option value="device">Device</option>
        </select>
      </label>

      {(scopeType === "customer" || scopeType === "site") && (
        <label>
          Customer
          <select
            value={scopeCustomerId}
            onChange={(e) => {
              setScopeCustomerId(e.target.value);
              setScopeSiteId("");
            }}
            required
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
        <SiteSelect
          customerId={scopeCustomerId}
          value={scopeSiteId}
          onChange={setScopeSiteId}
        />
      )}

      {scopeType === "device" && (
        <label>
          Device
          <select
            value={scopeDeviceId}
            onChange={(e) => setScopeDeviceId(e.target.value)}
            required
          >
            <option value="">Select…</option>
            {(devices.data?.devices ?? []).map((d) => (
              <option key={d.id} value={d.id}>
                {d.hostname}
              </option>
            ))}
          </select>
        </label>
      )}

      <fieldset>
        <legend>Filters (optional)</legend>
        <label>
          Tags
          <input
            value={tagsText}
            onChange={(e) => setTagsText(e.target.value)}
            placeholder="server prod"
          />
        </label>
        <label>
          Tag match
          <select
            value={tagsMatch}
            onChange={(e) => setTagsMatch(e.target.value as "any" | "all")}
          >
            <option value="any">Any of the tags</option>
            <option value="all">All of the tags</option>
          </select>
        </label>
        <label>
          Hostname regex
          <input
            value={hostnameRegex}
            onChange={(e) => setHostnameRegex(e.target.value)}
            placeholder="^web-"
          />
        </label>
      </fieldset>

      <label>
        <input
          type="checkbox"
          checked={enabled}
          onChange={(e) => setEnabled(e.target.checked)}
        />{" "}
        Enabled
      </label>

      {err && <p className="error">{err}</p>}
      <div className="form-actions">
        <button type="submit" disabled={mut.isPending}>
          {isEditing ? "Save" : "Create"}
        </button>
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
    </form>
  );
}
