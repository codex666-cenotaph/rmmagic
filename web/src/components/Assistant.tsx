import { useEffect, useRef, useState } from "react";
import {
  ApiError,
  AssistantMessage,
  AssistantProgress,
  AssistantToolCall,
  chatAssistantStream,
} from "../api/client";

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

// toolLabel turns a tool name into a short human description.
const TOOL_LABELS: Record<string, string> = {
  list_devices: "Listing devices",
  get_device: "Reading device",
  get_device_inventory: "Reading inventory",
  list_scripts: "Listing scripts",
  get_script: "Reading script",
  create_script: "Publishing script",
  update_script: "Updating script",
  dispatch_script: "Running script",
  list_jobs: "Listing jobs",
  get_job: "Checking job",
  get_job_output: "Reading job output",
  list_alerts: "Listing alerts",
  ack_alert: "Acknowledging alert",
  list_customers: "Listing customers",
  list_sites: "Listing sites",
  list_policies: "Listing policies",
  set_device_tags: "Updating tags",
  list_software: "Listing software",
  get_device_software: "Reading device software",
};

function toolLabel(name: string): string {
  return TOOL_LABELS[name] ?? name.replace(/_/g, " ");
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

export function Assistant({
  open,
  onClose,
}: {
  open: boolean;
  onClose: () => void;
}) {
  const [disabled, setDisabled] = useState(false);
  const [turns, setTurns] = useState<Turn[]>([
    { role: "assistant", content: GREETING },
  ]);
  const [input, setInput] = useState("");
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState<LiveProgress | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const bodyRef = useRef<HTMLDivElement>(null);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    if (bodyRef.current) {
      bodyRef.current.scrollTop = bodyRef.current.scrollHeight;
    }
  }, [turns, busy, open, progress]);

  // Tick once a second while working so the elapsed time stays current.
  useEffect(() => {
    if (!busy) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [busy]);

  // Abort an in-flight request if the panel unmounts.
  useEffect(() => () => abortRef.current?.abort(), []);

  async function send() {
    const text = input.trim();
    if (!text || busy) return;
    const next: Turn[] = [...turns, { role: "user", content: text }];
    setTurns(next);
    setInput("");
    setBusy(true);

    // Send only the actual conversation (drop the local greeting).
    const history: AssistantMessage[] = next
      .filter((t, i) => !(i === 0 && t.role === "assistant"))
      .map((t) => ({ role: t.role, content: t.content }));

    const ctrl = new AbortController();
    abortRef.current = ctrl;
    const started = Date.now();
    setNow(started);
    setProgress({ step: 0, tools: [], startedAt: started });

    try {
      const res = await chatAssistantStream(
        history,
        (ev) => setProgress((p) => (p ? applyProgress(p, ev) : p)),
        ctrl.signal,
      );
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
        <button type="button" className="icon-btn" onClick={onClose} aria-label="Close assistant">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
            <path d="M18 6 6 18M6 6l12 12" />
          </svg>
        </button>
      </div>
      <div className="assistant-body" ref={bodyRef}>
        {turns.map((t, i) => (
          <div key={i} className={`assistant-msg ${t.role}`}>
            {t.toolCalls && t.toolCalls.length > 0 && (
              <div className="assistant-tools">
                {t.toolCalls.map((c, j) => (
                  <span key={j} className="assistant-tool-chip">
                    {c.name}
                  </span>
                ))}
              </div>
            )}
            <div className="assistant-bubble">{t.content}</div>
          </div>
        ))}
        {busy && (
          <div className="assistant-msg assistant" aria-live="polite">
            {progress && progress.tools.length > 0 && (
              <div className="assistant-tools">
                {progress.tools.map((tl, j) => (
                  <span
                    key={j}
                    className={`assistant-tool-chip ${tl.state}`}
                    title={tl.state === "error" ? "returned an error" : undefined}
                  >
                    {tl.state === "running" && (
                      <span className="assistant-spinner" aria-hidden="true" />
                    )}
                    {tl.name}
                  </span>
                ))}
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
      <div className="assistant-input">
        <textarea
          rows={2}
          autoFocus
          value={input}
          disabled={disabled || busy}
          placeholder={
            disabled ? "Assistant unavailable" : "Ask about your fleet…"
          }
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={onKeyDown}
        />
        <button
          type="button"
          onClick={() => void send()}
          disabled={disabled || busy || !input.trim()}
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
