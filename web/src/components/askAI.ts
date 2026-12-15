import { createContext, useContext } from "react";

// Red (failure) and yellow (warning) status tags: clicking one opens a
// popup (components/IssuePopover) with what the tag means and, for update
// tags, a button that installs the update; from there the assistant can be
// asked about it with a prompt describing the issue.
//
// One document-level handler covers every tag, so pages need no wiring.
// The prompt is built from what is on screen around the tag: its text and
// tooltip (which often holds the raw error), the table row it sits in with
// the column names, the section and page it is on. Any ancestor (or the
// tag itself) can add facts the screen doesn't show, such as ids the
// assistant can look up, with a data-ai-context attribute. data-ai="off"
// opts an element and its children out.

// Red and yellow status tags. .badge.off is the red "failed/disabled"
// variant; [data-ai-issue] marks custom tags (value "failure"|"warning").
export const ISSUE_SELECTOR =
  ".badge-crit, .badge-error, .badge-warn, .badge.off, [data-ai-issue]";

const HINT = "Click for details";
const UPDATE_HINT = "Click to install";
const MAX_CELL = 240;
const MAX_BLOCK = 700;

function clean(s: string | null | undefined, max = MAX_CELL): string {
  const t = (s ?? "").replace(/\s+/g, " ").trim();
  return t.length > max ? t.slice(0, max - 1) + "…" : t;
}

// text is what el shows, with its lines (nested blocks) kept apart.
function text(el: Element | null | undefined, max = MAX_CELL): string {
  if (!el) return "";
  const raw = el instanceof HTMLElement ? el.innerText : el.textContent;
  return clean(
    (raw ?? "")
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean)
      .join(" · "),
    max,
  );
}

// isIssueTag reports whether el is a tag this feature handles.
export function isIssueTag(el: Element): el is HTMLElement {
  return (
    el instanceof HTMLElement &&
    el.matches(ISSUE_SELECTOR) &&
    !el.closest('[data-ai="off"], .assistant-panel, button, input, select, textarea, label')
  );
}

export function issueSeverity(el: HTMLElement): "failure" | "warning" {
  const explicit = el.getAttribute("data-ai-issue");
  if (explicit === "warning" || explicit === "failure") return explicit;
  return el.classList.contains("badge-warn") ? "warning" : "failure";
}

// The tooltip without the hint markIssueTags adds to it.
function tooltip(el: HTMLElement): string {
  const t = el.getAttribute("title") ?? "";
  for (const h of [HINT, UPDATE_HINT]) {
    if (t === h) return "";
    if (t.endsWith(`\n\n${h}`)) return t.slice(0, -h.length - 2);
  }
  return t;
}

// What an update tag installs, from its data-issue-action attribute (JSON).
// Pages set it on tags that have a fix the user can start right away.
export type IssueAction =
  | { kind: "os"; device: { id: string; hostname: string; os: string; online?: boolean } }
  | { kind: "reboot"; device: { id: string; hostname: string; os: string; online: boolean } }
  | { kind: "agent"; device: { id: string; hostname: string; os: string; arch: string; agent_version: string }; version?: string }
  | { kind: "tenant"; tenant: { id: string; name: string } };

export function issueAction(el: HTMLElement): IssueAction | null {
  const raw = el.getAttribute("data-issue-action");
  if (!raw) return null;
  try {
    const a = JSON.parse(raw) as IssueAction;
    return a && typeof a.kind === "string" ? a : null;
  } catch {
    return null;
  }
}

/** issueActionAttr is the attribute value for a tag's install action. */
export const issueActionAttr = (a: IssueAction) => JSON.stringify(a);

export interface IssueInfo {
  severity: "failure" | "warning";
  label: string;
  /** The tag's tooltip: often the raw error. */
  detail: string;
  where: string;
  facts: string[];
}

// describeIssue is what the popup shows about a clicked tag.
export function describeIssue(el: HTMLElement): IssueInfo {
  const page = pageTitle();
  const section = sectionTitle(el);
  const label = text(el, 100) || "(no text)";
  const tip = clean(tooltip(el), 1000);
  return {
    severity: issueSeverity(el),
    label,
    detail: tip && tip !== label ? tip : "",
    where: `${page}${section && section !== page ? ` › ${section}` : ""}`,
    facts: el.closest("tr") ? rowFacts(el) : blockFacts(el),
  };
}

// rowFacts turns the table row around el into "Column: value" pairs.
function rowFacts(el: HTMLElement): string[] {
  const row = el.closest("tr");
  const table = row?.closest("table");
  if (!row || !table) return [];
  const headRow = table.tHead?.rows[table.tHead.rows.length - 1];
  // Column names without sort arrows.
  const heads = headRow ? Array.from(headRow.cells).map((c) => clean(c.textContent?.replace(/[▲▼↑↓]/g, ""), 60)) : [];
  const out: string[] = [];
  let col = 0;
  for (const cell of Array.from(row.cells)) {
    const head = heads[col] ?? "";
    col += cell.colSpan || 1;
    // Action columns hold only buttons: their labels aren't facts.
    if (cell.querySelector("button")) {
      const copy = cell.cloneNode(true) as HTMLElement;
      copy.querySelectorAll("button").forEach((b) => b.remove());
      if (!copy.textContent?.trim()) continue;
    }
    // Tags inside a cell read as their own word ("1.2.0 · update").
    let t = text(cell);
    if (cell.querySelector(".badge")) {
      const copy = cell.cloneNode(true) as HTMLElement;
      copy.querySelectorAll(".badge").forEach((b) => b.replaceWith(` · ${b.textContent?.trim() ?? ""}`));
      t = clean(copy.textContent).replace(/^·\s*/, "");
    }
    if (!t) continue;
    out.push(head ? `${head}: ${t}` : t);
  }
  return out;
}

// blockFacts describes el when it isn't in a table: a definition list
// entry, or the card/panel/list item around it.
function blockFacts(el: HTMLElement): string[] {
  const dd = el.closest("dd");
  if (dd) {
    let dt = dd.previousElementSibling;
    while (dt && dt.tagName !== "DT") dt = dt.previousElementSibling;
    return [`${clean(dt?.textContent, 60) || "Field"}: ${text(dd)}`];
  }
  const block = el.closest("li, .card, .panel, .ud-panel, .notice, .stat-card, section");
  const t = text(block, MAX_BLOCK);
  return t ? [t] : [];
}

function sectionTitle(el: HTMLElement): string {
  for (let n: HTMLElement | null = el; n; n = n.parentElement) {
    if (n.matches(".card, .panel, .ud-panel, section, .page-section, dialog, .modal")) {
      const h = n.querySelector("h2, h3, .card-header strong, .ud-panel-title, legend");
      const t = clean(h?.textContent, 100);
      if (t) return t;
    }
  }
  return "";
}

// explicitContext collects data-ai-context from el and its ancestors,
// innermost first.
function explicitContext(el: HTMLElement): string[] {
  const out: string[] = [];
  for (let n: HTMLElement | null = el; n; n = n.parentElement) {
    const c = n.getAttribute("data-ai-context");
    if (c && !out.includes(c)) out.push(c);
  }
  return out;
}

function pageTitle(): string {
  const h1 = document.querySelector("main h1, .page-header h1, h1");
  return clean(h1?.textContent, 100) || document.title;
}

// Ids in the URL (/devices/<uuid>, /cloud/tenants/<uuid>, ...).
function urlFacts(): string[] {
  const out: string[] = [];
  const parts = window.location.pathname.split("/").filter(Boolean);
  for (let i = 1; i < parts.length; i++) {
    if (/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(parts[i])) {
      out.push(`${parts[i - 1].replace(/s$/, "")} id ${parts[i]}`);
    }
  }
  return out;
}

// buildIssuePrompt writes the assistant prompt for a clicked tag.
export function buildIssuePrompt(el: HTMLElement): string {
  const severity = issueSeverity(el);
  const label = text(el, 100) || "(no text)";
  const page = pageTitle();
  const section = sectionTitle(el);
  const tip = clean(tooltip(el), 1000);
  const explicit = explicitContext(el);
  const facts = el.closest("tr") ? rowFacts(el) : blockFacts(el);
  const ids = urlFacts();

  const lines: string[] = [
    `Explain this ${severity} and give me the full picture: what is wrong, the underlying error, the likely cause, what it affects and how to fix it (step by step).`,
    "Look the details up with your tools first (for example the device's health checks, job output, alerts, OS update status, inventory or software) instead of guessing, and quote the actual error you find.",
    "",
    `Status tag: "${label}" (${severity === "failure" ? "red" : "yellow"})`,
  ];
  if (tip && tip !== label) lines.push(`Tag detail: ${tip}`);
  lines.push(`Where: ${page}${section && section !== page ? ` › ${section}` : ""} (${window.location.pathname})`);
  for (const c of explicit) lines.push(`Context: ${c}`);
  for (const id of ids) {
    if (!explicit.some((c) => c.includes(id.split(" ").pop()!))) lines.push(`Context: ${id}`);
  }
  if (facts.length > 0) {
    lines.push(el.closest("tr") ? "Row:" : "Shown with it:");
    for (const f of facts) lines.push(`- ${f}`);
  }
  return lines.join("\n");
}

// markIssueTags makes the issue tags under root look and act clickable:
// keyboard focus, a button role and a tooltip hint. Idempotent, and run
// again when React changes a tag's class or title.
export function markIssueTags(root: ParentNode) {
  const els: Element[] = [];
  if (root instanceof Element && root.matches(ISSUE_SELECTOR)) els.push(root);
  root.querySelectorAll?.(ISSUE_SELECTOR).forEach((e) => els.push(e));
  for (const el of els) {
    if (!isIssueTag(el)) continue;
    // Only data-* attributes React doesn't manage; styling keys off
    // data-ai-ready plus the issue classes, so a tag that turns green
    // stops looking clickable.
    if (el.dataset.aiReady !== "1") {
      el.dataset.aiReady = "1";
      el.setAttribute("role", "button");
      el.tabIndex = 0;
    }
    const hint = el.hasAttribute("data-issue-action") ? UPDATE_HINT : HINT;
    const title = el.getAttribute("title");
    if (!title?.endsWith(hint)) {
      const base = title ? tooltip(el) : "";
      el.setAttribute("title", base ? `${base}\n\n${hint}` : hint);
    }
  }
}

// AskAIContext opens the assistant with a prompt (provided by AppShell), for
// places that offer "Ask AI" outside a status tag, such as alert knowledge.
// null where no assistant is mounted.
export const AskAIContext = createContext<((prompt: string) => void) | null>(null);

export const useAskAI = () => useContext(AskAIContext);
