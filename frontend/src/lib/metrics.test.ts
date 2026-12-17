import { describe, expect, test } from "bun:test";
import {
  aggregateLabel,
  defaultAggregates,
  formatMetricValue,
  metricAggregates,
  monitorRuleText,
  windowLabel,
} from "$lib/metrics";

describe("metricAggregates", () => {
  test("counters only fold by sum and rates", () => {
    expect(metricAggregates.counter).toEqual(["sum", "per_second", "per_minute"]);
  });
  test("gauges have no percentiles", () => {
    expect(metricAggregates.gauge).not.toContain("p95");
    expect(metricAggregates.gauge).toContain("last");
  });
  test("distributions offer percentiles", () => {
    expect(metricAggregates.distribution).toContain("p99");
  });
  test("defaults per type", () => {
    expect(defaultAggregates("counter")).toEqual(["sum"]);
    expect(defaultAggregates("gauge")).toEqual(["avg"]);
    expect(defaultAggregates("distribution")).toEqual(["p50", "p95", "p99"]);
  });
});

describe("formatMetricValue", () => {
  test("integers and decimals", () => {
    expect(formatMetricValue(245)).toBe("245");
    expect(formatMetricValue(245.7)).toBe("245.7");
    expect(formatMetricValue(null)).toBe("—");
  });
  test("small values use exponential", () => {
    expect(formatMetricValue(0.0000123)).toContain("e");
  });
});

describe("monitorRuleText", () => {
  test("reads like the issue message", () => {
    expect(
      monitorRuleText({ aggregate: "p95", metricName: "checkout.duration", comparison: "above", threshold: 1500, windowMinutes: 15 }),
    ).toBe("p95 of checkout.duration above 1,500 over the last 15 minutes");
    expect(windowLabel(120)).toBe("2 hours");
  });
  test("labels", () => {
    expect(aggregateLabel("per_minute")).toBe("Per minute");
    expect(aggregateLabel("bogus")).toBe("bogus");
  });
});
