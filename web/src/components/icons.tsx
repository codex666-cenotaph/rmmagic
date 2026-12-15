// Minimal feather-style stroke icons for the sidebar. They inherit
// `currentColor` and a 1.8 stroke so they match the nav text in both
// themes. Sized 18px to sit beside 14px labels.

type IconProps = { size?: number };

function Svg({
  size = 18,
  children,
}: IconProps & { children: React.ReactNode }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {children}
    </svg>
  );
}

export function ZapIcon({ size = 15 }: IconProps) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="currentColor"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2" />
    </svg>
  );
}

export function DashboardIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="3" y="3" width="7" height="9" rx="1" />
      <rect x="14" y="3" width="7" height="5" rx="1" />
      <rect x="14" y="12" width="7" height="9" rx="1" />
      <rect x="3" y="16" width="7" height="5" rx="1" />
    </Svg>
  );
}

export function DevicesIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="2" y="4" width="20" height="13" rx="2" />
      <path d="M8 21h8M12 17v4" />
    </Svg>
  );
}

export function LayersIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M12 3 2 8l10 5 10-5-10-5z" />
      <path d="m2 13 10 5 10-5" />
      <path d="m2 18 10 5 10-5" />
    </Svg>
  );
}

export function EnrollIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M12 5v14M5 12h14" />
    </Svg>
  );
}

export function AlertsIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
      <path d="M13.7 21a2 2 0 0 1-3.4 0" />
    </Svg>
  );
}

/** A management pack: a box. */
export function PacksIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M21 8 12 3 3 8v8l9 5 9-5V8z" />
      <path d="M3 8l9 5 9-5M12 13v8" />
    </Svg>
  );
}

export function ScriptsIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M8 9l-3 3 3 3M16 9l3 3-3 3M13 6l-2 12" />
    </Svg>
  );
}

export function JobsIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <polygon points="6 4 20 12 6 20 6 4" />
    </Svg>
  );
}

export function SchedulesIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 7v5l3 2" />
    </Svg>
  );
}

export function HealthIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M3 12h4l2 5 4-10 2 5h6" />
    </Svg>
  );
}

export function CustomersIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M3 21V8l6-4 6 4v13" />
      <path d="M15 21V11l6 4v6M7 9h0M7 13h0M7 17h0" />
    </Svg>
  );
}

export function UsersIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" />
      <circle cx="9" cy="7" r="4" />
      <path d="M22 21v-2a4 4 0 0 0-3-3.87" />
    </Svg>
  );
}

export function TokensIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <circle cx="8" cy="15" r="4" />
      <path d="M10.8 12.2 20 3M16 7l3 3M18 5l3 3" />
    </Svg>
  );
}

export function ReportIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z" />
      <path d="M14 3v5h5M9 17v-3M12 17v-6M15 17v-2" />
    </Svg>
  );
}

export function DownloadIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M12 4v11M7 10l5 5 5-5M5 20h14" />
    </Svg>
  );
}

export function AuditIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z" />
      <path d="M14 3v5h5M9 13h6M9 17h6" />
    </Svg>
  );
}

export function AppsIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="3" y="3" width="7" height="7" rx="1" />
      <rect x="14" y="3" width="7" height="7" rx="1" />
      <rect x="3" y="14" width="7" height="7" rx="1" />
      <path d="M17.5 14v7M14 17.5h7" />
    </Svg>
  );
}

export function RocketIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M4.5 16.5c-1.5 1.3-2 5-2 5s3.7-.5 5-2c.7-.8.7-2.1-.1-2.9a2.2 2.2 0 0 0-2.9-.1z" />
      <path d="m12 15-3-3a22 22 0 0 1 2-3.9A12.9 12.9 0 0 1 22 2c0 2.7-.8 7.5-6 11a22.4 22.4 0 0 1-4 2z" />
      <path d="M9 12H4s.6-3 2-4c1.6-1.1 5 0 5 0M12 15v5s3-.6 4-2c1.1-1.6 0-5 0-5" />
    </Svg>
  );
}

export function UpdatesIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M21 12a9 9 0 1 1-3-6.7L21 8" />
      <path d="M21 3v5h-5" />
    </Svg>
  );
}

export function SettingsIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.9.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.9l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.9.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.9-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.9V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z" />
    </Svg>
  );
}

// --- top-level app switcher + CloudManager ---

export function RmmIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="2" y="4" width="20" height="13" rx="2" />
      <path d="M8 21h8M12 17v4" />
      <path d="m7 11 2.5-2.5L12 11l2.5-2.5L17 11" />
    </Svg>
  );
}

export function CloudIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M17.5 19H8a5 5 0 1 1 .9-9.9A6 6 0 0 1 20 11.5 3.75 3.75 0 0 1 17.5 19z" />
    </Svg>
  );
}

export function ServerIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="3" y="3" width="18" height="7" rx="1.5" />
      <rect x="3" y="14" width="18" height="7" rx="1.5" />
      <path d="M7 6.5h.01M7 17.5h.01M11 6.5h6M11 17.5h6" />
    </Svg>
  );
}

/** A cluster: servers behind one shared entry point. */
export function NetworkIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="9" y="2" width="6" height="5" rx="1" />
      <rect x="2" y="17" width="6" height="5" rx="1" />
      <rect x="16" y="17" width="6" height="5" rx="1" />
      <path d="M12 7v5M5 17v-2.5a2.5 2.5 0 0 1 2.5-2.5h9a2.5 2.5 0 0 1 2.5 2.5V17" />
    </Svg>
  );
}

export function TenantIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="m12 2 9 5-9 5-9-5 9-5z" />
      <path d="m3 12 9 5 9-5" />
      <path d="m3 16.5 9 5 9-5" />
    </Svg>
  );
}

export function MoveIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M4 7h13M14 4l3 3-3 3" />
      <path d="M20 17H7M10 14l-3 3 3 3" />
    </Svg>
  );
}

export function TemplateIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <rect x="3" y="3" width="7" height="7" rx="1.5" />
      <rect x="14" y="3" width="7" height="7" rx="1.5" />
      <rect x="3" y="14" width="7" height="7" rx="1.5" />
      <path d="M17.5 14v7M14 17.5h7" />
    </Svg>
  );
}

// --- Action icons (row/toolbar buttons) ---

export function TrashIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M3 6h18" />
      <path d="M8 6V4h8v2" />
      <path d="M6 6l1 14h10l1-14" />
      <path d="M10 11v6M14 11v6" />
    </Svg>
  );
}

export function PlayIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <polygon points="6 4 20 12 6 20 6 4" />
    </Svg>
  );
}

export function EditIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M12 20h9" />
      <path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z" />
    </Svg>
  );
}

export function ArchiveIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="2" y="3" width="20" height="5" rx="1" />
      <path d="M4 8v12h16V8" />
      <path d="M10 12h4" />
    </Svg>
  );
}

export function ShieldCheckIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z" />
      <path d="m9 12 2 2 4-4" />
    </Svg>
  );
}

export function ShieldOffIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z" />
      <path d="M9 9l6 6M15 9l-6 6" />
    </Svg>
  );
}

/** Probe: a pulse line, "check the server now". */
export function PulseIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M3 12h4l3-8 4 16 3-8h4" />
    </Svg>
  );
}

/** Find stacks on disk: a folder with a magnifier. */
export function FolderSearchIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M10 19H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h5l2 2h8a1 1 0 0 1 1 1v3" />
      <circle cx="16.5" cy="15.5" r="3.5" />
      <path d="m19 18 2.5 2.5" />
    </Svg>
  );
}

/** Clean up: an eraser. */
export function EraserIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="m7 21-4.3-4.3a1 1 0 0 1 0-1.4l10-10a1 1 0 0 1 1.4 0l5.6 5.6a1 1 0 0 1 0 1.4L11 21" />
      <path d="M22 21H7" />
      <path d="m5 11 9 9" />
    </Svg>
  );
}

// --- More row-action icons ---

export function CheckIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M20 6 9 17l-5-5" />
    </Svg>
  );
}

/** Revoke (a token): a broken link. */
export function UnlinkIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M9 17H7a5 5 0 0 1 0-10h2M15 7h2a5 5 0 0 1 4 8" />
      <path d="M8 12h3M3 3l18 18" />
    </Svg>
  );
}

/** Cancel / end something in progress: an octagon with a cross. */
export function OctagonXIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M8 2h8l6 6v8l-6 6H8l-6-6V8Z" />
      <path d="m15 9-6 6M9 9l6 6" />
    </Svg>
  );
}

export function PauseIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="6" y="5" width="4" height="14" rx="1" />
      <rect x="14" y="5" width="4" height="14" rx="1" />
    </Svg>
  );
}

export function StopIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="6" y="6" width="12" height="12" rx="1.5" />
    </Svg>
  );
}

/** Redeploy / retry: a clockwise arrow. */
export function RedoIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M21 12a9 9 0 1 1-2.6-6.4L21 8" />
      <path d="M21 3v5h-5" />
    </Svg>
  );
}

/** Restore from a backup: a counter-clockwise arrow around a clock hand. */
export function HistoryIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M3 12a9 9 0 1 0 2.6-6.4L3 8" />
      <path d="M3 3v5h5" />
      <path d="M12 7v5l3 2" />
    </Svg>
  );
}

export function CopyIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="9" y="9" width="12" height="12" rx="2" />
      <path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1" />
    </Svg>
  );
}

export function PlusIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M12 5v14M5 12h14" />
    </Svg>
  );
}

export function XIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M18 6 6 18M6 6l12 12" />
    </Svg>
  );
}

/** Delete a record (not its data): a circle with a cross. */
export function XCircleIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <circle cx="12" cy="12" r="9" />
      <path d="m15 9-6 6M9 9l6 6" />
    </Svg>
  );
}

export function EyeIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Z" />
      <circle cx="12" cy="12" r="3" />
    </Svg>
  );
}

export function MapPinIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M20 10c0 6-8 12-8 12S4 16 4 10a8 8 0 0 1 16 0Z" />
      <circle cx="12" cy="10" r="3" />
    </Svg>
  );
}

/** Assign a role: an ID badge with a plus. */
export function BadgePlusIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="3" y="5" width="18" height="14" rx="2" />
      <circle cx="9" cy="11" r="2" />
      <path d="M6 16c.6-1.4 1.7-2 3-2s2.4.6 3 2" />
      <path d="M17 9v4M15 11h4" />
    </Svg>
  );
}

export function UserCheckIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <circle cx="9" cy="8" r="4" />
      <path d="M2 21v-1a6 6 0 0 1 6-6h2a6 6 0 0 1 6 6v1" />
      <path d="m16 11 2 2 4-4" />
    </Svg>
  );
}

export function UserXIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <circle cx="9" cy="8" r="4" />
      <path d="M2 21v-1a6 6 0 0 1 6-6h2a6 6 0 0 1 6 6v1" />
      <path d="m17 8 5 5M22 8l-5 5" />
    </Svg>
  );
}

/** Upgrade: an arrow up in a circle. */
export function UpgradeIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <circle cx="12" cy="12" r="9" />
      <path d="m8 12 4-4 4 4M12 16V8" />
    </Svg>
  );
}

/** Cut over / proceed: an arrow right in a circle. */
export function ArrowRightCircleIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <circle cx="12" cy="12" r="9" />
      <path d="m12 16 4-4-4-4M8 12h8" />
    </Svg>
  );
}

/** Skip a step. */
export function SkipIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="m5 4 10 8-10 8V4Z" />
      <path d="M19 5v14" />
    </Svg>
  );
}

/** Remote control: a monitor with a play mark. */
export function ScreenIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="2" y="4" width="20" height="13" rx="2" />
      <path d="M8 21h8M12 17v4" />
      <path d="m10 8 4 2.5-4 2.5z" />
    </Svg>
  );
}

/** A folder. */
export function FolderIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M4 20h16a1 1 0 0 0 1-1V8a1 1 0 0 0-1-1h-8l-2-3H4a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1z" />
    </Svg>
  );
}

/** A file. */
export function FileIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M14 3H6a1 1 0 0 0-1 1v16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V8z" />
      <path d="M14 3v5h5" />
    </Svg>
  );
}

/** Update OS: a monitor with a download arrow. */
export function OSUpdateIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <rect x="2" y="3" width="20" height="14" rx="2" />
      <path d="M8 21h8M12 17v4" />
      <path d="M12 6v7M9 10l3 3 3-3" />
    </Svg>
  );
}

/** Restart a device: a power symbol. */
export function RestartIcon(p: IconProps) {
  return (
    <Svg size={p.size ?? 15}>
      <path d="M12 2v10" />
      <path d="M18.4 6.6a9 9 0 1 1-12.8 0" />
    </Svg>
  );
}

/** OS patching section: a shield with a down arrow. */
export function PatchIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M12 3 4 6v6c0 4.5 3.4 8.3 8 9 4.6-.7 8-4.5 8-9V6l-8-3Z" />
      <path d="M12 8v7M9 12l3 3 3-3" />
    </Svg>
  );
}

/** Knowledge: what to do about an alert. */
export function BookIcon(p: IconProps) {
  return (
    <Svg {...p}>
      <path d="M4 19.5V5a2 2 0 0 1 2-2h14v16H6a2 2 0 0 0-2 2.5z" />
      <path d="M6 21h14M9 7h7M9 11h5" />
    </Svg>
  );
}
