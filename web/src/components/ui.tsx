import { ReactNode, useEffect, useState } from "react";
import { Link } from "react-router-dom";

/**
 * Standard page header: title + optional description on the left, the
 * page's primary actions on the right. Every top-level page uses this so
 * the main call-to-action is always in the same place.
 */
export function PageHeader({
  title,
  description,
  actions,
  eyebrow,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  eyebrow?: ReactNode;
}) {
  return (
    <header className="page-header">
      <div className="page-header-text">
        {eyebrow && <div className="page-eyebrow">{eyebrow}</div>}
        <h1>{title}</h1>
        {description && <p className="page-desc">{description}</p>}
      </div>
      {actions && <div className="page-actions">{actions}</div>}
    </header>
  );
}

/** Sub-section heading inside a page (h2 + optional actions). */
export function SectionHeader({
  title,
  description,
  actions,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
}) {
  return (
    <div className="section-header">
      <div>
        <h2>{title}</h2>
        {description && <p className="section-desc">{description}</p>}
      </div>
      {actions && <div className="page-actions">{actions}</div>}
    </div>
  );
}

/** Friendly empty state for lists and tables. */
export function EmptyState({
  title,
  children,
  action,
}: {
  title: ReactNode;
  children?: ReactNode;
  action?: ReactNode;
}) {
  return (
    <div className="empty-state">
      <div className="empty-state-mark" aria-hidden="true" />
      <div className="empty-state-title">{title}</div>
      {children && <div className="empty-state-text">{children}</div>}
      {action && <div className="empty-state-action">{action}</div>}
    </div>
  );
}

export function Modal({
  title,
  onClose,
  children,
  resizable = false,
}: {
  title: string;
  onClose: () => void;
  children: ReactNode;
  /** Output dialogs: drag the corner to resize, or maximize to fill the window. */
  resizable?: boolean;
}) {
  const [maximized, setMaximized] = useState(false);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  const cls = `modal${resizable ? " modal-resizable" : ""}${resizable && maximized ? " maximized" : ""}`;
  return (
    <div className="modal-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className={cls} role="dialog" aria-modal="true" aria-label={title}>
        <div className="modal-head">
          <h2>{title}</h2>
          <div className="modal-head-actions">
            {resizable && (
              <button
                type="button"
                className="icon-btn"
                onClick={() => setMaximized((m) => !m)}
                aria-label={maximized ? "Restore size" : "Maximize"}
                title={maximized ? "Restore size" : "Maximize"}
              >
                <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  {maximized ? (
                    <path d="M4 14h6v6M20 10h-6V4M14 10l7-7M3 21l7-7" />
                  ) : (
                    <path d="M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7" />
                  )}
                </svg>
              </button>
            )}
            <button type="button" className="icon-btn" onClick={onClose} aria-label="Close">
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
                <path d="M18 6 6 18M6 6l12 12" />
              </svg>
            </button>
          </div>
        </div>
        <div className="modal-body">{children}</div>
      </div>
    </div>
  );
}

export function CopyButton({ text, label = "Copy" }: { text: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      onClick={() => {
        void navigator.clipboard.writeText(text).then(() => {
          setCopied(true);
          setTimeout(() => setCopied(false), 1500);
        });
      }}
    >
      {copied ? "Copied!" : label}
    </button>
  );
}

export function ErrorText({ error }: { error: unknown }) {
  if (!error) return null;
  return (
    <p className="error">{error instanceof Error ? error.message : String(error)}</p>
  );
}

export const PAGE_SIZES = [25, 50, 100, 250] as const;

/**
 * Remembered rows-per-page for one table (localStorage), restricted to
 * PAGE_SIZES. `key` names the table, e.g. "devices".
 */
export function usePageSize(key: string, fallback: number = PAGE_SIZES[0]) {
  const storageKey = `rmm.pageSize.${key}`;
  const [size, setSize] = useState<number>(() => {
    const n = Number(localStorage.getItem(storageKey));
    return (PAGE_SIZES as readonly number[]).includes(n) ? n : fallback;
  });
  const update = (n: number) => {
    setSize(n);
    try {
      localStorage.setItem(storageKey, String(n));
    } catch {
      /* storage full or disabled: keep the in-memory choice */
    }
  };
  return [size, update] as const;
}

/**
 * Page controls for server- or client-paged lists. `page` is 0-based.
 * Pass onPageSize to show the rows-per-page pulldown; changing it should
 * also send the caller back to the first page.
 */
export function Pagination({
  page,
  pageSize,
  total,
  onPage,
  onPageSize,
  noun = "items",
}: {
  page: number;
  pageSize: number;
  total: number;
  onPage: (page: number) => void;
  onPageSize?: (size: number) => void;
  noun?: string;
}) {
  const pages = Math.max(1, Math.ceil(total / pageSize));
  const cur = Math.min(page, pages - 1);
  const from = total ? cur * pageSize + 1 : 0;
  const to = Math.min(total, (cur + 1) * pageSize);
  const nf = new Intl.NumberFormat();
  // Hide the pulldown when even the smallest size shows everything.
  const showSizes = !!onPageSize && total > PAGE_SIZES[0];
  return (
    <nav className="pagination" aria-label="Pagination">
      <span className="pagination-range">
        {total ? `${nf.format(from)}–${nf.format(to)} of ${nf.format(total)} ${noun}` : `No ${noun}`}
        {showSizes && (
          <label className="pagination-size">
            Show
            <select value={pageSize} onChange={(e) => onPageSize!(Number(e.target.value))} aria-label="Rows per page">
              {PAGE_SIZES.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
            </select>
            per page
          </label>
        )}
      </span>
      {pages > 1 && (
        <span className="pagination-btns">
          <button type="button" onClick={() => onPage(0)} disabled={cur === 0} aria-label="First page">
            «
          </button>
          <button type="button" onClick={() => onPage(cur - 1)} disabled={cur === 0}>
            Prev
          </button>
          <span className="pagination-page">
            Page {nf.format(cur + 1)} of {nf.format(pages)}
          </span>
          <button type="button" onClick={() => onPage(cur + 1)} disabled={cur >= pages - 1}>
            Next
          </button>
          <button type="button" onClick={() => onPage(pages - 1)} disabled={cur >= pages - 1} aria-label="Last page">
            »
          </button>
        </span>
      )}
    </nav>
  );
}

export function fmtTime(iso: string | null | undefined): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  // Compact, scannable: "29 Nov, 15:39" (year added when not this year).
  const sameYear = d.getFullYear() === new Date().getFullYear();
  return d.toLocaleString(undefined, {
    day: "numeric",
    month: "short",
    ...(sameYear ? {} : { year: "numeric" }),
    hour: "2-digit",
    minute: "2-digit",
  });
}

export function fmtRelative(iso: string | null | undefined): string {
  if (!iso) return "never";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec < 5) return "just now";
  if (diffSec < 60) return `${diffSec}s ago`;
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)}m ago`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)}h ago`;
  return `${Math.floor(diffSec / 86400)}d ago`;
}

export function fmtBytes(n: number): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i += 1;
  }
  return `${i === 0 ? Math.round(v) : v >= 10 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

// Build versions (see docs/RELEASING.md and shared/version/compare.go):
// 0.1.1, 0.1.1-beta.2, 0.1.1-nightly.20261213[.2], 0.1.1-dev-57-gabc1234,
// each optionally followed by git-describe "-N-g<hash>" and "-dirty".
const BUILD_VERSION =
  /^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-(dev|alpha|nightly|beta|rc)((?:\.\d+)*))?(?:-(\d+)-g[0-9a-f]+)?(?:-dirty)?$/;
const STAGE_RANK: Record<string, number> = { dev: 0, alpha: 1, nightly: 2, beta: 3, rc: 4, "": 5 };

function buildVersionKey(v: string): number[] | null {
  const m = BUILD_VERSION.exec(v);
  if (!m) return null;
  const pre = (m[5] ?? "").split(".").filter(Boolean).map(Number);
  // Pre-release numbers padded with -1 so "nightly.20261213.2" sorts after
  // "nightly.20261213" but before "nightly.20261214".
  while (pre.length < 4) pre.push(-1);
  // core, stage, pre-release numbers, commits since the tag.
  return [Number(m[1]), Number(m[2]), Number(m[3] ?? 0), STAGE_RANK[m[4] ?? ""],
    ...pre, Number(m[6] ?? 0)];
}

// Compare version strings; returns >0 if a is newer. Build versions follow
// shared/version (nightly < beta < release for one X.Y.Z); anything else is
// compared as dotted numbers ("1.4.2").
export function compareVersions(a: string, b: string): number {
  const ka = buildVersionKey(a);
  const kb = buildVersionKey(b);
  if (ka && kb && ka.length === kb.length) {
    for (let i = 0; i < ka.length; i++) {
      if (ka[i] !== kb[i]) return ka[i] - kb[i];
    }
    return 0;
  }
  const pa = a.split(/[.\-+]/);
  const pb = b.split(/[.\-+]/);
  const n = Math.max(pa.length, pb.length);
  for (let i = 0; i < n; i++) {
    const x = parseInt(pa[i] ?? "0", 10) || 0;
    const y = parseInt(pb[i] ?? "0", 10) || 0;
    if (x !== y) return x - y;
  }
  return 0;
}

export function DeviceStatusBadge({
  status,
  online,
}: {
  status: "active" | "decommissioned";
  online: boolean;
}) {
  if (status === "decommissioned")
    return <span className="badge off">decommissioned</span>;
  return (
    <span className={`badge ${online ? "on" : ""}`}>
      {online ? "online" : "offline"}
    </span>
  );
}

const HEALTH_LABEL: Record<string, string> = {
  healthy: "healthy",
  warning: "warning",
  critical: "critical",
  unknown: "unknown",
};

// HealthBadge renders a device's overall health: the worst of its
// monitoring-pack health tree and its script health checks. "unknown"
// means nothing has reported current data for the device yet. A
// warning whose only cause is a pending reboot reads "pending reboot".
export function HealthBadge({ status, reason }: { status: string; reason?: string }) {
  const cls =
    status === "healthy"
      ? "badge-ok"
      : status === "warning"
        ? "badge-warn"
        : status === "critical"
          ? "badge-crit"
          : "";
  const label =
    status === "warning" && reason === "pending_reboot" ? "pending reboot" : (HEALTH_LABEL[status] ?? status);
  return <span className={`badge ${cls}`}>{label}</span>;
}

type IconActionProps = {
  /** What the action does; the tooltip and accessible name. */
  label: string;
  /** The object it acts on, appended to the accessible name ("Delete Acme"). */
  name?: string;
  icon: ReactNode;
  tone?: "primary" | "danger";
  /** Tooltip override, e.g. why the action is disabled. */
  title?: string;
};

/** An icon-only row/card action with a tooltip. Group them in <IconActions>. */
export function IconButton({
  label,
  name,
  icon,
  tone,
  title,
  onClick,
  disabled,
}: IconActionProps & { onClick: () => void; disabled?: boolean }) {
  return (
    <button
      type="button"
      className={`icon-btn${tone ? ` icon-${tone}` : ""}`}
      title={title ?? label}
      aria-label={name ? `${label} ${name}` : label}
      onClick={onClick}
      disabled={disabled}
    >
      {icon}
    </button>
  );
}

/** IconButton that navigates. */
export function IconLink({ label, name, icon, tone, title, to }: IconActionProps & { to: string }) {
  return (
    <Link
      to={to}
      className={`icon-btn${tone ? ` icon-${tone}` : ""}`}
      title={title ?? label}
      aria-label={name ? `${label} ${name}` : label}
    >
      {icon}
    </Link>
  );
}

/** A row of icon actions, right-aligned in card headers. */
export function IconActions({ children }: { children: ReactNode }) {
  return <span className="icon-actions">{children}</span>;
}
