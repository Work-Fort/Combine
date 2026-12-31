// SPDX-License-Identifier: Apache-2.0
// The rules that grant a service operations for each new team, and the grants
// that were issued by them. As `combine setup-grants`; the API requires policy:admin.
import { createSignal, For, Show } from 'solid-js';
import { api, qs } from '../client';
import {
  idempotencyKeys,
  readSetupGrantRules,
  readSetupGrants,
  type SetupGrant,
  type SetupGrantPage,
  type SetupGrantRule,
  type SetupGrantRules,
} from '../lib/admin';
import { eventChecked, listen } from '../lib/events';
import { createGet } from '../lib/resource';
import type { Wire } from '../lib/answers';
import { stateLabel } from '../lib/format';
import { OverflowMenu } from './action-bar';
import { EmptyState, ErrorState, LoadingRows, TabCount, Time } from './common';
import { FormDialog, TextField } from './form-dialog';

const PATH = '/policy/setup-grants';
const DISABLE_NOTE = 'Disabling a rule stops future automatic grants. Existing grants remain active until revoked.';

const RULE_COLOR: Record<string, 'success' | 'warning' | 'default'> = { enabled: 'success', suspended: 'warning' };

type Named = Pick<SetupGrantRule, 'service_principal' | 'operation'>;
const idOf = (n: Named) => `${n.service_principal} ${n.operation}`;

function Subject(props: { of?: Named & { team_id?: string } }) {
  return (
    <Show when={props.of}>
      {(n) => (
        <div class="cmb-break">
          <strong>{n().service_principal}</strong>
          <div>
            <code>{n().operation}</code>
          </div>
          <Show when={n().team_id}>
            <code>{n().team_id}</code>
          </Show>
        </div>
      )}
    </Show>
  );
}

/** Enables operations for a service: those of `rule`, or what the user picks. */
function EnableDialog(props: { rules?: SetupGrantRules; rule?: SetupGrantRule; open: boolean; onDone: () => Promise<unknown>; onClose: () => void }) {
  const [service, setService] = createSignal('');
  const [picked, setPicked] = createSignal<string[]>([]);
  const keys = idempotencyKeys();
  const operations = () => (props.rule ? [props.rule.operation] : picked());

  const close = () => {
    setService('');
    setPicked([]);
    keys.reset();
    props.onClose();
  };
  const submit = async () => {
    const change = {
      service_principal: props.rule?.service_principal ?? service().trim(),
      operations: operations(),
      base_revision: String(props.rules?.revision ?? 0),
    };
    try {
      await api.post(`${PATH}/rules/enable`, { ...change, idempotency_key: keys.keyFor(change) });
    } catch (err) {
      // The rules may have changed since: the next attempt is based on the new ones.
      await props.onDone();
      throw err;
    }
    await props.onDone();
    close();
  };

  return (
    <FormDialog
      open={props.open}
      title="Enable automatic setup grants"
      submitLabel="Enable rule"
      submitDisabled={!operations().length || !(props.rule || service().trim())}
      onSubmit={submit}
      onClose={close}
    >
      <Show when={!props.rule} fallback={<Subject of={props.rule} />}>
        <TextField label="Service" required value={service()} onInput={setService} />
        <void-checkbox-group label="Operations" required>
          <For each={props.rules?.operations}>
            {(op) => (
              <void-checkbox
                value={op}
                checked={picked().includes(op)}
                ref={listen('void-change', (e: Event) => {
                  const on = eventChecked(e);
                  setPicked((list) => (on ? [...list.filter((x) => x !== op), op] : list.filter((x) => x !== op)));
                })}
              >
                {op}
              </void-checkbox>
            )}
          </For>
        </void-checkbox-group>
      </Show>
    </FormDialog>
  );
}

type Dialog = { kind: 'enable'; rule?: SetupGrantRule } | { kind: 'disable' | 'revoke-all'; rule: SetupGrantRule } | { kind: 'revoke'; grant: SetupGrant };

export function SetupGrants() {
  const [rules, { refetch: refetchRules }] = createGet<SetupGrantRules>(() => `${PATH}/rules`, readSetupGrantRules);
  // Only once the rules are there: a caller without access gets one message, not two.
  const [first, { refetch: refetchGrants }] = createGet<SetupGrantPage>(() => rules() && `${PATH}/grants`, readSetupGrants);
  const [more, setMore] = createSignal<SetupGrantPage | null>(null);
  const [moreError, setMoreError] = createSignal<unknown>(undefined);
  const [loadingMore, setLoadingMore] = createSignal(false);
  const [dialog, setDialog] = createSignal<Dialog | null>(null);
  const disableKeys = idempotencyKeys();
  let generation = 0;

  const grants = () => [...(first()?.grants ?? []), ...(more()?.grants ?? [])];
  const next = () => (more() ?? first())?.next_page_token ?? '';
  const refetch = async () => {
    generation++;
    setMore(null);
    setMoreError(undefined);
    await Promise.all([refetchRules(), refetchGrants()]);
  };
  const loadMore = async () => {
    if (loadingMore()) return;
    const from = generation;
    const before = more()?.grants ?? [];
    setLoadingMore(true);
    setMoreError(undefined);
    try {
      const page = readSetupGrants(await api.get<Wire<SetupGrantPage>>(`${PATH}/grants${qs({ page_token: next() })}`));
      if (from === generation) setMore({ grants: [...before, ...page.grants], next_page_token: page.next_page_token });
    } catch (err) {
      if (from === generation) setMoreError(() => err);
    } finally {
      setLoadingMore(false);
    }
  };

  const close = () => {
    disableKeys.reset();
    setDialog(null);
  };
  const ruleFor = (kind: Dialog['kind']) => {
    const d = dialog();
    return d?.kind === kind && 'rule' in d ? d.rule : undefined;
  };
  const grant = () => {
    const d = dialog();
    return d?.kind === 'revoke' ? d.grant : undefined;
  };

  return (
    <void-stack class="cmb-settings">
      <Show when={rules.loading && !rules()}>
        <LoadingRows rows={6} />
      </Show>
      <Show when={rules.error}>
        <ErrorState error={rules.error} onRetry={() => void refetchRules()} />
      </Show>
      <Show when={rules()}>
        {(r) => (
          <>
            <void-section aria-label="Rules">
              <void-section-head>
                <h2>
                  Rules
                  <TabCount value={r().rules.length} />
                </h2>
                <void-button variant="filled" onClick={() => setDialog({ kind: 'enable' })}>
                  Enable rule
                </void-button>
              </void-section-head>
              <Show when={r().rules.length} fallback={<EmptyState title="No setup grant rules configured." />}>
                <void-table aria-label="Rules" stack="48rem">
                  <table>
                    <thead>
                      <tr>
                        <th data-stack="title">Service</th>
                        <th>Active grants</th>
                        <th>State</th>
                        <th>
                          <span class="cmb-sr-only">Actions</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={r().rules} keyed={idOf}>
                        {(rule) => (
                          <tr>
                            <td>
                              <Subject of={rule()} />
                            </td>
                            <td>{rule().active_grant_count}</td>
                            <td>
                              <void-state color={RULE_COLOR[rule().state] ?? 'default'}>{stateLabel(rule().state)}</void-state>
                              <Show when={rule().suspension_reason}>
                                <div class="cmb-muted cmb-small">{rule().suspension_reason}</div>
                              </Show>
                            </td>
                            <td>
                              <void-actions class="cmb-row-actions">
                                <Show
                                  when={rule().state === 'enabled'}
                                  fallback={
                                    <void-button size="sm" onClick={() => setDialog({ kind: 'enable', rule: rule() })}>
                                      Enable rule
                                    </void-button>
                                  }
                                >
                                  <void-button size="sm" onClick={() => setDialog({ kind: 'disable', rule: rule() })}>
                                    Disable rule
                                  </void-button>
                                </Show>
                                <OverflowMenu
                                  size="sm"
                                  actions={[
                                    // Suspended rules can also be turned off for good.
                                    ...(rule().state === 'suspended'
                                      ? [{ value: 'disable', label: 'Disable rule', onSelect: () => setDialog({ kind: 'disable', rule: rule() }) }]
                                      : []),
                                    {
                                      value: 'revoke-all',
                                      label: 'Revoke all grants',
                                      destructive: true,
                                      disabled: !rule().active_grant_count,
                                      onSelect: () => setDialog({ kind: 'revoke-all', rule: rule() }),
                                    },
                                  ]}
                                />
                              </void-actions>
                            </td>
                          </tr>
                        )}
                      </For>
                    </tbody>
                  </table>
                </void-table>
              </Show>
            </void-section>

            <void-section aria-label="Grants">
              <void-section-head>
                <h2>Grants</h2>
              </void-section-head>
              <Show when={first.loading && !first()}>
                <LoadingRows />
              </Show>
              <Show when={first.error}>
                <ErrorState error={first.error} onRetry={() => void refetchGrants()} />
              </Show>
              <Show when={first()}>
                <Show when={grants().length} fallback={<EmptyState title="No automatic setup grants issued." />}>
                  <void-table aria-label="Grants" stack="48rem">
                    <table>
                      <thead>
                        <tr>
                          <th data-stack="title">Service</th>
                          <th>Team</th>
                          <th>Issued</th>
                          <th>State</th>
                          <th>
                            <span class="cmb-sr-only">Actions</span>
                          </th>
                        </tr>
                      </thead>
                      <tbody>
                        <For each={grants()} keyed={(g: SetupGrant) => `${idOf(g)} ${g.team_id}`}>
                          {(g) => (
                            <tr>
                              <td>
                                <Subject of={{ service_principal: g().service_principal, operation: g().operation }} />
                              </td>
                              <td>
                                <code class="cmb-break">{g().team_id}</code>
                              </td>
                              <td>
                                <Time iso={g().issued_at} />
                              </td>
                              <td>
                                <void-state color={g().state === 'active' ? 'success' : 'default'}>{stateLabel(g().state)}</void-state>
                              </td>
                              <td>
                                <void-actions class="cmb-row-actions">
                                  <void-button size="sm" onClick={() => setDialog({ kind: 'revoke', grant: g() })}>
                                    Revoke grant
                                  </void-button>
                                </void-actions>
                              </td>
                            </tr>
                          )}
                        </For>
                      </tbody>
                    </table>
                  </void-table>
                </Show>
              </Show>
              <Show when={moreError()}>
                <ErrorState error={moreError()} />
              </Show>
              <Show when={next()}>
                <void-button size="sm" disabled={loadingMore()} onClick={() => void loadMore()}>
                  Load more
                </void-button>
              </Show>
            </void-section>
          </>
        )}
      </Show>

      <EnableDialog rules={rules()} rule={ruleFor('enable')} open={dialog()?.kind === 'enable'} onDone={refetch} onClose={close} />
      <FormDialog
        open={!!ruleFor('disable')}
        title="Disable automatic setup grants"
        description={DISABLE_NOTE}
        submitLabel="Disable rule"
        onSubmit={async () => {
          const { service_principal, operation } = ruleFor('disable')!;
          const change = { service_principal, operations: [operation] };
          await api.post(`${PATH}/rules/disable`, { ...change, idempotency_key: disableKeys.keyFor(change) });
          await refetch();
          close();
        }}
        onClose={close}
      >
        <Subject of={ruleFor('disable')} />
      </FormDialog>
      <FormDialog
        open={!!ruleFor('revoke-all')}
        title="Revoke all grants"
        submitLabel="Revoke all grants"
        destructive
        onSubmit={async () => {
          const { service_principal, operation } = ruleFor('revoke-all')!;
          await api.post(`${PATH}/grants/bulk-revoke`, { service_principal, operations: [operation], all_teams: true });
          await refetch();
          close();
        }}
        onClose={close}
      >
        <Subject of={ruleFor('revoke-all')} />
      </FormDialog>
      <FormDialog
        open={!!grant()}
        title="Revoke grant"
        submitLabel="Revoke grant"
        destructive
        onSubmit={async () => {
          const { service_principal, operation, team_id } = grant()!;
          await api.post(`${PATH}/grants/revoke`, { service_principal, operation, team_id });
          await refetch();
          close();
        }}
        onClose={close}
      >
        <Subject of={grant()} />
      </FormDialog>
    </void-stack>
  );
}
