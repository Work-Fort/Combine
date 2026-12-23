// SPDX-License-Identifier: Apache-2.0
// The upstream_token_files setting: comma-separated OWNER=PATH entries, and at
// most one bare PATH, the default for other owners. The server validates it.

export const TOKEN_FILES_KEY = 'upstream_token_files';

export interface TokenFile {
  /** Empty for the default. */
  owner: string;
  path: string;
}

export function parseTokenFiles(value: string): TokenFile[] {
  return value
    .split(',')
    .map((entry) => entry.trim())
    .filter(Boolean)
    .map((entry) => {
      const i = entry.indexOf('=');
      return i < 0 ? { owner: '', path: entry } : { owner: entry.slice(0, i).trim(), path: entry.slice(i + 1).trim() };
    });
}

/** The setting's value for some rows. Rows that are entirely empty are left out. */
export function formatTokenFiles(rows: readonly TokenFile[]): string {
  return rows
    .map(({ owner, path }) => ({ owner: owner.trim(), path: path.trim() }))
    .filter(({ owner, path }) => owner || path)
    .map(({ owner, path }) => (owner ? `${owner}=${path}` : path))
    .join(',');
}
