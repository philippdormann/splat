import { describe, expect, it } from "bun:test";
import { isPlainPrimaryClick } from "./links";

const base = { button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false };

describe("isPlainPrimaryClick", () => {
  it("accepts a plain left click", () => {
    expect(isPlainPrimaryClick(base)).toBe(true);
  });

  it("rejects modified clicks (new tab / new window)", () => {
    expect(isPlainPrimaryClick({ ...base, metaKey: true })).toBe(false);
    expect(isPlainPrimaryClick({ ...base, ctrlKey: true })).toBe(false);
    expect(isPlainPrimaryClick({ ...base, shiftKey: true })).toBe(false);
    expect(isPlainPrimaryClick({ ...base, altKey: true })).toBe(false);
  });

  it("rejects non-primary buttons (middle/right click)", () => {
    expect(isPlainPrimaryClick({ ...base, button: 1 })).toBe(false);
    expect(isPlainPrimaryClick({ ...base, button: 2 })).toBe(false);
  });
});
