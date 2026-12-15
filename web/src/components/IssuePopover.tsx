import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import * as api from "../api/client";
import { useAuth } from "../auth";
import { describeIssue, IssueAction, issueAction } from "./askAI";
import { ErrorText, Modal } from "./ui";
import { OSUpdateDialog, RebootDialog } from "./OSUpdate";
import { KnowledgeBox, RuleKnowledge } from "./packs";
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
  // Pack alerts and health-tree rules carry knowledge: what to do.
  const [knowledgeOf] = useState(() => {
    const alertId = el.closest<HTMLElement>("[data-alert-id]")?.dataset.alertId;
    if (alertId) return { alertId };
    const rule = el.closest<HTMLElement>("[data-pack-rule]")?.dataset.packRule;
    if (rule && rule.includes("/")) {
      const i = rule.lastIndexOf("/");
      return { packId: rule.slice(0, i), ruleId: rule.slice(i + 1) };
    }
    return null;
  });
  const [showKnowledge, setShowKnowledge] = useState(false);
  const [dialog, setDialog] = useState<IssueAction | null>(null);
  const [pos, setPos] = useState<{ left: number; top?: number; bottom?: number }>({ left: -9999, top: 0 });

  // Below the tag, or above it when there is no room; inside the window.
  // Recomputed when the popover's height changes (knowledge opened/loaded);
  // the height is capped to the room on the chosen side, scrolling inside.
  const [maxH, setMaxH] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    const place = () => {
      const r = el.getBoundingClientRect();
      const h = ref.current?.scrollHeight ?? 240;
      const left = Math.max(8, Math.min(r.left, window.innerWidth - WIDTH - 8));
      const below = window.innerHeight - 8 - (r.bottom + 6);
      const above = r.top - 6 - 8;
      if (h > below && above > below) {
        setPos((p) => (p.left === left && p.bottom === window.innerHeight - r.top + 6 ? p : { left, bottom: window.innerHeight - r.top + 6 }));
        setMaxH(above);
      } else {
        const top = Math.max(8, Math.min(r.bottom + 6, window.innerHeight - h - 8));
        setPos((p) => (p.left === left && p.top === top ? p : { left, top }));
        setMaxH(window.innerHeight - 8 - top);
      }
    };
    place();
    const ro = new ResizeObserver(() => place());
    if (ref.current?.firstElementChild) {
      for (const c of Array.from(ref.current.children)) ro.observe(c);
    }
    return () => ro.disconnect();
  }, [el, showKnowledge]);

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
      style={{ width: WIDTH, left: pos.left, top: pos.top, bottom: pos.bottom, maxHeight: maxH }}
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
      {knowledgeOf && can("alerts.read") && (
        <div className="issue-popover-knowledge">
          <button type="button" className="link-btn" aria-expanded={showKnowledge} onClick={() => setShowKnowledge((s) => !s)}>
            {showKnowledge ? "Hide what to do" : "What to do"}
          </button>
          {showKnowledge &&
            ("alertId" in knowledgeOf ? (
              <PopoverAlertKnowledge alertId={knowledgeOf.alertId!} />
            ) : (
              <RuleKnowledge packId={knowledgeOf.packId!} ruleId={knowledgeOf.ruleId!} />
            ))}
        </div>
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

function PopoverAlertKnowledge({ alertId }: { alertId: string }) {
  const q = useQuery({
    queryKey: ["alert-knowledge", alertId],
    queryFn: () => api.getAlertKnowledge(alertId),
    staleTime: 5 * 60_000,
  });
  if (q.isLoading) return <p className="muted">Loading…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  return <KnowledgeBox markdown={q.data!.knowledge} />;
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
