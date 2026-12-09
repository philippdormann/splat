import { writable, type Writable } from "svelte/store";

// Per-code "copied" flags for recovery-code lists: copyCode writes the code
// to the clipboard and marks it copied for 2s. Clipboard failures are
// silent — the codes stay visible to copy manually. Re-copying a code
// restarts its 2s window.
export function createCodeCopier(): {
  copied: Writable<Record<string, boolean>>;
  copyCode: (code: string) => Promise<void>;
} {
  const copied = writable<Record<string, boolean>>({});
  const timers = new Map<string, ReturnType<typeof setTimeout>>();

  async function copyCode(code: string): Promise<void> {
    try {
      await navigator.clipboard.writeText(code);
    } catch {
      return;
    }
    copied.update((m) => ({ ...m, [code]: true }));
    clearTimeout(timers.get(code));
    timers.set(
      code,
      setTimeout(() => copied.update((m) => ({ ...m, [code]: false })), 2000),
    );
  }

  return { copied, copyCode };
}
