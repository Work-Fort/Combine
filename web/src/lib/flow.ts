// SPDX-License-Identifier: Apache-2.0
// Flow's action queue, read in the browser as the signed-in user: Scope
// proxies /forts/<fort>/api/flow/* to Flow with the session (the same way it
// serves Combine's own apiBase), so there is no token here.
import type { JsonValue } from '@bufbuild/protobuf';
import {
  fromWireJson,
  NotificationDismissedSchema,
  NotificationSchema,
  ServiceManifestSchema,
  type Notification,
  type NotificationDismissed,
} from '@workfort/proto';
import { qs } from '../client';
import type { Query } from './nav';
import type { Route } from './routes';

/** The pull request or Combine branch a Flow work item is linked to (Flow v0.81.0). */
export interface FlowPRLink {
  forge?: string;
  /** The forge repository (`owner/name`). */
  repo?: string;
  /** The forge's pull request number; absent or 0 before it is published. */
  number?: number;
  url?: string;
  state?: string;
  combine_repo?: string;
  combine_branch?: string;
}

/** The fields of a GET /v1/items row used here. */
export interface FlowItem {
  id: string;
  title: string;
  /** What the item waits for from the caller: assigned, approval or both. */
  action_kind?: string;
  updated_at?: string;
  pr: FlowPRLink;
}

export interface AttentionPage {
  items: FlowItem[];
  /** All matching items, not just this page. */
  total: number;
  offset: number;
}

/** Why the attention filter can't be used. */
export type FlowProblem = 'no-fort' | 'unavailable' | 'signed-out' | 'forbidden' | 'outdated';

export const FLOW_PROBLEM_TEXT: Record<FlowProblem, string> = {
  'no-fort': 'Only available in a WorkFort fort with Flow',
  unavailable: 'Flow is unavailable right now',
  'signed-out': 'Sign in again to see your Flow actions',
  forbidden: "You don't have access to Flow",
  outdated: 'Needs Flow 0.81.0 or later',
};

export class FlowError extends Error {
  constructor(public problem: FlowProblem) {
    super(FLOW_PROBLEM_TEXT[problem]);
    this.name = 'FlowError';
  }
}

export function flowProblem(err: unknown): FlowProblem {
  return err instanceof FlowError ? err.problem : 'unavailable';
}

/** Flow's base path behind Scope's proxy. */
export function flowBase(fort: string): string {
  return `/forts/${encodeURIComponent(fort)}/api/flow`;
}

/** The path of one page of the caller's open actions that have a pull request. */
export function attentionPath(limit: number, offset: number): string {
  return `/v1/items${qs({ needs_my_action: true, has_pr: true, limit, offset })}`;
}

function problemOfStatus(status: number): FlowProblem {
  if (status === 401) return 'signed-out';
  if (status === 403) return 'forbidden';
  return 'unavailable';
}

/** Loads a page of the attention list; rejects with a FlowError. */
export async function fetchAttention(base: string, limit: number, offset: number): Promise<AttentionPage> {
  let res: Response;
  let body: { items?: unknown; total?: unknown } | null;
  try {
    res = await fetch(`${base}${attentionPath(limit, offset)}`, {
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
    });
    if (!res.ok) throw new FlowError(problemOfStatus(res.status));
    body = (await res.json()) as typeof body;
  } catch (err) {
    // A network error, or a body that isn't JSON (a login or fallback page).
    throw err instanceof FlowError ? err : new FlowError('unavailable');
  }
  if (!body || typeof body !== 'object' || typeof body.total !== 'number') throw new FlowError('unavailable');
  // ProtoJSON leaves out empty lists, so no items is fine when there are none.
  if (body.items === undefined && body.total === 0) return { items: [], total: 0, offset };
  if (!Array.isArray(body.items)) throw new FlowError('unavailable');
  const items = body.items as (Partial<FlowItem> | null)[];
  // An older Flow ignores has_pr and returns items without a link.
  if (items.some((i) => !i?.pr)) throw new FlowError('outdated');
  return { items: items as FlowItem[], total: body.total, offset };
}

/** The Combine repository of a link; '' when unset or not a plain path. */
export function combineRepo(pr: FlowPRLink): string {
  const repo = (pr.combine_repo ?? '').trim();
  return repo.split('/').some((s) => s === '' || s === '.' || s === '..') ? '' : repo;
}

export type AttentionLink = { to: Route; query?: Query } | { url: string };

/**
 * Where a row leads: Combine's page of the upstream pull request, else the
 * comparison of its branch with the default branch, else the forge's own page
 * (https only, since the URL comes from a work item field), else nowhere.
 */
export function attentionLink(pr: FlowPRLink): AttentionLink | null {
  const repo = combineRepo(pr);
  if (repo && Number.isSafeInteger(pr.number) && pr.number! > 0) {
    return { to: { kind: 'upstream-pull', repo, number: pr.number! } };
  }
  const branch = (pr.combine_branch ?? '').trim().replace(/^refs\/heads\//, '');
  // The compare page's base defaults to the default branch.
  if (repo && branch) return { to: { kind: 'compare', repo }, query: { head: branch } };
  try {
    const url = new URL(pr.url ?? '');
    if (url.protocol === 'https:') return { url: url.href };
  } catch {
    // Not an absolute URL.
  }
  return null;
}

/** Ping and badge frames: not in Proto (v0.15.0), so typed here. */
export type FlowControlFrame = { type: 'ping' } | { type: 'badge'; count?: number };

/** A frame of Flow's notification stream, read with Proto's types where it has them. */
export type FlowFrame =
  | { kind: 'notification'; notification: Notification }
  | { kind: 'dismiss'; dismiss: NotificationDismissed }
  | { kind: 'control'; frame: FlowControlFrame }
  /** A frame type this reader doesn't know; ignored without a warning. */
  | { kind: 'other'; type: string };

/** A frame that can't be read; `reason` names what was wrong, never the content. */
export class FrameError extends Error {
  constructor(public reason: string) {
    super(`unreadable Flow notification frame: ${reason}`);
    this.name = 'FrameError';
  }
}

/** A JSON number ID as a string: Proto asks readers to accept both while IDs move to strings. */
function stringId(obj: Record<string, unknown>, key: string): Record<string, unknown> {
  const v = obj[key];
  return typeof v === 'number' && Number.isSafeInteger(v) && v >= 0 ? { ...obj, [key]: String(v) } : obj;
}

/** Reads one stream frame; throws a FrameError when it can't be read. */
export function readFrame(data: unknown): FlowFrame {
  let json: unknown;
  try {
    json = JSON.parse(String(data));
  } catch {
    throw new FrameError('not JSON');
  }
  if (!json || typeof json !== 'object' || Array.isArray(json)) throw new FrameError('not an object');
  const obj = json as Record<string, unknown>;
  const type = obj.type;
  if (type === undefined) {
    // A notification has an id and no type.
    let n: Notification;
    try {
      n = fromWireJson(NotificationSchema, stringId(obj, 'id') as JsonValue);
    } catch {
      throw new FrameError('not a workfort.common.v1.Notification');
    }
    if (!n.id) throw new FrameError('notification without an id');
    return { kind: 'notification', notification: n };
  }
  if (type === 'dismiss') {
    try {
      return { kind: 'dismiss', dismiss: fromWireJson(NotificationDismissedSchema, stringId(obj, 'up_to_id') as JsonValue) };
    } catch {
      throw new FrameError('not a workfort.common.v1.NotificationDismissed');
    }
  }
  if (type === 'ping') return { kind: 'control', frame: { type } };
  if (type === 'badge') {
    // Only its arrival matters here, so a strange count doesn't make it unreadable.
    return { kind: 'control', frame: typeof obj.count === 'number' ? { type, count: obj.count } : { type } };
  }
  if (typeof type !== 'string') throw new FrameError('type is not a string');
  return { kind: 'other', type };
}

/**
 * Reads notification_path from a /ui/health body (a
 * workfort.common.v1.ServiceManifest); '' when it has none, or isn't a manifest.
 */
export function manifestNotificationPath(body: unknown): string {
  try {
    const p = fromWireJson(ServiceManifestSchema, body as JsonValue).notificationPath ?? '';
    return p.startsWith('/') ? p : '';
  } catch {
    return '';
  }
}

/** Most warnings about unreadable frames that one watchFlow logs. */
export const MAX_FRAME_WARNINGS = 5;

/** Timing of the live connection (ms). */
export const LIVE = {
  /** Messages within this time cause one refetch. */
  debounce: 400,
  /** First reconnect delay; it doubles up to `maxBackoff`. */
  minBackoff: 1_000,
  maxBackoff: 60_000,
  /** Silence after which the connection counts as dead (Flow pings every 60 s). */
  silence: 150_000,
};

/**
 * Calls onChange (debounced) when Flow's notification stream says that the
 * caller's actions changed. Flow also sends its badge on every connect, so
 * changes missed while disconnected are picked up too. Does nothing when Flow
 * doesn't advertise a `notification_path`. Returns a function that closes it.
 */
export function watchFlow(base: string, onChange: () => void): () => void {
  let stopped = false;
  let path = '';
  let lastId = '';
  let backoff = LIVE.minBackoff;
  let socket: WebSocket | undefined;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let notify: ReturnType<typeof setTimeout> | undefined;
  let watchdog: ReturnType<typeof setTimeout> | undefined;
  const health = new AbortController();
  let warnings = 0;

  /** Logs an unreadable frame, at most MAX_FRAME_WARNINGS times, so a bad stream can't flood the console. */
  const warn = (text: string) => {
    if (warnings > MAX_FRAME_WARNINGS) return;
    warnings++;
    console.warn(
      warnings > MAX_FRAME_WARNINGS ? 'combine: more unreadable Flow notification frames; no longer logging them' : `combine: ${text}`,
    );
  };

  const drop = () => {
    clearTimeout(watchdog);
    const s = socket;
    socket = undefined;
    s?.close();
  };

  const reconnect = () => {
    drop();
    if (stopped) return;
    clearTimeout(retry);
    // Jitter, so that a Flow restart doesn't bring every browser back at once.
    retry = setTimeout(() => void connect(), backoff * (0.75 + Math.random() * 0.25));
    backoff = Math.min(backoff * 2, LIVE.maxBackoff);
  };

  /** Reads notification_path from the health manifest; '' when Flow has none. */
  const discover = async (): Promise<string> => {
    const res = await fetch(`${base}/ui/health`, { credentials: 'same-origin', signal: health.signal });
    // A Flow without the UI answers 503 or 267, still with its manifest.
    const p = manifestNotificationPath(await res.json());
    if (p) return p;
    if (!res.ok) throw new Error(`health: ${res.status}`);
    return '';
  };

  const onMessage = (s: WebSocket, data: unknown) => {
    clearTimeout(watchdog);
    watchdog = setTimeout(reconnect, LIVE.silence);
    // Not on open: Scope accepts the upgrade before it has reached Flow.
    backoff = LIVE.minBackoff;
    let frame: FlowFrame;
    try {
      frame = readFrame(data);
    } catch (err) {
      warn(err instanceof FrameError ? err.message : 'unreadable Flow notification frame');
      return;
    }
    if (frame.kind === 'other') return;
    if (frame.kind === 'control' && frame.frame.type === 'ping') {
      s.send('{"type":"pong"}');
      return;
    }
    if (frame.kind === 'notification') lastId = frame.notification.id;
    notify ??= setTimeout(() => {
      notify = undefined;
      onChange();
    }, LIVE.debounce);
  };

  const connect = async () => {
    try {
      path ||= await discover();
      if (stopped || !path) return;
      const query = qs({ dismiss: true, ping_interval: '60s', pong_timeout: '150s', since: lastId });
      const scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
      const s = new WebSocket(`${scheme}//${window.location.host}${base}${path}${query}`);
      socket = s;
      watchdog = setTimeout(reconnect, LIVE.silence);
      s.onmessage = (e) => {
        if (socket === s) onMessage(s, e.data);
      };
      s.onclose = () => {
        if (socket === s) reconnect();
      };
    } catch {
      reconnect();
    }
  };
  void connect();

  return () => {
    stopped = true;
    health.abort();
    clearTimeout(retry);
    clearTimeout(notify);
    drop();
  };
}
