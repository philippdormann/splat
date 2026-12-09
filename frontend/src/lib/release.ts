// Crash-free percentage tiers shared by the releases pages: green at
// 99%+, amber at 95%+, red below.
export function tier(pct: number): string {
  if (pct >= 99) return "text-green-700 dark:text-green-400";
  if (pct >= 95) return "text-amber-700 dark:text-amber-400";
  return "text-destructive";
}
