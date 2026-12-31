// SPDX-License-Identifier: Apache-2.0
import { createEffect, createMemo, For, Show } from 'solid-js';
import type { Branch, Tag } from '../types';

interface RefSelectProps {
  label: string;
  value: string;
  branches: Branch[];
  tags: Tag[];
  onChange: (v: string) => void;
  allowEmpty?: string;
  /** The label is only the control's name, and doesn't show. */
  bare?: boolean;
}

/** Chooses a branch or a tag. */
export function RefSelect(props: RefSelectProps) {
  return (
    <Show when={!props.bare} fallback={<Select {...props} />}>
      <void-field label={props.label}>
        <Select {...props} size="sm" />
      </void-field>
    </Show>
  );
}

function Select(props: RefSelectProps & { size?: 'sm' }) {
  let select: HTMLSelectElement | undefined;
  // Options before the branch/tag groups: the empty choice and a ref that is
  // in the URL but not in either list (a commit SHA).
  const leading = createMemo(() => {
    const out: { value: string; label: string }[] = [];
    if (props.allowEmpty !== undefined) out.push({ value: '', label: props.allowEmpty });
    const v = props.value;
    if (v && !props.branches.some((b) => b.name === v) && !props.tags.some((t) => t.name === v)) out.push({ value: v, label: v });
    return out;
  });
  // The browser chooses another option when the chosen one is replaced, as when the lists arrive.
  createEffect(
    () => [props.value, props.branches, props.tags] as const,
    ([value]) => {
      if (select && select.value !== value) select.value = value;
    },
  );
  return (
    <void-select size={props.size}>
      <select aria-label={props.label} value={props.value} ref={(el) => (select = el)} onChange={(e) => props.onChange(e.currentTarget.value)}>
        <For each={leading()} keyed={(o: { value: string }) => o.value}>
          {(o) => <option value={o().value}>{o().label}</option>}
        </For>
        <optgroup label="Branches" hidden={!props.branches.length}>
          <For each={props.branches}>{(b) => <option value={b.name}>{b.name}</option>}</For>
        </optgroup>
        <optgroup label="Tags" hidden={!props.tags.length}>
          <For each={props.tags}>{(t) => <option value={t.name}>{t.name}</option>}</For>
        </optgroup>
      </select>
    </void-select>
  );
}
