import { describe, expect, it } from "bun:test";
import { get } from "svelte/store";
import { clock24h, formatChartLabel, formatChartTooltip, formatLocal, localeUses24h } from "./time";

process.env.TZ = "UTC";

describe("locale default", () => {
  it("derives hour12 from the locale", () => {
    expect(localeUses24h("de-DE")).toBe(true);
    expect(localeUses24h("en-GB")).toBe(true);
    expect(localeUses24h("en-US")).toBe(false);
  });

  it("starts unset so the locale decides", () => {
    expect(get(clock24h)).toBeNull();
  });
});

describe("formatLocal", () => {
  const iso = "2026-10-27T15:05:00Z";

  it("honours an explicit 24-hour preference", () => {
    const out = formatLocal(iso, true, "en-US");
    expect(out).toContain("15:05");
    expect(out).not.toContain("PM");
  });

  it("honours an explicit 12-hour preference", () => {
    const out = formatLocal(iso, false, "en-US");
    expect(out).toContain("3:05");
    expect(out).toContain("PM");
  });

  it("falls back to the locale when unset", () => {
    expect(formatLocal(iso, null, "de-DE")).toContain("15:05");
    const us = formatLocal(iso, null, "en-US");
    expect(us).toContain("3:05");
    expect(us).toContain("PM");
  });

  it("passes invalid input through", () => {
    expect(formatLocal("not-a-date", true, "en-US")).toBe("not-a-date");
  });
});

describe("formatChartLabel", () => {
  it("keeps the compact form in 24-hour mode", () => {
    expect(formatChartLabel("2026-10-27 15:00", true, "en-US")).toBe("10-27 15:00");
  });

  it("converts the hour in 12-hour mode", () => {
    expect(formatChartLabel("2026-10-27 15:00", false, "en-US")).toBe("10-27 3:00 PM");
    expect(formatChartLabel("2026-10-27 00:00", false, "en-US")).toBe("10-27 12:00 AM");
    expect(formatChartLabel("2026-10-27 12:00", false, "en-US")).toBe("10-27 12:00 PM");
  });

  it("falls back to the locale when unset", () => {
    expect(formatChartLabel("2026-10-27 15:00", null, "de-DE")).toBe("10-27 15:00");
    expect(formatChartLabel("2026-10-27 15:00", null, "en-US")).toBe("10-27 3:00 PM");
  });

  it("leaves date-only buckets and unknown labels intact", () => {
    expect(formatChartLabel("2026-10-27", false, "en-US")).toBe("10-27");
    expect(formatChartLabel("custom", false, "en-US")).toBe("custom");
  });
});

describe("formatChartTooltip", () => {
  it("keeps the full date and localizes only the hour", () => {
    expect(formatChartTooltip("2026-10-27 15:00", true, "en-US")).toBe("2026-10-27, 15:00");
    expect(formatChartTooltip("2026-10-27 15:00", false, "en-US")).toBe("2026-10-27, 3:00 PM");
  });

  it("passes through labels without an hour", () => {
    expect(formatChartTooltip("2026-10-27", false, "en-US")).toBe("2026-10-27");
  });
});
