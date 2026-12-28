// SPDX-License-Identifier: Apache-2.0
// What @voidable/highlight needs to colour a diff: the language of a file, and
// its lines as plain text with the changed words in <ins>/<del>. It leaves a
// line alone that has any other markup in it.
import { detectLanguage, type HighlightLanguage } from '@voidable/highlight/tokenize';
import type { Range } from './worddiff';

/** File types without a grammar of their own that a similar language colours well. */
const SIMILAR = new Map<string, HighlightLanguage>([
  ['hujson', 'json'], ['json5', 'json'],
  ['scss', 'css'], ['less', 'css'],
  ['xml', 'html'], ['svg', 'html'], ['vue', 'html'], ['svelte', 'html'],
  ['ini', 'toml'], ['cfg', 'toml'], ['conf', 'toml'],
  ['env', 'sh'],
]);

/**
 * The `language` of a <void-diff> for a file path; `text` (no colours) when
 * there is none. It is always set, because the title of a renamed file holds
 * two paths, which @voidable/highlight cannot tell apart.
 */
export function languageFor(path: string): HighlightLanguage | 'text' {
  const known = detectLanguage('', path);
  if (known) return known;
  const name = path.slice(path.lastIndexOf('/') + 1).toLowerCase();
  if (name === 'makefile') return 'sh';
  if (name === 'go.mod' || name === 'go.sum') return 'go';
  if (name.endsWith('.dockerfile')) return 'dockerfile';
  const dot = name.lastIndexOf('.');
  return (dot >= 0 && SIMILAR.get(name.slice(dot + 1))) || 'text';
}

export function escapeHTML(s: string): string {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

/**
 * Renders a line as HTML: escaped text with the changed ranges wrapped in
 * `<ins>` (added line) or `<del>` (removed line).
 */
export function renderLine(text: string, changed: Range[] | null | undefined, mark: 'ins' | 'del' | null): string {
  if (!mark || !changed) return escapeHTML(text);
  let html = '';
  let at = 0;
  for (const r of changed) {
    if (r.end <= r.start) continue;
    html += `${escapeHTML(text.slice(at, r.start))}<${mark}>${escapeHTML(text.slice(r.start, r.end))}</${mark}>`;
    at = r.end;
  }
  return html + escapeHTML(text.slice(at));
}
