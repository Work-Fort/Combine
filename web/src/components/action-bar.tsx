// SPDX-License-Identifier: Apache-2.0
// Action rows keep at most four controls on a line, at every width: one or two
// primary ones, and the rest in an overflow menu.
import { createSignal, For, onSettled, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { listen } from '../lib/events';
import { plural } from '../lib/format';

export interface OverflowAction {
  value: string;
  label: string;
  /** Drawn in the error colour and listed after every other action. */
  destructive?: boolean;
  /** A line separates it from actions next to it that have another group, or none. */
  group?: string;
  disabled?: boolean;
  /** Set on a choice: `one` of several, or `toggle` for on or off. */
  choice?: 'one' | 'toggle';
  /** The choice is on, which a check mark shows. */
  checked?: boolean;
  onSelect: () => void;
}

/** An outline icon of 24 by 24. */
export function Icon(props: { path: string }) {
  return (
    <svg class="cmb-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d={props.path} />
    </svg>
  );
}

/** What failed, in a few words. A triangle, because not everyone can tell a red dot from a green one. */
export function Failure(props: { children: JSX.Element }) {
  return (
    <span class="cmb-failure">
      <svg viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true">
        <path d="M12 4 21.5 20.5H2.5z" />
      </svg>
      <span>{props.children}</span>
    </span>
  );
}

export const CHECK_ICON = 'M5 12.5l4.5 4.5L19 7.5';

function MenuItem(props: { action: OverflowAction }) {
  let item: HTMLElement | undefined;
  onSettled(() => {
    // The element makes itself a plain menu item when it is connected.
    if (props.action.choice) item?.setAttribute('role', props.action.choice === 'one' ? 'menuitemradio' : 'menuitemcheckbox');
  });
  return (
    <void-dropdown-menu-item
      value={props.action.value}
      destructive={props.action.destructive}
      disabled={props.action.disabled}
      aria-checked={props.action.choice ? (props.action.checked ? 'true' : 'false') : undefined}
      ref={(el: HTMLElement) => (item = el)}
    >
      {props.action.label}
      <Show when={props.action.checked}>
        <Icon path={CHECK_ICON} />
      </Show>
    </void-dropdown-menu-item>
  );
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
          {(a, i) => (
            <>
              <Show when={i() > 0 && ordered()[i() - 1]?.group !== a().group}>
                <void-dropdown-menu-separator />
              </Show>
              <MenuItem action={a()} />
            </>
          )}
        </For>
      </void-dropdown-menu-content>
    </void-dropdown-menu>
  );
}

/** Replaces the control that asked for confirmation; focus moves to Cancel. */
function Confirm(props: { label: string; color?: 'error'; busy: boolean; onConfirm: () => void; onCancel: () => void }) {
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

export interface MergeMethod {
  value: string;
  label: string;
}

/**
 * The actions of an open pull request. The page owns them, so that the merge
 * method and an open confirmation stay when another screen size puts the
 * buttons somewhere else.
 */
export interface PullActions {
  methodLabel: string;
  mergeLabel: string;
  closeLabel: string;
  methods: () => readonly MergeMethod[];
  method: () => string;
  setMethod: (method: string) => void;
  /** Why the pull request can't be merged now, when that is known. */
  blocked: () => string | undefined;
  /** How many checks failed, when that is known. Merging stays possible: people decide themselves. */
  failedChecks: () => number;
  busy: () => boolean;
  confirming: () => 'merge' | 'close' | null;
  confirm: (what: 'merge' | 'close') => void;
  /** Leaves the confirmation and gives focus back to the control that started it. */
  reset: () => void;
  merge: () => void;
  close: () => void;
  edit: () => void;
  mergeRef: (el: HTMLElement) => void;
  menuRef: (el: HTMLElement) => void;
}

export function createPullActions(
  spec: Pick<PullActions, 'methodLabel' | 'mergeLabel' | 'closeLabel' | 'methods' | 'blocked' | 'failedChecks' | 'busy' | 'edit'> & {
    merge: (method: string) => Promise<void>;
    close: () => Promise<void>;
  },
): PullActions {
  const [chosen, setMethod] = createSignal('');
  const [confirming, setConfirming] = createSignal<'merge' | 'close' | null>(null);
  let mergeButton: HTMLElement | undefined;
  let menuButton: HTMLElement | undefined;

  const method = () => spec.methods().find((m) => m.value === chosen())?.value ?? spec.methods()[0].value;
  const finish = (from: 'merge' | 'close' | null) => {
    setConfirming(null);
    requestAnimationFrame(() => {
      // Only when the button that had focus is gone.
      const active = document.activeElement;
      if (active && active !== document.body) return;
      (from === 'merge' ? mergeButton : menuButton)?.focus();
    });
  };
  return {
    ...spec,
    method,
    setMethod,
    confirming,
    confirm: (what) => setConfirming(what),
    reset: () => finish(confirming()),
    merge: () => void spec.merge(method()).then(() => finish('merge')),
    close: () => void spec.close().then(() => finish('close')),
    mergeRef: (el) => (mergeButton = el),
    menuRef: (el) => (menuButton = el),
  };
}

/** What the overflow menu of an open pull request has; with the merge methods where there is no room for a select. */
export function pullMenu(actions: PullActions, withMethods: boolean): OverflowAction[] {
  const busy = actions.busy();
  return [
    ...(withMethods
      ? actions.methods().map((m) => ({
          value: `method-${m.value}`,
          label: m.label,
          group: 'method',
          choice: 'one' as const,
          checked: m.value === actions.method(),
          disabled: busy,
          onSelect: () => actions.setMethod(m.value),
        }))
      : []),
    { value: 'edit', label: 'Edit details', disabled: busy, onSelect: actions.edit },
    { value: 'close', label: actions.closeLabel, destructive: true, disabled: busy, onSelect: () => actions.confirm('close') },
  ];
}

/** The merge button, or the confirmation of a merge or close. */
function MergeButtons(props: { actions: PullActions }) {
  return (
    <Show
      when={props.actions.confirming()}
      fallback={
        <void-button
          variant="filled"
          disabled={props.actions.busy() || !!props.actions.blocked()}
          title={props.actions.blocked()}
          ref={(el: HTMLElement) => props.actions.mergeRef(el)}
          onClick={() => props.actions.confirm('merge')}
        >
          {props.actions.mergeLabel}
        </void-button>
      }
    >
      <Show
        when={props.actions.confirming() === 'merge'}
        fallback={<Confirm label="Confirm close" color="error" busy={props.actions.busy()} onConfirm={props.actions.close} onCancel={props.actions.reset} />}
      >
        <Confirm
          label={props.actions.busy() ? 'Merging…' : 'Confirm merge'}
          busy={props.actions.busy()}
          onConfirm={props.actions.merge}
          onCancel={props.actions.reset}
        />
      </Show>
    </Show>
  );
}

function FailedChecks(props: { actions: PullActions }) {
  return (
    <Show when={props.actions.failedChecks()}>
      {(n) => <Failure>{plural(n(), 'check')} failed</Failure>}
    </Show>
  );
}

/** The actions in the head of an open pull request, each with a confirmation step. */
export function MergeBar(props: { actions: PullActions; wide: boolean; menu?: OverflowAction[] }) {
  return (
    <void-toolbar class="cmb-merge">
      <FailedChecks actions={props.actions} />
      <Show when={props.wide && props.actions.confirming() !== 'close'}>
        <void-select>
          <select
            aria-label={props.actions.methodLabel}
            value={props.actions.method()}
            disabled={props.actions.busy()}
            onChange={(e) => props.actions.setMethod(e.currentTarget.value)}
          >
            <For each={props.actions.methods()}>{(m) => <option value={m.value}>{m.label}</option>}</For>
          </select>
        </void-select>
      </Show>
      <MergeButtons actions={props.actions} />
      <OverflowMenu triggerRef={props.actions.menuRef} actions={[...(props.menu ?? []), ...pullMenu(props.actions, !props.wide)]} />
    </void-toolbar>
  );
}

/** On a phone, the two steps of a review side by side at the end of the screen, in space of their own. */
export function BottomBar(props: {
  actions: PullActions;
  /** What came of the last action: the head of the page is out of view here. */
  result: JSX.Element;
  children: JSX.Element;
}) {
  return (
    <div class="cmb-bottom-bar" role="group">
      {props.result}
      <Show when={props.actions.blocked()}>
        <p class="cmb-muted cmb-small">{props.actions.blocked()}</p>
      </Show>
      <FailedChecks actions={props.actions} />
      <div class="cmb-bottom-buttons">
        <Show when={!props.actions.confirming()}>{props.children}</Show>
        <MergeButtons actions={props.actions} />
      </div>
    </div>
  );
}
