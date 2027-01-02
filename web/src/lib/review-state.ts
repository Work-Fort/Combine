// SPDX-License-Identifier: Apache-2.0
// What the reader has not finished of a review: the files they marked as
// viewed and the comments they have not sent. Combine keeps it per user, so it
// is the same on every device.
import { create, type JsonValue } from '@bufbuild/protobuf';
import { fromWireJson, PullRequestReviewStateSchema, toWireJson } from '@workfort/proto';
import { createEffect, createMemo, createSignal } from 'solid-js';
import { api } from '../client';
import type { Side } from '../types';

export interface Draft {
  id: string;
  path: string;
  side: Side;
  line: number;
  body: string;
}

export interface ReviewState {
  /** The head at which the files were viewed. */
  head: string;
  viewed: string[];
  drafts: Draft[];
}

/** The viewed files of the diff that is shown. */
export interface ViewedFiles {
  paths: Set<string>;
  set: (path: string, viewed: boolean) => void;
}

const EMPTY: ReviewState = { head: '', viewed: [], drafts: [] };

type Change = (state: ReviewState) => ReviewState;

function read(answer: JsonValue): ReviewState {
  const s = fromWireJson(PullRequestReviewStateSchema, answer ?? {});
  return {
    head: s.headSha,
    viewed: s.viewedFiles,
    drafts: s.drafts.map((d) => ({ id: d.id, path: d.path, side: d.side === 'left' ? 'left' : 'right', line: d.line, body: d.body })),
  };
}

function write(s: ReviewState): JsonValue {
  return toWireJson(PullRequestReviewStateSchema, create(PullRequestReviewStateSchema, { headSha: s.head, viewedFiles: s.viewed, drafts: s.drafts }));
}

/** The files that were viewed at this head; those of another one have changed since. */
export const viewedAt = (s: ReviewState, head: string): string[] => (s.head === head ? s.viewed : []);

export const markViewed =
  (head: string, path: string, on: boolean): Change =>
  (s) => ({ ...s, head, viewed: [...viewedAt(s, head).filter((p) => p !== path), ...(on ? [path] : [])] });

export interface ReviewStateSync {
  load: () => void;
  /** Shows a change at once, and saves it. */
  change: (change: Change) => void;
  /** Sends a review with the drafts. The server removes them from the saved state. */
  submit: (send: (drafts: Draft[]) => Promise<void>) => Promise<void>;
}

/**
 * Keeps the state at an API path. A save replaces all of it, so there is one
 * request at a time, and none before the saved state is known. While the
 * server can't be reached or refuses, the state stays in memory; the next
 * change tries again.
 */
export function syncReviewState(path: string, show: (state: ReviewState) => void): ReviewStateSync {
  let state = EMPTY;
  let loaded = false;
  /** Changes from before the saved state was known, to make to it as well. */
  let early: Change[] = [];
  let unsaved = false;
  let submitting = false;
  let running: Promise<void> | undefined;

  function apply(change: Change) {
    state = change(state);
    if (!loaded) early.push(change);
    show(state);
  }

  async function run() {
    try {
      if (!loaded) {
        const saved = read(await api.get<JsonValue>(path));
        state = early.reduce((s, change) => change(s), saved);
        early = [];
        loaded = true;
        show(state);
      }
      while (unsaved && !submitting) {
        unsaved = false;
        try {
          await api.put(path, write(state));
        } catch (err) {
          unsaved = true;
          throw err;
        }
      }
    } catch {
      // Stays in memory.
    } finally {
      running = undefined;
    }
  }

  function sync() {
    if (running || submitting || (loaded && !unsaved)) return;
    running = run();
  }

  return {
    load: sync,
    change(change) {
      apply(change);
      unsaved = true;
      sync();
    },
    async submit(send) {
      // A save that arrives after the review would bring its drafts back.
      submitting = true;
      try {
        await running;
        const sent = state.drafts;
        await send(sent);
        apply((s) => ({ ...s, drafts: s.drafts.filter((d) => !sent.includes(d)) }));
        // Written while the review was on its way, and removed with the others.
        if (state.drafts.length) unsaved = true;
      } finally {
        submitting = false;
        if (unsaved) sync();
      }
    },
  };
}

export interface PullReviewState {
  drafts: () => Draft[];
  /** The files viewed at a head, or undefined where there is none to keep them for. */
  viewed: (head: () => string | undefined) => () => ViewedFiles | undefined;
  changeDrafts: (change: (drafts: Draft[]) => Draft[]) => void;
  submit: ReviewStateSync['submit'];
}

/** The caller's review state at the API path, which may change. */
export function createReviewState(path: () => string): PullReviewState {
  const [state, setState] = createSignal<ReviewState>(EMPTY, { ownedWrite: true });
  let current: ReviewStateSync | undefined;
  createEffect(path, (p) => {
    const sync = syncReviewState(p, (s) => {
      if (current === sync) setState(s);
    });
    current = sync;
    setState(EMPTY);
    sync.load();
  });
  return {
    drafts: () => state().drafts,
    viewed: (head) =>
      createMemo(() => {
        const h = head();
        if (!h) return undefined;
        return { paths: new Set(viewedAt(state(), h)), set: (p, on) => current?.change(markViewed(h, p, on)) };
      }),
    changeDrafts: (change) => current?.change((s) => ({ ...s, drafts: change(s.drafts) })),
    submit: async (send) => current?.submit(send),
  };
}

const sessionViewed = new Map<string, Set<string>>();

/**
 * Viewed files that are kept until the page is loaded again, for diffs without
 * a review state in Combine (pull requests on the upstream).
 */
export function createSessionViewed(key: () => string | undefined): () => ViewedFiles | undefined {
  const [changes, setChanges] = createSignal(0);
  return createMemo(() => {
    const k = key();
    changes();
    if (!k) return undefined;
    return {
      paths: sessionViewed.get(k) ?? new Set<string>(),
      set(path, on) {
        const next = new Set(sessionViewed.get(k));
        if (on) next.add(path);
        else next.delete(path);
        sessionViewed.set(k, next);
        setChanges((n) => n + 1);
      },
    };
  });
}
