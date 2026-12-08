import { describe, expect, test } from "bun:test";
import {
  deltaTone,
  formatDelta,
  percentChange,
  segmentPercent,
  toneClass,
} from "./performance";

describe("percentChange", () => {
  test("compares against a previous window of the same length", () => {
    expect(percentChange(150, 100)).toBe(50);
    expect(percentChange(80, 100)).toBe(-20);
  });

  test("has no baseline when the previous window was empty", () => {
    expect(percentChange(10, 0)).toBeNull();
    expect(percentChange(Number.NaN, 10)).toBeNull();
  });
});

describe("formatDelta", () => {
  test("labels signed change", () => {
    expect(formatDelta(150, 100)).toBe("vs previous: +50.0%");
    expect(formatDelta(80, 100)).toBe("vs previous: -20.0%");
  });

  test("renders tiny and missing changes without noise", () => {
    expect(formatDelta(100, 100)).toBe("vs previous: 0.0%");
    expect(formatDelta(5, 0)).toBe("vs previous: —");
  });
});

describe("deltaTone", () => {
  test("higher volume and higher failure rate are bad", () => {
    expect(deltaTone(150, 100)).toBe("up");
    expect(deltaTone(80, 100)).toBe("down");
    expect(toneClass(deltaTone(150, 100))).toContain("destructive");
  });

  test("higher throughput can be good", () => {
    expect(deltaTone(150, 100, false)).toBe("down");
  });
});

describe("segmentPercent", () => {
  test("stacked breakdown segments stay within the bar", () => {
    expect(segmentPercent(25, 100)).toBe(25);
    expect(segmentPercent(0.1, 100)).toBe(1);
    expect(segmentPercent(1, 0)).toBe(0);
  });
});
