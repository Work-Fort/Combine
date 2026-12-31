// SPDX-License-Identifier: Apache-2.0
// The caller's own SSH keys and access tokens, which need key:manage, and the
// API keys of agents, which need policy:admin or agent-key:manage.
import { createSignal, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { api, APIError, qs } from '../client';
import { accessKeyState, CAPABILITIES, sortAccessKeys, type AccessKey, type SSHKey } from '../lib/admin';
import { eventValue, listen } from '../lib/events';
import { stateLabel } from '../lib/format';
import { createGet, createResource, type Resource } from '../lib/resource';
import type { CurrentUser } from '../types';
import { copyText, EmptyState, ErrorState, LoadingRows, TabCount, Time } from './common';
import { FormDialog, TextAreaField, TextField } from './form-dialog';

const DAY = 24 * 60 * 60 * 1000;
const STATE_COLOR = { active: 'success', revoked: 'default', expired: 'warning' } as const;

/** Shows a new token, once. It closes only on purpose, since the token can't be shown again. */
function TokenDialog(props: { title: string; token: string | null; onClose: () => void }) {
  const [result, setResult] = createSignal<'Copied' | 'Copy failed' | null>(null);
  return (
    <void-dialog
      open={props.token !== null}
      ref={listen('void-close', (e: Event) => {
        const { reason } = (e as CustomEvent<{ reason?: string }>).detail ?? {};
        if (reason === 'outside' || reason === 'escape') return e.preventDefault();
        setResult(null);
        if (props.token !== null) props.onClose();
      })}
    >
      <void-dialog-title>{props.title}</void-dialog-title>
      <void-dialog-body>
        <void-stack>
          <void-alert color="warning">
            <void-alert-description>Copy this token now. It will not be shown again.</void-alert-description>
          </void-alert>
          <code class="cmb-break cmb-token">{props.token}</code>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <span role="status">{result()}</span>
        <void-button variant="filled" onClick={() => void copyText(props.token ?? '').then((ok) => setResult(ok ? 'Copied' : 'Copy failed'))}>
          Copy token
        </void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}

const NEW_KEY = { name: '', principal: '', scopes: [] as string[], days: '' };
type KeyDraft = typeof NEW_KEY;

/** Creates an API key of an agent, or a token of the caller, and then shows it. */
function CreateKeyDialog(props: {
  title: string;
  submitLabel: string;
  /** An API key: it has a principal, and needs scopes. */
  forAgent?: boolean;
  open: boolean;
  /** Creates it, and gives its secret. */
  onCreate: (draft: KeyDraft) => Promise<string>;
  onClose: () => void;
}) {
  const [draft, setDraft] = createSignal(NEW_KEY);
  const [token, setToken] = createSignal<string | null>(null);
  const patch = (p: Partial<KeyDraft>) => setDraft((d) => ({ ...d, ...p }));
  const days = () => draft().days.trim();
  const ready = () =>
    !!draft().name.trim() && (!days() || /^[1-9]\d{0,4}$/.test(days())) && (!props.forAgent || (!!draft().principal.trim() && draft().scopes.length > 0));

  const close = () => {
    setDraft(NEW_KEY);
    props.onClose();
  };
  return (
    <>
      <FormDialog
        open={props.open}
        title={props.title}
        submitLabel={props.submitLabel}
        submitDisabled={!ready()}
        onSubmit={async () => {
          const d = draft();
          const secret = await props.onCreate({ ...d, name: d.name.trim(), principal: d.principal.trim(), days: days() });
          close();
          setToken(secret);
        }}
        onClose={close}
      >
        <TextField label="Name" required value={draft().name} onInput={(name) => patch({ name })} />
        <Show when={props.forAgent}>
          <TextField label="Principal" required value={draft().principal} onInput={(principal) => patch({ principal })} />
        </Show>
        <void-field label="Scopes" required={props.forAgent}>
          <void-multiselect
            // Without scopes a token has no limit, which the list shows the same way.
            placeholder={props.forAgent ? undefined : '*'}
            ref={listen('void-change', (e: Event) => patch({ scopes: (e as CustomEvent<{ value: string[] }>).detail.value }))}
          >
            <void-multiselect-content>
              <For each={CAPABILITIES}>{(c) => (
                  <void-option value={c} selected={draft().scopes.includes(c)}>
                    {c}
                  </void-option>
                )}</For>
            </void-multiselect-content>
          </void-multiselect>
        </void-field>
        <TextField label="Expires in days" inputmode="numeric" value={draft().days} onInput={(d) => patch({ days: d })} />
      </FormDialog>
      <TokenDialog title={props.title} token={token()} onClose={() => setToken(null)} />
    </>
  );
}

/** A list with its heading and main action, in each of its states. */
function KeySection<T>(props: {
  title: string;
  list: Resource<T[]>;
  onRetry: () => void;
  empty: string;
  action: string;
  onAction: () => void;
  /** Between the heading and the list. */
  filter?: JSX.Element;
  /** Leaves out the list, until there is something to list. */
  hideList?: boolean;
  /** The caller may use the action. By default they may once the list is there. */
  ready?: boolean;
  row: (item: () => T) => JSX.Element;
  keyOf: (item: T) => string | number;
}) {
  return (
    <void-section aria-label={props.title}>
      <void-section-head>
        <h2>
          {props.title}
          <TabCount value={props.hideList ? undefined : props.list()?.length} />
        </h2>
        <Show when={props.ready ?? !!props.list()}>
          <void-button size="sm" onClick={() => props.onAction()}>
            {props.action}
          </void-button>
        </Show>
      </void-section-head>
      <Show when={props.list.error}>
        <ErrorState error={props.list.error} onRetry={props.onRetry} />
      </Show>
      <Show when={!(props.list.error instanceof APIError && props.list.error.status === 403)}>{props.filter}</Show>
      <Show when={!props.hideList}>
        <Show when={props.list.loading && !props.list()}>
          <LoadingRows />
        </Show>
        <Show when={props.list()}>
          {(list) => (
            <Show when={list().length} fallback={<EmptyState title={props.empty} />}>
              <void-rows class="cmb-webhooks">
                <For each={list()} keyed={(x: T) => props.keyOf(x)}>
                  {(x) => props.row(x as () => T)}
                </For>
              </void-rows>
            </Show>
          )}
        </Show>
      </Show>
    </void-section>
  );
}

function KeyRow(props: { item: AccessKey; onRevoke: () => void }) {
  const state = () => accessKeyState(props.item);
  return (
    <void-row>
      <void-row-text>
        <strong class="cmb-break">{props.item.name}</strong>
        <span class="cmb-break">
          <code>{props.item.key_prefix}</code> · {props.item.scopes?.length ? props.item.scopes.join(', ') : '*'}
        </span>
        <span class="cmb-muted cmb-small">
          Created <Time iso={props.item.created_at} />
          <Show when={props.item.expires_at}>
            {(at) => (
              <>
                {' '}
                · Expires <time datetime={at()}>{at().slice(0, 10)}</time>
              </>
            )}
          </Show>
        </span>
      </void-row-text>
      <void-state color={STATE_COLOR[state()]}>{stateLabel(state())}</void-state>
      <Show when={state() !== 'revoked'}>
        <void-button size="sm" onClick={() => props.onRevoke()}>
          Revoke
        </void-button>
      </Show>
    </void-row>
  );
}

type Dialog = { kind: 'api-key' | 'ssh-key' | 'token' } | { kind: 'delete-ssh'; key: SSHKey } | { kind: 'revoke'; path: string; key: AccessKey };

export function AccessKeys() {
  const [user] = createGet<CurrentUser>(() => '/user');
  const [sshKeys, { refetch: refetchSSH }] = createGet<SSHKey[]>(() => '/user/keys');
  const [tokens, { refetch: refetchTokens }] = createGet<AccessKey[]>(() => '/user/tokens', (a) => sortAccessKeys(a as AccessKey[]));
  const [name, setName] = createSignal('');
  const [principal, setPrincipal] = createSignal('');
  // The API lists the keys of one principal. Before the caller names one, asking for
  // their own tells whether they may manage API keys at all.
  const [answer, { refetch: refetchAPIKeys }] = createResource(
    () => principal() || user()?.username,
    async (who: string) => ({ who, keys: sortAccessKeys(await api.get<AccessKey[]>(`/api-keys${qs({ principal: who })}`)) }),
  );
  // Never the keys of the principal before, while the next ones load.
  const apiKeys = Object.defineProperties(() => (answer()?.who === principal() ? answer()!.keys : undefined), {
    loading: { get: () => answer.loading },
    error: { get: () => answer.error },
  }) as Resource<AccessKey[]>;
  const [dialog, setDialog] = createSignal<Dialog | null>(null);
  const [sshKey, setSSHKey] = createSignal('');

  const close = () => {
    setSSHKey('');
    setDialog(null);
  };
  const removing = () => {
    const d = dialog();
    return d?.kind === 'delete-ssh' ? d.key : undefined;
  };
  const revoking = () => {
    const d = dialog();
    return d?.kind === 'revoke' ? d : undefined;
  };

  return (
    <void-stack class="cmb-settings">
      <KeySection
        title="SSH keys"
        list={sshKeys}
        onRetry={() => void refetchSSH()}
        empty="No SSH keys added."
        action="Add SSH key"
        onAction={() => setDialog({ kind: 'ssh-key' })}
        keyOf={(k) => k.id}
        row={(k) => (
          <void-row>
            <void-row-text>
              <code class="cmb-ssh-key" title={k().key}>
                {k().key}
              </code>
              <span class="cmb-muted cmb-small">
                Created <Time iso={k().created_at} />
              </span>
            </void-row-text>
            <void-button size="sm" onClick={() => setDialog({ kind: 'delete-ssh', key: k() })}>
              Delete
            </void-button>
          </void-row>
        )}
      />
      <KeySection
        title="Personal access tokens"
        list={tokens}
        onRetry={() => void refetchTokens()}
        empty="No personal access tokens found."
        action="New token"
        onAction={() => setDialog({ kind: 'token' })}
        keyOf={(k) => k.id}
        row={(k) => <KeyRow item={k()} onRevoke={() => setDialog({ kind: 'revoke', path: `/user/tokens/${k().id}`, key: k() })} />}
      />
      <KeySection
        title="API keys"
        list={apiKeys}
        onRetry={() => void refetchAPIKeys()}
        empty="No API keys found."
        action="New API key"
        onAction={() => setDialog({ kind: 'api-key' })}
        hideList={!principal()}
        ready={!!answer()}
        filter={
          <void-input
            class="cmb-principal"
            type="search"
            aria-label="Principal"
            placeholder="Principal"
            value={name()}
            autocomplete="off"
            ref={listen('void-input', (e: Event) => setName(eventValue(e)))}
            onKeyDown={(e: KeyboardEvent) => {
              if (e.key === 'Enter' && !e.isComposing) setPrincipal(name().trim());
            }}
            onFocusOut={() => setPrincipal(name().trim())}
          />
        }
        keyOf={(k) => k.id}
        row={(k) => <KeyRow item={k()} onRevoke={() => setDialog({ kind: 'revoke', path: `/api-keys/${k().id}`, key: k() })} />}
      />

      <FormDialog
        open={dialog()?.kind === 'ssh-key'}
        title="Add an SSH key"
        submitLabel="Add SSH key"
        submitDisabled={!sshKey().trim()}
        onSubmit={async () => {
          await api.post('/user/keys', { key: sshKey().trim() });
          await refetchSSH();
          close();
        }}
        onClose={close}
      >
        <TextAreaField label="Public key" required value={sshKey()} onInput={setSSHKey} />
      </FormDialog>
      <CreateKeyDialog
        title="Create a personal access token"
        submitLabel="Create token"
        open={dialog()?.kind === 'token'}
        onCreate={async (d) => {
          const created = await api.post<{ token: string }>('/user/tokens', {
            name: d.name,
            scopes: d.scopes,
            ...(d.days && { expires_in_days: Number(d.days) }),
          });
          void refetchTokens();
          return created.token;
        }}
        onClose={close}
      />
      <CreateKeyDialog
        title="Create an API key"
        submitLabel="Create API key"
        forAgent
        open={dialog()?.kind === 'api-key'}
        onCreate={async (d) => {
          const created = await api.post<{ key: string }>('/api-keys', {
            name: d.name,
            principal: d.principal,
            scopes: d.scopes,
            ...(d.days && { expires_at: new Date(Date.now() + Number(d.days) * DAY).toISOString() }),
          });
          // Show the keys of that agent, with the new one.
          setName(d.principal);
          if (principal() === d.principal) void refetchAPIKeys();
          else setPrincipal(d.principal);
          return created.key;
        }}
        onClose={close}
      />
      <FormDialog
        open={!!removing()}
        title="Delete"
        submitLabel="Delete"
        destructive
        onSubmit={async () => {
          await api.delete(`/user/keys/${removing()!.id}`);
          await refetchSSH();
          close();
        }}
        onClose={close}
      >
        <code class="cmb-break">{removing()?.key}</code>
      </FormDialog>
      <FormDialog
        open={!!revoking()}
        title="Revoke"
        submitLabel="Revoke"
        destructive
        onSubmit={async () => {
          await api.delete(revoking()!.path);
          // One key can be in both lists.
          await Promise.all([refetchTokens(), refetchAPIKeys()]);
          close();
        }}
        onClose={close}
      >
        <div class="cmb-break">
          <strong>{revoking()?.key.name}</strong>
          <div>
            <code>{revoking()?.key.key_prefix}</code>
          </div>
        </div>
      </FormDialog>
    </void-stack>
  );
}
