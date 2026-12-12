import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { describeIssue, IssueAction, issueAction } from "./askAI";
import { ErrorText, Modal } from "./ui";
import { OSUpdateDialog, RebootDialog } from "./OSUpdate";
import { UpgradeDialog } from "../pages/UpdatesPage";

const WIDTH = 380;

// What an update tag's button does, and whether the user may do it.
function actionLabel(a: IssueAction): string {
  switch (a.kind) {
    case "os":
      return "Install updates…";
    case "reboot":
      return "Restart…";
    case "agent":
      return "Update agent…";
    case "tenant":
      return "Upgrade tenant…";
  }
}

function actionPerm(a: IssueAction): string {
  switch (a.kind) {
    case "os":
    case "reboot":
      return "osupdates.install";
    case "agent":
      return "agent.update";
    case "tenant":
      return "cloud.manage";
  }
}

/**
 * IssuePopover: what a clicked red/yellow status tag means, next to the
 * tag. Update tags (data-issue-action) get a button that opens the
 * matching install dialog; every tag can be handed to the assistant.
 */
export function IssuePopover({
  el,
  onClose,
  onAsk,
}: {
  el: HTMLElement;
  onClose: () => void;
  onAsk: (el: HTMLElement) => void;
}) {
  const { can } = useAuth();
  const ref = useRef<HTMLDivElement>(null);
  const [info] = useState(() => describeIssue(el));
  const [action] = useState(() => issueAction(el));
  const [dialog, setDialog] = useState<IssueAction | null>(null);
  const [pos, setPos] = useState<{ left: number; top?: number; bottom?: number }>({ left: -9999, top: 0 });

  // Below the tag, or above it when there is no room; inside the window.
  useLayoutEffect(() => {
    const r = el.getBoundingClientRect();
    const h = ref.current?.offsetHeight ?? 240;
    const left = Math.max(8, Math.min(r.left, window.innerWidth - WIDTH - 8));
    if (r.bottom + 6 + h > window.innerHeight - 8 && r.top - 6 - h > 8) {
      setPos({ left, bottom: window.innerHeight - r.top + 6 });
    } else {
      setPos({ left, top: Math.min(r.bottom + 6, window.innerHeight - h - 8) });
    }
  }, [el]);

  useEffect(() => {
    if (dialog) return;
    const onDown = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node) && !el.contains(e.target as Node)) onClose();
    };
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    const onScroll = (e: Event) => {
      if (!ref.current?.contains(e.target as Node)) onClose();
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    window.addEventListener("scroll", onScroll, true);
    window.addEventListener("resize", onClose);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("scroll", onScroll, true);
      window.removeEventListener("resize", onClose);
    };
  }, [dialog, el, onClose]);

  useEffect(() => {
    ref.current?.querySelector<HTMLButtonElement>("button.primary, button")?.focus();
  }, []);

  if (dialog) {
    return createPortal(<IssueActionDialog action={dialog} onClose={onClose} />, document.body);
  }

  const canAct = !!action && can(actionPerm(action));
  const kind = action ? "Update available" : info.severity === "failure" ? "Problem" : "Warning";
  return createPortal(
    <div
      ref={ref}
      className={`issue-popover ${action ? "is-update" : `is-${info.severity}`}`}
      role="dialog"
      aria-label={`${kind}: ${info.label}`}
      data-ai="off"
      style={{ width: WIDTH, left: pos.left, top: pos.top, bottom: pos.bottom }}
    >
      <div className="issue-popover-head">
        <span className="issue-popover-kind">{kind}</span>
        <span className="issue-popover-label">{info.label}</span>
      </div>
      {info.detail && <p className="issue-popover-detail">{info.detail}</p>}
      {info.facts.length > 0 && (
        <ul className="issue-popover-facts">
          {info.facts.slice(0, 8).map((f, i) => (
            <li key={i}>{f}</li>
          ))}
        </ul>
      )}
      {info.where && <div className="issue-popover-where">{info.where}</div>}
      {action && !canAct && (
        <p className="muted issue-popover-note">You don't have permission to install this.</p>
      )}
      <div className="issue-popover-actions">
        {action && canAct && (
          <button type="button" className="primary" onClick={() => setDialog(action)}>
            {actionLabel(action)}
          </button>
        )}
        <button
          type="button"
          className={action && canAct ? "" : "primary"}
          onClick={() => {
            onAsk(el);
            onClose();
          }}
        >
          ✦ Ask AI
        </button>
        <button type="button" className="link-btn" onClick={onClose}>
          Close
        </button>
      </div>
    </div>,
    document.body,
  );
}

function IssueActionDialog({ action, onClose }: { action: IssueAction; onClose: () => void }) {
  switch (action.kind) {
    case "os":
      return <OSUpdateDialog devices={[action.device]} onClose={onClose} />;
    case "reboot":
      return <RebootDialog devices={[action.device]} rebootPending onClose={onClose} />;
    case "agent":
      return <UpgradeDialog devices={[action.device as api.Device]} onClose={onClose} />;
    case "tenant":
      return <TenantUpgradeDialog tenant={action.tenant} onClose={onClose} />;
  }
}

/** Moves a CloudManager tenant to its template's current version. */
function TenantUpgradeDialog({ tenant, onClose }: { tenant: { id: string; name: string }; onClose: () => void }) {
  const qc = useQueryClient();
  const mut = useMutation({
    mutationFn: () => api.cloudTenantAction(tenant.id, "upgrade"),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["cloud-tenants"] }),
  });
  return (
    <Modal title={`Upgrade ${tenant.name}`} onClose={onClose}>
      {mut.isSuccess ? (
        <div style={{ display: "grid", gap: 12 }}>
          <p>The upgrade is queued. The tenant shows its progress in the tenant list.</p>
          {mut.data?.warning && <div className="warning">{mut.data.warning}</div>}
          <div className="row-actions">
            <button type="button" className="primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      ) : (
        <div style={{ display: "grid", gap: 12 }}>
          <p>
            The tenant's template changed since it was deployed. Upgrading redeploys the stack with the template's
            current version: its new images, settings and ports. Data stays in place; the stack restarts.
          </p>
          <p className="muted">Consider a backup first if this tenant has none recently.</p>
          <ErrorText error={mut.error} />
          <div className="row-actions">
            <button type="button" className="primary" disabled={mut.isPending} onClick={() => mut.mutate()}>
              {mut.isPending ? "Queuing…" : "Upgrade"}
            </button>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}
