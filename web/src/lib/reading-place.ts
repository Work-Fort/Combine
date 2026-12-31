// SPDX-License-Identifier: Apache-2.0
// Keeps the reader at the same line while the diff changes its layout or the
// element that scrolls it.

interface Place {
  path: string;
  /** The line at the top; none in a file that shows no lines. */
  line?: { side: 'left' | 'right'; number: string };
  /** Distance of the line, or of the file, from the top of the view. */
  offset: number;
}

const LINES = 'void-diff-line, void-diff-row';

/** The number of a line, on the new side if it has one there. */
function lineOf(el: Element): Place['line'] {
  const at = (side: 'left' | 'right') =>
    el.localName === 'void-diff-row'
      ? el.querySelector(`void-diff-cell[side="${side}"][line]`)?.getAttribute('line')
      : el.getAttribute(side === 'right' ? 'new' : 'old');
  const right = at('right');
  if (right) return { side: 'right', number: right };
  const left = at('left');
  return left ? { side: 'left', number: left } : undefined;
}

export function findLine(diff: Element, side: 'left' | 'right', number: string | number): Element | null {
  return (
    diff.querySelector(`void-diff-line[${side === 'left' ? 'old' : 'new'}="${number}"]`) ??
    diff.querySelector(`void-diff-cell[side="${side}"][line="${number}"]`)?.closest('void-diff-row') ??
    null
  );
}

/** The first line of the diffs in `pane` that is in view below `top`; undefined above the first one. */
function placeAt(pane: Element, top: number): Place | undefined {
  const diffs = [...pane.querySelectorAll<HTMLElement>('void-diff[data-path]')];
  if (!diffs.length || diffs[0].getBoundingClientRect().top >= top) return undefined;
  const diff = diffs.find((d) => d.getBoundingClientRect().bottom > top + 1);
  if (!diff) return undefined;
  const path = diff.dataset.path!;
  // The file's name stays at the top, over the lines.
  const head = diff.querySelector('void-diff-title')?.getBoundingClientRect().height ?? 0;
  const lines = diff.querySelectorAll(LINES);
  let [low, high] = [0, lines.length];
  while (low < high) {
    const mid = (low + high) >> 1;
    if (lines[mid].getBoundingClientRect().bottom > top + head + 1) high = mid;
    else low = mid + 1;
  }
  const line = lines[low];
  // A closed file has no boxes for its lines.
  if (!line?.getClientRects().length) return { path, offset: diff.getBoundingClientRect().top - top };
  return { path, line: lineOf(line), offset: line.getBoundingClientRect().top - top };
}

/** How long a resize must be over before scrolling counts as reading again (ms). */
const SETTLE = 200;

/**
 * Follows where the reader is in `pane`. `scroller` is the element that
 * scrolls it, or null for the page. `restore` goes back there; call it after
 * the layout changed.
 */
export function trackReadingPlace(pane: () => HTMLElement | undefined, scroller: () => HTMLElement | null) {
  let place: Place | undefined;
  let queued = 0;
  let resizing: ReturnType<typeof setTimeout> | undefined;
  let frozen = false;

  const top = () => scroller()?.getBoundingClientRect().top ?? 0;
  const record = () => {
    queued = 0;
    const el = pane();
    if (el && !frozen) place = placeAt(el, top());
  };
  const onScroll = () => {
    if (!queued && !frozen) queued = window.setTimeout(record, 80);
  };
  // A resize moves the lines before the new layout is there: that isn't reading.
  const freeze = () => {
    frozen = true;
    clearTimeout(queued);
    queued = 0;
    clearTimeout(resizing);
    resizing = setTimeout(() => {
      frozen = false;
      record();
    }, SETTLE);
  };

  // In the capture phase, so also when an element of the host page scrolls.
  window.addEventListener('scroll', onScroll, { capture: true, passive: true });
  window.addEventListener('resize', freeze);

  return {
    /** Notes the place now, before a change that isn't a resize. */
    hold() {
      record();
      freeze();
    },
    restore() {
      const to = place;
      if (!to) return;
      freeze();
      requestAnimationFrame(() => {
        const diff = [...(pane()?.querySelectorAll<HTMLElement>('void-diff[data-path]') ?? [])].find((d) => d.dataset.path === to.path);
        if (!diff) return;
        const target = ((to.line && findLine(diff, to.line.side, to.line.number)) || diff) as HTMLElement;
        const box = scroller();
        if (box) {
          box.scrollTop += target.getBoundingClientRect().top - top() - to.offset;
          box.scrollIntoView({ block: 'nearest' });
        } else {
          target.style.scrollMarginTop = `${to.offset}px`;
          target.scrollIntoView({ block: 'start' });
          target.style.scrollMarginTop = '';
        }
      });
    },
    dispose() {
      window.removeEventListener('scroll', onScroll, { capture: true });
      window.removeEventListener('resize', freeze);
      clearTimeout(queued);
      clearTimeout(resizing);
    },
  };
}
