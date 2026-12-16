import { FormEvent, ReactNode, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { CopyButton, ErrorText, PageHeader } from "../components/ui";
import { CodesignStatus } from "../components/CodesignStatus";
import { PQCStatus } from "../components/PQCStatus";
import { screenConnectURL } from "../components/RemoteControl";

type SettingsTab = "account" | "assistant" | "remote" | "logs" | "scripts" | "maintenance" | "codesign" | "pqc";

const TAB_LABELS: Record<SettingsTab, string> = {
  account: "Account",
  assistant: "AI assistant",
  remote: "Remote access",
  logs: "Logs",
  scripts: "Scripts",
  maintenance: "Maintenance",
  codesign: "Code signing",
  pqc: "Post-quantum status",
};

export function SettingsPage() {
  const { me, can, hasTenantWide } = useAuth();
  const [params, setParams] = useSearchParams();

  // Only offer the tabs this user can use.
  const tabs: SettingsTab[] = ["account"];
  if (hasTenantWide("tenant.manage")) tabs.push("assistant", "remote", "logs", "scripts", "maintenance");
  if (can("devices.read")) tabs.push("codesign");
  // Tenant-wide security overview (server and the whole fleet).
  if (hasTenantWide("devices.read")) tabs.push("pqc");

  // The open tab lives in the URL (?tab=) so a refresh or a shared link
  // lands on the same tab.
  const requested = params.get("tab") as SettingsTab | null;
  const tab: SettingsTab = requested && tabs.includes(requested) ? requested : "account";
  const selectTab = (t: SettingsTab) =>
    setParams(t === "account" ? {} : { tab: t }, { replace: true });

  return (
    <div>
      <PageHeader title="Settings" description="Your account security and tenant-wide configuration." />
      {tabs.length > 1 && (
        <div className="tabs" role="tablist" aria-label="Settings sections">
          {tabs.map((t) => (
            <button
              key={t}
              type="button"
              role="tab"
              id={`settings-tab-${t}`}
              aria-selected={tab === t}
              aria-controls="settings-tabpanel"
              className={tab === t ? "tab active" : "tab"}
              onClick={() => selectTab(t)}
            >
              {TAB_LABELS[t]}
            </button>
          ))}
        </div>
      )}
      <div id="settings-tabpanel" role="tabpanel" aria-labelledby={`settings-tab-${tab}`}>
        {tab === "account" && (
          <>
            <SettingsSection title="Account" description="The identity you're signed in with.">
              <dl className="meta-grid">
                <div>
                  <dt>Email</dt>
                  <dd>{me.user.email}</dd>
                </div>
                <div>
                  <dt>Tenant</dt>
                  <dd>
                    {me.tenant.name} <span className="muted mono">{me.tenant.slug}</span>
                  </dd>
                </div>
              </dl>
            </SettingsSection>
            <MfaSection />
          </>
        )}
        {tab === "assistant" && <AssistantSection />}
        {tab === "remote" && <RemoteAccessSection />}
        {tab === "logs" && <LogRetentionSection />}
        {tab === "scripts" && <ScriptVersionsSection />}
        {tab === "maintenance" && <MaintenanceSections />}
        {tab === "pqc" && (
          <div className="settings-wide">
            <div className="settings-section-text settings-wide-text">
              <h2>Post-quantum status</h2>
              <p>
                Which cryptography protects this server and every agent and collector, measured now: hybrid
                post-quantum, quantum-resistant symmetric, or classical. Read-only.
              </p>
            </div>
            <PQCStatus />
          </div>
        )}
        {tab === "codesign" && (
          <SettingsSection
            title="Code signing"
            description="The Authenticode signature on the Windows agent this server hands out — what Windows checks before running it."
          >
            <CodesignStatus />
          </SettingsSection>
        )}
      </div>
    </div>
  );
}

function SettingsSection({
  title,
  description,
  children,
}: {
  title: string;
  description?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="settings-section">
      <div className="settings-section-text">
        <h2>{title}</h2>
        {description && <p>{description}</p>}
      </div>
      <div className="card settings-section-body">{children}</div>
    </section>
  );
}

// Default model ids surfaced as placeholders per provider.
const PROVIDER_MODELS: Record<api.AssistantProvider, string> = {
  anthropic: "claude-opus-4-8",
  mistral: "mistral-large-latest",
};

function RemoteAccessSection() {
  const qc = useQueryClient();
  const { data, isLoading } = useQuery({
    queryKey: ["remote-access"],
    queryFn: api.getRemoteAccess,
  });
  const [url, setUrl] = useState("");
  const [saved, setSaved] = useState(false);
  useEffect(() => {
    if (data) setUrl(data.screenconnect_url);
  }, [data]);

  const saveMut = useMutation({
    mutationFn: (value: string) => api.updateRemoteAccess(value),
    onSuccess: () => {
      setSaved(true);
      void qc.invalidateQueries({ queryKey: ["remote-access"] });
    },
  });

  function onSave(e: FormEvent) {
    e.preventDefault();
    setSaved(false);
    saveMut.mutate(url.trim());
  }

  const placeholder = data?.placeholder ?? "{$INVENTORY_NUMBER}";
  const preview = url.trim() ? screenConnectURL(url.trim(), "EXAMPLE-PC01") : "";

  return (
    <SettingsSection
      title="Remote control"
      description={
        <>
          The ScreenConnect link behind the “Remote control” button on
          devices. The button appears when the ScreenConnect client service
          is found in a device's inventory; otherwise it points to App
          Deployment to push the client.
        </>
      }
    >
      {isLoading ? (
        <p className="muted">Loading…</p>
      ) : (
        <form className="form" onSubmit={onSave}>
          <label>
            ScreenConnect URL
            <input
              className="mono"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder={data?.screenconnect_url_default}
            />
            <span className="hint">
              <span className="mono">{placeholder}</span> is replaced by the
              device's name in ScreenConnect (its hostname). Leave empty to
              hide the buttons.
            </span>
          </label>
          {preview && (
            <p className="hint" style={{ margin: 0, wordBreak: "break-all" }}>
              Example: <span className="mono">{preview}</span>
            </p>
          )}
          <div className="form-actions">
            <button type="submit" className="primary" disabled={saveMut.isPending}>
              {saveMut.isPending ? "Saving…" : "Save changes"}
            </button>
            {data && url !== data.screenconnect_url_default && (
              <button type="button" onClick={() => setUrl(data.screenconnect_url_default)}>
                Reset to default
              </button>
            )}
            {saved && !saveMut.isPending && <span className="badge on">saved</span>}
          </div>
          <ErrorText error={saveMut.error} />
        </form>
      )}
    </SettingsSection>
  );
}

// Retention choices in days; 0 keeps everything.
const RETENTION_CHOICES = [0, 7, 14, 30, 60, 90, 180, 365, 730];

function retentionLabel(days: number): string {
  if (days === 0) return "Keep forever";
  if (days % 365 === 0) return days === 365 ? "1 year" : `${days / 365} years`;
  return `${days} days`;
}

function LogRetentionSection() {
  const qc = useQueryClient();
  const { data, isLoading, error } = useQuery({
    queryKey: ["log-retention"],
    queryFn: api.getLogRetention,
  });
  const [days, setDays] = useState(0);
  const [packDays, setPackDays] = useState(90);
  const [saved, setSaved] = useState(false);
  useEffect(() => {
    if (data) {
      setDays(data.job_log_days);
      setPackDays(data.pack_history_days);
    }
  }, [data]);

  const saveMut = useMutation({
    mutationFn: (value: number) => api.updateLogRetention({ job_log_days: value, pack_history_days: packDays }),
    onSuccess: (r) => {
      setSaved(true);
      qc.setQueryData(["log-retention"], r);
    },
  });

  function onSave(e: FormEvent) {
    e.preventDefault();
    setSaved(false);
    const current = data?.job_log_days ?? 0;
    // Shortening (or switching on) retention deletes history: confirm.
    const shrinks = days !== 0 && (current === 0 || days < current);
    if (
      shrinks &&
      !confirm(
        `Job logs older than ${retentionLabel(days).toLowerCase()} will be permanently deleted within about 10 minutes. Continue?`,
      )
    )
      return;
    if (
      data &&
      packDays < data.pack_history_days &&
      !confirm(`Monitoring history older than ${retentionLabel(packDays).toLowerCase()} will be permanently deleted. Pack reports cannot cover it any more. Continue?`)
    )
      return;
    saveMut.mutate(days);
  }

  // A value set through the API that isn't one of the choices still shows.
  const choices = data && !RETENTION_CHOICES.includes(data.job_log_days)
    ? [...RETENTION_CHOICES, data.job_log_days].sort((a, b) => (a || Infinity) - (b || Infinity))
    : RETENTION_CHOICES;

  return (
    <SettingsSection
      title="Log retention"
      description={
        <>
          How long the history of finished jobs is kept: script runs, package
          installs, agent updates and CloudManager tasks, with their output.
          Older entries are deleted automatically. Queued and running jobs are
          never deleted. Monitoring history for pack reports is always kept
          for a bounded time.
        </>
      }
    >
      {isLoading ? (
        <p className="muted">Loading…</p>
      ) : error ? (
        <ErrorText error={error} />
      ) : (
        <form className="form" onSubmit={onSave}>
          <label>
            Keep job logs for
            <select value={days} onChange={(e) => setDays(Number(e.target.value))}>
              {choices.map((d) => (
                <option key={d} value={d}>
                  {retentionLabel(d)}
                </option>
              ))}
            </select>
            <span className="hint">
              {days === 0
                ? "Nothing is deleted. History keeps growing with every job."
                : `Jobs that finished more than ${retentionLabel(days).toLowerCase()} ago are deleted, checked every 10 minutes.`}
            </span>
          </label>
          <label>
            Keep monitoring history for
            <select value={packDays} onChange={(e) => setPackDays(Number(e.target.value))}>
              {[...new Set([7, 30, 90, 180, 365, 730, data?.pack_history_days ?? 90])]
                .sort((a, b) => a - b)
                .map((d) => (
                  <option key={d} value={d}>
                    {retentionLabel(d)}
                  </option>
                ))}
            </select>
            <span className="hint">
              Rule state changes and hourly values of monitoring packs, which pack reports and the device health
              history read. A report cannot look further back than this.
            </span>
          </label>
          <div className="form-actions">
            <button
              type="submit"
              className="primary"
              disabled={saveMut.isPending || (days === (data?.job_log_days ?? 0) && packDays === (data?.pack_history_days ?? 90))}
            >
              {saveMut.isPending ? "Saving…" : "Save changes"}
            </button>
            {saved && !saveMut.isPending && <span className="badge on">saved</span>}
          </div>
          <ErrorText error={saveMut.error} />
        </form>
      )}
    </SettingsSection>
  );
}

// Mirrors maxCustomPromptLen on the server.
const MAX_CUSTOM_PROMPT = 8000;

function AssistantSection() {
  const qc = useQueryClient();
  const { data, isLoading } = useQuery({
    queryKey: ["assistant-settings"],
    queryFn: api.getAssistantSettings,
  });

  const [enabled, setEnabled] = useState(false);
  const [provider, setProvider] = useState<api.AssistantProvider>("anthropic");
  const [model, setModel] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [customPrompt, setCustomPrompt] = useState("");
  const [saved, setSaved] = useState(false);

  // Hydrate the form once settings load.
  useEffect(() => {
    if (data) {
      setEnabled(data.enabled);
      setProvider(data.provider);
      setModel(data.model);
      setCustomPrompt(data.custom_prompt ?? "");
    }
  }, [data]);

  const saveMut = useMutation({
    mutationFn: () =>
      api.updateAssistantSettings({
        enabled,
        provider,
        model: model.trim(),
        // Only send the key when the admin typed a new one.
        api_key: apiKey.trim() ? apiKey.trim() : undefined,
        custom_prompt: customPrompt,
      }),
    onSuccess: () => {
      setApiKey("");
      setSaved(true);
      void qc.invalidateQueries({ queryKey: ["assistant-settings"] });
    },
  });

  function onSave(e: FormEvent) {
    e.preventDefault();
    setSaved(false);
    saveMut.mutate();
  }

  const keySet = data?.key_set ?? false;

  return (
    <SettingsSection
      title="AI assistant"
      description={
        <>
          Configure “Ask AI”. The model can read your fleet and run the same
          actions you can — its tools run with each user's own permissions. The
          API key is stored encrypted and never shown again.
        </>
      }
    >
      {isLoading ? (
        <p className="muted">Loading…</p>
      ) : (
        <form className="form" onSubmit={onSave}>
          <label className="check-label">
            <input
              type="checkbox"
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
            />
            Enable the assistant for this tenant
          </label>

          <label>
            Provider
            <select
              value={provider}
              onChange={(e) =>
                setProvider(e.target.value as api.AssistantProvider)
              }
            >
              <option value="anthropic">Anthropic (Claude)</option>
              <option value="mistral">Mistral AI</option>
            </select>
          </label>

          <label>
            Model
            <input
              value={model}
              onChange={(e) => setModel(e.target.value)}
              placeholder={PROVIDER_MODELS[provider]}
            />
          </label>

          <label>
            API key
            <input
              type="password"
              autoComplete="off"
              value={apiKey}
              onChange={(e) => setApiKey(e.target.value)}
              placeholder={
                keySet ? "•••••••• (stored — leave blank to keep)" : "Paste API key"
              }
            />
          </label>

          <label>
            Instructions (base prompt)
            <textarea
              value={customPrompt}
              onChange={(e) => setCustomPrompt(e.target.value)}
              rows={8}
              maxLength={MAX_CUSTOM_PROMPT}
              placeholder={
                "Your way of working, e.g.:\n" +
                "- Answer in Dutch.\n" +
                "- Always name the customer and site of a device.\n" +
                "- Prefer diagnostics before proposing changes; never restart services during office hours (08:00–18:00)."
              }
            />
            <span className="hint">
              Added to the assistant's built-in instructions for everyone in this tenant.
              Safety rules (each user's permissions, scripts cleared for AI) always apply.{" "}
              {customPrompt.length.toLocaleString()} / {MAX_CUSTOM_PROMPT.toLocaleString()}
            </span>
          </label>

          {data?.default_prompt && (
            <details className="prompt-builtin">
              <summary>Show built-in instructions</summary>
              <pre>{data.default_prompt}</pre>
            </details>
          )}

          <div className="form-actions">
            <button type="submit" className="primary" disabled={saveMut.isPending}>
              {saveMut.isPending ? "Saving…" : "Save changes"}
            </button>
            {saved && !saveMut.isPending && (
              <span className="badge on">saved</span>
            )}
          </div>
          <ErrorText error={saveMut.error} />
        </form>
      )}
    </SettingsSection>
  );
}

function MfaSection() {
  const { me } = useAuth();
  const qc = useQueryClient();
  const [setup, setSetup] = useState<api.MfaSetupResponse | null>(null);
  const [code, setCode] = useState("");
  const [recoveryCodes, setRecoveryCodes] = useState<string[] | null>(null);

  const setupMut = useMutation({
    mutationFn: api.mfaSetup,
    onSuccess: (res) => setSetup(res),
  });
  const enableMut = useMutation({
    mutationFn: () => api.mfaEnable(code.trim()),
    onSuccess: (res) => {
      setRecoveryCodes(res.recovery_codes);
      setSetup(null);
      setCode("");
      void qc.invalidateQueries({ queryKey: ["me"] });
    },
  });

  function onEnable(e: FormEvent) {
    e.preventDefault();
    enableMut.mutate();
  }

  return (
    <SettingsSection
      title="Two-factor authentication"
      description="Require a code from an authenticator app when you sign in."
    >
      {recoveryCodes ? (
        <div>
          <div className="warning">
            <strong>Save these recovery codes now.</strong> They are shown only
            once and are the only way back into your account if you lose your
            authenticator device.
          </div>
          <div className="secret-box">
            {recoveryCodes.map((c) => (
              <div key={c}>{c}</div>
            ))}
          </div>
          <div className="row-actions">
            <CopyButton text={recoveryCodes.join("\n")} label="Copy recovery codes" />
            <button type="button" onClick={() => setRecoveryCodes(null)}>
              I have saved my recovery codes
            </button>
          </div>
        </div>
      ) : me.user.mfa_enabled ? (
        <p>
          <span className="badge on">enabled</span> Two-factor authentication is
          active on your account.
        </p>
      ) : !setup ? (
        <div>
          <p>
            <span className="badge off">disabled</span> Protect your account with
            a TOTP authenticator app.
          </p>
          <button
            type="button"
            className="primary"
            onClick={() => setupMut.mutate()}
            disabled={setupMut.isPending}
          >
            {setupMut.isPending ? "Starting…" : "Set up MFA"}
          </button>
          <ErrorText error={setupMut.error} />
        </div>
      ) : (
        <div>
          <p>
            Add this account to your authenticator app. Open the app and either
            paste the otpauth URL or enter the secret manually:
          </p>
          <div style={{ fontWeight: 500 }}>otpauth URL</div>
          <div className="secret-box">{setup.otpauth_url}</div>
          <div style={{ fontWeight: 500 }}>Secret (for manual entry)</div>
          <div className="secret-box">{setup.secret}</div>
          <div className="row-actions" style={{ marginBottom: 12 }}>
            <CopyButton text={setup.otpauth_url} label="Copy URL" />
            <CopyButton text={setup.secret} label="Copy secret" />
          </div>
          <form className="inline-form" onSubmit={onEnable}>
            <label>
              6-digit code from your app
              <input
                value={code}
                onChange={(e) => setCode(e.target.value)}
                inputMode="numeric"
                pattern="[0-9]{6}"
                placeholder="123456"
                required
              />
            </label>
            <button type="submit" className="primary" disabled={enableMut.isPending}>
              {enableMut.isPending ? "Enabling…" : "Enable MFA"}
            </button>
            <button
              type="button"
              onClick={() => {
                setSetup(null);
                setCode("");
              }}
            >
              Cancel
            </button>
          </form>
          <ErrorText error={enableMut.error} />
        </div>
      )}
    </SettingsSection>
  );
}

const KEEP_CHOICES = [1, 3, 5, 10, 20, 30, 50, 100];

function ScriptVersionsSection() {
  const qc = useQueryClient();
  const { data, isLoading, error } = useQuery({
    queryKey: ["script-version-settings"],
    queryFn: api.getScriptVersionSettings,
  });
  const [keep, setKeep] = useState(10);
  const [saved, setSaved] = useState(false);
  useEffect(() => {
    if (data) setKeep(data.keep_versions);
  }, [data]);

  const saveMut = useMutation({
    mutationFn: (value: number) => api.updateScriptVersionSettings(value),
    onSuccess: (r) => {
      setSaved(true);
      qc.setQueryData(["script-version-settings"], r);
      void qc.invalidateQueries({ queryKey: ["script-history"] });
    },
  });

  function onSave(e: FormEvent) {
    e.preventDefault();
    setSaved(false);
    const current = data?.keep_versions ?? 10;
    if (
      keep < current &&
      !confirm(`Each script keeps only its last ${keep} earlier version${keep > 1 ? "s" : ""}; older ones are deleted now. Continue?`)
    )
      return;
    saveMut.mutate(keep);
  }

  const choices = data && !KEEP_CHOICES.includes(data.keep_versions)
    ? [...KEEP_CHOICES, data.keep_versions].sort((a, b) => a - b)
    : KEEP_CHOICES;

  return (
    <SettingsSection
      title="Script version history"
      description={
        <>
          Every edit to a library script keeps the version it replaces. Open a script's version
          tag (v3) on the Scripts page to compare versions and restore an earlier one. Restoring
          saves it as a new version, so nothing is lost.
        </>
      }
    >
      {isLoading ? (
        <p className="muted">Loading…</p>
      ) : error ? (
        <ErrorText error={error} />
      ) : (
        <form className="form" onSubmit={onSave}>
          <label>
            Earlier versions to keep per script
            <select value={keep} onChange={(e) => setKeep(Number(e.target.value))}>
              {choices.map((n) => (
                <option key={n} value={n}>
                  {n} {n === 1 ? "version" : "versions"}
                </option>
              ))}
            </select>
            <span className="hint">
              You can go back up to {keep} version{keep > 1 ? "s" : ""}. Older versions are deleted when a
              script is edited.
            </span>
          </label>
          <div className="form-actions">
            <button
              type="submit"
              className="primary"
              disabled={saveMut.isPending || keep === (data?.keep_versions ?? 10)}
            >
              {saveMut.isPending ? "Saving…" : "Save changes"}
            </button>
            {saved && !saveMut.isPending && <span className="badge on">saved</span>}
          </div>
          <ErrorText error={saveMut.error} />
        </form>
      )}
    </SettingsSection>
  );
}

// Choices for the maintenance settings; a value saved through the API that
// isn't listed still shows.
const KEEP_VERSION_CHOICES = [3, 5, 10, 20, 50, 0];
const OFFLINE_DAY_CHOICES = [30, 60, 90, 180, 365, 0];

function withValue(choices: number[], v: number | undefined): number[] {
  if (v === undefined || choices.includes(v)) return choices;
  return [...choices, v].sort((a, b) => (a || Infinity) - (b || Infinity));
}

function MaintenanceSections() {
  const qc = useQueryClient();
  const { data, isLoading, error } = useQuery({
    queryKey: ["maintenance-settings"],
    queryFn: api.getMaintenance,
  });
  const [keep, setKeep] = useState(10);
  const [days, setDays] = useState(90);
  const [savedKeep, setSavedKeep] = useState(false);
  const [savedDays, setSavedDays] = useState(false);
  useEffect(() => {
    if (data) {
      setKeep(data.keep_agent_versions);
      setDays(data.decommission_offline_days);
    }
  }, [data]);

  const keepMut = useMutation({
    mutationFn: (v: number) => api.updateMaintenance({ keep_agent_versions: v }),
    onSuccess: (r) => {
      setSavedKeep(true);
      qc.setQueryData(["maintenance-settings"], r);
      void qc.invalidateQueries({ queryKey: ["agent-releases"] });
    },
  });
  const daysMut = useMutation({
    mutationFn: (v: number) => api.updateMaintenance({ decommission_offline_days: v }),
    onSuccess: (r) => {
      setSavedDays(true);
      qc.setQueryData(["maintenance-settings"], r);
    },
  });

  if (isLoading) return <p className="muted">Loading…</p>;
  if (error || !data) return <ErrorText error={error} />;

  function saveKeep(e: FormEvent) {
    e.preventDefault();
    setSavedKeep(false);
    const shrinks = keep !== 0 && (data!.keep_agent_versions === 0 || keep < data!.keep_agent_versions);
    if (
      shrinks &&
      !confirm(
        `Agent versions beyond the newest ${keep} are deleted now, with their binaries. Versions a device still runs are kept. Continue?`,
      )
    )
      return;
    keepMut.mutate(keep);
  }

  function saveDays(e: FormEvent) {
    e.preventDefault();
    setSavedDays(false);
    const tighter = days !== 0 && (data!.decommission_offline_days === 0 || days < data!.decommission_offline_days);
    if (
      tighter &&
      !confirm(
        `Devices offline for more than ${days} days will be decommissioned within about 10 minutes. ` +
          "Their agents can't reconnect without being enrolled again. Continue?",
      )
    )
      return;
    daysMut.mutate(days);
  }

  return (
    <>
      <SettingsSection
        title="Agent versions"
        description={
          <>
            How many agent versions the update catalog keeps per channel. Each deploy adds a version (one
            build per platform); older ones are deleted with their binaries. The newest build of every
            platform, and any version a device still runs or is being updated to, is always kept. This
            catalog is shared by the whole server.
          </>
        }
      >
        <form className="form" onSubmit={saveKeep}>
          <fieldset disabled={!data.can_edit_releases} style={{ border: 0, padding: 0, margin: 0 }}>
            <label>
              Keep agent versions
              <select value={keep} onChange={(e) => setKeep(Number(e.target.value))}>
                {withValue(KEEP_VERSION_CHOICES, data.keep_agent_versions).map((n) => (
                  <option key={n} value={n}>
                    {n === 0 ? "All versions" : `Newest ${n}`}
                  </option>
                ))}
              </select>
              <span className="hint">
                Now {data.agent_versions} version{data.agent_versions === 1 ? "" : "s"} ({data.agent_releases}{" "}
                build{data.agent_releases === 1 ? "" : "s"}).{" "}
                {keep === 0 ? "Nothing is deleted." : "Checked every 10 minutes and right after saving."}
              </span>
            </label>
            <div className="form-actions">
              <button
                type="submit"
                className="primary"
                disabled={keepMut.isPending || keep === data.keep_agent_versions}
              >
                {keepMut.isPending ? "Saving…" : "Save changes"}
              </button>
              {savedKeep && !keepMut.isPending && <span className="badge on">saved</span>}
            </div>
          </fieldset>
          {!data.can_edit_releases && (
            <p className="muted">Changing this needs the agent update permission.</p>
          )}
          <ErrorText error={keepMut.error} />
        </form>
      </SettingsSection>

      <SettingsSection
        title="Offline devices"
        description={
          <>
            Devices that haven&apos;t connected for this many days are decommissioned automatically, the same as
            the Decommission button: the agent&apos;s credentials are revoked, so it can&apos;t reconnect without
            being enrolled again. Each one is recorded in the audit log.
          </>
        }
      >
        <form className="form" onSubmit={saveDays}>
          <label>
            Decommission devices offline for
            <select value={days} onChange={(e) => setDays(Number(e.target.value))}>
              {withValue(OFFLINE_DAY_CHOICES, data.decommission_offline_days).map((d) => (
                <option key={d} value={d}>
                  {d === 0 ? "Never (off)" : `${d} days`}
                </option>
              ))}
            </select>
            <span className="hint">
              {data.decommission_offline_days === 0
                ? "Off: offline devices stay until you decommission them."
                : data.offline_devices_past_limit > 0
                  ? `${data.offline_devices_past_limit} device${data.offline_devices_past_limit === 1 ? " is" : "s are"} past the limit and will be decommissioned at the next check (every 10 minutes).`
                  : "No device is past the limit right now. Checked every 10 minutes."}
            </span>
          </label>
          <div className="form-actions">
            <button
              type="submit"
              className="primary"
              disabled={daysMut.isPending || days === data.decommission_offline_days}
            >
              {daysMut.isPending ? "Saving…" : "Save changes"}
            </button>
            {savedDays && !daysMut.isPending && <span className="badge on">saved</span>}
          </div>
          <ErrorText error={daysMut.error} />
        </form>
      </SettingsSection>
    </>
  );
}
