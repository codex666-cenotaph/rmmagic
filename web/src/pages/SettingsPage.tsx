import { FormEvent, ReactNode, useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { CopyButton, ErrorText, PageHeader } from "../components/ui";
import { CodesignStatus } from "../components/CodesignStatus";
import { screenConnectURL } from "../components/RemoteControl";

export function SettingsPage() {
  const { me, can } = useAuth();

  return (
    <div>
      <PageHeader title="Settings" description="Your account security and tenant-wide configuration." />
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
      {can("tenant.manage") && <DomainSection />}
      {can("tenant.manage") && <AssistantSection />}
      {can("tenant.manage") && <RemoteAccessSection />}
      {can("devices.read") && (
        <SettingsSection
          title="Code signing"
          description="The Authenticode signature on the Windows agent this server hands out — what Windows checks before running it."
        >
          <CodesignStatus />
        </SettingsSection>
      )}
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

// Platform domain & HTTPS. Only the operator tenant's Owners may see it;
// for everyone else the API answers 403 and the section stays hidden.
function DomainSection() {
  const qc = useQueryClient();
  const { data, isLoading, error } = useQuery({
    queryKey: ["platform-tls"],
    queryFn: api.getPlatformTLS,
    retry: false,
  });
  const [domain, setDomain] = useState("");
  const [status, setStatus] = useState<api.PlatformTLSStatus | null>(null);
  const [saved, setSaved] = useState(false);
  useEffect(() => {
    if (data) setDomain(data.domain);
  }, [data]);

  const checkMut = useMutation({
    mutationFn: () => api.checkPlatformTLS(),
    onSuccess: (st) => setStatus(st),
  });
  const saveMut = useMutation({
    mutationFn: (body: { domain: string; force_https: boolean; hsts: boolean }) =>
      api.updatePlatformTLS(body),
    onSuccess: async (_res, body) => {
      setSaved(true);
      await qc.invalidateQueries({ queryKey: ["platform-tls"] });
      // A newly saved domain: check right away, which also makes the edge
      // request its certificate.
      if (body.domain && body.domain !== data?.domain) checkMut.mutate();
      if (!body.domain) setStatus(null);
    },
    onError: (err) => {
      // 409 carries the failed check so the checklist shows why.
      const st = (err as api.ApiError).data as { status?: api.PlatformTLSStatus } | undefined;
      if (st?.status) setStatus(st.status);
    },
  });

  if (error instanceof api.ApiError && error.status === 403) return null;

  const savedDomain = data?.domain ?? "";
  const dirty = domain.trim().toLowerCase() !== savedDomain;
  const ready = !!status?.ready && status.domain === savedDomain;
  const onHttpsHere = !!data?.request_https && data.request_host === savedDomain;

  function onSave(e: FormEvent) {
    e.preventDefault();
    setSaved(false);
    setStatus(null);
    const d = domain.trim();
    // Changing the domain switches the redirect off until the new one is
    // verified (the server enforces this too).
    saveMut.mutate({ domain: d, force_https: false, hsts: false });
  }

  function setRedirect(force: boolean, hsts: boolean) {
    setSaved(false);
    saveMut.mutate({ domain: savedDomain, force_https: force, hsts });
  }

  return (
    <SettingsSection
      title="Domain & HTTPS"
      description={
        <>
          The address agents and users reach this server at. A free Let's
          Encrypt certificate is requested automatically for it and renewed
          before it expires. Applies to the whole installation.
        </>
      }
    >
      {isLoading ? (
        <p className="muted">Loading…</p>
      ) : (
        <div className="form">
          <form className="form" onSubmit={onSave}>
            <label>
              Public domain
              <input
                className="mono"
                value={domain}
                onChange={(e) => setDomain(e.target.value)}
                placeholder="rmm.example.com"
                autoComplete="off"
                spellCheck={false}
              />
              <span className="hint">
                First create a DNS <span className="mono">A</span> record for this
                name pointing to{" "}
                {data?.public_ip ? (
                  <>
                    <span className="mono">{data.public_ip}</span>{" "}
                    <CopyButton text={data.public_ip} label="Copy IP" />
                  </>
                ) : (
                  "this server's public IP"
                )}
                , and allow inbound TCP 80 and 443 (Azure: Network Security
                Group). Leave empty to serve plain HTTP only.
              </span>
            </label>
            <div className="form-actions">
              <button type="submit" className="primary" disabled={saveMut.isPending || !dirty}>
                {saveMut.isPending ? "Saving…" : savedDomain && !domain.trim() ? "Remove domain" : "Save domain"}
              </button>
              {savedDomain && !dirty && (
                <button type="button" onClick={() => checkMut.mutate()} disabled={checkMut.isPending}>
                  {checkMut.isPending ? "Checking… (can take up to a minute)" : "Check status"}
                </button>
              )}
              {saved && !saveMut.isPending && <span className="badge on">saved</span>}
            </div>
          </form>
          <ErrorText error={saveMut.error ?? checkMut.error} />

          {status && <TLSChecklist status={status} />}

          {savedDomain && !dirty && (
            <>
              <label className="check-label">
                <input
                  type="checkbox"
                  checked={!!data?.force_https}
                  disabled={saveMut.isPending || (!data?.force_https && !ready)}
                  onChange={(e) => setRedirect(e.target.checked, false)}
                />
                Redirect HTTP to HTTPS
              </label>
              <label className="check-label">
                <input
                  type="checkbox"
                  checked={!!data?.hsts}
                  disabled={saveMut.isPending || !data?.force_https}
                  onChange={(e) => setRedirect(true, e.target.checked)}
                />
                HSTS — browsers refuse plain HTTP for this domain for a year
              </label>
              {!data?.force_https && !ready && (
                <p className="hint" style={{ margin: 0 }}>
                  The redirect can be switched on once the status check shows an
                  active certificate.
                </p>
              )}
              {ready && !onHttpsHere && (
                <p style={{ margin: 0 }}>
                  <a className="btn primary" href={`https://${savedDomain}${window.location.pathname}`}>
                    Open https://{savedDomain}
                  </a>{" "}
                  <span className="hint">
                    Sign in there once; new agent install commands then use HTTPS.
                  </span>
                </p>
              )}
            </>
          )}
        </div>
      )}
    </SettingsSection>
  );
}

function TLSChecklist({ status }: { status: api.PlatformTLSStatus }) {
  const cert = status.certificate;
  return (
    <ul className="tls-checklist">
      <li>
        <span className={status.dns.ok ? "badge on" : "badge off"}>{status.dns.ok ? "ok" : "check"}</span>{" "}
        DNS: {status.dns.ok ? (
          <>
            <span className="mono">{status.domain}</span> →{" "}
            <span className="mono">{(status.dns.addresses ?? []).join(", ")}</span>
          </>
        ) : (
          status.dns.error ?? "not resolving to this server"
        )}
      </li>
      <li>
        <span className={cert.ok ? "badge on" : status.dns.ok ? "badge off" : "badge"}>
          {cert.ok ? "ok" : status.dns.ok ? "check" : "waiting"}
        </span>{" "}
        Certificate:{" "}
        {cert.ok && cert.cert ? (
          <>
            {cert.cert.issuer}, valid until {new Date(cert.cert.not_after).toLocaleDateString()}
          </>
        ) : status.dns.ok ? (
          cert.error ?? "not issued yet"
        ) : (
          "requested once DNS points here"
        )}
      </li>
    </ul>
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
  const [saved, setSaved] = useState(false);

  // Hydrate the form once settings load.
  useEffect(() => {
    if (data) {
      setEnabled(data.enabled);
      setProvider(data.provider);
      setModel(data.model);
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
