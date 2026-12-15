import { useEffect, useRef, useState } from "react";
import {
  ApiError,
  AssistantConversation,
  AssistantMessage,
  AssistantProgress,
  AssistantStoredMessage,
  AssistantToolCall,
  RunProposal,
  chatAssistantStream,
  deleteAssistantConversation,
  getAssistantConversation,
  getJob,
  listAssistantConversations,
} from "../api/client";
import { fmtTime } from "./ui";
import { Markdown } from "./Markdown";
import { LABEL_LANG } from "./assistantLang";
import { RunProposalCard } from "./RunProposalCard";

// LiveTool is a tool run shown while the assistant is still working.
interface LiveTool {
  name: string;
  state: "running" | "ok" | "error";
}

interface LiveProgress {
  step: number;
  tools: LiveTool[];
  startedAt: number;
}

// Friendly descriptions of the assistant's tools, shown on the step chips
// and the progress line. The technical tool name stays available as a
// tooltip. Dutch when the browser prefers Dutch, English otherwise.
const TOOL_LABELS: Record<"en" | "nl", Record<string, string>> = {
  en: {
    list_customers: "Fetching customers",
    list_sites: "Fetching sites",
    list_devices: "Fetching devices",
    get_device: "Reading device details",
    get_device_stats: "Reading device performance",
    get_device_inventory: "Reading device inventory",
    get_device_software: "Reading installed software",
    get_device_health: "Reading device health",
    list_software: "Fetching software overview",
    set_device_tags: "Updating device tags",
    list_scripts: "Looking up scripts",
    get_script: "Reading script",
    create_script: "Publishing new script",
    update_script: "Updating script",
    dispatch_script: "Running script",
    propose_script_run: "Proposing a script run",
    list_jobs: "Fetching jobs",
    get_job: "Checking job status",
    get_job_output: "Reading job output",
    list_schedules: "Fetching schedules",
    get_schedule: "Reading schedule",
    create_schedule: "Creating schedule",
    update_schedule: "Updating schedule",
    delete_schedule: "Deleting schedule",
    list_packs: "Fetching monitoring packs",
    list_pack_assignments: "Fetching pack assignments",
    get_effective_packs: "Checking which packs apply",
    get_alert_knowledge: "Reading alert knowledge",
    create_pack_assignment: "Creating pack assignment",
    update_pack_assignment: "Updating pack assignment",
    list_alerts: "Fetching alerts",
    get_alert: "Reading alert",
    ack_alert: "Acknowledging alert",
  },
  nl: {
    list_customers: "Klanten ophalen",
    list_sites: "Sites ophalen",
    list_devices: "Devices ophalen",
    get_device: "Gegevens van device ophalen",
    get_device_stats: "Prestaties van device ophalen",
    get_device_inventory: "Inventaris van device ophalen",
    get_device_software: "Geïnstalleerde software ophalen",
    get_device_health: "Health ophalen",
    list_software: "Software-overzicht ophalen",
    set_device_tags: "Tags van device aanpassen",
    list_scripts: "Scripts opzoeken",
    get_script: "Script inlezen",
    create_script: "Nieuw script publiceren",
    update_script: "Script aanpassen",
    dispatch_script: "Script uitvoeren",
    propose_script_run: "Uitvoering voorstellen",
    list_jobs: "Jobs ophalen",
    get_job: "Status van job controleren",
    get_job_output: "Uitvoer van job ophalen",
    list_schedules: "Schedules ophalen",
    get_schedule: "Schedule inlezen",
    create_schedule: "Schedule aanmaken",
    update_schedule: "Schedule aanpassen",
    delete_schedule: "Schedule verwijderen",
    list_packs: "Monitoring packs ophalen",
    list_pack_assignments: "Pack-toewijzingen ophalen",
    get_effective_packs: "Controleren welke packs gelden",
    get_alert_knowledge: "Kennis bij alert lezen",
    create_pack_assignment: "Pack-toewijzing aanmaken",
    update_pack_assignment: "Pack-toewijzing aanpassen",
    list_alerts: "Alerts ophalen",
    get_alert: "Alert inlezen",
    ack_alert: "Alert bevestigen",
  },
};

function toolLabel(name: string): string {
  return TOOL_LABELS[LABEL_LANG][name] ?? TOOL_LABELS.en[name] ?? name.replace(/_/g, " ");
}

// collapseRuns merges consecutive identical steps into one chip with a
// count ("Script uitvoeren ×2").
function collapseRuns<T>(items: T[], key: (t: T) => string): { item: T; count: number }[] {
  const out: { item: T; count: number }[] = [];
  for (const it of items) {
    const last = out[out.length - 1];
    if (last && key(last.item) === key(it)) last.count++;
    else out.push({ item: it, count: 1 });
  }
  return out;
}

function applyProgress(p: LiveProgress, ev: AssistantProgress): LiveProgress {
  switch (ev.type) {
    case "step":
      return { ...p, step: ev.step };
    case "tool_start":
      return { ...p, tools: [...p.tools, { name: ev.name, state: "running" }] };
    case "tool_end": {
      // Mark the most recent running call of this tool as finished.
      const tools = [...p.tools];
      for (let i = tools.length - 1; i >= 0; i--) {
        if (tools[i].name === ev.name && tools[i].state === "running") {
          tools[i] = { ...tools[i], state: ev.is_error ? "error" : "ok" };
          break;
        }
      }
      return { ...p, tools };
    }
  }
}

// Turn extends a chat message with the tool calls the assistant made on
// that turn, so the UI can show what it did under the hood.
interface Turn extends AssistantMessage {
  toolCalls?: AssistantToolCall[];
}

const GREETING =
  "Hi — I'm the rmmagic assistant. Ask me about your devices, alerts, jobs, or scripts, and I can run safe actions on your behalf.";

// Remembers the open conversation across page refreshes (per browser).
// The conversation itself lives on the server.
const CONVERSATION_KEY = "rmm.assistant.conversation";

function loadConversationId(): string | null {
  try {
    return window.localStorage.getItem(CONVERSATION_KEY);
  } catch {
    return null;
  }
}

function storeConversationId(id: string | null) {
  try {
    if (id) window.localStorage.setItem(CONVERSATION_KEY, id);
    else window.localStorage.removeItem(CONVERSATION_KEY);
  } catch {
    // storage unavailable (private mode): history still works this session
  }
}

const greetingTurn = (): Turn => ({ role: "assistant", content: GREETING });

// UNANSWERED is shown under a stored message whose turn ended without a
// reply (e.g. the server restarted). The message stays in the conversation,
// so the next one is answered with it in view.
const UNANSWERED =
  "This message didn't get an answer — the assistant was interrupted (for example by a server restart). " +
  "Send it again, or just say “try again”: I still have it in this conversation.";

function turnsFrom(msgs: AssistantStoredMessage[], pending = false): Turn[] {
  const turns: Turn[] = [greetingTurn()];
  msgs.forEach((m, i) => {
    turns.push({
      role: m.role,
      content: m.content,
      toolCalls: m.tool_calls && m.tool_calls.length > 0 ? m.tool_calls : undefined,
    });
    const last = i === msgs.length - 1;
    if (m.role === "user" && (last ? !pending : msgs[i + 1].role === "user")) {
      turns.push({ role: "assistant", content: UNANSWERED });
    }
  });
  return turns;
}

// How often to check on an answer that is still being produced after a
// page refresh.
const PENDING_POLL_MS = 3000;

// After a proposed run is approved, wait (up to JOB_WAIT_MS) for its job to
// finish before asking the assistant for the result, so it can read the
// output instead of reporting "still running".
const JOB_WAIT_MS = 60_000;
const JOB_POLL_MS = 2000;
const JOB_DONE = new Set(["succeeded", "failed", "timed_out", "expired"]);

// approvedFollowUp is the message sent for the user once a proposed run
// was approved, so the assistant picks up its result.
function approvedFollowUp(p: RunProposal): string {
  return LABEL_LANG === "nl"
    ? `Akkoord gegeven: “${p.script.name}” is eenmalig uitgevoerd op ${p.device_hostname} (job ${p.job_id}). Wat is de uitkomst?`
    : `Approved: “${p.script.name}” was run once on ${p.device_hostname} (job ${p.job_id}). What is the result?`;
}

// AssistantAsk is a question to ask in a new chat as soon as the panel is
// free (e.g. "explain this failure" from a status tag). id makes each ask
// distinct.
export interface AssistantAsk {
  id: number;
  prompt: string;
}

export function Assistant({
  open,
  onClose,
  ask,
}: {
  open: boolean;
  onClose: () => void;
  ask?: AssistantAsk | null;
}) {
  const [disabled, setDisabled] = useState(false);
  const [turns, setTurns] = useState<Turn[]>([greetingTurn()]);
  const [conversationId, setConversationId] = useState<string | null>(null);
  const [input, setInput] = useState("");
  const [busy, setBusy] = useState(false);
  // pending: a reply from before a page refresh is still being produced.
  const [pending, setPending] = useState(false);
  const [progress, setProgress] = useState<LiveProgress | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [view, setView] = useState<"chat" | "history">("chat");
  const [history, setHistory] = useState<AssistantConversation[] | null>(null);
  const [historyError, setHistoryError] = useState("");
  const bodyRef = useRef<HTMLDivElement>(null);
  const abortRef = useRef<AbortController | null>(null);
  const restoredRef = useRef(false);
  const askedRef = useRef<number | null>(null);
  // A message to send for the user once the panel is free (after a
  // proposed run was approved), for the conversation it belongs to.
  const [followUp, setFollowUp] = useState<{ conv: string | null; text: string } | null>(null);
  const conversationRef = useRef<string | null>(null);
  conversationRef.current = conversationId;

  // onProposalApproved waits for the approved run's job to finish, then
  // asks the assistant for its result in the same conversation.
  async function onProposalApproved(p: RunProposal) {
    const conv = conversationRef.current;
    const deadline = Date.now() + JOB_WAIT_MS;
    while (p.job_id && Date.now() < deadline) {
      try {
        if (JOB_DONE.has((await getJob(p.job_id)).status)) break;
      } catch {
        break;
      }
      await new Promise((r) => window.setTimeout(r, JOB_POLL_MS));
    }
    if (conversationRef.current === conv) setFollowUp({ conv, text: approvedFollowUp(p) });
  }

  function selectConversation(id: string | null) {
    setConversationId(id);
    storeConversationId(id);
  }

  // loadConversation shows a stored conversation; returns false if it is
  // gone (deleted, or belongs to another account).
  async function loadConversation(id: string): Promise<boolean> {
    try {
      const detail = await getAssistantConversation(id);
      setTurns(turnsFrom(detail.messages, detail.pending));
      selectConversation(id);
      setPending(detail.pending);
      return true;
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        selectConversation(null);
        return false;
      }
      throw err;
    }
  }

  // Restore the last conversation the first time the panel opens.
  useEffect(() => {
    if (!open || restoredRef.current) return;
    restoredRef.current = true;
    // Opened to ask something: that starts a new chat instead.
    if (ask && ask.id !== askedRef.current) return;
    const id = loadConversationId();
    if (id) void loadConversation(id).catch(() => undefined);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  // While an answer from before a refresh is pending, poll until it lands.
  useEffect(() => {
    if (!pending || !conversationId) return;
    const id = conversationId;
    const timer = window.setInterval(() => {
      void getAssistantConversation(id)
        .then((d) => {
          if (!d.pending) {
            setTurns(turnsFrom(d.messages, false));
            setPending(false);
          }
        })
        .catch(() => setPending(false));
    }, PENDING_POLL_MS);
    return () => window.clearInterval(timer);
  }, [pending, conversationId]);

  useEffect(() => {
    if (bodyRef.current) {
      bodyRef.current.scrollTop = bodyRef.current.scrollHeight;
    }
  }, [turns, busy, open, progress, pending, view]);

  // Tick once a second while working so the elapsed time stays current.
  useEffect(() => {
    if (!busy) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [busy]);

  // Abort an in-flight request if the panel unmounts. The server keeps
  // working on it and stores the reply.
  useEffect(() => () => abortRef.current?.abort(), []);

  function newChat() {
    if (busy) return;
    selectConversation(null);
    setTurns([greetingTurn()]);
    setPending(false);
    setView("chat");
  }

  async function openHistory() {
    setView("history");
    setHistoryError("");
    try {
      setHistory((await listAssistantConversations()).conversations);
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : "could not load history");
    }
  }

  async function pickConversation(id: string) {
    if (busy) return;
    setView("chat");
    if (!(await loadConversation(id).catch(() => false))) {
      setTurns([greetingTurn(), { role: "assistant", content: "That conversation is no longer available." }]);
    }
  }

  async function removeConversation(c: AssistantConversation) {
    if (!confirm(`Delete the conversation "${c.title || "Untitled"}"?`)) return;
    try {
      await deleteAssistantConversation(c.id);
      setHistory((h) => (h ? h.filter((x) => x.id !== c.id) : h));
      if (c.id === conversationId) newChat();
      setView("history");
    } catch (err) {
      setHistoryError(err instanceof Error ? err.message : "delete failed");
    }
  }

  // Ask in a new chat once the panel is open and not answering.
  useEffect(() => {
    if (!open || !ask || ask.id === askedRef.current || busy || pending) return;
    askedRef.current = ask.id;
    setView("chat");
    void send(ask.prompt, true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, ask, busy, pending]);

  // Send a queued follow-up once the panel is free.
  useEffect(() => {
    if (!followUp || busy || pending) return;
    setFollowUp(null);
    if (followUp.conv !== conversationId || view !== "chat") return;
    void send(followUp.text);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [followUp, busy, pending]);

  // send sends the input box, or text in a new chat when fresh.
  async function send(textArg?: string, fresh = false) {
    const text = (textArg ?? input).trim();
    if (!text || busy || (pending && !fresh)) return;
    if (fresh) {
      selectConversation(null);
      setPending(false);
      setTurns([greetingTurn(), { role: "user", content: text }]);
    } else {
      setTurns((prev) => [...prev, { role: "user", content: text }]);
      if (textArg === undefined) setInput("");
    }
    setBusy(true);

    const ctrl = new AbortController();
    abortRef.current = ctrl;
    const started = Date.now();
    setNow(started);
    setProgress({ step: 0, tools: [], startedAt: started });
    const convAtSend = fresh ? null : conversationId;
    // The conversation this turn is stored in: known from the start of the
    // stream, even for a new chat whose stream later drops.
    let convOfTurn = convAtSend;

    try {
      const res = await chatAssistantStream(
        { message: text, conversation_id: convAtSend },
        (ev) => setProgress((p) => (p ? applyProgress(p, ev) : p)),
        ctrl.signal,
        (id) => {
          convOfTurn = id;
          selectConversation(id);
        },
      );
      if (res.conversation_id) selectConversation(res.conversation_id);
      setTurns((prev) => [
        ...prev,
        {
          role: "assistant",
          content: res.reply || "(no reply)",
          toolCalls: res.tool_calls ?? undefined,
        },
      ]);
    } catch (err) {
      if (ctrl.signal.aborted) return;
      if (err instanceof ApiError && err.status === 503) {
        setDisabled(true);
        setTurns((prev) => [
          ...prev,
          {
            role: "assistant",
            content:
              "The AI assistant isn't configured on this server. An administrator can enable it by setting RMM_ANTHROPIC_API_KEY.",
          },
        ]);
      } else if (err instanceof ApiError && err.status === 404 && convAtSend) {
        // The conversation was deleted elsewhere: start fresh.
        selectConversation(null);
        setTurns((prev) => [
          ...prev,
          { role: "assistant", content: "That conversation no longer exists — send your message again to start a new one." },
        ]);
      } else if (!(err instanceof ApiError) && convOfTurn) {
        // Connection dropped: the server keeps working and stores the
        // reply, so pick it up from the conversation (polling while it is
        // still pending; marked unanswered if the turn died).
        const id = convOfTurn;
        const loaded = await loadConversation(id).catch(() => false);
        if (!loaded) {
          // The server is unreachable (e.g. restarting). The message is
          // stored, so a follow-up continues this conversation.
          setTurns((prev) => [...prev, { role: "assistant", content: UNANSWERED }]);
        }
      } else {
        const msg = err instanceof Error ? err.message : "request failed";
        setTurns((prev) => [
          ...prev,
          { role: "assistant", content: `Sorry — ${msg}.` },
        ]);
      }
    } finally {
      if (abortRef.current === ctrl) abortRef.current = null;
      setProgress(null);
      setBusy(false);
    }
  }

  function onKeyDown(e: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      void send();
    }
  }

  if (!open) return null;

  return (
    <div className="assistant-panel" role="dialog" aria-label="AI assistant">
      <div className="assistant-header">
        <span className="assistant-title">
          <span className="assistant-spark" aria-hidden="true">✦</span>
          Assistant
          <span className="assistant-sub">reads your fleet · acts with your permissions</span>
        </span>
        <span className="assistant-header-actions">
          <button
            type="button"
            className={`icon-btn${view === "history" ? " active" : ""}`}
            onClick={() => (view === "history" ? setView("chat") : void openHistory())}
            aria-label="Chat history"
            aria-pressed={view === "history"}
            title="Chat history"
          >
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M3 12a9 9 0 1 0 3-6.7L3 8" />
              <path d="M3 3v5h5M12 7v5l3 2" />
            </svg>
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={newChat}
            disabled={busy}
            aria-label="New chat"
            title="New chat"
          >
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
              <path d="M12 5v14M5 12h14" />
            </svg>
          </button>
          <button type="button" className="icon-btn" onClick={onClose} aria-label="Close assistant">
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
              <path d="M18 6 6 18M6 6l12 12" />
            </svg>
          </button>
        </span>
      </div>
      {view === "history" ? (
        <div className="assistant-body assistant-history" ref={bodyRef}>
          <div className="assistant-history-title">Your conversations</div>
          {historyError && <p className="error">{historyError}</p>}
          {history === null && !historyError && <p className="muted">Loading…</p>}
          {history && history.length === 0 && <p className="muted">No saved conversations yet.</p>}
          {history?.map((c) => (
            <div
              key={c.id}
              className={`assistant-history-item${c.id === conversationId ? " current" : ""}`}
            >
              <button type="button" className="assistant-history-open" onClick={() => void pickConversation(c.id)}>
                <span className="assistant-history-name">{c.title || "Untitled"}</span>
                <span className="assistant-history-time">{fmtTime(c.updated_at)}</span>
              </button>
              <button
                type="button"
                className="icon-btn"
                onClick={() => void removeConversation(c)}
                aria-label={`Delete conversation ${c.title}`}
                title="Delete"
              >
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14" />
                </svg>
              </button>
            </div>
          ))}
        </div>
      ) : (
        <div className="assistant-body" ref={bodyRef}>
          {turns.map((t, i) => (
            <div key={i} className={`assistant-msg ${t.role}`}>
              {t.toolCalls && t.toolCalls.length > 0 && (
                <div className="assistant-tools">
                  {collapseRuns(t.toolCalls, (c) => c.name).map(({ item: c, count }, j) => (
                    <span key={j} className="assistant-tool-chip" title={c.name}>
                      {toolLabel(c.name)}
                      {count > 1 && <span className="assistant-tool-count">×{count}</span>}
                    </span>
                  ))}
                </div>
              )}
              <div className={`assistant-bubble${t.role === "assistant" ? " assistant-md" : ""}`}>
                {t.role === "assistant" ? <Markdown text={t.content} /> : t.content}
              </div>
              {t.toolCalls
                ?.filter((c) => c.name === "propose_script_run" && c.proposal_id)
                .map((c) => (
                  <RunProposalCard
                    key={c.proposal_id}
                    id={c.proposal_id!}
                    onApproved={(p) => void onProposalApproved(p)}
                  />
                ))}
            </div>
          ))}
          {pending && !busy && (
            <div className="assistant-msg assistant" aria-live="polite">
              <div className="assistant-bubble assistant-progress">
                <span className="assistant-spinner" aria-hidden="true" />
                <span>Still working on this — the answer appears here when it's ready.</span>
              </div>
            </div>
          )}
          {busy && (
            <div className="assistant-msg assistant" aria-live="polite">
              {progress && progress.tools.length > 0 && (
                <div className="assistant-tools">
                  {collapseRuns(progress.tools, (tl) => `${tl.name}:${tl.state}`).map(
                    ({ item: tl, count }, j) => (
                      <span
                        key={j}
                        className={`assistant-tool-chip ${tl.state}`}
                        title={tl.state === "error" ? `${tl.name} — returned an error` : tl.name}
                      >
                        {tl.state === "running" && (
                          <span className="assistant-spinner" aria-hidden="true" />
                        )}
                        {toolLabel(tl.name)}
                        {count > 1 && <span className="assistant-tool-count">×{count}</span>}
                      </span>
                    ),
                  )}
                </div>
              )}
              <div className="assistant-bubble assistant-progress">
                <span className="assistant-spinner" aria-hidden="true" />
                <span>{progressLabel(progress)}</span>
                {progress && (
                  <span className="assistant-elapsed">
                    {Math.max(0, Math.floor((now - progress.startedAt) / 1000))}s
                  </span>
                )}
              </div>
            </div>
          )}
        </div>
      )}
      <div className="assistant-input">
        <textarea
          rows={2}
          autoFocus
          value={input}
          disabled={disabled || busy || pending}
          placeholder={
            disabled ? "Assistant unavailable" : pending ? "Waiting for the previous answer…" : "Ask about your fleet…"
          }
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={onKeyDown}
        />
        <button
          type="button"
          onClick={() => void send()}
          disabled={disabled || busy || pending || !input.trim()}
        >
          Send
        </button>
      </div>
    </div>
  );
}

// progressLabel describes what the assistant is doing right now.
function progressLabel(p: LiveProgress | null): string {
  if (!p) return "Working…";
  const running = [...p.tools].reverse().find((t) => t.state === "running");
  if (running) return `${toolLabel(running.name)}…`;
  if (p.step <= 1 && p.tools.length === 0) return "Thinking…";
  return `Thinking… (step ${p.step})`;
}
