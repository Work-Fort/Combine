// SPDX-License-Identifier: Apache-2.0
// The diff workspace's <void-splitter>, with the width of its first pane (the
// file tree) kept in the user's preferences.
import { onCleanup, onSettled } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { listen } from '../lib/events';
import { loadTreeSize, saveTreeSize, subscribeTreeSize } from '../lib/preferences';

type SplitterElement = HTMLElement & { sizes: number[] };
type SplitterEvent = CustomEvent<{ sizes: number[] }>;

export function DiffSplitter(props: { children: JSX.Element }) {
  let el: SplitterElement | undefined;
  let size = loadTreeSize();
  let dragged = false;

  // The width is set through `sizes`, not the pane's `size` attribute: that one
  // stays at the default, which a double-click on the separator restores.
  function apply() {
    if (!el?.isConnected || !customElements.get('void-splitter') || el.hasAttribute('dragging')) return;
    if (el.sizes[0] !== size) el.sizes = [size, 100 - size];
  }

  onCleanup(
    subscribeTreeSize((next) => {
      size = next;
      apply();
    }),
  );

  // Both run before the splitter's first paint, also when it is defined later.
  onSettled(() => {
    apply();
    if (!customElements.get('void-splitter')) void customElements.whenDefined('void-splitter').then(apply);
  });

  const onInput = listen('void-input', () => (dragged = true));
  const onChange = listen('void-change', (e: SplitterEvent) => {
    size = e.detail.sizes[0] ?? size;
    // Send a finished drag at once; debounce repeated key presses.
    saveTreeSize(size, dragged);
    dragged = false;
  });

  return (
    <void-splitter
      class="cmb-diff-splitter"
      ref={(node: HTMLElement) => {
        el = node as SplitterElement;
        onInput(node);
        onChange(node);
      }}
    >
      {props.children}
    </void-splitter>
  );
}
