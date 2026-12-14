import { describe, expect, it } from "bun:test";
import { applyCheckboxState, toggleCheckboxSelection } from "./selection";

const ids = [1, 2, 3, 4, 5];

describe("toggleCheckboxSelection", () => {
  it("toggles a single row and remembers it as the anchor", () => {
    const on = toggleCheckboxSelection({
      selected: new Set<number>(),
      visibleIds: ids,
      anchorId: null,
      targetId: 2,
      checked: true,
      shiftKey: false,
    });
    expect([...on.selected]).toEqual([2]);
    expect(on.anchorId).toBe(2);

    const off = toggleCheckboxSelection({
      selected: on.selected,
      visibleIds: ids,
      anchorId: on.anchorId,
      targetId: 2,
      checked: false,
      shiftKey: false,
    });
    expect([...off.selected]).toEqual([]);
    expect(off.anchorId).toBe(2);
  });

  it("selects the whole range on Shift+click from the anchor", () => {
    const result = toggleCheckboxSelection({
      selected: new Set([1]),
      visibleIds: ids,
      anchorId: 1,
      targetId: 5,
      checked: true,
      shiftKey: true,
    });
    expect([...result.selected].sort((a, b) => a - b)).toEqual([1, 2, 3, 4, 5]);
    // Anchor stays put so a follow-up Shift+click adjusts the same range.
    expect(result.anchorId).toBe(1);
  });

  it("works upwards too (anchor below the target)", () => {
    const result = toggleCheckboxSelection({
      selected: new Set([5]),
      visibleIds: ids,
      anchorId: 5,
      targetId: 2,
      checked: true,
      shiftKey: true,
    });
    expect([...result.selected].sort((a, b) => a - b)).toEqual([2, 3, 4, 5]);
    expect(result.anchorId).toBe(5);
  });

  it("deselects the whole range when Shift+clicking an unchecked row", () => {
    const result = toggleCheckboxSelection({
      selected: new Set(ids),
      visibleIds: ids,
      anchorId: 2,
      targetId: 4,
      checked: false,
      shiftKey: true,
    });
    expect([...result.selected].sort((a, b) => a - b)).toEqual([1, 5]);
  });

  it("keeps selections outside the range untouched", () => {
    const result = toggleCheckboxSelection({
      selected: new Set([1, 99]),
      visibleIds: ids,
      anchorId: 1,
      targetId: 3,
      checked: true,
      shiftKey: true,
    });
    expect([...result.selected].sort((a, b) => a - b)).toEqual([1, 2, 3, 99]);
  });

  it("falls back to a single toggle when there is no anchor yet", () => {
    const result = toggleCheckboxSelection({
      selected: new Set<number>(),
      visibleIds: ids,
      anchorId: null,
      targetId: 3,
      checked: true,
      shiftKey: true,
    });
    expect([...result.selected]).toEqual([3]);
    expect(result.anchorId).toBe(3);
  });

  it("falls back to a single toggle when the anchor is not visible", () => {
    const result = toggleCheckboxSelection({
      selected: new Set([42]),
      visibleIds: ids,
      anchorId: 42,
      targetId: 4,
      checked: true,
      shiftKey: true,
    });
    expect([...result.selected].sort((a, b) => a - b)).toEqual([4, 42]);
    expect(result.anchorId).toBe(4);
  });

  it("Shift+clicking the anchor row itself only toggles that row", () => {
    const result = toggleCheckboxSelection({
      selected: new Set([3]),
      visibleIds: ids,
      anchorId: 3,
      targetId: 3,
      checked: false,
      shiftKey: true,
    });
    expect([...result.selected]).toEqual([]);
    expect(result.anchorId).toBe(3);
  });

  it("applyCheckboxState adds/removes without mutating the input", () => {
    const input = new Set([1, 2]);
    expect([...applyCheckboxState(input, 3, true)].sort((a, b) => a - b)).toEqual([1, 2, 3]);
    expect([...applyCheckboxState(input, 1, false)]).toEqual([2]);
    expect([...input]).toEqual([1, 2]);
  });

  it("does not mutate the input set", () => {
    const input = new Set([1]);
    toggleCheckboxSelection({
      selected: input,
      visibleIds: ids,
      anchorId: 1,
      targetId: 4,
      checked: true,
      shiftKey: true,
    });
    expect([...input]).toEqual([1]);
  });
});
