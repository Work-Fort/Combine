// SPDX-License-Identifier: Apache-2.0
// The dialogs that create and edit a pull request.
import { createSignal, For } from 'solid-js';
import { api, repoPath } from '../client';
import { readPullRequest, type Wire } from '../lib/answers';
import { useNav } from '../lib/nav';
import type { Branch, PullRequest } from '../types';
import { FormDialog, TextAreaField, TextField } from './form-dialog';

function BranchField(props: { label: string; value: string; branches: Branch[]; onChange: (v: string) => void }) {
  return (
    <void-field label={props.label} required>
      <void-select>
        <select aria-label={props.label} required value={props.value} onChange={(e) => props.onChange(e.currentTarget.value)}>
          <option value="" />
          <For each={props.branches}>{(b) => <option value={b.name}>{b.name}</option>}</For>
        </select>
      </void-select>
    </void-field>
  );
}

const NEW_PULL = { title: '', body: '', source: '', target: undefined as string | undefined };

/** Creates a pull request, by default into the default branch, and opens it. */
export function NewPullDialog(props: { repo: string; branches: Branch[]; defaultBranch: string; open: boolean; onClose: () => void }) {
  const nav = useNav();
  const [draft, setDraft] = createSignal(NEW_PULL);
  const patch = (p: Partial<typeof NEW_PULL>) => setDraft((d) => ({ ...d, ...p }));
  const target = () => draft().target ?? props.defaultBranch;

  const close = () => {
    setDraft(NEW_PULL);
    props.onClose();
  };
  const submit = async () => {
    const d = draft();
    const created = readPullRequest(
      await api.post<Wire<PullRequest>>(`/repos/${repoPath(props.repo)}/pulls`, {
        title: d.title.trim(),
        body: d.body,
        source_branch: d.source,
        target_branch: target(),
      }),
    );
    close();
    nav.go({ kind: 'pull', repo: props.repo, number: created.number });
  };

  return (
    <FormDialog
      open={props.open}
      title="Create a pull request"
      submitLabel="Create pull request"
      submitDisabled={!draft().title.trim() || !draft().source || !target()}
      onSubmit={submit}
      onClose={close}
    >
      <TextField label="Title" required value={draft().title} onInput={(title) => patch({ title })} />
      <TextAreaField label="Description" value={draft().body} onInput={(body) => patch({ body })} />
      <BranchField label="Source branch" value={draft().source} branches={props.branches} onChange={(source) => patch({ source })} />
      <BranchField label="Target branch" value={target()} branches={props.branches} onChange={(v) => patch({ target: v })} />
    </FormDialog>
  );
}

export interface PullChanges {
  title?: string;
  body?: string;
  base?: string;
}

/**
 * Edits a pull request; saves only what the user changed. The base branch can
 * be changed if `base` is given: the API has it for upstream pull requests only.
 */
export function EditPullDialog(props: {
  open: boolean;
  title: string;
  body: string;
  base?: string;
  onSave: (changes: PullChanges) => Promise<void>;
  onClose: () => void;
}) {
  const [edits, setEdits] = createSignal<PullChanges>({});
  const patch = (p: PullChanges) => setEdits((d) => ({ ...d, ...p }));
  const title = () => edits().title ?? props.title;
  const base = () => edits().base ?? props.base ?? '';

  const close = () => {
    setEdits({});
    props.onClose();
  };
  const submit = async () => {
    const changes: PullChanges = {};
    if (title().trim() !== props.title) changes.title = title().trim();
    if (edits().body !== undefined && edits().body !== props.body) changes.body = edits().body;
    if (props.base !== undefined && base().trim() !== props.base) changes.base = base().trim();
    if (Object.keys(changes).length) await props.onSave(changes);
    close();
  };

  return (
    <FormDialog
      open={props.open}
      title="Edit pull request"
      submitLabel="Save changes"
      submitDisabled={!title().trim() || (props.base !== undefined && !base().trim())}
      onSubmit={submit}
      onClose={close}
    >
      <TextField label="Title" required value={title()} onInput={(v) => patch({ title: v })} />
      <TextAreaField label="Description" value={edits().body ?? props.body} onInput={(body) => patch({ body })} />
      {props.base === undefined ? null : <TextField label="Base branch" required value={base()} onInput={(v) => patch({ base: v })} />}
    </FormDialog>
  );
}
