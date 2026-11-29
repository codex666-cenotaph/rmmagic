import { ComponentType, ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "react-router-dom";
import * as api from "../api/client";

export interface PaletteNavItem {
  to: string;
  label: string;
  group: string;
  icon: ComponentType<{ size?: number }>;
}

export interface PaletteAction {
  id: string;
  label: string;
  hint?: string;
  icon?: ReactNode;
  run: () => void;
}

interface Entry {
  id: string;
  section: string;
  label: string;
  meta?: string;
  icon: ReactNode;
  run: () => void;
}

const SearchIcon = () => (
  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <circle cx="11" cy="11" r="7" />
    <path d="m20 20-3.5-3.5" />
  </svg>
);
const DeviceIcon = () => (
  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <rect x="2" y="4" width="20" height="13" rx="2" />
    <path d="M8 21h8M12 17v4" />
  </svg>
);

/**
 * ⌘K command palette: jump to any page or device, or run a global action.
 * Keyboard-first — arrows to move, Enter to run, Esc to close.
 */
export function CommandPalette({
  nav,
  actions,
  canReadDevices,
  onClose,
}: {
  nav: PaletteNavItem[];
  actions: PaletteAction[];
  canReadDevices: boolean;
  onClose: () => void;
}) {
  const navigate = useNavigate();
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const listRef = useRef<HTMLDivElement>(null);

  // Shares the cache entry with the Devices page, so it's usually instant.
  const devices = useQuery({
    queryKey: ["devices"],
    queryFn: api.listDevices,
    enabled: canReadDevices,
    staleTime: 15_000,
  });

  const entries = useMemo<Entry[]>(() => {
    const needle = q.trim().toLowerCase();
    const match = (...fields: (string | undefined)[]) =>
      !needle || fields.some((f) => f && f.toLowerCase().includes(needle));

    const pages: Entry[] = nav
      .filter((n) => match(n.label, n.group))
      .map((n) => {
        const Icon = n.icon;
        return {
          id: `nav:${n.to}`,
          section: "Pages",
          label: n.label,
          meta: n.group,
          icon: <Icon size={16} />,
          run: () => navigate(n.to),
        };
      });

    const devs: Entry[] = (devices.data?.devices ?? [])
      .filter((d) => d.status !== "decommissioned")
      .filter((d) => needle && match(d.hostname, d.customer_name, d.site_name, ...(d.tags ?? [])))
      .slice(0, 6)
      .map((d) => ({
        id: `dev:${d.id}`,
        section: "Devices",
        label: d.hostname,
        meta: `${d.customer_name} · ${d.online ? "online" : "offline"}`,
        icon: <DeviceIcon />,
        run: () => navigate(`/devices/${d.id}`),
      }));

    const acts: Entry[] = actions
      .filter((a) => match(a.label, a.hint))
      .map((a) => ({
        id: `act:${a.id}`,
        section: "Actions",
        label: a.label,
        meta: a.hint,
        icon: a.icon ?? <span className="cmdk-dot" />,
        run: a.run,
      }));

    return [...devs, ...pages, ...acts];
  }, [q, nav, actions, devices.data, navigate]);

  useEffect(() => setActive(0), [q]);

  useEffect(() => {
    const el = listRef.current?.querySelector<HTMLElement>(`[data-idx="${active}"]`);
    el?.scrollIntoView({ block: "nearest" });
  }, [active]);

  function run(e: Entry | undefined) {
    if (!e) return;
    onClose();
    e.run();
  }

  function onKeyDown(e: React.KeyboardEvent) {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActive((i) => Math.min(i + 1, entries.length - 1));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActive((i) => Math.max(i - 1, 0));
    } else if (e.key === "Enter") {
      e.preventDefault();
      run(entries[active]);
    } else if (e.key === "Escape") {
      e.preventDefault();
      onClose();
    }
  }

  let lastSection = "";
  return (
    <div className="cmdk-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="cmdk" role="dialog" aria-modal="true" aria-label="Command palette" onKeyDown={onKeyDown}>
        <div className="cmdk-input">
          <SearchIcon />
          <input
            autoFocus
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Search pages, devices and actions…"
            aria-label="Search"
            role="combobox"
            aria-expanded="true"
            aria-controls="cmdk-list"
            aria-activedescendant={entries[active] ? `cmdk-${active}` : undefined}
          />
          <kbd>esc</kbd>
        </div>
        <div className="cmdk-list" id="cmdk-list" role="listbox" ref={listRef}>
          {entries.length === 0 && <div className="cmdk-empty">No results for “{q}”</div>}
          {entries.map((e, i) => {
            const header = e.section !== lastSection ? e.section : null;
            lastSection = e.section;
            return (
              <div key={e.id}>
                {header && <div className="cmdk-section">{header}</div>}
                <div
                  id={`cmdk-${i}`}
                  data-idx={i}
                  role="option"
                  aria-selected={i === active}
                  className={`cmdk-item${i === active ? " active" : ""}`}
                  onMouseMove={() => setActive(i)}
                  onClick={() => run(e)}
                >
                  <span className="cmdk-icon">{e.icon}</span>
                  <span className="cmdk-label">{e.label}</span>
                  {e.meta && <span className="cmdk-meta">{e.meta}</span>}
                </div>
              </div>
            );
          })}
        </div>
        <div className="cmdk-foot">
          <span><kbd>↑</kbd><kbd>↓</kbd> navigate</span>
          <span><kbd>↵</kbd> open</span>
          <span><kbd>esc</kbd> close</span>
        </div>
      </div>
    </div>
  );
}
