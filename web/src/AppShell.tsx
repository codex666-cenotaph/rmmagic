import { ComponentType, Fragment, useEffect, useRef, useState } from "react";
import { Link, NavLink, Outlet, useLocation, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getVersion, logout } from "./api/client";
import { useAuth } from "./auth";
import { useTheme } from "./theme";
import { Assistant, AssistantAsk } from "./components/Assistant";
import { AskAIContext, buildIssuePrompt, isIssueTag, ISSUE_SELECTOR, markIssueTags } from "./components/askAI";
import { IssuePopover } from "./components/IssuePopover";
import { watchTableLabels } from "./components/responsiveTables";
import {
  CommandPalette,
  PaletteAction,
  PaletteNavItem,
} from "./components/CommandPalette";
import {
  AlertsIcon,
  AppsIcon,
  AuditIcon,
  CloudIcon,
  CustomersIcon,
  DashboardIcon,
  DevicesIcon,
  LayersIcon,
  EnrollIcon,
  HealthIcon,
  JobsIcon,
  PatchIcon,
  PacksIcon,
  ReportIcon,
  RmmIcon,
  RocketIcon,
  SchedulesIcon,
  ScriptsIcon,
  ServerIcon,
  NetworkIcon,
  TemplateIcon,
  SettingsIcon,
  TenantIcon,
  MoveIcon,
  TokensIcon,
  UpdatesIcon,
  UpgradeIcon,
  UsersIcon,
  ZapIcon,
} from "./components/icons";

interface NavItem {
  to: string;
  label: string;
  icon: ComponentType<{ size?: number }>;
  perm?: string;
}

// A rail section: one icon in the sidebar, its pages shown as tabs at the
// top of the content area. Keeps the rail short however many
// pages there are, without dropping any.
interface NavGroup {
  id: string;
  title: string;
  icon: ComponentType<{ size?: number }>;
  items: NavItem[];
  // Pinned to the bottom of the rail.
  bottom?: boolean;
  // Optional grouping for single-page sections: a separator is drawn
  // where it changes, and search lists pages under it.
  group?: string;
}

// Grouped by workflow: the customers you serve, the fleet you manage (Endpoints), what is installed
// on it (Software), how you watch it (Monitoring), what you run on it
// (Automation), and tenant administration (Admin).
const NAV: NavGroup[] = [
  {
    id: "dashboard",
    title: "Dashboard",
    icon: DashboardIcon,
    items: [{ to: "/dashboard", label: "Dashboard", icon: DashboardIcon }],
  },
  {
    id: "customers",
    title: "Customers",
    icon: CustomersIcon,
    items: [{ to: "/customers", label: "Customers", icon: CustomersIcon }],
  },
  {
    id: "endpoints",
    title: "Endpoints",
    icon: DevicesIcon,
    items: [
      { to: "/devices", label: "Devices", icon: DevicesIcon },
      { to: "/enroll", label: "Enrollment", icon: EnrollIcon, perm: "devices.enroll" },
      { to: "/hardware", label: "Hardware", icon: ServerIcon, perm: "devices.read" },
    ],
  },
  {
    id: "updates",
    title: "Updates",
    icon: UpdatesIcon,
    items: [
      { to: "/update-overview", label: "Overview", icon: DashboardIcon, perm: "devices.read" },
      { to: "/os-updates", label: "OS Updates", icon: PatchIcon, perm: "devices.read" },
      { to: "/os-update-automation", label: "OS Update Automation", icon: SchedulesIcon, perm: "devices.read" },
      { to: "/updates", label: "Agent Updates", icon: UpgradeIcon, perm: "devices.read" },
    ],
  },
  {
    id: "software",
    title: "Software",
    icon: LayersIcon,
    items: [
      { to: "/software", label: "Inventory", icon: LayersIcon },
      { to: "/deployments", label: "App Deployment", icon: AppsIcon, perm: "apps.read" },
      { to: "/apps", label: "Quick Deploy", icon: RocketIcon, perm: "apps.deploy" },
    ],
  },
  {
    id: "monitoring",
    title: "Monitoring",
    icon: AlertsIcon,
    items: [
      { to: "/alerts", label: "Alerts", icon: AlertsIcon, perm: "alerts.read" },
      { to: "/health-checks", label: "Health Checks", icon: HealthIcon, perm: "scripts.read" },
      { to: "/packs", label: "Monitoring Packs", icon: PacksIcon, perm: "policies.read" },
    ],
  },
  {
    id: "automation",
    title: "Automation",
    icon: ScriptsIcon,
    items: [
      { to: "/scripts", label: "Scripts", icon: ScriptsIcon, perm: "scripts.read" },
      { to: "/jobs", label: "Jobs", icon: JobsIcon, perm: "scripts.read" },
      { to: "/schedules", label: "Schedules", icon: SchedulesIcon, perm: "scripts.read" },
    ],
  },
  {
    id: "reports",
    title: "Reports",
    icon: ReportIcon,
    items: [{ to: "/reports", label: "Reports", icon: ReportIcon, perm: "devices.read" }],
  },
  {
    id: "admin",
    title: "Admin",
    icon: SettingsIcon,
    bottom: true,
    items: [
      { to: "/users", label: "Users", icon: UsersIcon },
      { to: "/tokens", label: "API Tokens", icon: TokensIcon },
      { to: "/audit", label: "Audit Log", icon: AuditIcon },
      { to: "/settings", label: "Settings", icon: SettingsIcon },
    ],
  },
];

// CloudManager's own sidebar: customer environments (from the template
// library) hosted on RMM-managed servers. Few enough pages to keep one
// rail icon per page, so every section here holds a single page (no tab
// strip); `group` keeps the old groupings for separators and search.
const CLOUD_NAV: NavGroup[] = [
  { id: "cloud-dashboard", title: "Cloud Dashboard", group: "Overview", icon: DashboardIcon,
    items: [{ to: "/cloud", label: "Cloud Dashboard", icon: DashboardIcon }] },
  { id: "cloud-customers", title: "Customers", group: "Overview", icon: CustomersIcon,
    items: [{ to: "/cloud/customers", label: "Customers", icon: CustomersIcon }] },
  { id: "cloud-servers", title: "Servers", group: "Hosting", icon: ServerIcon,
    items: [{ to: "/cloud/servers", label: "Servers", icon: ServerIcon }] },
  { id: "cloud-clusters", title: "Clusters", group: "Hosting", icon: NetworkIcon,
    items: [{ to: "/cloud/clusters", label: "Clusters", icon: NetworkIcon }] },
  { id: "cloud-tenants", title: "Tenants", group: "Hosting", icon: TenantIcon,
    items: [{ to: "/cloud/tenants", label: "Tenants", icon: TenantIcon }] },
  { id: "cloud-templates", title: "Templates", group: "Hosting", icon: TemplateIcon,
    items: [{ to: "/cloud/templates", label: "Templates", icon: TemplateIcon }] },
  { id: "cloud-migrations", title: "Moves & copies", group: "Hosting", icon: MoveIcon,
    items: [{ to: "/cloud/migrations", label: "Moves & copies", icon: MoveIcon }] },
  { id: "cloud-settings", title: "Cloud Settings", group: "System", icon: SettingsIcon, bottom: true,
    items: [{ to: "/cloud/settings", label: "Cloud Settings", icon: SettingsIcon }] },
];

// Top-level apps, switched with the tabs in the top bar. Each app has its
// own sidebar; the shell, account menu, search and assistant are shared.
interface AppDef {
  id: "rmm" | "cloud";
  label: string;
  home: string;
  icon: ComponentType<{ size?: number }>;
  nav: NavGroup[];
  // Permission for every page of the app; RMM pages gate individually.
  perm?: string;
}

const APPS: AppDef[] = [
  { id: "rmm", label: "RMM", home: "/dashboard", icon: RmmIcon, nav: NAV },
  {
    id: "cloud",
    label: "CloudManager",
    home: "/cloud",
    icon: CloudIcon,
    nav: CLOUD_NAV,
    perm: "cloud.read",
  },
];

// The section a path belongs to: the item with the longest matching
// prefix, so detail routes (/devices/123, /cloud/servers/abc) light up
// their list page's section. App homes (/dashboard, /cloud) match exactly.
function matchItem(sections: NavGroup[], pathname: string, home: string) {
  let best: { section: NavGroup; item: NavItem } | null = null;
  for (const section of sections) {
    for (const item of section.items) {
      const hit =
        item.to === home ? pathname === home : pathname === item.to || pathname.startsWith(`${item.to}/`);
      if (hit && (!best || item.to.length > best.item.to.length)) best = { section, item };
    }
  }
  return best;
}

// Sibling pages of the active section, as tabs above the page.
function SectionTabs({ section, home }: { section: NavGroup; home: string }) {
  if (section.items.length < 2) return null;
  return (
    <nav className="section-tabs" aria-label={`${section.title} pages`}>
      {section.items.map((item) => {
        const Icon = item.icon;
        return (
          <NavLink key={item.to} to={item.to} end={item.to === home} className={({ isActive }) => (isActive ? "active" : "")}>
            <Icon size={15} />
            {item.label}
          </NavLink>
        );
      })}
    </nav>
  );
}

function appForPath(pathname: string): AppDef {
  return pathname === "/cloud" || pathname.startsWith("/cloud/") ? APPS[1] : APPS[0];
}

const SunIcon = () => (
  <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
    <circle cx="12" cy="12" r="4" />
    <path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" />
  </svg>
);
const MoonIcon = () => (
  <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z" />
  </svg>
);
const SearchIcon = () => (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <circle cx="11" cy="11" r="7" />
    <path d="m20 20-3.5-3.5" />
  </svg>
);
const MenuIcon = () => (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
    <path d="M4 6h16M4 12h16M4 18h16" />
  </svg>
);
const ChevronIcon = () => (
  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="m6 9 6 6 6-6" />
  </svg>
);

const isMac =
  typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

function UserMenu({ email, tenant, onLogout }: { email: string; tenant: string; onLogout: () => void }) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);
  return (
    <div className="user-menu" ref={ref}>
      <button
        type="button"
        className="user-trigger"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
      >
        <span className="who-avatar">{email.charAt(0)}</span>
        <span className="who-email">{email}</span>
        <ChevronIcon />
      </button>
      {open && (
        <div className="menu" role="menu">
          <div className="menu-head">
            <div className="menu-title">{email}</div>
            <div className="menu-sub">{tenant}</div>
          </div>
          <Link to="/settings" role="menuitem" className="menu-item" onClick={() => setOpen(false)}>
            Account settings
          </Link>
          <button type="button" role="menuitem" className="menu-item danger" onClick={onLogout}>
            Log out
          </button>
          <VersionLine onOpen={() => setOpen(false)} />
        </div>
      )}
    </div>
  );
}

// The build the server runs, at the foot of the user menu: which version
// is live on a test or beta instance at a glance (docs/RELEASING.md). It
// opens the version page with the changes in this build.
function VersionLine({ onOpen }: { onOpen: () => void }) {
  const v = useQuery({ queryKey: ["server-version"], queryFn: getVersion, staleTime: 60_000 });
  if (!v.data) return null;
  const { version, commit, channel } = v.data;
  return (
    <Link to="/version" role="menuitem" className="menu-foot" title={`Commit ${commit} · see what changed`} onClick={onOpen}>
      <span>
        rmmagic <span className="menu-version">{version}</span>
      </span>
      {channel !== "release" && <span className={`channel-pill channel-${channel}`}>{channel}</span>}
      <span className="menu-foot-more" aria-hidden="true">
        Changes ›
      </span>
    </Link>
  );
}

export function AppShell() {
  const { me, can } = useAuth();
  const { theme, toggle } = useTheme();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const isDashboard = pathname === "/dashboard" || pathname === "/cloud";
  const activeApp = appForPath(pathname);
  const qc = useQueryClient();
  const [navOpen, setNavOpen] = useState(false);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [assistantOpen, setAssistantOpen] = useState(false);
  const [assistantAsk, setAssistantAsk] = useState<AssistantAsk | null>(null);

  // Red/yellow status tags anywhere open a popup about the issue (what it
  // means; for update tags, a button that installs the update), from which
  // the assistant can be asked about it (components/askAI.ts,
  // IssuePopover). Capture phase, so a tag inside a link or a clickable
  // row opens the popup instead of navigating.
  const [issueEl, setIssueEl] = useState<HTMLElement | null>(null);
  const askAssistant = (prompt: string) => {
    setAssistantAsk({ id: Date.now(), prompt });
    setAssistantOpen(true);
  };
  const askAboutIssue = (el: HTMLElement) => {
    askAssistant(buildIssuePrompt(el));
  };
  useEffect(() => {
    const ask = (el: HTMLElement) => setIssueEl((cur) => (cur === el ? null : el));
    const target = (e: Event) => {
      const el = (e.target as Element | null)?.closest?.(ISSUE_SELECTOR);
      return el && isIssueTag(el) ? el : null;
    };
    const onClick = (e: MouseEvent) => {
      const el = target(e);
      if (!el || e.button !== 0) return;
      e.preventDefault();
      e.stopPropagation();
      ask(el);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Enter" && e.key !== " ") return;
      const el = target(e);
      if (!el || e.target !== el) return;
      e.preventDefault();
      e.stopPropagation();
      ask(el);
    };
    document.addEventListener("click", onClick, true);
    document.addEventListener("keydown", onKey, true);
    markIssueTags(document.body);
    const obs = new MutationObserver((records) => {
      for (const r of records) {
        if (r.type === "attributes") markIssueTags(r.target as Element);
        else r.addedNodes.forEach((n) => n instanceof Element && markIssueTags(n));
      }
    });
    obs.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ["class", "title"] });
    const stopTableLabels = watchTableLabels(document.body);
    return () => {
      stopTableLabels();
      document.removeEventListener("click", onClick, true);
      document.removeEventListener("keydown", onKey, true);
      obs.disconnect();
    };
  }, []);

  async function onLogout() {
    try {
      await logout();
    } finally {
      qc.clear();
      navigate("/login", { replace: true });
    }
  }

  // Global shortcuts: ⌘K / Ctrl+K anywhere, "/" when not typing.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      const typing =
        !!target &&
        (target.tagName === "INPUT" ||
          target.tagName === "TEXTAREA" ||
          target.tagName === "SELECT" ||
          target.isContentEditable);
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPaletteOpen((o) => !o);
      } else if (e.key === "/" && !typing) {
        e.preventDefault();
        setPaletteOpen(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const visibleGroups = (nav: NavGroup[]) =>
    nav
      .map((g) => ({
        ...g,
        items: g.items.filter((item) => !item.perm || can(item.perm)),
      }))
      .filter((g) => g.items.length > 0);
  const apps = APPS.filter((a) => !a.perm || can(a.perm));
  const groups = visibleGroups(activeApp.nav);
  const current = matchItem(groups, pathname, activeApp.home);

  // A rail icon always opens the section's first page.
  const sectionTarget = (section: NavGroup) => section.items[0].to;

  // Search covers every app the user can open, not just the active one.
  const paletteNav: PaletteNavItem[] = apps.flatMap((a) =>
    visibleGroups(a.nav).flatMap((g) =>
      g.items.map((i) => ({
        to: i.to,
        label: i.label,
        group: a.id === "rmm" ? (g.group ?? g.title) : `${a.label} · ${g.group ?? g.title}`,
        icon: i.icon,
      })),
    ),
  );
  const paletteActions: PaletteAction[] = [
    { id: "assistant", label: "Ask the AI assistant", hint: "Assistant", run: () => setAssistantOpen(true) },
    ...apps
      .filter((a) => a.id !== activeApp.id)
      .map((a) => ({
        id: `app-${a.id}`,
        label: `Switch to ${a.label}`,
        hint: "Apps",
        run: () => navigate(a.home),
      })),
    {
      id: "theme",
      label: `Switch to ${theme === "dark" ? "light" : "dark"} theme`,
      hint: "Appearance",
      run: toggle,
    },
    { id: "logout", label: "Log out", hint: "Account", run: () => void onLogout() },
  ];

  return (
    <div className={`shell ${navOpen ? "nav-open" : ""}`}>
      <header className="topbar">
        <Link to={activeApp.home} className="topbar-brand" aria-label={`rmmagic — ${me.tenant.name}`}>
          <span className="brand-mark">
            <ZapIcon size={15} />
          </span>
          <span className="tenant-status" aria-hidden="true" />
          <span className="tenant-name">{me.tenant.name}</span>
        </Link>
        <button
          type="button"
          className="nav-burger icon-btn"
          onClick={() => setNavOpen((o) => !o)}
          aria-label="Toggle navigation"
          aria-expanded={navOpen}
          style={{ alignSelf: "center", marginLeft: 4 }}
        >
          <MenuIcon />
        </button>
        <nav className="app-tabs" aria-label="Apps">
          {apps.map((app) => {
            const Icon = app.icon;
            const active = app.id === activeApp.id;
            return (
              <Link
                key={app.id}
                to={app.home}
                title={app.label}
                aria-current={active ? "page" : undefined}
                className={active ? "active" : ""}
              >
                <Icon />
                <span className="tab-label">{app.label}</span>
              </Link>
            );
          })}
        </nav>
        <div className="topbar-center">
          <button
            type="button"
            className="search-trigger"
            onClick={() => setPaletteOpen(true)}
            aria-label="Search pages and devices"
          >
            <SearchIcon />
            <span className="search-trigger-text">Search pages, devices, actions…</span>
            <kbd>{isMac ? "⌘" : "Ctrl"} K</kbd>
          </button>
        </div>
        <div className="topbar-actions">
          <button
            type="button"
            className={`ask-ai${assistantOpen ? " active" : ""}`}
            onClick={() => setAssistantOpen((o) => !o)}
            aria-pressed={assistantOpen}
          >
            <span aria-hidden="true">✦</span>
            <span className="ask-ai-text">Ask AI</span>
          </button>
          <button
            type="button"
            className="icon-btn"
            onClick={toggle}
            title={`Switch to ${theme === "dark" ? "light" : "dark"} mode`}
            aria-label="Toggle color theme"
          >
            {theme === "dark" ? <SunIcon /> : <MoonIcon />}
          </button>
          <span className="who-divider" />
          <UserMenu email={me.user.email} tenant={me.tenant.name} onLogout={() => void onLogout()} />
        </div>
      </header>
      <div className="shell-body">
        <aside className="rail">
          <nav aria-label={`${activeApp.label} navigation`}>
            {groups.map((section, i) => {
              const Icon = section.icon;
              const active = current?.section.id === section.id;
              const sep =
                i > 0 && !section.bottom && !!section.group && section.group !== groups[i - 1].group;
              return (
                <Fragment key={section.id}>
                  {sep && <div className="rail-sep" role="presentation" />}
                  <Link
                    to={sectionTarget(section)}
                    aria-label={section.title}
                    aria-current={active ? "page" : undefined}
                    data-label={section.title}
                    onClick={() => setNavOpen(false)}
                    className={[active ? "active" : "", section.bottom ? "rail-bottom" : ""].filter(Boolean).join(" ")}
                  >
                    <Icon />
                    <span className="rail-label">{section.title}</span>
                  </Link>
                </Fragment>
              );
            })}
          </nav>
        </aside>
        <div className="shell-main">
          <main className={`content${isDashboard ? " content-wide" : ""}`}>
            {current && <SectionTabs section={current.section} home={activeApp.home} />}
            <AskAIContext.Provider value={askAssistant}>
              <Outlet />
            </AskAIContext.Provider>
          </main>
        </div>
        {issueEl && (
          <AskAIContext.Provider value={askAssistant}>
            <IssuePopover el={issueEl} onClose={() => setIssueEl(null)} onAsk={askAboutIssue} />
          </AskAIContext.Provider>
        )}
        {/* Docked to the right: the page makes room instead of being covered. */}
        <Assistant open={assistantOpen} onClose={() => setAssistantOpen(false)} ask={assistantAsk} />
      </div>
      {navOpen && (
        <div className="nav-scrim" onClick={() => setNavOpen(false)} />
      )}
      {paletteOpen && (
        <CommandPalette
          nav={paletteNav}
          actions={paletteActions}
          canReadDevices={can("devices.read")}
          onClose={() => setPaletteOpen(false)}
        />
      )}
    </div>
  );
}
