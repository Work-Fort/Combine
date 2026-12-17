// SPDX-License-Identifier: Apache-2.0
// Combine REST client. Auth is handled by Scope's reverse proxy via the
// session cookie, so requests carry credentials: 'same-origin' and no
// explicit Authorization header.

let apiBase = '';

export function setAPIBase(base: string | undefined): void {
  apiBase = (base ?? '').replace(/\/+$/, '');
}

export function getAPIBase(): string {
  return apiBase;
}

/** Builds the full URL of a Combine API path (`/repos/...`). */
export function apiURL(path: string): string {
  return `${apiBase}/api/v1${path.startsWith('/') ? path : `/${path}`}`;
}

export class APIError extends Error {
  constructor(
    public status: number,
    message: string,
    public code?: string,
  ) {
    super(message);
    this.name = 'APIError';
  }
}

async function request<T>(method: string, path: string, body?: unknown, accept = 'application/json'): Promise<T> {
  const headers: Record<string, string> = { Accept: accept };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  let res: Response;
  try {
    res = await fetch(apiURL(path), {
      method,
      headers,
      credentials: 'same-origin',
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch (err) {
    throw new APIError(0, err instanceof Error ? err.message : 'network error');
  }
  if (!res.ok) {
    const text = await res.text().catch(() => '');
    let message = text || res.statusText;
    let code: string | undefined;
    try {
      const parsed = JSON.parse(text) as { error?: string; message?: string; code?: string };
      message = parsed.error ?? parsed.message ?? message;
      code = parsed.code ?? (typeof parsed.error === 'string' ? parsed.error : undefined);
    } catch {
      // Plain-text error body.
    }
    throw new APIError(res.status, message.trim(), code);
  }
  if (res.status === 204) return undefined as T;
  if (accept !== 'application/json') return (await res.text()) as T;
  const text = await res.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

export const api = {
  get: <T>(path: string) => request<T>('GET', path),
  text: (path: string) => request<string>('GET', path, undefined, 'text/plain'),
  post: <T>(path: string, body?: unknown) => request<T>('POST', path, body ?? {}),
  patch: <T>(path: string, body?: unknown) => request<T>('PATCH', path, body ?? {}),
};

/** Encodes a repository name for an API path: segments escaped, slashes kept. */
export function repoPath(repo: string): string {
  return repo
    .split('/')
    .map((s) => encodeURIComponent(s))
    .join('/');
}

/** Builds a query string from defined, non-empty values (with leading `?`). */
export function qs(params: Record<string, string | number | boolean | undefined | null>): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue;
    sp.set(k, String(v));
  }
  const s = sp.toString();
  return s ? `?${s}` : '';
}
