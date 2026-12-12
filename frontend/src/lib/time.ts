import { get, readable, writable } from "svelte/store";

// Shared clock: re-renders every 30s so relative times keep ticking
// without a reload. Single interval no matter how many timestamps show.
export const now = readable(Date.now(), (set) => {
  const t = setInterval(() => set(Date.now()), 30_000);
  return () => clearInterval(t);
});

// Per-user clock format from /api/v1/me. null = no explicit choice, so the
// viewer's language/locale decides. true = 24-hour, false = 12-hour.
// Applied on every me() load, including right after sign-in.
export const clock24h = writable<boolean | null>(null);

// Intl resolves hour12 from the locale (e.g. de-DE -> 24h, en-US -> 12h).
// An explicit locale keeps this pure and testable outside the browser.
export function localeUses24h(locale?: string): boolean {
  const loc = locale ?? (typeof navigator !== "undefined" ? navigator.language : undefined);
  try {
    return new Intl.DateTimeFormat(loc, { hour: "numeric" }).resolvedOptions().hour12 === false;
  } catch {
    return false;
  }
}

function uses24h(pref: boolean | null, locale?: string): boolean {
  return pref === null ? localeUses24h(locale) : pref;
}

export function formatRelative(iso: string, at: number): string {
  const d = at - new Date(iso).getTime();
  if (Number.isNaN(d) || d < 0) return "just now";
  const m = Math.floor(d / 60_000);
  if (m < 1) return "just now";
  if (m < 60) return `${m}m ago`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h}h ago`;
  const days = Math.floor(h / 24);
  if (days < 30) return `${days}d ago`;
  const months = Math.floor(days / 30);
  if (months < 12) return `${months}mo ago`;
  return `${Math.floor(months / 12)}y ago`;
}

// Absolute time in the viewer's locale, e.g. "10/27/2026, 11:05:00 AM" for
// 12h or "27.10.2026, 11:05:00" for de-DE/24h. Pass $clock24h from templates
// so a preference change re-renders immediately.
export function formatLocal(iso: string, pref: boolean | null = get(clock24h), locale?: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(locale, { hour12: !uses24h(pref, locale) });
}

// Like formatLocal but in an explicit IANA time zone (e.g. a cron monitor's
// own zone) instead of the viewer's. Same clock24h/locale rules; an empty
// zone falls back to the viewer's zone. Throws on an invalid zone — callers
// that accept user-entered zones should catch and fall back.
export function formatInTimeZone(iso: string, timeZone: string, pref: boolean | null = get(clock24h), locale?: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return new Intl.DateTimeFormat(locale, {
    timeZone: timeZone || undefined,
    dateStyle: "medium",
    timeStyle: "short",
    hour12: !uses24h(pref, locale),
  }).format(d);
}

// Bucket labels from the API are "YYYY-MM-DD HH:MM" (or date-only for wide
// ranges). Keep the existing compact "MM-DD HH:MM" shape, but render the
// hour in the signed-in user's format too.
function chartHour(label: string, pref: boolean | null, locale?: string): { date: string; time: string } | null {
  const m = /^(\d{4}-\d{2}-\d{2}) (\d{2}):(\d{2})$/.exec(label);
  if (!m) return null;
  if (uses24h(pref, locale)) return { date: m[1], time: `${m[2]}:${m[3]}` };
  const hour = Number(m[2]);
  return { date: m[1], time: `${hour % 12 || 12}:${m[3]} ${hour < 12 ? "AM" : "PM"}` };
}

export function formatChartLabel(label: string, pref: boolean | null = get(clock24h), locale?: string): string {
  if (/^\d{4}-\d{2}-\d{2}$/.test(label)) return label.slice(5);
  const parts = chartHour(label, pref, locale);
  return parts ? `${parts.date.slice(5)} ${parts.time}` : label;
}

// Tooltip headers keep the full date, with only the hour localized.
export function formatChartTooltip(label: string, pref: boolean | null = get(clock24h), locale?: string): string {
  const parts = chartHour(label, pref, locale);
  return parts ? `${parts.date}, ${parts.time}` : label;
}

// Canonical UTC form for tooltips, e.g. "2026-10-27T11:05:00Z".
export function formatUTC(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace(/\.\d{3}Z$/, "Z");
}

// Duration in the reader's locale, e.g. "12.34 ms" or "1,23 s" for de-DE.
export function formatDuration(
  ms: number | null | undefined,
  prefOrLocale?: boolean | null | string,
  locale?: string,
): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return "—";
  let loc = locale;
  if (typeof prefOrLocale === "string") {
    loc = prefOrLocale;
  }
  const resolvedLocale =
    loc ?? (typeof navigator !== "undefined" ? navigator.language : undefined);
  const fmt = (value: number, digits: number) =>
    new Intl.NumberFormat(resolvedLocale, {
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
    }).format(value);
  if (ms < 1) return `${fmt(ms, 2)} ms`;
  if (ms < 1000) return `${fmt(ms, 1)} ms`;
  return `${fmt(ms / 1000, 2)} s`;
}
