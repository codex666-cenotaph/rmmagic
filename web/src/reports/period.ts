// Report periods: presets in the viewer's local time. `to` is exclusive.

import { fmtDay } from "./export";

export type PeriodPreset =
  | "last7"
  | "last30"
  | "last90"
  | "this_month"
  | "last_month"
  | "this_quarter"
  | "last_quarter"
  | "ytd"
  | "last_year"
  | "custom";

export const PERIOD_PRESETS: { id: PeriodPreset; label: string }[] = [
  { id: "last7", label: "Last 7 days" },
  { id: "last30", label: "Last 30 days" },
  { id: "last90", label: "Last 90 days" },
  { id: "this_month", label: "This month" },
  { id: "last_month", label: "Last month" },
  { id: "this_quarter", label: "This quarter" },
  { id: "last_quarter", label: "Last quarter" },
  { id: "ytd", label: "Year to date" },
  { id: "last_year", label: "Last year" },
  { id: "custom", label: "Custom range…" },
];

export interface Period {
  from: Date;
  to: Date;
}

const startOfDay = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate());
const addDays = (d: Date, n: number) => new Date(d.getFullYear(), d.getMonth(), d.getDate() + n);

/** The period for a preset; custom uses from/to as YYYY-MM-DD (to inclusive). */
export function resolvePeriod(p: PeriodPreset, customFrom: string, customTo: string, now = new Date()): Period | null {
  const today = startOfDay(now);
  const tomorrow = addDays(today, 1);
  const q = Math.floor(now.getMonth() / 3);
  switch (p) {
    case "last7":
      return { from: addDays(tomorrow, -7), to: tomorrow };
    case "last30":
      return { from: addDays(tomorrow, -30), to: tomorrow };
    case "last90":
      return { from: addDays(tomorrow, -90), to: tomorrow };
    case "this_month":
      return { from: new Date(now.getFullYear(), now.getMonth(), 1), to: tomorrow };
    case "last_month":
      return { from: new Date(now.getFullYear(), now.getMonth() - 1, 1), to: new Date(now.getFullYear(), now.getMonth(), 1) };
    case "this_quarter":
      return { from: new Date(now.getFullYear(), q * 3, 1), to: tomorrow };
    case "last_quarter":
      return { from: new Date(now.getFullYear(), q * 3 - 3, 1), to: new Date(now.getFullYear(), q * 3, 1) };
    case "ytd":
      return { from: new Date(now.getFullYear(), 0, 1), to: tomorrow };
    case "last_year":
      return { from: new Date(now.getFullYear() - 1, 0, 1), to: new Date(now.getFullYear(), 0, 1) };
    case "custom": {
      if (!customFrom || !customTo) return null;
      const [fy, fm, fd] = customFrom.split("-").map(Number);
      const [ty, tm, td] = customTo.split("-").map(Number);
      const from = new Date(fy, fm - 1, fd);
      const to = new Date(ty, tm - 1, td + 1);
      if (Number.isNaN(from.getTime()) || Number.isNaN(to.getTime()) || from >= to) return null;
      return { from, to };
    }
  }
}

export const MAX_PERIOD_DAYS = 366;

export function periodError(p: Period | null): string | null {
  if (!p) return "Choose a start and end date (the start before the end).";
  if ((p.to.getTime() - p.from.getTime()) / 86_400_000 > MAX_PERIOD_DAYS) return "A report can cover at most 366 days.";
  return null;
}

export const defaultCustomRange = () => {
  const t = new Date();
  return { from: fmtDay(addDays(t, -29)), to: fmtDay(t) };
};
