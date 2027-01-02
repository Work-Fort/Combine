// SPDX-License-Identifier: Apache-2.0
// The app keeps nothing in the browser: what a user sets or writes belongs in
// the database, so that it is on all their devices and isn't lost with the
// browser's data. Use lib/preferences.ts for a preference, and the API for the rest.
import { expect, it } from 'vitest';

const STORAGE = /localStorage|sessionStorage|indexedDB|window\s*\??\.\s*caches|\bcaches\s*\??\.|document\s*\??\.\s*cookie/;

// Everything but this file, which a glob never has in its result.
const files = import.meta.glob<string>('../**/*', { query: '?raw', import: 'default', eager: true, exhaustive: true });

it('reads all source files', () => {
  const paths = Object.keys(files);
  for (const path of ['../dev.tsx', '../index.tsx', './preferences.ts', '../components/pull-detail.tsx']) expect(paths).toContain(path);
  for (const [path, text] of Object.entries(files)) expect(typeof text, path).toBe('string');
});

it('knows every browser storage', () => {
  for (const use of ["localStorage.getItem('a')", "window['sessionStorage']", 'indexedDB.open(x)', 'window.caches', "await caches.open('a')", 'document.cookie = x']) {
    expect(use).toMatch(STORAGE);
  }
  for (const other of ['clearResourceCache()', 'const cache = new Map()', "credentials: 'same-origin'"]) expect(other).not.toMatch(STORAGE);
});

it('uses no browser storage', () => {
  const uses = Object.entries(files).flatMap(([path, text]) =>
    text.split('\n').flatMap((line, i) => (STORAGE.test(line) ? [`${path}:${i + 1}: ${line.trim()}`] : [])),
  );
  expect(uses).toEqual([]);
});
