// SPDX-License-Identifier: Apache-2.0
// The webhooks of a repository.
import { createSignal, For, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { readRedeliverFailedResult, readRedeliverResult, readWebhooks, type Wire } from '../lib/answers';
import { eventChecked, listen } from '../lib/events';
import { createGet } from '../lib/resource';
import type { RedeliverFailedResult, RedeliverResult, Webhook } from '../types';
import { OverflowMenu } from './action-bar';
import { Breadcrumbs, EmptyState, ErrorState, LoadingRows } from './common';
import { FormDialog, TextField } from './form-dialog';

/** Combine's event names (internal/domain/webhook_event.go). */
const EVENTS = [
  'push',
  'branch_tag_create',
  'branch_tag_delete',
  'pull_request_opened',
  'pull_request_closed',
  'pull_request_merged',
  'pull_request_review',
  'issue_opened',
  'issue_status_changed',
  'issue_closed',
  'issue_comment',
  'collaborator',
  'repository',
  'repository_visibility_change',
];
const FORMATS = ['legacy', 'standard'];

type Draft = Pick<Webhook, 'url' | 'format' | 'events' | 'active'>;
const NEW_WEBHOOK: Draft = { url: '', format: 'legacy', events: [], active: true };

const sameEvents = (a: string[], b: string[]) => a.length === b.length && a.every((e) => b.includes(e));

/** The fields of a webhook that the user changed. */
function changes(old: Webhook, next: Draft): Partial<Omit<Webhook, 'id'>> {
  return {
    ...(next.url !== old.url && { url: next.url }),
    ...(next.format !== old.format && { format: next.format }),
    // The standard format is only sent as JSON; the server refuses it for a form webhook.
    ...(next.format !== old.format && next.format === 'standard' && old.content_type === 'form' && { content_type: 'json' }),
    ...(!sameEvents(next.events, old.events) && { events: next.events }),
    ...(next.active !== old.active && { active: next.active }),
  };
}

/** Creates a webhook or, with `webhook`, changes that one. */
function WebhookDialog(props: {
  title: string;
  submitLabel: string;
  webhook?: Webhook;
  open: boolean;
  onSave: (draft: Draft) => Promise<void>;
  onClose: () => void;
}) {
  const [edits, setEdits] = createSignal<Partial<Draft>>({});
  const patch = (p: Partial<Draft>) => setEdits((d) => ({ ...d, ...p }));
  const draft = (): Draft => {
    const { url, format, events, active } = props.webhook ?? NEW_WEBHOOK;
    return { url, format, events, active, ...edits() };
  };
  const toggle = (event: string, on: boolean) => {
    const rest = draft().events.filter((e) => e !== event);
    patch({ events: on ? [...rest, event] : rest });
  };

  const close = () => {
    setEdits({});
    props.onClose();
  };

  return (
    <FormDialog
      open={props.open}
      title={props.title}
      submitLabel={props.submitLabel}
      onSubmit={async () => {
        await props.onSave({ ...draft(), url: draft().url.trim() });
        close();
      }}
      onClose={close}
    >
      <TextField label="Payload URL" required value={draft().url} onInput={(url) => patch({ url })} />
      <void-field label="Format">
        <void-select>
          <select aria-label="Format" value={draft().format} onChange={(e) => patch({ format: e.currentTarget.value })}>
            <For each={FORMATS}>{(f) => <option value={f}>{f}</option>}</For>
          </select>
        </void-select>
      </void-field>
      <void-switch checked={draft().active} ref={listen('void-change', (e: Event) => patch({ active: eventChecked(e) }))}>
        Active
      </void-switch>
      <void-checkbox-group label="Events" required>
        <For each={EVENTS}>
          {(name) => (
            <void-checkbox
              value={name}
              checked={draft().events.includes(name)}
              ref={listen('void-change', (e: Event) => toggle(name, eventChecked(e)))}
            >
              {name}
            </void-checkbox>
          )}
        </For>
      </void-checkbox-group>
    </FormDialog>
  );
}

/** Sends one delivery again. The API has no list of deliveries, so the user gives the ID. */
function RedeliverDialog(props: { path: string; open: boolean; onSent: () => void; onClose: () => void }) {
  const [id, setID] = createSignal('');
  const close = () => {
    setID('');
    props.onClose();
  };
  const submit = async () => {
    const res = readRedeliverResult(
      await api.post<Wire<RedeliverResult>>(`${props.path}/deliveries/${encodeURIComponent(id().trim())}/redeliver`),
    );
    // The call also answers 200 when the receiver refused the delivery.
    if (!res.success) throw new Error(res.error || `The receiver answered ${res.response_status}.`);
    close();
    props.onSent();
  };
  return (
    <FormDialog open={props.open} title="Redeliver" submitLabel="Redeliver" onSubmit={submit} onClose={close}>
      <TextField label="Delivery ID" required value={id()} onInput={setID} />
    </FormDialog>
  );
}

type Dialog = { kind: 'create' } | { kind: 'edit' | 'redeliver' | 'delete'; webhook: Webhook };
type Notice = { color: 'success' | 'warning'; text: string } | { error: unknown };

export function WebhooksPage(props: { repo: string }) {
  const path = () => `/repos/${repoPath(props.repo)}/webhooks`;
  const [webhooks, { refetch }] = createGet<Webhook[]>(path, readWebhooks);
  const [dialog, setDialog] = createSignal<Dialog | null>(null);
  const [notice, setNotice] = createSignal<Notice | null>(null);
  const [redelivering, setRedelivering] = createSignal<number | null>(null);

  const show = (d: Dialog) => {
    setNotice(null);
    setDialog(d);
  };
  const close = () => setDialog(null);
  /** The webhook that the open dialog of this kind is about. */
  const subject = (kind: Dialog['kind']) => {
    const d = dialog();
    return d?.kind === kind && 'webhook' in d ? d.webhook : undefined;
  };
  const pathOf = (w?: Webhook) => `${path()}/${w?.id ?? ''}`;

  const redeliverFailed = async (w: Webhook) => {
    if (redelivering() !== null) return;
    setRedelivering(w.id);
    setNotice(null);
    try {
      // The route needs a start time: from the creation on, that's every failed delivery.
      const url = `${pathOf(w)}/deliveries/redeliver${qs({ failed: true, since: w.created_at })}`;
      const res = readRedeliverFailedResult(await api.post<Wire<RedeliverFailedResult>>(url));
      setNotice(
        res.failed || res.remaining
          ? { color: 'warning', text: `Sent ${res.sent}, failed ${res.failed}, remaining ${res.remaining}.` }
          : { color: 'success', text: 'Failed deliveries queued for redelivery.' },
      );
    } catch (error) {
      setNotice({ error });
    } finally {
      setRedelivering(null);
    }
  };

  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} current="Webhooks" />
      <void-page-head>
        <span data-void-type="label">{props.repo}</span>
        <h1>Webhooks</h1>
        <void-actions>
          <void-button variant="filled" onClick={() => show({ kind: 'create' })}>
            New webhook
          </void-button>
        </void-actions>
      </void-page-head>
      <Show when={notice()}>
        {(n) => {
          const error = () => (n() as { error?: unknown }).error;
          const message = () => n() as { color: 'success' | 'warning'; text: string };
          return (
            <Show when={!error()} fallback={<ErrorState error={error()} />}>
              <void-alert color={message().color} role="status">
                <void-alert-description>{message().text}</void-alert-description>
              </void-alert>
            </Show>
          );
        }}
      </Show>
      <void-section aria-label="Webhooks">
        <Show when={webhooks.loading && !webhooks()}>
          <LoadingRows />
        </Show>
        <Show when={webhooks.error}>
          <ErrorState error={webhooks.error} onRetry={() => void refetch()} />
        </Show>
        <Show when={webhooks()}>
          {(list) => (
            <Show when={list().length} fallback={<EmptyState title="No webhooks configured." />}>
              <void-rows class="cmb-webhooks">
                <For each={list()}>
                  {(w) => (
                    <void-row>
                      <void-row-text>
                        <code class="cmb-webhook-text">{w.url}</code>
                        <span class="cmb-muted cmb-small cmb-webhook-text">
                          {w.format} · {w.events.join(', ')}
                        </span>
                      </void-row-text>
                      <void-state color={w.active ? 'success' : 'default'}>{w.active ? 'active' : 'inactive'}</void-state>
                      <OverflowMenu
                        size="sm"
                        actions={[
                          { value: 'edit', label: 'Edit webhook', onSelect: () => show({ kind: 'edit', webhook: w }) },
                          {
                            value: 'redeliver-failed',
                            label: 'Redeliver failed',
                            disabled: redelivering() !== null,
                            onSelect: () => void redeliverFailed(w),
                          },
                          { value: 'redeliver', label: 'Redeliver', onSelect: () => show({ kind: 'redeliver', webhook: w }) },
                          { value: 'delete', label: 'Delete webhook', destructive: true, onSelect: () => show({ kind: 'delete', webhook: w }) },
                        ]}
                      />
                    </void-row>
                  )}
                </For>
              </void-rows>
            </Show>
          )}
        </Show>
      </void-section>

      <WebhookDialog
        title="Create a webhook"
        submitLabel="Create webhook"
        open={dialog()?.kind === 'create'}
        onSave={async (d) => {
          await api.post(path(), d);
          await refetch();
        }}
        onClose={close}
      />
      <WebhookDialog
        title="Edit webhook"
        submitLabel="Save changes"
        webhook={subject('edit')}
        open={!!subject('edit')}
        onSave={async (d) => {
          const old = subject('edit')!;
          const changed = changes(old, d);
          if (!Object.keys(changed).length) return;
          await api.patch(pathOf(old), changed);
          await refetch();
        }}
        onClose={close}
      />
      <RedeliverDialog
        path={pathOf(subject('redeliver'))}
        open={!!subject('redeliver')}
        onSent={() => setNotice({ color: 'success', text: 'Delivery queued for redelivery.' })}
        onClose={close}
      />
      <FormDialog
        open={!!subject('delete')}
        title="Delete webhook"
        submitLabel="Delete webhook"
        destructive
        onSubmit={async () => {
          await api.delete(pathOf(subject('delete')));
          await refetch();
          close();
        }}
        onClose={close}
      >
        <code class="cmb-webhook-text">{subject('delete')?.url}</code>
      </FormDialog>
    </void-page>
  );
}
