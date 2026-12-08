import { describe, expect, it } from "bun:test";
import { selfReportingOptions } from "./selfreport";

describe("selfReportingOptions", () => {
  it("stays off without a DSN", () => {
    expect(selfReportingOptions({})).toBeNull();
    expect(selfReportingOptions({ version: "1.2.3" })).toBeNull();
  });

  it("uses the DSN and release from meta", () => {
    expect(
      selfReportingOptions({ selfDsn: "https://key@errors.example.com/1", version: "1.2.3" }),
    ).toEqual({
      dsn: "https://key@errors.example.com/1",
      release: "splat@1.2.3",
    });
  });

  it("falls back to a dev release", () => {
    expect(selfReportingOptions({ selfDsn: "https://key@errors.example.com/1" })?.release).toBe(
      "splat@dev",
    );
  });
});
