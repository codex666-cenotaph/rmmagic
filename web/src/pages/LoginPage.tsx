import { FormEvent, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { login, mfaVerify } from "../api/client";
import { ErrorText } from "../components/ui";
import { ZapIcon } from "../components/icons";

export function LoginPage() {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [step, setStep] = useState<"credentials" | "mfa">("credentials");
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const navigate = useNavigate();
  const qc = useQueryClient();

  async function finishLogin() {
    await qc.invalidateQueries({ queryKey: ["me"] });
    navigate("/dashboard", { replace: true });
  }

  async function onSubmitCredentials(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      const res = await login(email, password);
      if (res.mfa_required) {
        setStep("mfa");
      } else {
        await finishLogin();
      }
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  async function onSubmitMfa(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      await mfaVerify(code.trim());
      await finishLogin();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="login-page">
      <aside className="login-hero" aria-hidden="true">
        <div className="login-brand">
          <span className="brand-mark">
            <ZapIcon size={15} />
          </span>
          rmmagic
        </div>
        <div className="login-pitch">
          <h2>Every endpoint, one calm console.</h2>
          <p>Monitor, patch and automate your customers' fleets — with alerts that only fire when they matter.</p>
          <ul className="login-points">
            <li>Live health across every customer and site</li>
            <li>Scripts, schedules and app deployment</li>
            <li>Signed agent updates with staged rollouts</li>
          </ul>
        </div>
        <div className="login-foot">Remote monitoring &amp; management</div>
      </aside>
      <section className="login-panel">
        <div className="login-wrap">
          <div className="login-mobile-brand">
            <span className="brand-mark">
              <ZapIcon size={15} />
            </span>
            rmmagic
          </div>
          <h1>{step === "credentials" ? "Sign in" : "Verify it's you"}</h1>
          <p className="login-sub">
            {step === "credentials"
              ? "Welcome back. Sign in to your workspace."
              : "Two-factor authentication is enabled on this account."}
          </p>
          {step === "credentials" ? (
            <form id="login-form" method="post" action="/login" onSubmit={onSubmitCredentials}>
              {/* name/id/method let password managers recognise a login form:
                  Android autofill services (Keeper, ...) see only the fields'
                  attributes, and several rely on name and id, not just
                  autocomplete. type="text" + inputMode="email" keeps the email
                  keyboard while matching managers that skip type="email". */}
              <label htmlFor="username">
                Email
                <input
                  id="username"
                  name="username"
                  type="text"
                  inputMode="email"
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                  autoComplete="username"
                  required
                />
              </label>
              <label htmlFor="password">
                Password
                <input
                  id="password"
                  name="password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  autoComplete="current-password"
                  required
                />
              </label>
              <ErrorText error={error} />
              <button type="submit" className="primary" disabled={busy}>
                {busy ? "Signing in…" : "Sign in"}
              </button>
            </form>
          ) : (
            <form id="mfa-form" method="post" action="/login" onSubmit={onSubmitMfa}>
              <label htmlFor="one-time-code">
                6-digit code or recovery code
                <input
                  id="one-time-code"
                  name="one-time-code"
                  autoCapitalize="none"
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                  autoComplete="one-time-code"
                  autoFocus
                  required
                />
              </label>
              <ErrorText error={error} />
              <button type="submit" className="primary" disabled={busy}>
                {busy ? "Verifying…" : "Verify"}
              </button>
              <button
                type="button"
                className="link"
                onClick={() => {
                  setStep("credentials");
                  setCode("");
                  setError(null);
                }}
              >
                Back to sign in
              </button>
            </form>
          )}
        </div>
      </section>
    </main>
  );
}
