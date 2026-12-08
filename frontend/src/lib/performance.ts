// Shared presentation helpers for the performance view. Kept free of Svelte
// and browser globals so they can be unit-tested directly.

export type DeltaTone = "up" | "down" | "flat" | "unknown";

/** Relative change against the preceding window of the same length. */
export function percentChange(current: number, previous: number): number | null {
  if (!Number.isFinite(current) || !Number.isFinite(previous) || previous <= 0) return null;
  return ((current - previous) / previous) * 100;
}

export function formatDelta(current: number, previous: number): string {
  const pct = percentChange(current, previous);
  if (pct === null) return "vs previous: —";
  const rounded = Math.abs(pct) < 0.05 ? 0 : pct;
  return `vs previous: ${rounded > 0 ? "+" : ""}${rounded.toFixed(1)}%`;
}

/** `higherIsBad` flips the coloring for metrics where down is good. */
export function deltaTone(
  current: number,
  previous: number,
  higherIsBad = true,
): DeltaTone {
  const pct = percentChange(current, previous);
  if (pct === null || Math.abs(pct) < 0.05) return "unknown";
  const up = pct > 0;
  if (up === higherIsBad) return "up";
  return "down";
}

export function toneClass(tone: DeltaTone): string {
  if (tone === "up") return "text-destructive";
  if (tone === "down") return "text-green-700 dark:text-green-400";
  return "text-muted-foreground";
}

/** Width of a stacked breakdown segment, with a minimum visible sliver. */
export function segmentPercent(part: number, total: number): number {
  if (!Number.isFinite(part) || !Number.isFinite(total) || total <= 0) return 0;
  const pct = (part / total) * 100;
  return pct > 0 && pct < 1 ? 1 : pct;
}
