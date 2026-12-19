// SPDX-License-Identifier: Apache-2.0
import { For, Show } from 'solid-js';
import { api, qs, repoPath } from '../client';
import { firstLine } from '../lib/format';
import { createResource } from '../lib/resource';
import type { CommitDetail, DiffFile } from '../types';
import { Breadcrumbs, ErrorState, Link, LoadingRows, Sha, Time } from './common';
import { DiffViewer } from './diff-viewer';

export function CommitView(props: { repo: string; sha: string }) {
  const path = () => `/repos/${repoPath(props.repo)}/commits/${encodeURIComponent(props.sha)}`;
  const [detail, { refetch }] = createResource(path, (p) => api.get<CommitDetail>(p));
  const loadFull = async (file: string): Promise<DiffFile | undefined> => {
    const d = await api.get<CommitDetail>(`${path()}${qs({ path: file, full: 'true' })}`);
    return d.diff.files.find((f) => f.path === file || f.old_path === file);
  };
  const body = () => (detail()?.commit.message ?? '').split('\n').slice(1).join('\n').trim();

  return (
    <void-page width="full">
      <Breadcrumbs repo={props.repo} current={`Commit ${props.sha.slice(0, 7)}`} />
      <Show when={detail.loading && !detail()}>
        <LoadingRows rows={5} />
      </Show>
      <Show when={detail.error}>
        <ErrorState error={detail.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={detail()}>
        {(d) => (
          <>
            <void-page-head>
              <span data-void-type="label">Commit</span>
              <h1>{firstLine(d().commit.message)}</h1>
            </void-page-head>
            <Show when={body()}>
              <pre class="cmb-commit-body">{body()}</pre>
            </Show>
            <void-description-list>
              <dl>
                <div>
                  <dt>Author</dt>
                  <dd>
                    {d().commit.author}
                    <Show when={d().commit.author_email}>
                      <span class="cmb-muted"> &lt;{d().commit.author_email}&gt;</span>
                    </Show>
                  </dd>
                </div>
                <div>
                  <dt>Date</dt>
                  <dd>
                    <Time iso={d().commit.date} />
                  </dd>
                </div>
                <div>
                  <dt>Commit</dt>
                  <dd>
                    <code>{d().commit.sha}</code>
                  </dd>
                </div>
                <div>
                  <dt>{(d().commit.parents?.length ?? 0) > 1 ? 'Parents' : 'Parent'}</dt>
                  <dd class="cmb-inline">
                    <Show when={d().commit.parents?.length} fallback={<span class="cmb-muted">none (root commit)</span>}>
                      <For each={d().commit.parents}>
                        {(p) => (
                          <Link to={{ kind: 'commit', repo: props.repo, sha: p }}>
                            <Sha sha={p} />
                          </Link>
                        )}
                      </For>
                    </Show>
                  </dd>
                </div>
              </dl>
            </void-description-list>
            <DiffViewer diff={d().diff} repo={props.repo} headRef={d().commit.sha} baseRef={d().commit.parents?.[0]} loadFull={loadFull} />
          </>
        )}
      </Show>
    </void-page>
  );
}
