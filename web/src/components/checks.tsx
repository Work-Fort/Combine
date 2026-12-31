// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, onSettled, Show, untrack } from 'solid-js';
import { api, APIError, qs, repoPath } from '../client';
import { readForgeChecks, readForgeJobLog, type Wire } from '../lib/answers';
import { stateLabel } from '../lib/format';
import { createGet } from '../lib/resource';
import { parseInputs } from '../lib/workflow-inputs';
import type { ForgeCheck, ForgeChecks, ForgeJobLog } from '../types';
import { OverflowMenu, type OverflowAction } from './action-bar';
import { EmptyState, ErrorState, LoadingRows, Time } from './common';
import { FormDialog, TextAreaField, TextField } from './form-dialog';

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

const NEW_RUN = { workflow: '', ref: undefined as string | undefined, inputs: '' };

/** Starts a workflow by hand on the upstream forge. Without a ref it runs on the upstream's default branch. */
function RunWorkflowDialog(props: { repo: string; branch?: string; open: boolean; onStarted: () => void; onClose: () => void }) {
  const [draft, setDraft] = createSignal(NEW_RUN);
  const patch = (p: Partial<typeof NEW_RUN>) => setDraft((d) => ({ ...d, ...p }));
  const ref = () => draft().ref ?? props.branch ?? '';

  const close = () => {
    setDraft(NEW_RUN);
    props.onClose();
  };
  const submit = async () => {
    const inputs = parseInputs(draft().inputs);
    await api.post(`/repos/${repoPath(props.repo)}/ci/workflows/${encodeURIComponent(draft().workflow.trim())}/dispatch`, {
      ref: ref().trim() || undefined,
      inputs,
    });
    close();
    props.onStarted();
  };

  return (
    <FormDialog open={props.open} title="Run a workflow" submitLabel="Start workflow" onSubmit={submit} onClose={close}>
      <TextField label="Workflow file" required placeholder="check.yml" value={draft().workflow} onInput={(workflow) => patch({ workflow })} />
      <TextField label="Branch or tag" value={ref()} onInput={(v) => patch({ ref: v })} />
      <TextAreaField label="Inputs" placeholder="key=value" value={draft().inputs} onInput={(inputs) => patch({ inputs })} />
    </FormDialog>
  );
}

/**
 * The CI checks of a commit, which a pull request shows beside its merge
 * button too. Without a commit they aren't loaded.
 */
export function createChecks(repo: () => string, sha: () => string | undefined) {
  return createGet<ForgeChecks>(() => (sha() ? `/repos/${repoPath(repo())}/ci/checks${qs({ sha: sha() })}` : null), readForgeChecks);
}

/** CI checks of a commit on the upstream forge, with logs, re-runs, cancelling and starting workflows on `branch`. */
export function ChecksPanel(props: { repo: string; sha?: string; branch?: string; source: ReturnType<typeof createChecks> }) {
  const [checks, { refetch }] = untrack(() => props.source);
  onSettled(() => {
    // The page may have loaded them a while ago.
    if (checks() && !checks.loading) void refetch();
  });
  const [log, setLog] = createSignal<{ check: ForgeCheck; data?: ForgeJobLog; error?: unknown; full?: boolean } | null>(null);
  /** The run that a re-run or cancel request is under way for. */
  const [busyRun, setBusyRun] = createSignal<number | null>(null);
  const [notice, setNotice] = createSignal<{ text: string } | { error: unknown } | null>(null);
  const noticeError = () => {
    const n = notice();
    return n && 'error' in n ? n.error : undefined;
  };
  const noticeText = () => {
    const n = notice();
    return n && 'text' in n ? n.text : undefined;
  };
  const [starting, setStarting] = createSignal(false);

  const runsWith = (match: (c: ForgeCheck) => boolean) => {
    const ids = new Set<number>();
    for (const c of checks()?.checks ?? []) if (match(c) && c.run_id) ids.add(c.run_id);
    return [...ids];
  };
  const failedRuns = createMemo(() => runsWith(failed));
  const pendingRuns = createMemo(() => runsWith((c) => c.state === 'pending'));

  type Action = OverflowAction & { color?: 'warning' | 'error' };
  const runActions = createMemo<Action[]>(() => {
    const label = (text: string, runs: number[], id: number) => `${text}${runs.length > 1 ? ` (run ${id})` : ''}`;
    return [
      ...failedRuns().map((id) => ({
        value: `rerun-${id}`,
        label: label('Re-run failed jobs', failedRuns(), id),
        color: 'warning' as const,
        disabled: busyRun() === id,
        onSelect: () => void rerunFailed(id),
      })),
      ...pendingRuns().map((id) => ({
        value: `cancel-${id}`,
        label: label('Cancel run', pendingRuns(), id),
        color: 'error' as const,
        destructive: true,
        disabled: busyRun() === id,
        onSelect: () => void cancelRun(id),
      })),
    ];
  });
  const start: Action = { value: 'start', label: 'Run workflow', onSelect: () => setStarting(true) };
  // Two actions fit beside Refresh and the menu; with more, all but the first go in the menu.
  // Starting a workflow is one of the two only while nothing has failed.
  const inline = createMemo<Action[]>(() => {
    const runs = runActions();
    if (!failedRuns().length && runs.length < 2) return [...runs, start];
    return runs.slice(0, runs.length > 2 ? 1 : 2);
  });
  const overflow = () => [...runActions(), start].filter((a) => !inline().some((i) => i.value === a.value));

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

  async function changeRun(runId: number, change: () => Promise<string>) {
    setBusyRun(runId);
    setNotice(null);
    try {
      setNotice({ text: await change() });
      void refetch();
    } catch (error) {
      setNotice({ error });
    } finally {
      setBusyRun(null);
    }
  }

  const rerunFailed = (runId: number) =>
    changeRun(runId, async () => {
      const res = await api.post<{ reruns: number; max_reruns: number }>(`/repos/${repoPath(props.repo)}/ci/runs/${runId}/rerun-failed`);
      return `Re-run requested (${res.reruns} of ${res.max_reruns}).`;
    });

  const cancelRun = (runId: number) =>
    changeRun(runId, async () => {
      await api.post(`/repos/${repoPath(props.repo)}/ci/runs/${runId}/cancel`);
      return 'Cancellation requested.';
    });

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
              <For each={inline()} keyed={(a: Action) => a.value}>
                {(a) => (
                  <void-button size="sm" color={a().color ?? 'default'} disabled={a().disabled} onClick={() => a().onSelect()}>
                    {a().label}
                  </void-button>
                )}
              </For>
              <void-button size="sm" variant="ghost" onClick={() => void refetch()}>
                Refresh
              </void-button>
              <Show when={overflow().length}>
                <OverflowMenu size="sm" actions={overflow()} />
              </Show>
            </void-toolbar>
            <Show when={noticeError()}>
              <ErrorState error={noticeError()} />
            </Show>
            <Show when={noticeText()}>
              <void-alert color="success" role="status">
                <void-alert-description>{noticeText()}</void-alert-description>
              </void-alert>
            </Show>
            <RunWorkflowDialog
              repo={props.repo}
              branch={props.branch}
              open={starting()}
              onStarted={() => {
                setNotice({ text: 'Workflow run started.' });
                void refetch();
              }}
              onClose={() => setStarting(false)}
            />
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
                            <void-state color={STATE_COLOR[item().state] ?? 'default'}>{stateLabel(item().conclusion || item().state)}</void-state>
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
