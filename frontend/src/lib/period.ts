// Trailing window used by performance list reads. 90 days is the default
// and the ceiling: a legacy `all` value from a link or a saved view maps
// onto it rather than widening the query.
export const performancePeriods = ["7d", "30d", "90d"] as const;
export type PerformancePeriod = (typeof performancePeriods)[number];

export function isPerformancePeriod(v: unknown): v is PerformancePeriod {
  return typeof v === "string" && (performancePeriods as readonly string[]).includes(v);
}

export function normalizePerformancePeriod(v: unknown): PerformancePeriod {
  return isPerformancePeriod(v) ? v : "90d";
}
