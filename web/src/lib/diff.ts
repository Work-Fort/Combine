// SPDX-License-Identifier: Apache-2.0
// Pure helpers over the structured diff: split rows, rendered lines with
// word diff and syntax highlighting, context gaps between hunks and splicing
// expanded context back in, and the changed-file tree.
import type { DiffFile, DiffHunk, DiffLine, FileStatus, Side } from '../types';
import { languageFor, renderLine, tokenize, type HighlightState } from './highlight';
import { pairChangedLines, wordDiff, type Range } from './worddiff';

/** A diff line with its HTML (highlighted, changed words marked). */
export interface RenderedLine extends DiffLine {
  html: string;
}

export interface SplitRow {
  left?: RenderedLine;
  right?: RenderedLine;
}

/** Renders a hunk's lines, word-diffing paired removed/added lines. */
export function renderHunkLines(lines: DiffLine[], path: string): RenderedLine[] {
  const lang = languageFor(path);
  const oldState: HighlightState = { inBlock: false };
  const newState: HighlightState = { inBlock: false };
  const pairs = pairChangedLines(lines.map((l) => l.type));
  const changed = new Map<number, Range[] | null>();
  for (const [a, b] of pairs) {
    if (lines[a].type !== 'del' || changed.has(a)) continue;
    const wd = wordDiff(lines[a].content, lines[b].content);
    changed.set(a, wd ? wd.old : null);
    changed.set(b, wd ? wd.new : null);
  }
  return lines.map((l, idx) => {
    // Context lines advance both sides' block-comment state.
    let tokens;
    if (l.type === 'del') tokens = tokenize(l.content, lang, oldState);
    else if (l.type === 'add') tokens = tokenize(l.content, lang, newState);
    else {
      tokens = tokenize(l.content, lang, newState);
      oldState.inBlock = newState.inBlock;
    }
    const mark = l.type === 'add' ? 'ins' : l.type === 'del' ? 'del' : null;
    return { ...l, html: renderLine(l.content, tokens, changed.get(idx), mark) };
  });
}

/** Lays rendered lines out as split rows: removed left, added right. */
export function toSplitRows(lines: RenderedLine[]): SplitRow[] {
  const rows: SplitRow[] = [];
  let i = 0;
  while (i < lines.length) {
    const l = lines[i];
    if (l.type === 'context') {
      rows.push({ left: l, right: l });
      i++;
      continue;
    }
    const dels: RenderedLine[] = [];
    const adds: RenderedLine[] = [];
    while (i < lines.length && lines[i].type === 'del') dels.push(lines[i++]);
    while (i < lines.length && lines[i].type === 'add') adds.push(lines[i++]);
    for (let k = 0; k < Math.max(dels.length, adds.length); k++) {
      rows.push({ left: dels[k], right: adds[k] });
    }
  }
  return rows;
}

/** The (side, line) anchors a unified line can carry a comment on. */
export function lineAnchors(l: DiffLine): { side: Side; line: number }[] {
  const out: { side: Side; line: number }[] = [];
  if (l.type !== 'add' && l.old_line) out.push({ side: 'left', line: l.old_line });
  if (l.type !== 'del' && l.new_line) out.push({ side: 'right', line: l.new_line });
  return out;
}

/** A run of hidden unchanged lines, in new-file numbering (old = new - offset). */
export interface Gap {
  /** Index of the hunk after the gap (hunks.length for the gap after the last). */
  before: number;
  /** First hidden new-side line. */
  start: number;
  /** Last hidden new-side line, or null when unknown (end of file). */
  end: number | null;
  /** old_line = new_line - offset for lines in this gap. */
  offset: number;
}

function hunkNewEnd(h: DiffHunk): number {
  return h.new_start + h.new_lines - 1;
}

/**
 * The hidden context gaps of a file: above the first hunk, between hunks
 * and below the last one (open-ended). Added and deleted files have none.
 */
export function contextGaps(file: DiffFile, bottomDone = false): Gap[] {
  const hunks = file.hunks ?? [];
  if (!hunks.length || file.status === 'added' || file.status === 'deleted') return [];
  const gaps: Gap[] = [];
  let prevEnd = 0; // last shown new-side line
  let offset = 0;
  hunks.forEach((h, idx) => {
    const start = prevEnd + 1;
    const end = h.new_start - 1;
    offset = h.new_start - h.old_start;
    if (end >= start) gaps.push({ before: idx, start, end, offset });
    prevEnd = Math.max(prevEnd, hunkNewEnd(h));
  });
  if (!bottomDone) {
    const last = hunks[hunks.length - 1];
    gaps.push({ before: hunks.length, start: prevEnd + 1, end: null, offset: last.new_start + last.new_lines - (last.old_start + last.old_lines) });
  }
  return gaps;
}

/** Context lines fetched for a gap, as diff lines. */
export function contextLines(lines: { line: number; content: string }[], offset: number): DiffLine[] {
  return lines.map((l) => ({ type: 'context' as const, new_line: l.line, old_line: l.line - offset, content: l.content }));
}

/**
 * Splices fetched context lines into the hunks. Lines that close a gap
 * completely merge the hunks on either side into one.
 */
export function spliceContext(hunks: DiffHunk[], gap: Gap, lines: DiffLine[]): DiffHunk[] {
  if (!lines.length) return hunks;
  const out = hunks.map((h) => ({ ...h, lines: [...h.lines] }));
  const first = lines[0].new_line!;
  const last = lines[lines.length - 1].new_line!;
  const prev = gap.before > 0 ? out[gap.before - 1] : undefined;
  const next = gap.before < out.length ? out[gap.before] : undefined;
  const touchesPrev = !!prev && first === hunkNewEnd(prev) + 1;
  const touchesNext = !!next && last === next.new_start - 1;

  if (touchesPrev && touchesNext && prev && next) {
    const merged: DiffHunk = {
      header: prev.header,
      old_start: prev.old_start,
      new_start: prev.new_start,
      old_lines: next.old_start + next.old_lines - prev.old_start,
      new_lines: next.new_start + next.new_lines - prev.new_start,
      lines: [...prev.lines, ...lines, ...next.lines],
    };
    out.splice(gap.before - 1, 2, merged);
    return out;
  }
  if (touchesPrev && prev) {
    prev.lines.push(...lines);
    prev.old_lines += lines.length;
    prev.new_lines += lines.length;
    return out;
  }
  if (touchesNext && next) {
    next.lines.unshift(...lines);
    next.old_start -= lines.length;
    next.new_start -= lines.length;
    next.old_lines += lines.length;
    next.new_lines += lines.length;
    return out;
  }
  // Not adjacent to either hunk (should not happen): make its own hunk.
  const h: DiffHunk = {
    header: '',
    old_start: lines[0].old_line!,
    new_start: first,
    old_lines: lines.length,
    new_lines: lines.length,
    lines,
  };
  out.splice(gap.before, 0, h);
  return out;
}

/** Lines fetched per expand press (the API caps a request at 500). */
export const EXPAND_STEP = 20;

/** The new-side line range to fetch for an expand press on a gap. */
export function expandRange(gap: Gap, direction: 'up' | 'down' | 'all'): { start: number; end: number } {
  const end = gap.end;
  if (direction === 'all' && end !== null) {
    return { start: gap.start, end: Math.min(end, gap.start + 499) };
  }
  if (direction === 'up' && end !== null) {
    return { start: Math.max(gap.start, end - EXPAND_STEP + 1), end };
  }
  const stop = end === null ? gap.start + EXPAND_STEP - 1 : Math.min(end, gap.start + EXPAND_STEP - 1);
  return { start: gap.start, end: stop };
}

export const STATUS_LETTER: Record<FileStatus, string> = {
  added: 'A',
  modified: 'M',
  deleted: 'D',
  renamed: 'R',
};

export const STATUS_COLOR: Record<FileStatus, 'success' | 'warning' | 'error' | 'info'> = {
  added: 'success',
  modified: 'warning',
  deleted: 'error',
  renamed: 'info',
};

export interface TreeNode {
  /** Display name (directories with a single child directory are joined). */
  name: string;
  /** Full directory path or file path. */
  path: string;
  file?: DiffFile;
  children: TreeNode[];
}

/** Builds the directory tree of changed files, sorted dirs-first. */
export function buildFileTree(files: DiffFile[]): TreeNode[] {
  const root: TreeNode = { name: '', path: '', children: [] };
  for (const f of files) {
    const parts = f.path.split('/');
    let node = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const path = parts.slice(0, i + 1).join('/');
      let child = node.children.find((c) => !c.file && c.path === path);
      if (!child) {
        child = { name: parts[i], path, children: [] };
        node.children.push(child);
      }
      node = child;
    }
    node.children.push({ name: parts[parts.length - 1], path: f.path, file: f, children: [] });
  }
  const compress = (n: TreeNode): TreeNode => {
    n.children = n.children.map(compress);
    while (!n.file && n.path && n.children.length === 1 && !n.children[0].file) {
      const c = n.children[0];
      n = { name: `${n.name}/${c.name}`, path: c.path, children: c.children };
    }
    n.children.sort((a, b) => (!!a.file === !!b.file ? a.name.localeCompare(b.name) : a.file ? 1 : -1));
    return n;
  };
  return compress(root).children;
}

/** Files of a tree in display order (matches the tree). */
export function treeOrder(nodes: TreeNode[]): DiffFile[] {
  const out: DiffFile[] = [];
  const walk = (ns: TreeNode[]) => {
    for (const n of ns) {
      if (n.file) out.push(n.file);
      else walk(n.children);
    }
  };
  walk(nodes);
  return out;
}

/** localStorage key of a PR's viewed files (repo + PR + head commit). */
export function viewedKey(repo: string, pr: number | string, headSha: string): string {
  return `combine:viewed:${repo}:${pr}:${headSha}`;
}

export function loadViewed(key: string | undefined): Set<string> {
  if (!key) return new Set();
  try {
    const raw = localStorage.getItem(key);
    return new Set(raw ? (JSON.parse(raw) as string[]) : []);
  } catch {
    return new Set();
  }
}

export function saveViewed(key: string | undefined, viewed: Set<string>): void {
  if (!key) return;
  try {
    if (viewed.size) localStorage.setItem(key, JSON.stringify([...viewed]));
    else localStorage.removeItem(key);
  } catch {
    // Storage full or blocked: viewed state stays in memory.
  }
}

export type DiffLayout = 'unified' | 'split';
const LAYOUT_KEY = 'combine:diff-layout';

export function loadLayout(): DiffLayout {
  try {
    return localStorage.getItem(LAYOUT_KEY) === 'split' ? 'split' : 'unified';
  } catch {
    return 'unified';
  }
}

export function saveLayout(layout: DiffLayout): void {
  try {
    localStorage.setItem(LAYOUT_KEY, layout);
  } catch {
    // Ignore.
  }
}
