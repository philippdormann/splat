import { describe, expect, it } from "bun:test";
import {
  defaultSidebarPrefs,
  hideSidebarProject,
  reorderSidebarProjects,
  setSidebarSort,
  showSidebarProject,
  visibleSidebarProjects,
  type SidebarProject,
} from "./sidebar";

const projects: SidebarProject[] = [
  { id: 1, name: "Zebra", activity: 2 },
  { id: 2, name: "Alpha", activity: 30 },
  { id: 3, name: "Middle", activity: 10 },
];

const names = (list: SidebarProject[]) => list.map((p) => p.name);

describe("sidebar sort", () => {
  it("uses API order in manual mode with no saved order", () => {
    expect(names(visibleSidebarProjects(projects, defaultSidebarPrefs()))).toEqual(["Zebra", "Alpha", "Middle"]);
  });

  it("sorts by name", () => {
    const prefs = setSidebarSort(projects, defaultSidebarPrefs(), "name");
    expect(names(visibleSidebarProjects(projects, prefs))).toEqual(["Alpha", "Middle", "Zebra"]);
  });

  it("sorts by activity, falling back to name on ties", () => {
    const prefs = setSidebarSort(projects, defaultSidebarPrefs(), "activity");
    expect(names(visibleSidebarProjects(projects, prefs))).toEqual(["Alpha", "Middle", "Zebra"]);
    const tied: SidebarProject[] = [
      { id: 1, name: "B", activity: 1 },
      { id: 2, name: "A", activity: 1 },
    ];
    expect(names(visibleSidebarProjects(tied, prefs))).toEqual(["A", "B"]);
  });
});

describe("sidebar hide", () => {
  it("omits hidden projects but keeps them for later restoring", () => {
    const prefs = hideSidebarProject(defaultSidebarPrefs(), 2);
    expect(names(visibleSidebarProjects(projects, prefs))).toEqual(["Zebra", "Middle"]);
    expect(names(visibleSidebarProjects(projects, showSidebarProject(prefs, 2)))).toEqual(["Zebra", "Alpha", "Middle"]);
  });
});

describe("sidebar manual order", () => {
  it("appends a new project at the end", () => {
    const prefs = reorderSidebarProjects(projects, defaultSidebarPrefs(), 3, 1);
    expect(names(visibleSidebarProjects(projects, prefs))).toEqual(["Middle", "Zebra", "Alpha"]);
    const withNew = [...projects, { id: 4, name: "Brand new", activity: 99 }];
    expect(names(visibleSidebarProjects(withNew, prefs))).toEqual(["Middle", "Zebra", "Alpha", "Brand new"]);
  });

  it("keeps hidden projects out when reordering", () => {
    const hidden = hideSidebarProject(defaultSidebarPrefs(), 1);
    const reordered = reorderSidebarProjects(projects, hidden, 3, 2);
    expect(names(visibleSidebarProjects(projects, reordered))).toEqual(["Middle", "Alpha"]);
    expect(names(visibleSidebarProjects(projects, showSidebarProject(reordered, 1)))).toEqual(["Middle", "Alpha", "Zebra"]);
  });

  it("materialises the current view when dragging out of name sort", () => {
    const byName = setSidebarSort(projects, defaultSidebarPrefs(), "name");
    const reordered = reorderSidebarProjects(projects, byName, 1, 2);
    expect(reordered.sort).toBe("manual");
    expect(names(visibleSidebarProjects(projects, reordered))).toEqual(["Zebra", "Alpha", "Middle"]);
  });

  it("keeps the current view when switching to manual", () => {
    const byName = setSidebarSort(projects, defaultSidebarPrefs(), "name");
    const manual = setSidebarSort(projects, byName, "manual");
    expect(manual.sort).toBe("manual");
    expect(names(visibleSidebarProjects(projects, manual))).toEqual(["Alpha", "Middle", "Zebra"]);
  });

  it("ignores drags to an unknown target", () => {
    const prefs = defaultSidebarPrefs();
    expect(reorderSidebarProjects(projects, prefs, 1, 999)).toBe(prefs);
  });
});
