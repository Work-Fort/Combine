// SPDX-License-Identifier: Apache-2.0
// The dialogs that create, import, change and delete a repository.
import { createSignal, For, Show } from 'solid-js';
import { api, repoPath } from '../client';
import { listen } from '../lib/events';
import { useNav } from '../lib/nav';
import { clearResourceCache } from '../lib/resource';
import type { Repo } from '../types';
import { FormDialog, TextField } from './form-dialog';

const eventChecked = (e: Event) => (e as CustomEvent<{ checked: boolean }>).detail.checked;

function PrivateSwitch(props: { checked: boolean; onChange: (checked: boolean) => void }) {
  return (
    <void-switch checked={props.checked} ref={listen('void-change', (e: Event) => props.onChange(eventChecked(e)))}>
      Private repository
    </void-switch>
  );
}

const NEW_REPO = { name: '', upstreamURL: '', description: '', private: false };

/** Creates an empty repository or, with `mode="import"`, one from an upstream; then opens it. */
export function NewRepoDialog(props: { mode: 'create' | 'import'; open: boolean; onClose: () => void }) {
  const nav = useNav();
  const [draft, setDraft] = createSignal(NEW_REPO);
  const patch = (p: Partial<typeof NEW_REPO>) => setDraft((d) => ({ ...d, ...p }));
  const importing = () => props.mode === 'import';

  const close = () => {
    setDraft(NEW_REPO);
    props.onClose();
  };
  const submit = async () => {
    const d = draft();
    const body = { name: d.name.trim(), description: d.description.trim(), private: d.private };
    const created = importing()
      ? (await api.post<{ repo?: Partial<Repo> }>('/repos/import', { ...body, upstream_url: d.upstreamURL.trim() })).repo
      : await api.post<Partial<Repo>>('/repos', body);
    close();
    nav.go({ kind: 'repo', repo: created?.name || body.name });
  };

  return (
    <FormDialog
      open={props.open}
      title={importing() ? 'Import a repository' : 'Create a repository'}
      submitLabel={importing() ? 'Import repository' : 'Create repository'}
      onSubmit={submit}
      onClose={close}
    >
      <TextField label="Repository name" required value={draft().name} onInput={(name) => patch({ name })} />
      <Show when={importing()}>
        <TextField label="Upstream URL" required value={draft().upstreamURL} onInput={(upstreamURL) => patch({ upstreamURL })} />
      </Show>
      <TextField label="Description" value={draft().description} onInput={(description) => patch({ description })} />
      <PrivateSwitch checked={draft().private} onChange={(v) => patch({ private: v })} />
    </FormDialog>
  );
}

const MERGE_METHODS = [
  { key: 'allow_merge_commit', label: 'Merge commit' },
  { key: 'allow_squash_merge', label: 'Squash' },
  { key: 'allow_rebase_merge', label: 'Rebase' },
] as const;

type RepoSettings = Pick<Repo, 'description' | 'private' | (typeof MERGE_METHODS)[number]['key']>;

/** Changes the settings of a repository; sends only what the user changed. */
export function RepoSettingsDialog(props: { repo: Repo; open: boolean; onSaved: () => Promise<unknown>; onClose: () => void }) {
  const [edits, setEdits] = createSignal<Partial<RepoSettings>>({});
  const patch = (p: Partial<RepoSettings>) => setEdits((d) => ({ ...d, ...p }));
  const value = <K extends keyof RepoSettings>(key: K): RepoSettings[K] => (edits()[key] ?? props.repo[key]) as RepoSettings[K];

  const close = () => {
    setEdits({});
    props.onClose();
  };
  const submit = async () => {
    const changed = Object.entries(edits()).filter(([k, v]) => v !== (props.repo[k as keyof RepoSettings] ?? ''));
    if (changed.length) {
      await api.patch(`/repos/${repoPath(props.repo.name)}`, Object.fromEntries(changed));
      await props.onSaved();
    }
    close();
  };

  return (
    <FormDialog open={props.open} title="Repository settings" submitLabel="Save changes" onSubmit={submit} onClose={close}>
      <TextField label="Description" value={value('description') ?? ''} onInput={(description) => patch({ description })} />
      <PrivateSwitch checked={!!value('private')} onChange={(v) => patch({ private: v })} />
      <void-checkbox-group label="Allowed merge methods" required>
        <For each={MERGE_METHODS}>
          {(m) => (
            <void-checkbox
              value={m.key}
              checked={!!value(m.key)}
              ref={listen('void-change', (e: Event) => patch({ [m.key]: eventChecked(e) }))}
            >
              {m.label}
            </void-checkbox>
          )}
        </For>
      </void-checkbox-group>
    </FormDialog>
  );
}

/** Deletes a repository once the user has typed its name; then goes home. */
export function DeleteRepoDialog(props: { repo: string; open: boolean; onClose: () => void }) {
  const nav = useNav();
  const [typed, setTyped] = createSignal('');

  const close = () => {
    setTyped('');
    props.onClose();
  };
  const submit = async () => {
    await api.delete(`/repos/${repoPath(props.repo)}`);
    // The remembered repository list still has this one.
    clearResourceCache();
    close();
    nav.go({ kind: 'home' }, {}, { replace: true });
  };

  return (
    <FormDialog
      open={props.open}
      title="Delete repository"
      description="Deleting this repository permanently removes its Git history, pull requests, and issues. This cannot be undone."
      submitLabel="Delete repository"
      destructive
      submitDisabled={typed() !== props.repo}
      onSubmit={submit}
      onClose={close}
    >
      <TextField label="Type the repository name to confirm" value={typed()} onInput={setTyped} />
    </FormDialog>
  );
}
