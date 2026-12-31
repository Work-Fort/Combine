// SPDX-License-Identifier: Apache-2.0
// Solid 2 removed the `on:*` JSX namespace. Custom element events (such as
// @voidable/ui's `void-change`, `void-select`, `void-diff-comment`) are bound
// with a ref directive: `ref={listen('void-select', handler)}` on a void-tree.
import { onCleanup } from 'solid-js';

/**
 * Ref directive adding a DOM event listener, removed on disposal.
 *
 * void-* value events (`void-change`, `void-input`, `void-select`) bubble, so
 * a control nested inside another (a segmented control inside <void-tabs>)
 * would trigger its ancestor's handler too. Those listeners only accept
 * events dispatched by their own element; pass `{ descendants: true }` for
 * events meant to come from children (void-diff-comment, void-diff-expand).
 */
export function listen<E extends Event = Event>(type: string, handler: (e: E) => void, opts?: { descendants?: boolean }) {
  let target: Element | undefined;
  const listener = (e: Event) => {
    if (!opts?.descendants && e.target !== e.currentTarget) return;
    handler(e as E);
  };
  onCleanup(() => target?.removeEventListener(type, listener));
  return (el: Element) => {
    target = el;
    el.addEventListener(type, listener);
  };
}

/** The value of a void-* change/input event (or a native control). */
export function eventValue(e: Event): string {
  const detail = (e as CustomEvent<{ value?: unknown }>).detail;
  if (detail && typeof detail === 'object' && 'value' in detail && typeof detail.value === 'string') return detail.value;
  return (e.target as HTMLInputElement | null)?.value ?? '';
}

/** The state of a void-checkbox or void-switch after its `void-change` event. */
export const eventChecked = (e: Event): boolean => (e as CustomEvent<{ checked: boolean }>).detail.checked;
