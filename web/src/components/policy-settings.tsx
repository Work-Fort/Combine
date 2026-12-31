// SPDX-License-Identifier: Apache-2.0
// The access policy: the document, a check of what it allows, and its
// revisions. As `combine policy`; the API decides who may read and change it.
import { createSignal, For, Show } from 'solid-js';
import { api, APIError, qs } from '../client';
import { CAPABILITIES, type Policy, type PolicyCheck, type PolicyRevision } from '../lib/admin';
import { createGet } from '../lib/resource';
import { OverflowMenu } from './action-bar';
import { ErrorState, LoadingRows, TabCount, Time } from './common';
import { FormDialog, TextField } from './form-dialog';

/** Revisions shown at a time. The API sends all of them. */
const PAGE = 20;

const NEW_CHECK = { username: '', kind: 'agent', repo: '', capability: 'repo:read', branch: '' };

function CheckAccess() {
  const [query, setQuery] = createSignal(NEW_CHECK);
  const [result, setResult] = createSignal<PolicyCheck | null>(null);
  const [error, setError] = createSignal<unknown>(undefined);
  const [busy, setBusy] = createSignal(false);
  let asked = 0;

  /** An answer never stays beside a question that it wasn't for. */
  const patch = (p: Partial<typeof NEW_CHECK>) => {
    asked++;
    setBusy(false);
    setResult(null);
    setError(undefined);
    setQuery((q) => ({ ...q, ...p }));
  };
  const check = async () => {
    const { kind, ...q } = query();
    const id = ++asked;
    setBusy(true);
    setError(undefined);
    try {
      const answer = await api.post<PolicyCheck>('/policy/check', {
        username: q.username.trim(),
        // A person counts as signed in, which super admins must be.
        ...(kind === 'user' ? { human: true } : { kind }),
        capability: q.capability,
        repo: q.repo.trim(),
        branch: q.branch.trim(),
      });
      if (id === asked) setResult(answer);
    } catch (err) {
      if (id === asked) setError(() => err);
    } finally {
      if (id === asked) setBusy(false);
    }
  };

  return (
    <void-section aria-label="Check access">
      <void-section-head>
        <h2>Check access</h2>
      </void-section-head>
      <form
        class="cmb-check-form"
        onSubmit={(e: Event) => {
          e.preventDefault();
          void check();
        }}
        onKeyDown={(e: KeyboardEvent) => {
          if (e.key === 'Enter' && !e.isComposing && e.composedPath()[0] instanceof HTMLInputElement) {
            e.preventDefault();
            (e.currentTarget as HTMLFormElement).requestSubmit();
          }
        }}
      >
        <TextField label="Principal" required value={query().username} onInput={(username) => patch({ username })} />
        <void-field label="Kind">
          <void-select>
            <select aria-label="Kind" value={query().kind} onChange={(e) => patch({ kind: e.currentTarget.value })}>
              <option value="agent">agent</option>
              <option value="user">user</option>
            </select>
          </void-select>
        </void-field>
        <void-field label="Action">
          <void-select>
            <select aria-label="Action" value={query().capability} onChange={(e) => patch({ capability: e.currentTarget.value })}>
              <For each={CAPABILITIES}>{(c) => <option value={c}>{c}</option>}</For>
            </select>
          </void-select>
        </void-field>
        <TextField label="Repository" value={query().repo} onInput={(repo) => patch({ repo })} />
        <TextField label="Branch" value={query().branch} onInput={(branch) => patch({ branch })} />
        <void-button type="submit" disabled={busy()}>
          Check access
        </void-button>
      </form>
      <div role="status" class="cmb-check-result">
        <Show when={result()}>
          {(r) => (
            <>
              <void-state color={r().allowed ? 'success' : 'error'}>{r().allowed ? 'Allowed' : 'Denied'}</void-state>
              <Show when={r().super_admin}>
                <span>super admin</span>
              </Show>
              <Show when={r().teams?.length}>
                <span class="cmb-muted">{r().teams.join(', ')}</span>
              </Show>
              <Show when={r().note}>
                <span class="cmb-muted">{r().note}</span>
              </Show>
            </>
          )}
        </Show>
      </div>
      <Show when={error()}>
        <ErrorState error={error()} />
      </Show>
    </void-section>
  );
}

export function PolicySettings() {
  const [policy, { refetch: refetchPolicy }] = createGet<Policy>(() => '/policy');
  // Only once the policy is there: a caller without access gets one message, not two.
  const [revisions, { refetch: refetchRevisions }] = createGet<PolicyRevision[]>(() => policy() && '/policy/revisions');
  /** What the user wrote, and the revision that they started from. */
  const [draft, setDraft] = createSignal<{ text: string; base: number } | null>(null);
  const [saving, setSaving] = createSignal(false);
  const [saveError, setSaveError] = createSignal<unknown>(undefined);
  const [target, setTarget] = createSignal<PolicyRevision | null>(null);
  const [shown, setShown] = createSignal(PAGE);

  const text = () => draft()?.text ?? JSON.stringify(policy()?.policy ?? {}, null, 2);
  const refetch = () => Promise.all([refetchPolicy(), refetchRevisions()]);
  const discard = () => {
    setDraft(null);
    setSaveError(undefined);
  };

  const save = async () => {
    const d = draft();
    if (!d || saving()) return;
    setSaving(true);
    setSaveError(undefined);
    try {
      await api.putText(`/policy${qs({ expected_revision: d.base })}`, d.text);
      await refetch();
      setDraft(null);
    } catch (err) {
      setSaveError(() => err);
      // The draft keeps its base, so that it can't overwrite somebody else's change.
      if (err instanceof APIError && err.status === 409) await refetch();
    } finally {
      setSaving(false);
    }
  };

  return (
    <void-stack class="cmb-settings">
      <Show when={policy.loading && !policy()}>
        <LoadingRows rows={8} />
      </Show>
      <Show when={policy.error}>
        <ErrorState error={policy.error} onRetry={() => void refetchPolicy()} />
      </Show>
      <Show when={policy()}>
        {(p) => (
          <>
            <void-section aria-label="Policy">
              <void-section-head>
                <h2>
                  Revision <TabCount value={p().revision} />
                </h2>
                <span class="cmb-muted cmb-small">{p().source}</span>
              </void-section-head>
              <Show when={p().warnings?.length}>
                <void-alert color="warning">
                  <void-alert-description>
                    <For each={p().warnings}>{(w) => <div>{w}</div>}</For>
                  </void-alert-description>
                </void-alert>
              </Show>
              <void-textarea
                class="cmb-policy-editor"
                aria-label="Policy"
                value={text()}
                disabled={saving()}
                autosize
                rows={12}
                max-rows={28}
                spellcheck="false"
                autocapitalize="off"
                autocorrect="off"
                // The native event: it crosses the shadow root.
                onInput={(e: Event) => {
                  const value = (e.currentTarget as HTMLElement & { value: string }).value;
                  setDraft((d) => ({ text: value, base: d?.base ?? p().revision }));
                }}
              />
              <Show when={saveError()}>
                <ErrorState error={saveError()} />
              </Show>
              <void-actions>
                <void-button variant="filled" disabled={!draft() || saving()} onClick={() => void save()}>
                  Save policy
                </void-button>
                <Show when={draft()}>
                  <void-button disabled={saving()} onClick={discard}>
                    Cancel
                  </void-button>
                </Show>
              </void-actions>
            </void-section>

            <CheckAccess />

            <void-section aria-label="Revisions">
              <void-section-head>
                <h2>
                  Revisions
                  <TabCount value={revisions()?.length} />
                </h2>
              </void-section-head>
              <Show when={revisions.loading && !revisions()}>
                <LoadingRows />
              </Show>
              <Show when={revisions.error}>
                <ErrorState error={revisions.error} onRetry={() => void refetchRevisions()} />
              </Show>
              <Show when={revisions()?.length}>
                <void-rows class="cmb-webhooks">
                  <For each={revisions()?.slice(0, shown())} keyed={(r: PolicyRevision) => r.revision}>
                    {(r) => (
                      <void-row>
                        <void-row-text>
                          <strong>Revision {r().revision}</strong>
                          <Show when={r().note}>
                            <span class="cmb-break">{r().note}</span>
                          </Show>
                          <span class="cmb-muted cmb-small">
                            {r().created_by} · <Time iso={r().created_at} />
                          </span>
                        </void-row-text>
                        <Show when={r().revision !== p().revision} fallback={<void-state color="success">Active</void-state>}>
                          <OverflowMenu size="sm" actions={[{ value: 'rollback', label: 'Roll back', onSelect: () => setTarget(r()) }]} />
                        </Show>
                      </void-row>
                    )}
                  </For>
                </void-rows>
                <Show when={(revisions()?.length ?? 0) > shown()}>
                  <void-button size="sm" onClick={() => setShown((n) => n + PAGE)}>
                    Load more
                  </void-button>
                </Show>
              </Show>
            </void-section>
          </>
        )}
      </Show>

      <FormDialog
        open={!!target()}
        title="Roll back policy"
        submitLabel="Roll back"
        destructive
        onSubmit={async () => {
          await api.post(`/policy/rollback${qs({ expected_revision: policy()?.revision })}`, { revision: target()!.revision });
          await refetch();
          setTarget(null);
        }}
        onClose={() => setTarget(null)}
      >
        <Show when={target()}>
          {(r) => (
            <div>
              <strong>Revision {r().revision}</strong>
              <div class="cmb-muted cmb-small">
                {r().created_by} · <Time iso={r().created_at} />
              </div>
            </div>
          )}
        </Show>
      </FormDialog>
    </void-stack>
  );
}
