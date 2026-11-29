import { ComponentType, Fragment, useEffect, useRef, useState } from "react";
import { Link, NavLink, Outlet, useLocation, useNavigate } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { logout } from "./api/client";
import { useAuth } from "./auth";
import { useTheme } from "./theme";
import { Assistant } from "./components/Assistant";
import {
  CommandPalette,
  PaletteAction,
  PaletteNavItem,
} from "./components/CommandPalette";
import {
  AlertsIcon,
  AppsIcon,
  AuditIcon,
  CustomersIcon,
  DashboardIcon,
  DevicesIcon,
  EnrollIcon,
  HealthIcon,
  JobsIcon,
  PoliciesIcon,
  RocketIcon,
  SchedulesIcon,
  ScriptsIcon,
  SettingsIcon,
  TokensIcon,
  UpdatesIcon,
  UsersIcon,
  ZapIcon,
} from "./components/icons";

interface NavItem {
  to: string;
  label: string;
  icon: ComponentType<{ size?: number }>;
  perm?: string;
}

interface NavGroup {
  title: string;
  items: NavItem[];
}

// Grouped by workflow: what you look at (Overview), the fleet you manage
// (Endpoints), how you watch it (Monitoring), what you run on it
// (Automation), who/what it belongs to (Organization), and admin (System).
const NAV: NavGroup[] = [
  {
    title: "Overview",
    items: [{ to: "/dashboard", label: "Dashboard", icon: DashboardIcon }],
  },
  {
    title: "Endpoints",
    items: [
      { to: "/devices", label: "Devices", icon: DevicesIcon },
      {
        to: "/enroll",
        label: "Enrollment",
        icon: EnrollIcon,
        perm: "devices.enroll",
      },
    ],
  },
  {
    title: "Monitoring",
    items: [
      { to: "/alerts", label: "Alerts", icon: AlertsIcon, perm: "alerts.read" },
      {
        to: "/health-checks",
        label: "Health Checks",
        icon: HealthIcon,
        perm: "scripts.read",
      },
      {
        to: "/policies",
        label: "Policies",
        icon: PoliciesIcon,
        perm: "policies.read",
      },
    ],
  },
  {
    title: "Automation",
    items: [
      {
        to: "/scripts",
        label: "Scripts",
        icon: ScriptsIcon,
        perm: "scripts.read",
      },
      { to: "/jobs", label: "Jobs", icon: JobsIcon, perm: "scripts.read" },
      {
        to: "/schedules",
        label: "Schedules",
        icon: SchedulesIcon,
        perm: "scripts.read",
      },
      {
        to: "/deployments",
        label: "App Deployment",
        icon: AppsIcon,
        perm: "apps.read",
      },
      {
        to: "/apps",
        label: "Quick Deploy",
        icon: RocketIcon,
        perm: "apps.deploy",
      },
      {
        to: "/updates",
        label: "Agent Updates",
        icon: UpdatesIcon,
        perm: "devices.read",
      },
    ],
  },
  {
    title: "Organization",
    items: [
      { to: "/customers", label: "Customers", icon: CustomersIcon },
      { to: "/users", label: "Users", icon: UsersIcon },
      { to: "/tokens", label: "API Tokens", icon: TokensIcon },
    ],
  },
  {
    title: "System",
    items: [
      { to: "/audit", label: "Audit Log", icon: AuditIcon },
      { to: "/settings", label: "Settings", icon: SettingsIcon },
    ],
  },
];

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
        </div>
      )}
    </div>
  );
}

export function AppShell() {
  const { me, can } = useAuth();
  const { theme, toggle } = useTheme();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const isDashboard = pathname === "/dashboard";
  const qc = useQueryClient();
  const [navOpen, setNavOpen] = useState(false);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [assistantOpen, setAssistantOpen] = useState(false);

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

  const groups = NAV.map((g) => ({
    ...g,
    items: g.items.filter((item) => !item.perm || can(item.perm)),
  })).filter((g) => g.items.length > 0);

  const paletteNav: PaletteNavItem[] = groups.flatMap((g) =>
    g.items.map((i) => ({ to: i.to, label: i.label, group: g.title, icon: i.icon })),
  );
  const paletteActions: PaletteAction[] = [
    { id: "assistant", label: "Ask the AI assistant", hint: "Assistant", run: () => setAssistantOpen(true) },
    {
      id: "theme",
      label: `Switch to ${theme === "dark" ? "light" : "dark"} theme`,
      hint: "Appearance",
      run: toggle,
    },
    { id: "logout", label: "Log out", hint: "Account", run: () => void onLogout() },
  ];

  // UniFi-style quick tabs in the top bar: the most-used sections.
  const TAB_PATHS = ["/dashboard", "/devices", "/scripts", "/alerts"];
  const allItems = groups.flatMap((g) => g.items);
  const tabs = TAB_PATHS.map((p) => allItems.find((i) => i.to === p)).filter(
    (i): i is NavItem => !!i,
  );
  const bottomPaths = new Set(["/settings"]);

  return (
    <div className={`shell ${navOpen ? "nav-open" : ""}`}>
      <header className="topbar">
        <Link to="/dashboard" className="topbar-brand" aria-label={`rmmagic — ${me.tenant.name}`}>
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
        <nav className="app-tabs" aria-label="Quick sections">
          {tabs.map((item) => {
            const Icon = item.icon;
            return (
              <NavLink
                key={item.to}
                to={item.to}
                aria-label={item.label}
                title={item.label}
                className={({ isActive }) => (isActive ? "active" : "")}
              >
                <Icon />
                <span className="tab-label">{item.label}</span>
              </NavLink>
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
          <nav aria-label="Main">
            {groups.map((group, gi) => (
              <Fragment key={group.title}>
                {gi > 0 && group.items.some((i) => !bottomPaths.has(i.to)) && (
                  <div className="rail-sep" role="presentation" />
                )}
                {group.items.map((item) => {
                  const Icon = item.icon;
                  return (
                    <NavLink
                      key={item.to}
                      to={item.to}
                      aria-label={item.label}
                      data-label={item.label}
                      onClick={() => setNavOpen(false)}
                      className={({ isActive }) =>
                        [isActive ? "active" : "", bottomPaths.has(item.to) ? "rail-bottom" : ""]
                          .filter(Boolean)
                          .join(" ")
                      }
                    >
                      <Icon />
                      <span className="rail-label">{item.label}</span>
                    </NavLink>
                  );
                })}
              </Fragment>
            ))}
          </nav>
        </aside>
        <div className="shell-main">
          <main className={`content${isDashboard ? " content-wide" : ""}`}>
            <Outlet />
          </main>
        </div>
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
      <Assistant open={assistantOpen} onClose={() => setAssistantOpen(false)} />
    </div>
  );
}
