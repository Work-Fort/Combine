// SPDX-License-Identifier: Apache-2.0
// The settings area. Each tab asks the server for its own data when it is
// opened, so that a caller without rights to one still gets the others.
import { For, Show } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import { useNav } from '../lib/nav';
import { AccessKeys } from './access-keys';
import { Link } from './common';
import { PolicySettings } from './policy-settings';
import { ServerSettings } from './server-settings';
import { SetupGrants } from './setup-grants';

const TABS = [
  { value: 'server', label: 'Server settings', view: () => <ServerSettings /> },
  { value: 'setup-grants', label: 'Setup grants', view: () => <SetupGrants /> },
  { value: 'policy', label: 'Policy', view: () => <PolicySettings /> },
  { value: 'keys', label: 'Keys & tokens', view: () => <AccessKeys /> },
];

export function SettingsPage() {
  const nav = useNav();
  const tab = () => TABS.find((t) => t.value === nav.loc().query.tab) ?? TABS[0];
  const open = (value: string) => nav.setQuery({ tab: value === TABS[0].value ? null : value });

  return (
    <void-page width="full">
      <void-page-head>
        <span data-void-type="label">
          <Link to={{ kind: 'home' }}>Combine</Link>
        </span>
        <h1>{tab().label}</h1>
        <Show when={tab() === TABS[0]}>
          <p class="cmb-muted">Changes apply without a restart.</p>
        </Show>
      </void-page-head>
      <void-tabs value={tab().value} ref={listen('void-change', (e: Event) => open(eventValue(e)))}>
        <void-tabs-list>
          <For each={TABS}>{(t) => <void-tabs-trigger value={t.value}>{t.label}</void-tabs-trigger>}</For>
        </void-tabs-list>
        <For each={TABS}>
          {(t) => (
            <void-tabs-content value={t.value}>
              <Show when={tab() === t}>{t.view()}</Show>
            </void-tabs-content>
          )}
        </For>
      </void-tabs>
    </void-page>
  );
}
