// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show, untrack } from 'solid-js';
import { api } from '../client';
import { eventValue, listen } from '../lib/events';
import { createGet } from '../lib/resource';
import { readSetting, readSettings, type ListSettingsResponse, type Setting } from '../lib/settings';
import { formatTokenFiles, parseTokenFiles, TOKEN_FILES_KEY, type TokenFile } from '../lib/token-files';
import { describeError, ErrorState, Link, LoadingRows } from './common';

const SOURCE_LABEL: Record<string, string> = {
  database: 'database',
  flag: 'startup flag',
  environment: 'environment',
  config_file: 'config file',
  default: 'default',
};

/** Edits the token file list with one row per owner. It reports the setting's value on each change. */
function TokenFileRows(props: { value: string; disabled: boolean; onChange: (value: string) => void }) {
  let nextID = 0;
  const row = (f: TokenFile) => ({ ...f, id: nextID++ });
  let current = untrack(() => parseTokenFiles(props.value)).map(row);
  if (!current.length) current = [row({ owner: '', path: '' })];
  const [rows, setRows] = createSignal(current);

  const change = (next: typeof current) => {
    current = next;
    setRows(next);
    props.onChange(formatTokenFiles(next));
  };
  const edit = (id: number, patch: Partial<TokenFile>) => change(current.map((r) => (r.id === id ? { ...r, ...patch } : r)));

  return (
    <div class="cmb-token-files" role="group" aria-label={TOKEN_FILES_KEY}>
      <For each={rows()} keyed={(r) => r.id}>
        {(r, i) => (
          <div class="cmb-token-file">
            <void-input
              size="sm"
              aria-label={`Owner ${i() + 1}`}
              placeholder="All other owners"
              value={r().owner}
              disabled={props.disabled}
              ref={listen('void-input', (e: Event) => edit(untrack(r).id, { owner: eventValue(e) }))}
            />
            <void-input
              size="sm"
              aria-label={`Token file ${i() + 1}`}
              placeholder="Absolute path on the server"
              value={r().path}
              disabled={props.disabled}
              ref={listen('void-input', (e: Event) => edit(untrack(r).id, { path: eventValue(e) }))}
            />
            <void-button
              size="sm"
              aria-label={`Remove row ${i() + 1}`}
              disabled={props.disabled}
              onClick={() => change(current.filter((x) => x.id !== r().id))}
            >
              Remove
            </void-button>
          </div>
        )}
      </For>
      <void-button size="sm" disabled={props.disabled} onClick={() => change([...current, row({ owner: '', path: '' })])}>
        Add row
      </void-button>
    </div>
  );
}

/** The value of a setting and the form that changes it. */
function SettingValue(props: { setting: Setting; onSaved: (s: Setting) => void }) {
  const [draft, setDraft] = createSignal<string | undefined>(undefined);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');

  const close = () => {
    setDraft(undefined);
    setError('');
  };
  const save = async () => {
    const value = draft();
    if (value === undefined || busy()) return;
    setBusy(true);
    setError('');
    try {
      props.onSaved(readSetting(await api.put<unknown>(`/settings/${encodeURIComponent(props.setting.key)}`, { value })));
      close();
    } catch (err) {
      setError(describeError(err).detail);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Show
      when={draft() !== undefined}
      fallback={
        <div class="cmb-setting-value">
          <Show when={props.setting.value} fallback={<span class="cmb-muted">empty</span>}>
            <code>{props.setting.value}</code>
          </Show>
          <void-button size="sm" aria-label={`Edit ${props.setting.key}`} onClick={() => setDraft(props.setting.value ?? '')}>
            Edit
          </void-button>
        </div>
      }
    >
      <form
        class="cmb-setting-value"
        onSubmit={(e: Event) => {
          e.preventDefault();
          void save();
        }}
        // A form with several fields and no native submit button doesn't
        // submit on Enter by itself, so Enter in any field saves.
        onKeyDown={(e: KeyboardEvent) => {
          const target = e.composedPath()[0];
          if (e.key === 'Enter' && !e.isComposing && target instanceof HTMLInputElement) {
            e.preventDefault();
            void save();
          }
        }}
      >
        <Show
          when={props.setting.key === TOKEN_FILES_KEY}
          fallback={
            <void-input
              size="sm"
              aria-label={props.setting.key}
              value={draft()}
              disabled={busy()}
              ref={listen('void-input', (e: Event) => setDraft(eventValue(e)))}
            />
          }
        >
          <TokenFileRows value={props.setting.value ?? ''} disabled={busy()} onChange={setDraft} />
        </Show>
        <void-button size="sm" variant="filled" disabled={busy()} onClick={() => void save()}>
          {busy() ? 'Saving…' : 'Save'}
        </void-button>
        <void-button size="sm" disabled={busy()} onClick={close}>
          Cancel
        </void-button>
      </form>
      <Show when={error()}>
        <void-alert color="error" role="alert">
          <void-alert-description>{error()}</void-alert-description>
        </void-alert>
      </Show>
    </Show>
  );
}

/** The runtime settings of the server. The API requires policy:admin. */
export function ServerSettings() {
  const [settings, { mutate, refetch }] = createGet<ListSettingsResponse>(() => '/settings', readSettings);
  const saved = (next: Setting) => mutate((list) => list && { ...list, settings: list.settings.map((s) => (s.key === next.key ? next : s)) });

  return (
    <void-page width="wide">
      <void-page-head>
        <span data-void-type="label">
          <Link to={{ kind: 'home' }}>Combine</Link>
        </span>
        <h1>Server settings</h1>
        <p class="cmb-muted">Changes apply without a restart.</p>
      </void-page-head>
      <Show when={settings.loading && !settings()}>
        <LoadingRows rows={8} />
      </Show>
      <Show when={settings.error}>
        <ErrorState error={settings.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={settings()}>
        <void-table compact aria-label="Server settings" stack="48rem">
          <table>
            <thead>
              <tr>
                <th data-stack="title">Setting</th>
                <th>Value</th>
                <th>Source</th>
              </tr>
            </thead>
            <tbody>
              <For each={settings()?.settings} keyed={(s: Setting) => s.key}>
                {(s) => (
                  <tr>
                    <td>
                      <code>{s().key}</code>
                      <div class="cmb-muted cmb-small">{s().description}</div>
                    </td>
                    <td>
                      <SettingValue setting={s()} onSaved={saved} />
                      <Show when={s().error}>
                        <void-alert color="error">
                          <void-alert-description>{s().error}</void-alert-description>
                        </void-alert>
                      </Show>
                    </td>
                    <td>
                      <void-badge size="sm" variant="outline">
                        {SOURCE_LABEL[s().source] ?? s().source}
                      </void-badge>
                    </td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </void-table>
      </Show>
    </void-page>
  );
}
