// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { api } from '../client';
import { eventValue, listen } from '../lib/events';
import { createGet } from '../lib/resource';
import type { Setting } from '../types';
import { describeError, ErrorState, Link, LoadingRows } from './common';

const SOURCE_LABEL: Record<Setting['source'], string> = {
  database: 'database',
  flag: 'startup flag',
  environment: 'environment',
  config_file: 'config file',
  default: 'default',
};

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
      props.onSaved(await api.put<Setting>(`/settings/${encodeURIComponent(props.setting.key)}`, { value }));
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
          <void-button size="sm" aria-label={`Edit ${props.setting.key}`} onClick={() => setDraft(props.setting.value)}>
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
      >
        <void-input
          size="sm"
          aria-label={props.setting.key}
          value={draft()}
          disabled={busy()}
          ref={listen('void-input', (e: Event) => setDraft(eventValue(e)))}
        />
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
  const [settings, { mutate, refetch }] = createGet<Setting[]>(() => '/settings');
  const saved = (next: Setting) => mutate((list) => list?.map((s) => (s.key === next.key ? next : s)));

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
              <For each={settings()} keyed={(s: Setting) => s.key}>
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
