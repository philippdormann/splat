import { describe, expect, it } from "bun:test";
import { slugify } from "./slug";

// Pins the frontend project-slug rule. The server stores project slugs
// verbatim (internal/projects), so this function is authoritative for them.
// It intentionally differs from the Go teams slugify (internal/teams) in one
// edge: a non-ASCII letter between alphanumerics becomes a "-" separator
// here, while the Go version drops it (slugify("aéb") is "a-b" here, "ab" in
// teams). For ASCII inputs — including "_", "--" and leading/trailing
// separators — the two agree.
describe("slugify", () => {
  it("lowercases and dashes spaces", () => {
    expect(slugify("My Cool Project")).toBe("my-cool-project");
  });

  it("treats underscores as separators and collapses runs", () => {
    expect(slugify("my_project__name")).toBe("my-project-name");
    expect(slugify("a--b")).toBe("a-b");
    expect(slugify("a - _ b")).toBe("a-b");
  });

  it("strips leading and trailing separators", () => {
    expect(slugify("--Hello--")).toBe("hello");
    expect(slugify("  padded  ")).toBe("padded");
    expect(slugify("_under_")).toBe("under");
  });

  it("keeps digits and strips punctuation runs", () => {
    expect(slugify("App 2.0!")).toBe("app-2-0");
  });

  it("returns empty for separator-only input", () => {
    expect(slugify("")).toBe("");
    expect(slugify("--__--")).toBe("");
  });

  it("turns an interior non-ASCII letter into a separator (documented divergence from Go teams slugify)", () => {
    expect(slugify("aéb")).toBe("a-b");
    expect(slugify("Café App")).toBe("caf-app");
  });
});
