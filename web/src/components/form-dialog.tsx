// SPDX-License-Identifier: Apache-2.0
// The modal form that the dialogs share, and its fields.
import { createSignal, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { APIError } from '../client';
import { eventValue, listen } from '../lib/events';
import { describeError } from './common';

/**
 * A modal form. It stays open, with what the user entered, when `onSubmit`
 * fails, and shows why. It can't be closed while a request runs.
 */
export function FormDialog(props: {
  open: boolean;
  title: string;
  description?: string;
  submitLabel: string;
  destructive?: boolean;
  submitDisabled?: boolean;
  onSubmit: () => Promise<void>;
  onClose: () => void;
  children: JSX.Element;
}) {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>(undefined);

  const close = () => {
    setError(undefined);
    props.onClose();
  };
  const submit = async () => {
    if (busy() || props.submitDisabled) return;
    setBusy(true);
    setError(undefined);
    try {
      await props.onSubmit();
    } catch (err) {
      setError(() => err);
    } finally {
      setBusy(false);
    }
  };

  return (
    <void-dialog
      open={props.open}
      ref={listen('void-close', (e: Event) => {
        if (busy() && e.cancelable) e.preventDefault();
        else if (props.open) close();
      })}
    >
      <form
        onSubmit={(e: Event) => {
          e.preventDefault();
          void submit();
        }}
        // void-button is no native submit button, so Enter in a text field
        // doesn't submit by itself.
        onKeyDown={(e: KeyboardEvent) => {
          const target = e.composedPath()[0];
          if (e.key === 'Enter' && !e.isComposing && target instanceof HTMLInputElement && target.type !== 'checkbox') {
            e.preventDefault();
            (e.currentTarget as HTMLFormElement).requestSubmit();
          }
        }}
      >
        <void-dialog-title>{props.title}</void-dialog-title>
        <Show when={props.description}>
          <void-dialog-description>{props.description}</void-dialog-description>
        </Show>
        <void-dialog-body>
          <void-stack>
            {props.children}
            <Show when={error()}>
              {(err) => (
                <void-alert color="error" role="alert">
                  <Show when={err() instanceof APIError && (err() as APIError).status === 403}>
                    <void-alert-title>{describeError(err()).title}</void-alert-title>
                  </Show>
                  <void-alert-description>{describeError(err()).detail}</void-alert-description>
                </void-alert>
              )}
            </Show>
          </void-stack>
        </void-dialog-body>
        <void-dialog-actions>
          <void-button variant="ghost" disabled={busy()} onClick={close}>
            Cancel
          </void-button>
          <void-button
            type="submit"
            variant="filled"
            color={props.destructive ? 'error' : 'default'}
            disabled={busy() || props.submitDisabled}
          >
            {props.submitLabel}
          </void-button>
        </void-dialog-actions>
      </form>
    </void-dialog>
  );
}

export function TextField(props: {
  label: string;
  value: string;
  required?: boolean;
  placeholder?: string;
  inputmode?: 'numeric';
  onInput: (v: string) => void;
}) {
  return (
    <void-field label={props.label} required={props.required}>
      <void-input
        inputmode={props.inputmode}
        value={props.value}
        required={props.required}
        placeholder={props.placeholder}
        autocomplete="off"
        ref={listen('void-input', (e: Event) => props.onInput(eventValue(e)))}
      />
    </void-field>
  );
}

/** A text field of several lines, which Enter doesn't submit. */
export function TextAreaField(props: { label: string; value: string; required?: boolean; placeholder?: string; onInput: (v: string) => void }) {
  return (
    <void-field label={props.label} required={props.required}>
      <void-textarea
        required={props.required}
        value={props.value}
        placeholder={props.placeholder}
        autosize
        rows={4}
        max-rows={12}
        // The native event: it crosses the shadow root.
        onInput={(e: Event) => props.onInput((e.currentTarget as HTMLElement & { value: string }).value)}
      />
    </void-field>
  );
}
