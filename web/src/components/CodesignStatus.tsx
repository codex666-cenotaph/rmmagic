import { useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { CopyButton, fmtTime } from "./ui";

const DAY = 86_400_000;
const EXPIRY_WARN_DAYS = 30;

const ARCH_LABEL: Record<string, string> = { amd64: "x64", arm64: "ARM64", "386": "x86" };

function fmtDate(iso: string) {
  return new Date(iso).toLocaleDateString(undefined, {
    day: "numeric",
    month: "short",
    year: "numeric",
  });
}

const STATUS: Record<api.CodesignRelease["status"], { label: string; cls: string }> = {
  signed: { label: "Signed", cls: "badge badge-ok" },
  unsigned: { label: "Unsigned", cls: "badge badge-warn" },
  invalid: { label: "Invalid signature", cls: "badge badge-error" },
  external: { label: "Externally hosted", cls: "badge" },
  error: { label: "Can't inspect", cls: "badge badge-error" },
};

/**
 * Read-only Authenticode status of the Windows agent installers this server
 * hands out. Signing is configured on the server host (deploy.sh
 * --setup-codesign); the dashboard never stores or shows credentials.
 */
export function CodesignStatus() {
  const q = useQuery({
    queryKey: ["codesign"],
    queryFn: api.getCodesignStatus,
    staleTime: 60_000,
  });

  if (q.isLoading) return <p className="muted">Checking the Windows agent signature…</p>;
  if (q.error)
    return <p className="error">Couldn't load signing status: {(q.error as Error).message}</p>;

  const releases = q.data?.releases ?? [];
  if (releases.length === 0) {
    return (
      <p className="muted" style={{ margin: 0 }}>
        No Windows agent is registered yet. Deploy with <code>./deploy.sh --build</code> to
        have the server build and register one.
      </p>
    );
  }

  return (
    <div className="codesign">
      {releases.map((r) => (
        <CodesignRelease key={r.release_id} r={r} />
      ))}
      <p className="codesign-foot">
        Signing uses the certificate in Azure Key Vault and is configured on the server host
        with <code>./deploy.sh --setup-codesign</code>. Credentials are never stored in or
        shown by the dashboard.
      </p>
    </div>
  );
}

function CodesignRelease({ r }: { r: api.CodesignRelease }) {
  const st = STATUS[r.status];
  const ac = r.authenticode;
  const signer = ac?.signer;
  const now = Date.now();
  const daysLeft = signer ? Math.floor((new Date(signer.not_after).getTime() - now) / DAY) : 0;
  const expired = signer ? daysLeft < 0 : false;
  const ts = ac?.timestamp;
  const timestamped = !!ts && ts.matches;
  const issuer = ac?.chain && ac.chain.length > 1 ? ac.chain[1].common_name : undefined;

  return (
    <div className="codesign-item">
      <div className="codesign-head">
        <div>
          <div className="codesign-title">
            Windows {ARCH_LABEL[r.arch] ?? r.arch} agent
            <span className="muted mono"> v{r.version}</span>
          </div>
          <div className="codesign-sub">
            {r.channel} channel · registered {fmtTime(r.created_at)}
          </div>
        </div>
        <span className={st.cls}>{st.label}</span>
      </div>

      {r.status === "unsigned" && (
        <div className="warning">
          This installer isn't code-signed, so Windows SmartScreen will warn when it's run.
          Configure signing on the server with <code>./deploy.sh --setup-codesign</code> and
          redeploy.
        </div>
      )}
      {(r.status === "invalid" || r.status === "error" || r.status === "external") && r.error && (
        <div className={r.status === "external" ? "codesign-note" : "warning"}>{r.error}</div>
      )}

      {signer && (
        <>
          {expired ? (
            <div className={timestamped ? "warning" : "codesign-alert"}>
              The signing certificate expired on {fmtDate(signer.not_after)}.{" "}
              {timestamped
                ? "This installer stays valid because it's timestamped, but new builds can't be signed until the certificate is renewed."
                : "This installer isn't timestamped, so Windows no longer trusts its signature."}
            </div>
          ) : (
            daysLeft <= EXPIRY_WARN_DAYS && (
              <div className="warning">
                The signing certificate expires in {daysLeft} day{daysLeft === 1 ? "" : "s"} (
                {fmtDate(signer.not_after)}). Renew it in Azure Key Vault before then.
              </div>
            )
          )}

          <dl className="meta-grid codesign-grid">
            <div>
              <dt>Signed by</dt>
              <dd>
                {signer.common_name}
                {signer.organization && signer.organization !== signer.common_name && (
                  <span className="muted"> · {signer.organization}</span>
                )}
              </dd>
            </div>
            <div>
              <dt>Issued by</dt>
              <dd>{issuer ?? signer.issuer}</dd>
            </div>
            <div>
              <dt>Valid until</dt>
              <dd className={expired ? "text-error" : daysLeft <= EXPIRY_WARN_DAYS ? "text-warn" : ""}>
                {fmtDate(signer.not_after)}
                {!expired && <span className="muted"> · {daysLeft} days left</span>}
              </dd>
            </div>
            <div>
              <dt>Timestamp</dt>
              <dd>
                {ts ? (
                  <>
                    {fmtTime(ts.time)}
                    {ts.authority && <span className="muted"> · {ts.authority}</span>}
                    {!ts.matches && <span className="text-error"> · doesn't match signature</span>}
                  </>
                ) : (
                  <span className="text-warn">Not timestamped</span>
                )}
              </dd>
            </div>
            <div>
              <dt>Integrity</dt>
              <dd className={ac?.integrity_ok ? "text-ok" : "text-error"}>
                {ac?.integrity_ok ? "Unmodified since signing" : ac?.integrity_error}
              </dd>
            </div>
            <div>
              <dt>Digest</dt>
              <dd>{ac?.digest_algorithm ?? "—"}</dd>
            </div>
          </dl>

          <div className="codesign-thumb">
            <span className="codesign-thumb-label">Thumbprint</span>
            <span className="mono">{signer.thumbprint}</span>
            <CopyButton text={signer.thumbprint} label="Copy" />
          </div>

          {ac?.chain && ac.chain.length > 0 && (
            <div className="codesign-chain" aria-label="Certificate chain">
              <div className="codesign-chain-title">Certificate chain in the signature</div>
              {[...ac.chain].reverse().map((c, i) => (
                <div className="codesign-chain-row" key={c.thumbprint} style={{ paddingLeft: i * 18 }}>
                  {i > 0 && <span className="codesign-chain-arrow" aria-hidden="true">↳</span>}
                  <div>
                    <div className="codesign-chain-name">{c.subject}</div>
                    <div className="codesign-chain-meta mono">
                      {c.thumbprint} · valid to {fmtDate(c.not_after)}
                    </div>
                  </div>
                </div>
              ))}
            </div>
          )}
        </>
      )}
    </div>
  );
}
