import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import * as api from "../api/client";
import { EmptyState, ErrorText, PageHeader, fmtRelative, fmtTime } from "../components/ui";

// A run of consecutive changes that shipped in the same release (or in
// none yet).
type Group = { key: string; releases: string[]; changes: api.VersionChange[] };

function groupByRelease(changes: api.VersionChange[]): Group[] {
  const groups: Group[] = [];
  for (const c of changes) {
    const key = c.releases.join(" ");
    const last = groups[groups.length - 1];
    if (last && last.key === key) last.changes.push(c);
    else groups.push({ key, releases: c.releases, changes: [c] });
  }
  return groups;
}

// "v0.1.1-nightly.20261213" → { version: "0.1.1", channel: "nightly" }
function releaseParts(tag: string): { version: string; channel: "release" | "beta" | "nightly" } {
  const t = tag.replace(/^v/, "");
  if (t.includes("-nightly.")) return { version: t, channel: "nightly" };
  if (t.includes("-beta.")) return { version: t, channel: "beta" };
  return { version: t, channel: "release" };
}

// VersionPage shows the build the server runs and the changes in it,
// newest first, grouped by the release each change first shipped in.
export function VersionPage() {
  const q = useQuery({ queryKey: ["server-version-changes"], queryFn: api.getVersionChanges, staleTime: 60_000 });
  const [filter, setFilter] = useState("");

  const groups = useMemo(() => {
    const needle = filter.trim().toLowerCase();
    const list = (q.data?.commits ?? []).filter(
      (c) =>
        !needle ||
        c.subject.toLowerCase().includes(needle) ||
        c.body.toLowerCase().includes(needle) ||
        c.hash.startsWith(needle) ||
        c.author.toLowerCase().includes(needle),
    );
    return groupByRelease(list);
  }, [q.data, filter]);

  if (q.isLoading) return <p>Loading changes…</p>;
  if (q.error) return <ErrorText error={q.error} />;
  const d = q.data!;
  const unreleased = d.commits.filter((c) => c.releases.length === 0).length;
  const running = d.commit && d.commit !== "unknown" ? d.commit : (d.head ?? "").slice(0, 7);

  return (
    <div className="version-page">
      <PageHeader
        title="What's in this version"
        description="The changes in the rmmagic build this server runs, newest first, grouped by the release they first shipped in."
      />

      <div className="vp-summary">
        <div>
          <span className="vp-summary-label">Running</span>
          <span className="vp-summary-value mono">{d.version}</span>
          {d.channel !== "release" && <span className={`channel-pill channel-${d.channel}`}>{d.channel}</span>}
        </div>
        <div>
          <span className="vp-summary-label">Commit</span>
          <span className="vp-summary-value mono">{running || "unknown"}</span>
        </div>
        {d.available && (
          <>
            <div>
              <span className="vp-summary-label">Changes listed</span>
              <span className="vp-summary-value">{d.commits.length}</span>
            </div>
            <div>
              <span className="vp-summary-label">Not in a release yet</span>
              <span className="vp-summary-value">{unreleased}</span>
            </div>
          </>
        )}
      </div>

      {!d.available ? (
        <EmptyState title="No change list in this build">
          This server was built without its list of changes. Builds made by the release workflows and by{" "}
          <span className="mono">deploy.sh --build</span> include it; for another build, run{" "}
          <span className="mono">scripts/changelog.sh</span> before building the server.
        </EmptyState>
      ) : (
        <>
          <div className="vp-toolbar">
            <input
              type="search"
              className="vp-search"
              placeholder="Search changes, commit or author…"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              aria-label="Search changes"
            />
            {filter && (
              <span className="muted">
                {groups.reduce((n, g) => n + g.changes.length, 0)} of {d.commits.length}
              </span>
            )}
          </div>
          {groups.length === 0 && <p className="muted">No changes match “{filter}”.</p>}
          {groups.map((g) => (
            <section key={g.key + g.changes[0].hash} className="vp-group">
              <header className="vp-group-head">
                {g.releases.length === 0 ? (
                  <span className="vp-group-title">Not in a release yet</span>
                ) : (
                  g.releases.map((tag) => {
                    const { version, channel } = releaseParts(tag);
                    return (
                      <span key={tag} className="vp-group-title">
                        <span className="mono">{version}</span>
                        {channel !== "release" && <span className={`channel-pill channel-${channel}`}>{channel}</span>}
                      </span>
                    );
                  })
                )}
                <span className="muted vp-group-meta">
                  {g.changes.length} change{g.changes.length === 1 ? "" : "s"} · {fmtTime(g.changes[0].date)}
                </span>
              </header>
              <ol className="vp-list">
                {g.changes.map((c) => (
                  <Change key={c.hash} change={c} running={!!running && c.hash.startsWith(running)} />
                ))}
              </ol>
            </section>
          ))}
        </>
      )}
    </div>
  );
}

function Change({ change: c, running }: { change: api.VersionChange; running: boolean }) {
  const [open, setOpen] = useState(false);
  return (
    <li className={running ? "vp-change running" : "vp-change"}>
      <span className="vp-hash mono" title={c.hash}>
        {c.short}
      </span>
      <div className="vp-change-main">
        <div className="vp-subject">
          {c.body ? (
            <button type="button" className="vp-toggle" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="m9 18 6-6-6-6" />
              </svg>
              {c.subject}
            </button>
          ) : (
            <span className="vp-subject-text">{c.subject}</span>
          )}
          {running && <span className="badge badge-ok">running</span>}
        </div>
        <div className="vp-meta muted">
          <span title={fmtTime(c.date)}>{fmtRelative(c.date)}</span> · {c.author}
        </div>
        {open && c.body && <p className="vp-body">{c.body}</p>}
      </div>
    </li>
  );
}
