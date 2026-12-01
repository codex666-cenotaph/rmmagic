import { ReactNode } from "react";

// Markdown renders the small subset of Markdown the assistant uses:
// paragraphs, line breaks, **bold**, *italic*, `code`, fenced code blocks,
// bullet and numbered lists, and headings (shown as bold lines). It builds
// React elements only — never raw HTML — so model output can't inject
// markup or scripts. Anything it doesn't understand stays plain text.

type Block =
  | { kind: "p"; lines: string[] }
  | { kind: "code"; text: string }
  | { kind: "ul"; items: string[] }
  | { kind: "ol"; items: string[]; start: number }
  | { kind: "h"; text: string };

const BULLET = /^\s*[-*•]\s+(.*)$/;
const NUMBERED = /^\s*(\d+)[.)]\s+(.*)$/;
const HEADING = /^\s*#{1,6}\s+(.*)$/;
const FENCE = /^\s*```/;

function parseBlocks(src: string): Block[] {
  const lines = src.replace(/\r\n?/g, "\n").split("\n");
  const blocks: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (FENCE.test(line)) {
      const body: string[] = [];
      i++;
      while (i < lines.length && !FENCE.test(lines[i])) body.push(lines[i++]);
      i++; // closing fence (or end of text)
      blocks.push({ kind: "code", text: body.join("\n") });
      continue;
    }
    if (!line.trim()) {
      i++;
      continue;
    }
    const h = HEADING.exec(line);
    if (h) {
      blocks.push({ kind: "h", text: h[1] });
      i++;
      continue;
    }
    if (BULLET.test(line)) {
      const items: string[] = [];
      while (i < lines.length && BULLET.test(lines[i])) items.push(BULLET.exec(lines[i++])![1]);
      blocks.push({ kind: "ul", items });
      continue;
    }
    const n = NUMBERED.exec(line);
    if (n) {
      const items: string[] = [];
      while (i < lines.length && NUMBERED.test(lines[i])) items.push(NUMBERED.exec(lines[i++])![2]);
      blocks.push({ kind: "ol", items, start: Number(n[1]) });
      continue;
    }
    const para: string[] = [];
    while (
      i < lines.length &&
      lines[i].trim() &&
      !FENCE.test(lines[i]) &&
      !HEADING.test(lines[i]) &&
      !BULLET.test(lines[i]) &&
      !NUMBERED.test(lines[i])
    ) {
      para.push(lines[i++]);
    }
    blocks.push({ kind: "p", lines: para });
  }
  return blocks;
}

// Inline: `code` first (its contents are literal), then **bold**, then
// *italic*. Underscore emphasis is deliberately not supported: it would
// mangle identifiers like get_job_output or agent_test_1.
const INLINE_SRC = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\*[^*\s][^*\n]*\*)/.source;

function renderInline(text: string, key: string): ReactNode[] {
  // A fresh regex per call: renderInline recurses for **bold**, and a
  // shared global regex's lastIndex would be reset by the inner call.
  const INLINE = new RegExp(INLINE_SRC, "g");
  const out: ReactNode[] = [];
  let last = 0;
  let m: RegExpExecArray | null;
  let n = 0;
  while ((m = INLINE.exec(text))) {
    if (m.index > last) out.push(text.slice(last, m.index));
    const k = `${key}-${n++}`;
    if (m[1]) out.push(<code key={k}>{m[1].slice(1, -1)}</code>);
    else if (m[2]) out.push(<strong key={k}>{renderInline(m[2].slice(2, -2), k)}</strong>);
    else out.push(<em key={k}>{m[3].slice(1, -1)}</em>);
    last = INLINE.lastIndex;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

export function Markdown({ text }: { text: string }) {
  return (
    <div className="md">
      {parseBlocks(text).map((b, i) => {
        const k = String(i);
        switch (b.kind) {
          case "code":
            return (
              <pre key={k}>
                <code>{b.text}</code>
              </pre>
            );
          case "h":
            return (
              <p key={k} className="md-heading">
                {renderInline(b.text, k)}
              </p>
            );
          case "ul":
            return (
              <ul key={k}>
                {b.items.map((it, j) => (
                  <li key={j}>{renderInline(it, `${k}-${j}`)}</li>
                ))}
              </ul>
            );
          case "ol":
            return (
              <ol key={k} start={b.start}>
                {b.items.map((it, j) => (
                  <li key={j}>{renderInline(it, `${k}-${j}`)}</li>
                ))}
              </ol>
            );
          default:
            return (
              <p key={k}>
                {b.lines.map((l, j) => (
                  <span key={j}>
                    {j > 0 && <br />}
                    {renderInline(l, `${k}-${j}`)}
                  </span>
                ))}
              </p>
            );
        }
      })}
    </div>
  );
}
