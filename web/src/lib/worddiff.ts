// SPDX-License-Identifier: Apache-2.0
// Word-level diff of a removed line against the added line that replaces it.

/** A character range [start, end) of a line that changed. */
export interface Range {
  start: number;
  end: number;
}

const TOKEN = /\w+|\s+|[^\w\s]/g;

function tokenize(s: string): string[] {
  return s.match(TOKEN) ?? [];
}

/** Upper bound of tokens(a) * tokens(b) before giving up on a word diff. */
const MAX_CELLS = 250_000;

/**
 * Computes the changed character ranges of `a` (old) and `b` (new) from a
 * longest common subsequence of their word tokens. Returns null when the
 * lines are too long to diff or share too little to be useful (then the
 * whole line is the change and nothing is marked inside it).
 */
export function wordDiff(a: string, b: string): { old: Range[]; new: Range[] } | null {
  if (a === b) return { old: [], new: [] };
  const ta = tokenize(a);
  const tb = tokenize(b);
  const n = ta.length;
  const m = tb.length;
  if (n === 0 || m === 0 || n * m > MAX_CELLS) return null;

  // LCS lengths, suffix form: L[i][j] = LCS(ta[i:], tb[j:]).
  const L: Uint32Array[] = [];
  for (let i = 0; i <= n; i++) L.push(new Uint32Array(m + 1));
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      L[i][j] = ta[i] === tb[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
    }
  }

  const keepA = new Array<boolean>(n).fill(false);
  const keepB = new Array<boolean>(m).fill(false);
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (ta[i] === tb[j]) {
      keepA[i++] = true;
      keepB[j++] = true;
    } else if (L[i + 1][j] >= L[i][j + 1]) {
      i++;
    } else {
      j++;
    }
  }

  // Only mark words when a meaningful part of the line stayed the same.
  const common = keepA.reduce((acc, k, idx) => acc + (k && /\S/.test(ta[idx]) ? ta[idx].length : 0), 0);
  const visible = Math.max(a.replace(/\s/g, '').length, b.replace(/\s/g, '').length);
  if (visible > 0 && common / visible < 0.25) return null;

  return { old: ranges(ta, keepA), new: ranges(tb, keepB) };
}

function ranges(tokens: string[], keep: boolean[]): Range[] {
  const out: Range[] = [];
  let pos = 0;
  for (let k = 0; k < tokens.length; k++) {
    const len = tokens[k].length;
    if (!keep[k]) {
      const last = out[out.length - 1];
      if (last && last.end === pos) last.end = pos + len;
      else out.push({ start: pos, end: pos + len });
    }
    pos += len;
  }
  // Whitespace-only changes at the edges of a range are not worth marking.
  return out.filter((r) => r.end > r.start);
}

/**
 * Pairs removed and added lines inside each change block (a run of removed
 * lines followed by a run of added lines) for word diffing. Returns, for each
 * line index, the index of its partner.
 */
export function pairChangedLines(types: readonly string[]): Map<number, number> {
  const pairs = new Map<number, number>();
  let i = 0;
  while (i < types.length) {
    if (types[i] !== 'del') {
      i++;
      continue;
    }
    const delStart = i;
    while (i < types.length && types[i] === 'del') i++;
    const addStart = i;
    while (i < types.length && types[i] === 'add') i++;
    const dels = addStart - delStart;
    const adds = i - addStart;
    for (let k = 0; k < Math.min(dels, adds); k++) {
      pairs.set(delStart + k, addStart + k);
      pairs.set(addStart + k, delStart + k);
    }
  }
  return pairs;
}
