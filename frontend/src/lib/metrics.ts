import type { MetricType } from "$lib/api";

// Aggregates a metric type offers, mirroring the server's validation:
// counters only fold by sum/rates, gauges by everything but
// percentiles, distributions by everything. The first entry is the
// type's default chart aggregate.
export const metricAggregates: Record<MetricType, string[]> = {
  counter: ["sum", "per_second", "per_minute"],
  gauge: ["avg", "last", "min", "max", "sum", "count", "per_second", "per_minute"],
  distribution: ["p95", "p50", "p75", "p90", "p99", "avg", "sum", "min", "max", "count", "per_second", "per_minute"],
};

export const aggregateLabels: Record<string, string> = {
  sum: "Sum",
  avg: "Average",
  count: "Count",
  min: "Min",
  max: "Max",
  last: "Last",
  per_second: "Per second",
  per_minute: "Per minute",
  p50: "p50",
  p75: "p75",
  p90: "p90",
  p95: "p95",
  p99: "p99",
};

export function aggregateLabel(agg: string): string {
  return aggregateLabels[agg] ?? agg;
}

// defaultAggregates is the chart selection a fresh metric page starts
// with: distributions lead with their headline percentile and can
// overlay the other percentiles.
export function defaultAggregates(type: MetricType): string[] {
  if (type === "distribution") return ["p50", "p95", "p99"];
  return [metricAggregates[type][0]];
}

// formatMetricValue renders a sample/aggregate value the way the Go
// side does ('g' formatting), trimming float noise for display.
export function formatMetricValue(v: number | null | undefined): string {
  if (v === null || v === undefined) return "—";
  if (!Number.isFinite(v)) return String(v);
  if (v !== 0 && Math.abs(v) < 0.001) return v.toExponential(2);
  if (Number.isInteger(v)) return v.toLocaleString();
  return String(parseFloat(v.toPrecision(6)));
}

export function windowLabel(minutes: number): string {
  if (minutes >= 60 && minutes % 60 === 0) {
    const h = minutes / 60;
    return h === 1 ? "1 hour" : `${h} hours`;
  }
  return minutes === 1 ? "1 minute" : `${minutes} minutes`;
}

export function monitorRuleText(m: {
  aggregate: string;
  metricName: string;
  comparison: string;
  threshold: number;
  windowMinutes: number;
}): string {
  return `${aggregateLabel(m.aggregate)} of ${m.metricName} ${m.comparison} ${formatMetricValue(m.threshold)} over the last ${windowLabel(m.windowMinutes)}`;
}
