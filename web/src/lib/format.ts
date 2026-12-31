// SPDX-License-Identifier: Apache-2.0

export function shortSha(sha: string | undefined | null): string {
  return sha ? sha.slice(0, 7) : '';
}

/** "3 days ago" style relative time; falls back to the date. */
export function relativeTime(iso: string | undefined | null, now = Date.now()): string {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return iso;
  const s = Math.round((now - t) / 1000);
  if (s < 45) return 'just now';
  const units: [number, string][] = [
    [60, 'minute'],
    [3600, 'hour'],
    [86400, 'day'],
    [86400 * 30, 'month'],
    [86400 * 365, 'year'],
  ];
  let unit = 'second';
  let div = 1;
  for (const [d, name] of units) {
    if (Math.abs(s) >= d) {
      unit = name;
      div = d;
    }
  }
  const n = Math.round(s / div);
  return `${n} ${unit}${n === 1 ? '' : 's'} ago`;
}

export function firstLine(msg: string | undefined | null): string {
  return (msg ?? '').split('\n')[0];
}

/** A state as its label: `changes_requested` is "Changes requested". */
export function stateLabel(state: string): string {
  const words = state.replace(/_/g, ' ');
  return words.charAt(0).toUpperCase() + words.slice(1);
}

export function plural(n: number, word: string): string {
  return `${n} ${word}${n === 1 ? '' : 's'}`;
}

/** Notice for the changed files left out of a truncated diff. */
export function truncatedFilesNotice(remaining: number): string {
  return remaining === 1
    ? 'The remaining 1 file exceeds the diff size limit and is not shown.'
    : `The remaining ${remaining} files exceed the diff size limit and are not shown.`;
}
