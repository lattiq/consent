// Cursor pagination with Previous and Next over opaque cursors. A pager is an immutable value.

export const newPager = () => ({ cursors: [null], index: 0, next: null });

/** The cursor to send for the page on screen (null for the first page). */
export const currentCursor = pager => pager.cursors[pager.index];

/** Record the `next_cursor` that came back with the page on screen. */
export const withNext = (pager, nextCursor) => ({
  ...pager,
  next: nextCursor ?? null,
});

export const hasPrev = pager => pager.index > 0;
export const hasNext = pager => pager.next !== null;
export const pageNumber = pager => pager.index + 1;

export function goNext(pager) {
  if (!hasNext(pager)) return pager;
  return {
    cursors: [...pager.cursors.slice(0, pager.index + 1), pager.next],
    index: pager.index + 1,
    next: null,
  };
}

export function goPrev(pager) {
  return hasPrev(pager)
    ? { ...pager, index: pager.index - 1, next: pager.cursors[pager.index] }
    : pager;
}
