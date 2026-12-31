// SPDX-License-Identifier: Apache-2.0
// Action rows keep at most four controls on a line, at every width: one or two
// primary ones, and the rest in an overflow menu.
import { createSignal, For, onSettled, Show } from 'solid-js';
import { listen } from '../lib/events';

export interface OverflowAction {
  value: string;
  label: string;
  /** Drawn in the error colour and listed after every other action. */
  destructive?: boolean;
  disabled?: boolean;
  onSelect: () => void;
}

/** The three-dot button at the end of an action row, and its menu. */
export function OverflowMenu(props: { actions: OverflowAction[]; size?: 'sm' | 'md'; triggerRef?: (el: HTMLElement) => void }) {
  const ordered = () => [...props.actions.filter((a) => !a.destructive), ...props.actions.filter((a) => a.destructive)];
  return (
    <void-dropdown-menu
      align="end"
      ref={listen(
        'void-select',
        (e: Event) => {
          const { value } = (e as CustomEvent<{ value: string }>).detail;
          props.actions.find((a) => a.value === value)?.onSelect();
        },
        { descendants: true },
      )}
    >
      <void-dropdown-menu-trigger>
        <void-button variant="ghost" size={props.size ?? 'md'} aria-label="More actions" ref={(el: HTMLElement) => props.triggerRef?.(el)}>
          <svg viewBox="0 0 24 24" width="1em" height="1em" fill="currentColor" aria-hidden="true">
            <circle cx="5" cy="12" r="2" />
            <circle cx="12" cy="12" r="2" />
            <circle cx="19" cy="12" r="2" />
          </svg>
        </void-button>
      </void-dropdown-menu-trigger>
      <void-dropdown-menu-content>
        <For each={ordered()} keyed={(a: OverflowAction) => a.value}>
          {(a) => (
            <void-dropdown-menu-item value={a().value} destructive={a().destructive} disabled={a().disabled}>
              {a().label}
            </void-dropdown-menu-item>
          )}
        </For>
      </void-dropdown-menu-content>
    </void-dropdown-menu>
  );
}

/** Replaces the control that asked for confirmation; focus moves to Cancel. */
function Confirm(props: { label: string; color: 'success' | 'error'; busy: boolean; onConfirm: () => void; onCancel: () => void }) {
  let cancel: HTMLElement | undefined;
  onSettled(() => {
    // After the menu has given focus back to its trigger.
    requestAnimationFrame(() => cancel?.focus());
  });
  return (
    <>
      <void-button variant="filled" color={props.color} disabled={props.busy} onClick={() => props.onConfirm()}>
        {props.label}
      </void-button>
      <void-button variant="ghost" disabled={props.busy} ref={(el: HTMLElement) => (cancel = el)} onClick={() => props.onCancel()}>
        Cancel
      </void-button>
    </>
  );
}

/** The merge and close actions of an open pull request, each with a confirmation step. */
export function MergeBar(props: {
  methodLabel: string;
  methods: readonly { value: string; label: string }[];
  method: string;
  onMethod: (method: string) => void;
  mergeLabel: string;
  mergeDisabled?: boolean;
  closeLabel: string;
  onEdit: () => void;
  busy: boolean;
  onMerge: () => Promise<void>;
  onClose: () => Promise<void>;
}) {
  const [confirming, setConfirming] = createSignal<'merge' | 'close' | null>(null);
  let bar: HTMLElement | undefined;
  let mergeButton: HTMLElement | undefined;
  let menuButton: HTMLElement | undefined;

  /** Leaves the confirmation and gives focus back to the control that started it. */
  const reset = (from: 'merge' | 'close') => {
    setConfirming(null);
    requestAnimationFrame(() => {
      const active = document.activeElement;
      if (active && active !== document.body && !bar?.contains(active)) return;
      (from === 'merge' ? mergeButton : menuButton)?.focus();
    });
  };

  return (
    <void-toolbar class="cmb-merge" ref={(el: HTMLElement) => (bar = el)}>
      <Show
        when={confirming() !== 'close'}
        fallback={
          <Confirm
            label="Confirm close"
            color="error"
            busy={props.busy}
            onConfirm={() => void props.onClose().then(() => reset('close'))}
            onCancel={() => reset('close')}
          />
        }
      >
        <void-select>
          <select aria-label={props.methodLabel} value={props.method} disabled={props.busy} onChange={(e) => props.onMethod(e.currentTarget.value)}>
            <For each={props.methods}>{(m) => <option value={m.value}>{m.label}</option>}</For>
          </select>
        </void-select>
        <Show
          when={confirming() === 'merge'}
          fallback={
            <void-button
              variant="filled"
              color="success"
              disabled={props.busy || props.mergeDisabled}
              ref={(el: HTMLElement) => (mergeButton = el)}
              onClick={() => setConfirming('merge')}
            >
              {props.mergeLabel}
            </void-button>
          }
        >
          <Confirm
            label={props.busy ? 'Merging…' : 'Confirm merge'}
            color="success"
            busy={props.busy}
            onConfirm={() => void props.onMerge().then(() => reset('merge'))}
            onCancel={() => reset('merge')}
          />
        </Show>
      </Show>
      <void-spacer />
      <OverflowMenu
        triggerRef={(el) => (menuButton = el)}
        actions={[
          { value: 'edit', label: 'Edit details', disabled: props.busy, onSelect: () => props.onEdit() },
          { value: 'close', label: props.closeLabel, destructive: true, disabled: props.busy, onSelect: () => setConfirming('close') },
        ]}
      />
    </void-toolbar>
  );
}
