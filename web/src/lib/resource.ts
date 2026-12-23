// SPDX-License-Identifier: Apache-2.0
// Minimal async-fetch primitive with a `.loading` / `.error` surface. Solid 2
// removed `createResource` in favour of async memos + <Loading>/<Errored>;
// the views here render their own skeletons and inline error states, so a
// small signal-backed helper keeps that behaviour without suspense.
//
// Values stay on screen while they are fetched again. Resources with a cache
// key also remember their values for the session: a view that was open before
// starts with its last value and refreshes it.
import { createEffect, createSignal, onCleanup, untrack } from 'solid-js';
import { api, APIError, apiURL } from '../client';
import type { Wire } from './answers';

export interface Resource<T> {
  (): T | undefined;
  readonly loading: boolean;
  readonly error: unknown;
}

export interface ResourceActions<T> {
  /** Replaces the value, and drops the answer of a running request, which is older. */
  mutate: (next: T | undefined | ((prev: T | undefined) => T | undefined)) => void;
  refetch: () => Promise<T | undefined>;
}

type Source<S> = S | false | null | undefined;

/** Responses kept in memory; the least recently used is dropped first. */
const CACHE_SIZE = 100;
const cache = new Map<string, unknown>();

function remember(key: string, value: unknown) {
  cache.delete(key);
  if (value === undefined) return;
  cache.set(key, value);
  if (cache.size > CACHE_SIZE) cache.delete(cache.keys().next().value!);
}

/** Forgets all remembered values. */
export function clearResourceCache(): void {
  cache.clear();
}

/** The server did not answer the question, so what it said before may still hold. */
const isTransient = (err: unknown) => err instanceof APIError && (err.status === 0 || err.status >= 500);

/** Text to compare answers by; Flow's messages hold bigints, which JSON has no form for. */
const fingerprint = (v: unknown) => JSON.stringify(v, (_, x: unknown) => (typeof x === 'bigint' ? `${x}n` : x));

const isOff = (src: unknown): src is false | null | undefined => src === undefined || src === null || src === false;

export function createResource<T, S>(
  source: () => Source<S>,
  fetcher: (src: S) => Promise<T>,
  cacheKey?: (src: S) => string,
): [Resource<T>, ResourceActions<T>] {
  const keyOf = (src: Source<S>) => (isOff(src) || !cacheKey ? undefined : cacheKey(src as S));

  // Read the cache before the first render, so that no skeleton shows.
  let key = untrack(() => keyOf(source()));
  let data = key === undefined ? undefined : (cache.get(key) as T | undefined);
  /** The cache key that `data` belongs to. */
  let dataKey = data === undefined ? undefined : key;

  const [value, setValue] = createSignal<T | undefined>(data as Exclude<T, Function> | undefined, { ownedWrite: true });
  const [loading, setLoading] = createSignal(true, { ownedWrite: true });
  const [error, setError] = createSignal<unknown>(undefined, { ownedWrite: true });

  let current: Source<S> = undefined;
  let seq = 0;

  function show(next: T | undefined) {
    data = next;
    dataKey = key;
    setValue(() => next);
  }

  async function load(src: Source<S>): Promise<T | undefined> {
    const id = ++seq;
    if (isOff(src)) {
      setLoading(false);
      return undefined;
    }
    setLoading(true);
    try {
      const next = await fetcher(src as S);
      if (id === seq) {
        // An unchanged answer keeps the old objects, so that nothing renders again.
        if (data === undefined || dataKey !== key || fingerprint(next) !== fingerprint(data)) show(next);
        if (key !== undefined) remember(key, data);
        setError(undefined);
      }
      return next;
    } catch (err) {
      if (err instanceof APIError && err.status === 401) clearResourceCache();
      if (id === seq) {
        if (key === undefined || dataKey !== key || !isTransient(err)) {
          if (key !== undefined && !isTransient(err)) cache.delete(key);
          show(undefined);
        }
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
    if (!isOff(src)) {
      key = keyOf(src);
      const cached = key === undefined || key === dataKey ? undefined : (cache.get(key) as T | undefined);
      if (cached !== undefined) {
        show(cached);
        setError(undefined);
      }
    }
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
      mutate: (next) => {
        seq++;
        setLoading(false);
        show(typeof next === 'function' ? (next as (p: T | undefined) => T | undefined)(data) : next);
        if (key !== undefined) remember(key, data);
      },
      refetch: () => load(current),
    },
  ];
}

/** The JSON at an API path, remembered per URL. `read` turns the answer into a T, for routes that answer in wire form. */
export function createGet<T>(path: () => Source<string>, read?: (answer: Wire<T>) => T): [Resource<T>, ResourceActions<T>] {
  return createResource(path, async (p: string) => (read ? read(await api.get<Wire<T>>(p)) : api.get<T>(p)), apiURL);
}
