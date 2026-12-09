// Project slugs are built here: the server stores the slug as-is
// (internal/projects Create inserts it verbatim), so this is the rule.
//
// Runs of non-[a-z0-9] characters (spaces, underscores, dashes, ...) collapse
// to a single "-", and leading/trailing dashes are stripped.
export function slugify(s: string): string {
  return s.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
}
