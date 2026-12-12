import { useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { AgentInstall, Platform } from "./AgentInstall";
import { SiteSelect } from "./SiteSelect";
import { CopyButton, ErrorText, Modal } from "./ui";

const STEPS = ["Customer", "Operating system", "Token", "Install"];

const EXPIRY: { label: string; hours: number }[] = [
  { label: "1 hour", hours: 1 },
  { label: "24 hours", hours: 24 },
  { label: "7 days", hours: 24 * 7 },
  { label: "30 days", hours: 24 * 30 },
];

/**
 * EnrollWizard adds a device step by step: the customer (picked, or
 * created with its first site), the device's operating system, an
 * enrollment token for that site, and then the install steps with the
 * token filled in. It watches for the device to enroll and links to it.
 */
export function EnrollWizard({ onClose }: { onClose: () => void }) {
  const { can } = useAuth();
  const canCreateCustomer = can("org.manage");
  const qc = useQueryClient();
  const [step, setStep] = useState(0);
  const [err, setErr] = useState("");

  // Step 1: customer and site.
  const customers = useQuery({ queryKey: ["customers"], queryFn: api.listCustomers });
  const list = useMemo(
    () => [...(customers.data?.customers ?? [])].sort((a, b) => a.name.localeCompare(b.name)),
    [customers.data],
  );
  const [mode, setMode] = useState<"existing" | "new">("existing");
  const [customerId, setCustomerId] = useState("");
  const [siteId, setSiteId] = useState("");
  const [newName, setNewName] = useState("");
  const [newSite, setNewSite] = useState("Main office");
  // Name of a customer created here (the list refetches in the background).
  const [createdName, setCreatedName] = useState("");
  // A tenant with no customers yet starts on "new".
  useEffect(() => {
    if (customers.isSuccess && list.length === 0 && canCreateCustomer) setMode("new");
  }, [customers.isSuccess, list.length, canCreateCustomer]);

  const createCustomer = useMutation({
    mutationFn: async () => {
      const c = await api.createCustomer(newName.trim());
      const site = await api.createSite(c.id, newSite.trim() || "Main office",
        Intl.DateTimeFormat().resolvedOptions().timeZone || undefined);
      return { c, site };
    },
    onSuccess: ({ c, site }) => {
      void qc.invalidateQueries({ queryKey: ["customers"] });
      setCustomerId(c.id);
      setCreatedName(c.name);
      setSiteId(site.id);
      setMode("existing");
      setNewName("");
      setStep(1);
    },
  });

  // Step 2: operating system.
  const [platform, setPlatform] = useState<Platform | "">("");

  // Step 3: token.
  const [expiryHours, setExpiryHours] = useState(24);
  const [maxUses, setMaxUses] = useState(1);
  const [token, setToken] = useState("");
  const [startedAt] = useState(() => Date.now());
  const createToken = useMutation({
    mutationFn: () =>
      api.createEnrollmentToken({
        site_id: siteId,
        kind: "agent",
        max_uses: maxUses,
        expires_at: new Date(Date.now() + expiryHours * 3600_000).toISOString(),
      }),
    onSuccess: (res) => {
      setToken(res.token);
      void qc.invalidateQueries({ queryKey: ["enrollment-tokens"] });
      setStep(3);
    },
  });

  // Step 4: watch for the device(s) to enroll into the site.
  const devices = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    enabled: step === 3 && can("devices.read"),
    refetchInterval: step === 3 ? 5_000 : false,
  });
  const enrolled = (devices.data?.devices ?? []).filter(
    (d) => d.site_id === siteId && new Date(d.created_at).getTime() >= startedAt - 60_000,
  );

  const customerName = list.find((c) => c.id === customerId)?.name ?? createdName;

  function next() {
    setErr("");
    if (step === 0) {
      if (mode === "new") {
        if (!newName.trim()) return setErr("Enter the customer's name");
        createCustomer.mutate();
        return;
      }
      if (!customerId) return setErr("Choose a customer");
      if (!siteId) return setErr("Choose the site the device belongs to");
      setStep(1);
    } else if (step === 1) {
      if (!platform) return setErr("Choose the device's operating system");
      setStep(2);
    } else if (step === 2) {
      createToken.mutate();
    }
  }

  const busy = createCustomer.isPending || createToken.isPending;
  // Once the token exists the earlier choices are fixed.
  const canGoBack = step > 0 && step < 3;

  return (
    <Modal title="Add a device" onClose={onClose}>
      <div className="form wizard enroll-wizard">
        <ol className="wizard-steps" aria-label="Steps">
          {STEPS.map((label, n) => (
            <li key={label} className={n === step ? "current" : n < step ? "done" : ""}>
              <button
                type="button"
                disabled={n >= step || step === 3}
                onClick={() => {
                  setErr("");
                  setStep(n);
                }}
              >
                <span className="wizard-num">{n + 1}</span> {label}
              </button>
            </li>
          ))}
        </ol>

        {step === 0 && (
          <>
            <p className="muted wizard-lead">Which customer is the device for?</p>
            {canCreateCustomer && (
              <div className="tabs segmented" role="group" aria-label="Customer">
                <button
                  type="button"
                  className={mode === "existing" ? "tab active" : "tab"}
                  aria-pressed={mode === "existing"}
                  disabled={list.length === 0}
                  onClick={() => setMode("existing")}
                >
                  Existing customer
                </button>
                <button
                  type="button"
                  className={mode === "new" ? "tab active" : "tab"}
                  aria-pressed={mode === "new"}
                  onClick={() => setMode("new")}
                >
                  New customer
                </button>
              </div>
            )}
            {mode === "existing" ? (
              <>
                <label>
                  Customer
                  <select
                    value={customerId}
                    autoFocus
                    onChange={(e) => {
                      setCustomerId(e.target.value);
                      setSiteId("");
                    }}
                  >
                    <option value="">{customers.isLoading ? "Loading…" : "Select a customer…"}</option>
                    {list.map((c) => (
                      <option key={c.id} value={c.id}>
                        {c.name}
                      </option>
                    ))}
                  </select>
                </label>
                {customerId && <SiteSelect customerId={customerId} value={siteId} onChange={setSiteId} />}
                {!canCreateCustomer && list.length === 0 && !customers.isLoading && (
                  <p className="error">There are no customers yet. Ask an administrator to add one.</p>
                )}
              </>
            ) : (
              <>
                <label>
                  Customer name
                  <input value={newName} autoFocus placeholder="Acme Corporation"
                    onChange={(e) => setNewName(e.target.value)} />
                </label>
                <label>
                  First site
                  <input value={newSite} placeholder="Main office" onChange={(e) => setNewSite(e.target.value)} />
                  <span className="hint">Devices enroll into a site; a customer can have several (offices, data centres).</span>
                </label>
              </>
            )}
            <ErrorText error={customers.error || createCustomer.error} />
          </>
        )}

        {step === 1 && (
          <>
            <p className="muted wizard-lead">What does the device run?</p>
            <div className="os-choice" role="radiogroup" aria-label="Operating system">
              {(
                [
                  { id: "windows", title: "Windows", sub: "Windows 10/11 and Windows Server. Installs a Windows service." },
                  { id: "linux", title: "Linux", sub: "systemd distributions (Debian, Ubuntu, RHEL, …). Installs a systemd service." },
                ] as const
              ).map((o) => (
                <button
                  key={o.id}
                  type="button"
                  role="radio"
                  aria-checked={platform === o.id}
                  className={`os-card${platform === o.id ? " on" : ""}`}
                  onClick={() => setPlatform(o.id)}
                  onDoubleClick={() => {
                    setPlatform(o.id);
                    setStep(2);
                  }}
                >
                  <strong>{o.title}</strong>
                  <span>{o.sub}</span>
                </button>
              ))}
            </div>
            <p className="hint">macOS isn't supported by the installer yet.</p>
          </>
        )}

        {step === 2 && (
          <>
            <p className="muted wizard-lead">
              An enrollment token lets devices join <strong>{customerName}</strong>. Keep it short-lived.
            </p>
            <div className="form-row">
              <label>
                Valid for
                <select value={expiryHours} onChange={(e) => setExpiryHours(Number(e.target.value))}>
                  {EXPIRY.map((x) => (
                    <option key={x.hours} value={x.hours}>
                      {x.label}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Devices
                <input type="number" min={1} max={1000} value={maxUses}
                  onChange={(e) => setMaxUses(Math.max(1, Number(e.target.value) || 1))} />
                <span className="hint">How many devices may enroll with it.</span>
              </label>
            </div>
            <ErrorText error={createToken.error} />
          </>
        )}

        {step === 3 && platform && (
          <>
            <ol className="install-steps">
              <li>
                {platform === "windows" ? (
                  <>Open <strong>PowerShell as Administrator</strong> on the device.</>
                ) : (
                  <>Open a terminal on the device as a user with <strong>sudo</strong>.</>
                )}
              </li>
              <li>
                Run this command. It downloads the agent from this server, checks it, enrolls the device into{" "}
                <strong>{customerName}</strong> and installs the {platform === "windows" ? "Windows" : "systemd"} service.
                <AgentInstall token={token} platform={platform} />
              </li>
              <li>The device appears below and in the device list within a minute.</li>
            </ol>
            <div className="enroll-token">
              <span className="muted">Token (shown only now):</span> <code className="mono">{token}</code>
              <CopyButton text={token} label="Copy token" />
            </div>
            <div className={`enroll-wait${enrolled.length ? " done" : ""}`} role="status">
              {enrolled.length === 0 ? (
                <>
                  <span className="spinner" aria-hidden="true" /> Waiting for the device to enroll…
                </>
              ) : (
                <>
                  ✓ Enrolled:{" "}
                  {enrolled.map((d, i) => (
                    <span key={d.id}>
                      {i > 0 && ", "}
                      <Link to={`/devices/${d.id}`} onClick={onClose}>
                        {d.hostname}
                      </Link>
                    </span>
                  ))}
                </>
              )}
            </div>
          </>
        )}

        {err && <p className="error">{err}</p>}
        <div className="form-actions wizard-actions">
          {canGoBack && (
            <button type="button" onClick={() => setStep((s) => s - 1)} disabled={busy}>
              Back
            </button>
          )}
          <span className="spacer" />
          {step < 3 ? (
            <>
              <button type="button" onClick={onClose}>
                Cancel
              </button>
              <button type="button" className="primary" disabled={busy} onClick={next}>
                {busy
                  ? "Working…"
                  : step === 0 && mode === "new"
                    ? "Create customer"
                    : step === 2
                      ? "Create token"
                      : "Next"}
              </button>
            </>
          ) : (
            <button type="button" className="primary" onClick={onClose}>
              Done
            </button>
          )}
        </div>
      </div>
    </Modal>
  );
}
