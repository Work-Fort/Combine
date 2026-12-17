// SPDX-License-Identifier: Apache-2.0
// Minimal async-fetch primitive with a `.loading` / `.error` surface. Solid 2
// removed `createResource` in favour of async memos + <Loading>/<Errored>;
// the views here render their own skeletons and inline error states, so a
// small signal-backed helper keeps that behaviour without suspense.
import { createEffect, createSignal, onCleanup } from 'solid-js';

export interface Resource<T> {
  (): T | undefined;
  readonly loading: boolean;
  readonly error: unknown;
}

export interface ResourceActions<T> {
  mutate: (next: T | undefined | ((prev: T | undefined) => T | undefined)) => void;
  refetch: () => Promise<T | undefined>;
}

type Source<S> = S | false | null | undefined;

export function createResource<T, S>(
  source: () => Source<S>,
  fetcher: (src: S) => Promise<T>,
): [Resource<T>, ResourceActions<T>] {
  const [value, setValue] = createSignal<T | undefined>(undefined, { ownedWrite: true });
  const [loading, setLoading] = createSignal(true, { ownedWrite: true });
  const [error, setError] = createSignal<unknown>(undefined, { ownedWrite: true });

  let current: Source<S> = undefined;
  let seq = 0;

  async function load(src: Source<S>): Promise<T | undefined> {
    const id = ++seq;
    if (src === undefined || src === null || src === false) {
      setLoading(false);
      return undefined;
    }
    setLoading(true);
    try {
      const next = await fetcher(src as S);
      if (id === seq) {
        setValue(() => next);
        setError(undefined);
      }
      return next;
    } catch (err) {
      if (id === seq) {
        setValue(undefined);
        setError(() => err);
      }
      return undefined;
    } finally {
      if (id === seq) setLoading(false);
    }
  }

  onCleanup(() => {
    seq++;
  });

  createEffect(source, (src) => {
    current = src;
    void load(src);
  });

  const resource = (() => value()) as Resource<T>;
  Object.defineProperties(resource, {
    loading: { get: () => loading() },
    error: { get: () => error() },
  });

  return [
    resource,
    {
      mutate: (next) =>
        setValue((prev) => (typeof next === 'function' ? (next as (p: T | undefined) => T | undefined)(prev) : next)),
      refetch: () => load(current),
    },
  ];
}
