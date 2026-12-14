// Helpers for using real <a href> elements inside the SPA: a plain primary
// click is routed in-page (no reload), while Ctrl/Cmd/Shift+click and
// middle-click are left to the browser so they open a new tab — and the
// href gives hover URL previews and copy-link for free.

export interface ClickLike {
  button: number;
  metaKey: boolean;
  ctrlKey: boolean;
  shiftKey: boolean;
  altKey: boolean;
}

/** True for an unmodified primary-button click that the SPA should handle. */
export function isPlainPrimaryClick(e: ClickLike): boolean {
  return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
}

/** Open an in-app path in a new tab (for row clicks, which have no href). */
export function openPathInNewTab(path: string): void {
  window.open(path, "_blank", "noopener");
}
