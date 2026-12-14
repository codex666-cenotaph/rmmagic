import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import {
  RunProposal,
  approveRunProposal,
  getRunProposal,
  rejectRunProposal,
} from "../api/client";
import { LABEL_LANG } from "./assistantLang";

// RunProposalCard shows a one-time run the assistant proposed: the exact
// script, device and parameters, with buttons to approve (run it once, as
// the signed-in user) or reject it. The script itself stays not cleared
// for AI.

const T = {
  en: {
    title: "Run this script once?",
    on: "on",
    params: "Parameters",
    note: "Runs once, as you. The script stays not cleared for AI.",
    approve: "Approve & run",
    reject: "Reject",
    working: "Starting…",
    approved: "Approved — started as job",
    viewJobs: "View jobs",
    rejected: "Rejected — nothing was run.",
    expired: "This proposal has expired. Ask the assistant to propose the run again.",
    outdated: "The script was changed after this proposal, so it can no longer be approved. Ask the assistant to propose the run again.",
    loading: "Loading proposal…",
    gone: "This proposal is no longer available.",
    showScript: "Script",
  },
  nl: {
    title: "Dit script eenmalig uitvoeren?",
    on: "op",
    params: "Parameters",
    note: "Draait één keer, als jou. Het script blijft niet vrijgegeven voor AI.",
    approve: "Akkoord, uitvoeren",
    reject: "Afwijzen",
    working: "Bezig met starten…",
    approved: "Akkoord — gestart als job",
    viewJobs: "Naar jobs",
    rejected: "Afgewezen — er is niets uitgevoerd.",
    expired: "Dit voorstel is verlopen. Vraag de assistent het opnieuw voor te stellen.",
    outdated: "Het script is na dit voorstel gewijzigd en kan daarom niet meer worden goedgekeurd. Vraag de assistent het opnieuw voor te stellen.",
    loading: "Voorstel laden…",
    gone: "Dit voorstel is niet meer beschikbaar.",
    showScript: "Script",
  },
}[LABEL_LANG];

export function RunProposalCard({
  id,
  onApproved,
}: {
  id: string;
  // Called once after this card's proposal was approved here.
  onApproved?: (p: RunProposal) => void;
}) {
  const [prop, setProp] = useState<RunProposal | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    let live = true;
    getRunProposal(id)
      .then((p) => live && setProp(p))
      .catch(() => live && setLoadError(true));
    return () => {
      live = false;
    };
  }, [id]);

  async function decide(approve: boolean) {
    if (!prop || busy) return;
    setBusy(true);
    setError("");
    try {
      const p = approve ? await approveRunProposal(prop.id) : await rejectRunProposal(prop.id);
      setProp(p);
      if (approve && p.status === "approved") onApproved?.(p);
    } catch (err) {
      setError(err instanceof Error ? err.message : "request failed");
      // Show the current state (e.g. it expired or the script changed).
      getRunProposal(prop.id).then(setProp).catch(() => undefined);
    } finally {
      setBusy(false);
    }
  }

  if (loadError) return <div className="run-proposal muted">{T.gone}</div>;
  if (!prop) return <div className="run-proposal muted">{T.loading}</div>;

  const params = Object.entries(prop.parameters ?? {});
  return (
    <div className={`run-proposal ${prop.status}`} aria-label={T.title}>
      <div className="run-proposal-title">{T.title}</div>
      <div className="run-proposal-target">
        <strong>{prop.script.name}</strong>{" "}
        <span className="muted">
          ({prop.script.language}, v{prop.script.version})
        </span>{" "}
        {T.on} <strong>{prop.device_hostname || prop.device_id}</strong>
      </div>
      {prop.reason && <div className="run-proposal-reason">{prop.reason}</div>}
      {params.length > 0 && (
        <div className="run-proposal-params">
          <span className="muted">{T.params}:</span>{" "}
          {params.map(([k, v]) => (
            <code key={k}>
              {k}={String(v)}
            </code>
          ))}
        </div>
      )}
      {prop.script.body !== undefined && (
        <details className="run-proposal-script" open={prop.status === "pending"}>
          <summary>{T.showScript}</summary>
          <pre>{prop.script.body}</pre>
        </details>
      )}
      {prop.status === "pending" && (
        <>
          <div className="run-proposal-note muted">{T.note}</div>
          <div className="run-proposal-actions">
            <button type="button" className="primary" disabled={busy} onClick={() => void decide(true)}>
              {busy ? T.working : T.approve}
            </button>
            <button type="button" disabled={busy} onClick={() => void decide(false)}>
              {T.reject}
            </button>
          </div>
        </>
      )}
      {prop.status === "approved" && (
        <div className="run-proposal-state ok">
          {T.approved} <code>{prop.job_id?.slice(0, 8)}</code> · <Link to="/jobs">{T.viewJobs}</Link>
        </div>
      )}
      {prop.status === "rejected" && <div className="run-proposal-state">{T.rejected}</div>}
      {prop.status === "expired" && <div className="run-proposal-state">{T.expired}</div>}
      {prop.status === "outdated" && <div className="run-proposal-state">{T.outdated}</div>}
      {error && <div className="error run-proposal-error">{error}</div>}
    </div>
  );
}
