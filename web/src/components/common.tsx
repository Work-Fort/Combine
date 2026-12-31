// SPDX-License-Identifier: Apache-2.0
import { createSignal, onCleanup, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { APIError } from '../client';
import { listen } from '../lib/events';
import { relativeTime, stateLabel } from '../lib/format';
import { useNav, type Query } from '../lib/nav';
import type { Route } from '../lib/routes';
import type { PullStatus } from '../types';
import { CHECK_ICON, Icon } from './action-bar';

/** An in-app link: a real href (new tab works), pushState on plain clicks. */
export function Link(props: { to: Route; query?: Query; class?: string; children: JSX.Element; 'aria-label'?: string; 'aria-current'?: 'page' }) {
  const nav = useNav();
  return (
    <a
      href={nav.href(props.to, props.query)}
      class={props.class}
      aria-label={props['aria-label']}
      aria-current={props['aria-current']}
      onClick={(e: MouseEvent) => {
        if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        nav.go(props.to, props.query);
      }}
    >
      {props.children}
    </a>
  );
}

/** 403 messages that carry no information beyond the status itself. */
const GENERIC_403 = /^(forbidden|access denied|permission denied)[.!]?$/i;

/** Human-readable title and description for an API error. */
export function describeError(err: unknown): { title: string; detail: string } {
  if (err instanceof APIError) {
    switch (err.status) {
      case 0:
        return { title: 'Combine is unreachable', detail: err.message };
      case 401:
        return { title: 'Sign in required', detail: 'Your session has expired or you are not signed in.' };
      case 403: {
        const reason = err.message.trim();
        if (!reason || GENERIC_403.test(reason)) {
          return { title: 'Permission denied', detail: "You don't have access to this. Ask a Combine admin for access." };
        }
        // Keep the server's specific reason verbatim (e.g. a username taken by
        // another identity, or the missing permission) so it is actionable.
        return { title: 'Permission denied', detail: `${reason}${/[.!?]$/.test(reason) ? '' : '.'} Ask a Combine admin for help.` };
      }
      case 404:
        return { title: 'Not found', detail: err.message || 'It may have been deleted or renamed.' };
      case 422:
        return { title: 'Cannot be shown', detail: err.message };
      default:
        return { title: `Request failed (${err.status})`, detail: err.message };
    }
  }
  return { title: 'Something went wrong', detail: err instanceof Error ? err.message : String(err) };
}

export function ErrorState(props: { error: unknown; onRetry?: () => void }) {
  const d = () => describeError(props.error);
  return (
    <void-alert color={props.error instanceof APIError && props.error.status === 403 ? 'warning' : 'error'} role="alert">
      <void-alert-title>{d().title}</void-alert-title>
      <void-alert-description>{d().detail}</void-alert-description>
      <Show when={props.onRetry}>
        <void-alert-actions>
          <void-button size="sm" onClick={() => props.onRetry?.()}>
            Retry
          </void-button>
        </void-alert-actions>
      </Show>
    </void-alert>
  );
}

export function EmptyState(props: { title: string; children?: JSX.Element }) {
  return (
    <void-empty bordered size="sm">
      <h3>{props.title}</h3>
      <Show when={props.children}>
        <p>{props.children}</p>
      </Show>
    </void-empty>
  );
}

export function LoadingRows(props: { rows?: number }) {
  return (
    <div class="cmb-loading" aria-busy="true" aria-label="Loading">
      {Array.from({ length: props.rows ?? 3 }).map(() => (
        <void-skeleton />
      ))}
    </div>
  );
}

const STATUS_COLOR: Record<string, 'success' | 'info' | 'error' | 'default'> = {
  open: 'success',
  merged: 'info',
  closed: 'error',
};

export function PullState(props: { status: PullStatus | string; draft?: boolean }) {
  return (
    <void-state color={props.draft ? 'default' : (STATUS_COLOR[props.status] ?? 'default')}>
      {stateLabel(props.draft ? 'draft' : props.status)}
    </void-state>
  );
}

/**
 * The pages of a list, with the items of this page in words ("1 to 25 of 31").
 * The range of void-pagination has a dash, and its texts are shared with the
 * other apps of the shell, so the range is written here.
 */
export function Pagination(props: { total: number; pageSize: number; page: number; onChange: (page: number) => void }) {
  const range = () => {
    const end = Math.min(props.page * props.pageSize, props.total);
    const start = Math.min((props.page - 1) * props.pageSize + 1, end);
    return start === end ? `${end} of ${props.total}` : `${start} to ${end} of ${props.total}`;
  };
  return (
    <div class="cmb-pagination">
      <span class="cmb-pagination-range">{range()}</span>
      <void-pagination
        param="page"
        total={Math.max(1, Math.ceil(props.total / props.pageSize))}
        value={props.page}
        ref={listen('void-change', (e: Event) => {
          e.preventDefault();
          props.onChange((e as CustomEvent<{ value: number }>).detail.value);
        })}
      />
    </div>
  );
}

/** The total at the end of a tab's label, once it is known. */
export function TabCount(props: { value?: number | string }) {
  return (
    <Show when={props.value !== undefined}>
      {' '}
      <span class="cmb-count">{props.value}</span>
    </Show>
  );
}

export function Time(props: { iso?: string | null }) {
  return (
    <Show when={props.iso}>
      <time datetime={props.iso!} title={props.iso!}>
        {relativeTime(props.iso)}
      </time>
    </Show>
  );
}

export function Sha(props: { sha?: string | null; label?: string }) {
  return (
    <Show when={props.sha}>
      <code class="cmb-sha" title={props.sha!}>
        {props.label ? `${props.label} ` : ''}
        {props.sha!.slice(0, 7)}
      </code>
    </Show>
  );
}

export function Breadcrumbs(props: { repo?: string; current?: string }) {
  return (
    <void-breadcrumbs>
      <void-breadcrumbs-list>
        <void-breadcrumbs-item>
          <Link to={{ kind: 'home' }}>Combine</Link>
        </void-breadcrumbs-item>
        <Show when={props.repo}>
          <void-breadcrumbs-item aria-current={props.current ? undefined : 'page'}>
            <Show when={props.current} fallback={props.repo}>
              <Link to={{ kind: 'repo', repo: props.repo! }}>{props.repo}</Link>
            </Show>
          </void-breadcrumbs-item>
        </Show>
        <Show when={props.current}>
          <void-breadcrumbs-item aria-current="page">{props.current}</void-breadcrumbs-item>
        </Show>
      </void-breadcrumbs-list>
    </void-breadcrumbs>
  );
}

/** Copies text to the clipboard; resolves false when the browser refuses. */
export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

const COPY_ICON = 'M9 9h10a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9a1 1 0 0 1-1-1V10a1 1 0 0 1 1-1M16 9V5a1 1 0 0 0-1-1H5a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h3';
/** How long it shows whether the text was copied. */
const COPY_RESULT_MS = 2000;

/** Copies text, and says for a moment whether that worked. */
export function createCopy() {
  const [result, setResult] = createSignal<'Copied' | 'Copy failed' | null>(null);
  let timer: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    clearTimeout(timer);
  });
  const copy = async (text: string) => {
    // Nothing may be awaited before copyText: webviews only allow the
    // clipboard while the click is being handled.
    const ok = await copyText(text);
    if (disposed) return;
    clearTimeout(timer);
    setResult(ok ? 'Copied' : 'Copy failed');
    timer = setTimeout(() => setResult(null), COPY_RESULT_MS);
  };
  return [result, copy] as const;
}

export function CopyPathButton(props: { path: string }) {
  const [result, copy] = createCopy();
  return (
    <>
      <void-button size="sm" variant="ghost" aria-label="Copy path" title={result() ?? 'Copy path'} onClick={() => void copy(props.path)}>
        <Icon path={result() === 'Copied' ? CHECK_ICON : COPY_ICON} />
      </void-button>
      {/* The button's name stays the same, so the result is announced here. */}
      <span class="cmb-sr-only" role="status">
        {result()}
      </span>
    </>
  );
}

/**
 * Key bindings of multi-line review composers: Ctrl/Cmd+Enter submits, so
 * Enter adds a new line as in a code review summary.
 */
export const SUBMIT_KEYS = { send: ['Control+Enter', 'Meta+Enter'] };
