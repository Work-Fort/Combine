// SPDX-License-Identifier: Apache-2.0
import { createMemo, Show } from 'solid-js';
import { api, APIError, qs, repoPath } from '../client';
import { eventValue, listen } from '../lib/events';
import { plural } from '../lib/format';
import { useNav } from '../lib/nav';
import { createResource } from '../lib/resource';
import type { Branch, Compare as CompareResult, DiffFile, Repo, Tag } from '../types';
import { Breadcrumbs, EmptyState, ErrorState, LoadingRows, Sha } from './common';
import { DiffViewer } from './diff-viewer';
import { CommitRows, RefSelect } from './repo-overview';

export function Compare(props: { repo: string }) {
  const nav = useNav();
  const q = () => nav.loc().query;
  const path = () => `/repos/${repoPath(props.repo)}`;
  const mode = () => (q().mode === 'two_dot' ? 'two_dot' : 'three_dot');

  const [repo] = createResource(path, (p) => api.get<Repo>(p));
  const [branches] = createResource(path, (p) => api.get<Branch[]>(`${p}/branches`));
  const [tags] = createResource(path, (p) => api.get<Tag[]>(`${p}/tags`));
  const params = createMemo(() => ({ repo: props.repo, base: q().base ?? '', head: q().head ?? '', mode: mode() }));
  const [result, { refetch }] = createResource(
    () => (params().head ? params() : null),
    (p) =>
      api.get<CompareResult>(
        `/repos/${repoPath(p.repo)}/compare${qs({ base: p.base || undefined, head: p.head, mode: p.mode === 'two_dot' ? 'two_dot' : undefined })}`,
      ),
  );

  const defaultBranch = () => repo()?.default_branch ?? branches()?.find((b) => b.is_default)?.name ?? '';
  const noMergeBase = () => {
    const e = result.error;
    return e instanceof APIError && e.status === 422;
  };
  const loadFull = async (file: string): Promise<DiffFile | undefined> => {
    const p = params();
    const d = await api.get<CompareResult>(
      `/repos/${repoPath(p.repo)}/compare${qs({ base: p.base || undefined, head: p.head, mode: p.mode === 'two_dot' ? 'two_dot' : undefined, path: file, full: 'true' })}`,
    );
    return d.diff.files.find((f) => f.path === file || f.old_path === file);
  };

  const setRef = (key: 'base' | 'head', v: string) => nav.setQuery({ [key]: v || null, file: null, side: null, line: null });

  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} current="Compare" />
      <void-page-head>
        <span data-void-type="label">Compare</span>
        <h1>
          {q().base || defaultBranch() || 'default'} {mode() === 'two_dot' ? '..' : '...'} {q().head || '?'}
        </h1>
      </void-page-head>
      <void-toolbar class="cmb-compare-form">
        <RefSelect
          label="Base"
          value={q().base ?? ''}
          allowEmpty={`default (${defaultBranch() || 'default branch'})`}
          branches={branches() ?? []}
          tags={tags() ?? []}
          onChange={(v) => setRef('base', v)}
        />
        <void-button
          size="sm"
          variant="ghost"
          aria-label="Swap base and head"
          disabled={!q().head}
          onClick={() => nav.setQuery({ base: q().head ?? null, head: q().base || defaultBranch() || null, file: null })}
        >
          ⇄
        </void-button>
        <RefSelect label="Head" value={q().head ?? ''} allowEmpty="choose a ref" branches={branches() ?? []} tags={tags() ?? []} onChange={(v) => setRef('head', v)} />
        <void-spacer />
        <void-segmented-control
          aria-label="Comparison mode"
          size="sm"
          value={mode()}
          ref={listen('void-change', (e: Event) => nav.setQuery({ mode: eventValue(e) === 'two_dot' ? 'two_dot' : null }))}
        >
          <void-segmented-control-item value="three_dot" title="Changes on head since it diverged from base">
            Three-dot
          </void-segmented-control-item>
          <void-segmented-control-item value="two_dot" title="Direct difference between the two refs">
            Two-dot
          </void-segmented-control-item>
        </void-segmented-control>
      </void-toolbar>

      <Show when={!q().head}>
        <EmptyState title="Choose a ref to compare">Pick the head branch, tag or commit to compare against the base.</EmptyState>
      </Show>
      <Show when={result.loading && !result()}>
        <LoadingRows rows={6} />
      </Show>
      <Show when={noMergeBase()}>
        <void-alert color="warning">
          <void-alert-title>No common history</void-alert-title>
          <void-alert-description>
            {q().head} and {q().base || defaultBranch()} have no merge base, so a three-dot comparison is impossible.{' '}
            Try a two-dot comparison instead.
          </void-alert-description>
          <void-alert-actions>
            <void-button size="sm" onClick={() => nav.setQuery({ mode: 'two_dot' })}>
              Compare two-dot
            </void-button>
          </void-alert-actions>
        </void-alert>
      </Show>
      <Show when={result.error && !noMergeBase()}>
        <ErrorState error={result.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={result()}>
        {(r) => (
          <>
            <div class="cmb-inline cmb-wrap cmb-small">
              <Sha sha={r().base_sha} label="base" />
              <Sha sha={r().head_sha} label="head" />
              <Sha sha={r().merge_base_sha} label="merge base" />
              <span class="cmb-muted">
                {plural(r().total_commits, 'commit')} ahead
                {r().total_commits > r().commits.length ? ` (showing ${r().commits.length})` : ''}
              </span>
            </div>
            <void-section>
              <void-section-head>
                <h2>Commits</h2>
              </void-section-head>
              <CommitRows repo={props.repo} commits={r().commits} />
            </void-section>
            <void-section>
              <void-section-head>
                <h2>Changes</h2>
              </void-section-head>
              <DiffViewer diff={r().diff} repo={props.repo} headRef={r().head_sha} baseRef={r().base_sha} loadFull={loadFull} />
            </void-section>
          </>
        )}
      </Show>
    </void-page>
  );
}
