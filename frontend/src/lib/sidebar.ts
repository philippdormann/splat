// Per-user sidebar layout preferences.
//
// The project list itself comes from the access-scoped API; these settings
// only reorder/hide what that list already contains, so they can never reveal
// a project the user cannot see. Stored in the browser alongside the other UI
// preferences (dashboard range, list filters) rather than on the server: it is
// a view choice, not shared project state.
import { loadPersisted, savePersisted } from "./persisted";

export type SidebarSort = "manual" | "name" | "activity";
export const sidebarSorts: readonly SidebarSort[] = ["manual", "name", "activity"];

export interface SidebarProject {
  id: number;
  name: string;
  // Events in the last 7 days; activity sort falls back to name on ties.
  activity?: number;
}

export interface SidebarPrefs {
  sort: SidebarSort;
  hidden: number[];
  order: number[];
}

const KEY = "splat.sidebar.projects";

export function defaultSidebarPrefs(): SidebarPrefs {
  return { sort: "manual", hidden: [], order: [] };
}

function idList(value: unknown): number[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<number>();
  const out: number[] = [];
  for (const item of value) {
    if (typeof item !== "number" || !Number.isFinite(item) || seen.has(item)) continue;
    seen.add(item);
    out.push(item);
  }
  return out;
}

function isSidebarSort(value: unknown): value is SidebarSort {
  return typeof value === "string" && (sidebarSorts as readonly string[]).includes(value);
}

export function loadSidebarPrefs(): SidebarPrefs {
  const raw = loadPersisted<unknown>(KEY, null);
  if (!raw || typeof raw !== "object") return defaultSidebarPrefs();
  const value = raw as Record<string, unknown>;
  const sort = isSidebarSort(value.sort) ? value.sort : "manual";
  return { sort, hidden: idList(value.hidden), order: idList(value.order) };
}

export function saveSidebarPrefs(prefs: SidebarPrefs): void {
  savePersisted(KEY, prefs);
}

// visibleSidebarProjects applies the saved sort/hide settings to a fresh API
// list. In manual mode, ids saved earlier keep their rank and any new id is
// appended at the end, so a newly created project never jumps into the middle.
export function visibleSidebarProjects<T extends SidebarProject>(projects: T[], prefs: SidebarPrefs): T[] {
  const hidden = new Set(prefs.hidden);
  const visible = projects.filter((p) => !hidden.has(p.id));
  if (prefs.sort === "name") {
    return [...visible].sort((a, b) => a.name.localeCompare(b.name));
  }
  if (prefs.sort === "activity") {
    return [...visible].sort((a, b) => (b.activity ?? 0) - (a.activity ?? 0) || a.name.localeCompare(b.name));
  }
  const rank = new Map(prefs.order.map((id, index) => [id, index]));
  const known = visible.filter((p) => rank.has(p.id));
  const fresh = visible.filter((p) => !rank.has(p.id));
  known.sort((a, b) => (rank.get(a.id) ?? 0) - (rank.get(b.id) ?? 0));
  return [...known, ...fresh];
}

export function hiddenSidebarProjects(projects: SidebarProject[], prefs: SidebarPrefs): SidebarProject[] {
  const hidden = new Set(prefs.hidden);
  return projects.filter((p) => hidden.has(p.id));
}

export function setSidebarSort(projects: SidebarProject[], prefs: SidebarPrefs, sort: SidebarSort): SidebarPrefs {
  // Switching to manual keeps what is on screen as the starting order;
  // otherwise the list would jump back to the API's order mid-customization.
  if (sort === "manual" && prefs.sort !== "manual") {
    return { ...prefs, sort, order: visibleSidebarProjects(projects, prefs).map((p) => p.id) };
  }
  return { ...prefs, sort };
}

export function hideSidebarProject(prefs: SidebarPrefs, id: number): SidebarPrefs {
  return { ...prefs, hidden: idList([...prefs.hidden, id]) };
}

export function showSidebarProject(prefs: SidebarPrefs, id: number): SidebarPrefs {
  return { ...prefs, hidden: prefs.hidden.filter((v) => v !== id) };
}

// reorderSidebarProjects moves draggedId to targetId's position. It first
// materialises the current view as an explicit order so switching from name or
// activity sort to a manual drag keeps what the user was looking at.
export function reorderSidebarProjects(
  projects: SidebarProject[],
  prefs: SidebarPrefs,
  draggedID: number,
  targetID: number,
): SidebarPrefs {
  if (draggedID === targetID) return prefs;
  const current = visibleSidebarProjects(projects, prefs).map((p) => p.id);
  const from = current.indexOf(draggedID);
  const to = current.indexOf(targetID);
  if (from < 0 || to < 0) return prefs;
  const order = [...current];
  order.splice(from, 1);
  order.splice(to, 0, draggedID);
  return { ...prefs, sort: "manual", order };
}
