// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, Show } from 'solid-js';
import { api, APIError, qs, repoPath } from '../client';
import { readForgeChecks, readForgeJobLog, type Wire } from '../lib/answers';
import { createGet } from '../lib/resource';
import type { ForgeCheck, ForgeChecks, ForgeJobLog } from '../types';
import { OverflowMenu } from './action-bar';
import { describeError, EmptyState, ErrorState, LoadingRows, Time } from './common';

const STATE_COLOR: Record<string, 'success' | 'error' | 'warning' | 'default'> = {
  success: 'success',
  failure: 'error',
  timed_out: 'error',
  action_required: 'error',
  startup_failure: 'error',
  pending: 'warning',
};

function failed(c: ForgeCheck): boolean {
  return ['failure', 'timed_out', 'action_required', 'startup_failure'].includes(c.state);
}

/** CI checks of a commit on the upstream forge, with logs and re-runs. */
export function ChecksPanel(props: { repo: string; sha?: string }) {
  const [checks, { refetch }] = createGet<ForgeChecks>(
    () => (props.sha ? `/repos/${repoPath(props.repo)}/ci/checks${qs({ sha: props.sha })}` : null),
    readForgeChecks,
  );
  const [log, setLog] = createSignal<{ check: ForgeCheck; data?: ForgeJobLog; error?: unknown; full?: boolean } | null>(null);
  const [rerun, setRerun] = createSignal<{ runId: number; state: 'busy' | 'done' | 'error'; message?: string } | null>(null);

  const failedRuns = createMemo(() => {
    const ids = new Set<number>();
    for (const c of checks()?.checks ?? []) if (failed(c) && c.run_id) ids.add(c.run_id);
    return [...ids];
  });

  // Two runs fit beside Refresh; with more, all but the first go in the overflow menu.
  const inlineRuns = () => (failedRuns().length > 2 ? 1 : 2);
  const rerunning = (runId: number) => rerun()?.runId === runId && rerun()?.state === 'busy';
  const rerunLabel = (runId: number) => `Re-run failed jobs${failedRuns().length > 1 ? ` (run ${runId})` : ''}`;

  // 400/404/424 mean no upstream forge (or no CI) is configured for the repo.
  const notConfigured = () => {
    const e = checks.error;
    return e instanceof APIError && [400, 404, 424, 501].includes(e.status);
  };

  async function openLog(check: ForgeCheck, full = false) {
    if (!check.job_id) return;
    setLog({ check, full });
    try {
      const data = readForgeJobLog(
        await api.get<Wire<ForgeJobLog>>(
          `/repos/${repoPath(props.repo)}/ci/jobs/${check.job_id}/log${qs({ full: full ? 'true' : undefined })}`,
        ),
      );
      setLog({ check, data, full });
    } catch (error) {
      setLog({ check, error, full });
    }
  }

  async function rerunFailed(runId: number) {
    setRerun({ runId, state: 'busy' });
    try {
      const res = await api.post<{ reruns: number; max_reruns: number }>(
        `/repos/${repoPath(props.repo)}/ci/runs/${runId}/rerun-failed`,
      );
      setRerun({ runId, state: 'done', message: `Re-run requested (${res.reruns} of ${res.max_reruns}).` });
      void refetch();
    } catch (err) {
      setRerun({ runId, state: 'error', message: describeError(err).detail });
    }
  }

  return (
    <section class="cmb-checks" aria-label="CI checks">
      <Show when={!props.sha}>
        <EmptyState title="No commit to check">This pull request has no head commit.</EmptyState>
      </Show>
      <Show when={props.sha && checks.loading && !checks()}>
        <LoadingRows rows={3} />
      </Show>
      <Show when={checks.error && notConfigured()}>
        <EmptyState title="No CI checks">
          CI status comes from the repository's upstream forge. None is configured for this repository, or it reports no
          checks for this commit.
        </EmptyState>
      </Show>
      <Show when={checks.error && !notConfigured()}>
        <ErrorState error={checks.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={checks()}>
        {(c) => (
          <>
            <void-toolbar>
              <span>
                <strong>{c().summary.total}</strong> checks ·{' '}
                <span class="cmb-ok">{c().summary.passed} passed</span> ·{' '}
                <span class="cmb-bad">{c().summary.failed} failed</span> · {c().summary.pending} pending
              </span>
              <void-spacer />
              <For each={failedRuns().slice(0, inlineRuns())}>
                {(runId) => (
                  <void-button size="sm" color="warning" disabled={rerunning(runId)} onClick={() => void rerunFailed(runId)}>
                    {rerunLabel(runId)}
                  </void-button>
                )}
              </For>
              <void-button size="sm" variant="ghost" onClick={() => void refetch()}>
                Refresh
              </void-button>
              <Show when={failedRuns().length > inlineRuns()}>
                <OverflowMenu
                  size="sm"
                  actions={failedRuns()
                    .slice(inlineRuns())
                    .map((runId) => ({
                      value: String(runId),
                      label: rerunLabel(runId),
                      disabled: rerunning(runId),
                      onSelect: () => void rerunFailed(runId),
                    }))}
                />
              </Show>
            </void-toolbar>
            <Show when={rerun()?.message}>
              <void-alert color={rerun()?.state === 'error' ? 'error' : 'success'}>
                <void-alert-description>{rerun()!.message}</void-alert-description>
              </void-alert>
            </Show>
            <Show when={c().checks.length} fallback={<EmptyState title="No checks have run for this commit yet." />}>
              <void-table hoverable compact aria-label="Checks" stack="48rem">
                <table>
                  <thead>
                    <tr>
                      <th data-stack="title">Check</th>
                      <th>State</th>
                      <th>Finished</th>
                      <th data-align="end" data-stack="actions">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    <For each={c().checks} keyed={(x: ForgeCheck) => x.check_id || `run-${x.run_id}`}>
                      {(item) => (
                        <tr>
                          <td>
                            {item().name}
                            <Show when={item().app}>
                              <span class="cmb-muted"> · {item().app}</span>
                            </Show>
                          </td>
                          <td>
                            <void-badge size="sm" color={STATE_COLOR[item().state] ?? 'default'}>
                              {item().conclusion || item().state}
                            </void-badge>
                          </td>
                          <td>
                            <Time iso={item().completed_at ?? item().started_at} />
                          </td>
                          <td data-align="end">
                            <Show when={item().job_id}>
                              <void-button size="sm" variant="ghost" onClick={() => void openLog(item())}>
                                {failed(item()) ? 'View failure log' : 'View log'}
                              </void-button>
                            </Show>
                            <Show when={item().html_url}>
                              <a href={item().html_url} target="_blank" rel="noopener">
                                Open ↗
                              </a>
                            </Show>
                          </td>
                        </tr>
                      )}
                    </For>
                  </tbody>
                </table>
              </void-table>
            </Show>
          </>
        )}
      </Show>
      <Show when={log()}>
        {(l) => (
          <void-panel variant="bordered" class="cmb-log">
            <void-panel-header>
              <void-panel-title>Log: {l().check.name}</void-panel-title>
              <void-actions>
                <Show when={l().data && !l().full}>
                  <void-button size="sm" variant="ghost" onClick={() => void openLog(l().check, true)}>
                    Full log
                  </void-button>
                </Show>
                <void-button size="sm" variant="ghost" onClick={() => setLog(null)}>
                  Close
                </void-button>
              </void-actions>
            </void-panel-header>
            <void-panel-body>
              <Show when={!l().data && !l().error}>
                <LoadingRows rows={4} />
              </Show>
              <Show when={l().error}>
                <ErrorState error={l().error} />
              </Show>
              <Show when={l().data}>
                {(d) => (
                  <>
                    <Show when={!l().full && d().excerpt?.length}>
                      <h4>Failure excerpt</h4>
                      <pre class="cmb-pre">{d().excerpt!.join('\n')}</pre>
                    </Show>
                    <Show when={d().truncated}>
                      <p class="cmb-muted">The log is truncated.</p>
                    </Show>
                    <pre class="cmb-pre cmb-log-body">{d().log}</pre>
                  </>
                )}
              </Show>
            </void-panel-body>
          </void-panel>
        )}
      </Show>
    </section>
  );
}
