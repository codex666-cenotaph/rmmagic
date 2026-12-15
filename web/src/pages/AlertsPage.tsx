import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { ErrorText, PageHeader, fmtRelative, IconActions, IconButton, Modal } from "../components/ui";
import { BookIcon, CheckIcon } from "../components/icons";
import { AlertKnowledge, AlertRuleCell, alertAIContext } from "../components/packs";

export function AlertsPage() {
  const { can } = useAuth();
  const canManage = can("alerts.manage");
  const [status, setStatus] = useState<"" | "firing" | "resolved">("");
  const qc = useQueryClient();

  const alerts = useQuery({
    queryKey: ["alerts", status],
    queryFn: () => api.listAlerts({ status: status || undefined, limit: 200 }),
    refetchInterval: 30_000,
  });

  const ackMut = useMutation({
    mutationFn: (id: string) => api.ackAlert(id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["alerts"] }),
  });

  const rows = alerts.data?.alerts ?? [];

  return (
    <div>
      <PageHeader
        title="Alerts"
        description="Alerts raised by the rules of your monitoring packs. Each rule comes with knowledge: what the alert means and what to do."
      />

      <div className="toolbar">
        <div className="tabs segmented">
          {(["", "firing", "resolved"] as const).map((s) => (
            <button
              key={s || "all"}
              type="button"
              className={status === s ? "tab active" : "tab"}
              onClick={() => setStatus(s)}
            >
              {s === "" ? "All" : s.charAt(0).toUpperCase() + s.slice(1)}
            </button>
          ))}
        </div>
      </div>

      <ErrorText error={alerts.error} />
      {alerts.isLoading && <p>Loading…</p>}

      {!alerts.isLoading && rows.length === 0 && (
        <p className="muted">No alerts{status ? ` with status "${status}"` : ""}.</p>
      )}

      {rows.length > 0 && (
        <div className="card">
          <table className="data-table">
            <thead>
              <tr>
                <th>Device</th>
                <th>Rule</th>
                <th>Severity</th>
                <th>Message</th>
                <th>Status</th>
                <th>Fired</th>
                <th>Resolved</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {rows.map((a) => (
                <tr key={a.id} data-alert-id={a.id} data-ai-context={alertAIContext(a)}>
                  <td>
                    <Link to={`/devices/${a.device_id}`}>{a.hostname}</Link>
                  </td>
                  <td>
                    <AlertRuleCell alert={a} />
                  </td>
                  <td>
                    <span className={a.severity === "critical" ? "badge badge-error" : "badge badge-warn"}>
                      {a.severity}
                    </span>
                  </td>
                  <td>{a.message}</td>
                  <td>
                    <span className={a.status === "firing" ? "badge badge-error" : "badge badge-ok"}>{a.status}</span>
                  </td>
                  <td className="muted">{fmtRelative(a.fired_at)}</td>
                  <td className="muted">{a.resolved_at ? fmtRelative(a.resolved_at) : "—"}</td>
                  <td>
                    <IconActions>
                      <AlertKnowledgeButton alert={a} />
                      {canManage && a.status === "firing" && !a.acked_at && (
                        <IconButton
                          label="Acknowledge"
                          name={a.hostname}
                          icon={<CheckIcon />}
                          tone="primary"
                          disabled={ackMut.isPending}
                          onClick={() => ackMut.mutate(a.id)}
                        />
                      )}
                      {a.acked_at && (
                        <span className="muted" title={`Acked ${fmtRelative(a.acked_at)}`}>
                          Acked
                        </span>
                      )}
                    </IconActions>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

/** Row action: the knowledge of the alert's rule in a dialog, with Ask AI. */
export function AlertKnowledgeButton({ alert }: { alert: api.Alert }) {
  const [open, setOpen] = useState(false);
  const title = alert.pack_id ? `${alert.rule_name ?? alert.rule_id} — ${alert.hostname}` : `Alert on ${alert.hostname}`;
  return (
    <>
      <IconButton label="What to do" name={alert.hostname} icon={<BookIcon />} onClick={() => setOpen(true)} />
      {open && (
        <Modal title={title} onClose={() => setOpen(false)}>
          <div className="knowledge-dialog" data-ai="off">
            <p>
              <span className={alert.severity === "critical" ? "badge badge-crit" : "badge badge-warn"}>{alert.severity}</span>{" "}
              {alert.message}
              {alert.instance && <span className="muted"> · {alert.instance}</span>}
            </p>
            <AlertKnowledge alert={alert} onAsked={() => setOpen(false)} />
          </div>
        </Modal>
      )}
    </>
  );
}
