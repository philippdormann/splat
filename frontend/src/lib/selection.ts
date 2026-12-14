// Checkbox-list selection with Shift+click range support.
//
// A plain click toggles one row and remembers it as the anchor. A
// Shift+click applies that same new state (checked/unchecked) to every
// visible row between the anchor and the clicked row, inclusive, and
// leaves the anchor where it was — so repeated Shift+clicks keep
// extending/adjusting the range from the original row. Without a usable
// anchor (none yet, or it is not on the current page/filter), a
// Shift+click behaves like a plain click.

export interface CheckboxToggleResult {
  selected: Set<number>;
  anchorId: number | null;
}

/** Return a new set with one row's checked state applied (no anchor logic). */
export function applyCheckboxState(
  selected: ReadonlySet<number>,
  id: number,
  checked: boolean,
): Set<number> {
  const next = new Set(selected);
  if (checked) next.add(id);
  else next.delete(id);
  return next;
}

export function toggleCheckboxSelection(options: {
  selected: ReadonlySet<number>;
  visibleIds: readonly number[];
  anchorId: number | null;
  targetId: number;
  checked: boolean;
  shiftKey: boolean;
}): CheckboxToggleResult {
  const { selected, visibleIds, anchorId, targetId, checked, shiftKey } = options;
  const next = new Set(selected);

  const targetIndex = visibleIds.indexOf(targetId);
  const anchorIndex = anchorId === null ? -1 : visibleIds.indexOf(anchorId);

  if (shiftKey && targetIndex >= 0 && anchorIndex >= 0) {
    const from = Math.min(anchorIndex, targetIndex);
    const to = Math.max(anchorIndex, targetIndex);
    for (let i = from; i <= to; i++) {
      if (checked) next.add(visibleIds[i]);
      else next.delete(visibleIds[i]);
    }
    return { selected: next, anchorId };
  }

  if (checked) next.add(targetId);
  else next.delete(targetId);
  return { selected: next, anchorId: targetId };
}
