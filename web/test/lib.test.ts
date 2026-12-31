// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { href, parseDeepLink, parseLocation, repoTab, routePath } from '../src/lib/routes';
import { findReadme, foldersAbove, sortEntries, toLines } from '../src/lib/code';
import { parseInputs } from '../src/lib/workflow-inputs';
import { pairChangedLines, wordDiff } from '../src/lib/worddiff';
import { languageFor, renderLine } from '../src/lib/highlight';
import {
  buildFileTree,
  contextGaps,
  contextLines,
  expandRange,
  renderHunkLines,
  spliceContext,
  toSplitRows,
  treeOrder,
  viewedKey,
} from '../src/lib/diff';
import type { DiffFile, DiffHunk } from '../src/types';

describe('workflow inputs', () => {
  it('reads one key=value per line', () => {
    expect(parseInputs('')).toBeUndefined();
    expect(parseInputs('arch=arm64\r\n\n flags =-a=b c\nempty=')).toEqual({ arch: 'arm64', flags: '-a=b c', empty: '' });
    expect(parseInputs('__proto__=x')).toEqual(JSON.parse('{"__proto__":"x"}'));
    expect(() => parseInputs('a=1\nbroken')).toThrow('"broken" is not key=value');
    expect(() => parseInputs('=1')).toThrow('"=1" is not key=value');
    expect(() => parseInputs('a=1\na=2')).toThrow('a is given twice');
  });
});

describe('routes', () => {
  it('parses every locked route, with and without a fort prefix', () => {
    expect(parseLocation('/combine')?.route).toEqual({ kind: 'home' });
    expect(parseLocation('/forts/main/combine/')?.route).toEqual({ kind: 'home' });
    expect(parseLocation('/combine/repositories')?.route).toEqual({ kind: 'repos' });
    expect(parseLocation('/forts/main/combine/repos/')?.route).toEqual({ kind: 'repos' });
    expect(routePath({ kind: 'repos' })).toBe('/combine/repositories');
    // A repository may have the name of the page.
    expect(parseLocation('/combine/repos/repositories')?.route).toEqual({ kind: 'repo', repo: 'repositories' });
    expect(parseLocation('/forts/main/combine/settings')?.route).toEqual({ kind: 'settings' });
    expect(routePath({ kind: 'settings' })).toBe('/combine/settings');
    expect(parseLocation('/combine/repos/combine')?.route).toEqual({ kind: 'repo', repo: 'combine' });
    expect(parseLocation('/forts/main/combine/repos/org/repo')?.route).toEqual({ kind: 'repo', repo: 'org/repo' });
    expect(parseLocation('/combine/repos/org/repo/pulls/12')?.route).toEqual({ kind: 'pull', repo: 'org/repo', number: 12 });
    expect(parseLocation('/combine/repos/org/repo/upstream/pulls/3')?.route).toEqual({
      kind: 'upstream-pull',
      repo: 'org/repo',
      number: 3,
    });
    expect(parseLocation('/combine/repos/a/b/c/compare?base=main&head=feat%2Fx&mode=two_dot')).toEqual({
      route: { kind: 'compare', repo: 'a/b/c' },
      query: { base: 'main', head: 'feat/x', mode: 'two_dot' },
    });
    for (const [path, route] of [
      ['/combine/repos/org/repo/issues', { kind: 'issues', repo: 'org/repo' }],
      ['/combine/repos/org/repo/webhooks', { kind: 'webhooks', repo: 'org/repo' }],
      ['/combine/repos/org/repo/issues/12', { kind: 'issue', repo: 'org/repo', number: 12 }],
      ['/combine/repos/org/repo/upstream/issues/3', { kind: 'upstream-issue', repo: 'org/repo', number: 3 }],
    ] as const) {
      expect(parseLocation(path)?.route).toEqual(route);
      expect(routePath(route)).toBe(path);
    }
    expect(parseLocation('/combine/repos/org/repo/commits/abc123')?.route).toEqual({ kind: 'commit', repo: 'org/repo', sha: 'abc123' });
  });

  it('keeps PR query anchors', () => {
    const loc = parseLocation('/combine/repos/r/pulls/1?tab=files&file=src%2Fa.go&side=left&line=10&view=split');
    expect(loc?.query).toEqual({ tab: 'files', file: 'src/a.go', side: 'left', line: '10', view: 'split' });
  });

  it('ignores non-Combine routes', () => {
    expect(parseLocation('/flow/projects')).toBeNull();
    expect(parseLocation('')).toBeNull();
    expect(parseLocation('/combine/nope')?.route.kind).toBe('not-found');
  });

  it('formats hrefs with raw slashes in repo names and encoded query values', () => {
    expect(routePath({ kind: 'pull', repo: 'org/repo', number: 4 })).toBe('/combine/repos/org/repo/pulls/4');
    expect(href('main', { kind: 'compare', repo: 'org/repo' }, { base: 'main', head: 'feat/x y' })).toBe(
      '/forts/main/combine/repos/org/repo/compare?base=main&head=feat%2Fx+y',
    );
    expect(href(undefined, { kind: 'home' })).toBe('/combine');
  });

  it('round-trips through parse', () => {
    const route = { kind: 'commit' as const, repo: 'a b/c', sha: 'deadbeef' };
    expect(parseLocation(href('f', route))?.route).toEqual(route);
  });

  it('parses deep links and ignores other services', () => {
    expect(parseDeepLink({ serviceRoute: '/flow', path: '/combine' })).toBeNull();
    expect(parseDeepLink({ serviceRoute: '/combine', path: '/combine/repos/x/pulls/2', search: '?tab=checks' })).toEqual({
      route: { kind: 'pull', repo: 'x', number: 2 },
      query: { tab: 'checks' },
    });
    expect(parseDeepLink({ rawRoute: '/forts/main/combine/repos/x' })?.route).toEqual({ kind: 'repo', repo: 'x' });
  });
});

describe('word diff', () => {
  it('marks only the changed words', () => {
    const d = wordDiff('timeout: 30 seconds', 'timeout: 60 seconds')!;
    expect(d.old).toEqual([{ start: 9, end: 11 }]);
    expect(d.new).toEqual([{ start: 9, end: 11 }]);
  });

  it('gives up on lines that share too little', () => {
    expect(wordDiff('completely different', 'nothing alike here at all')).toBeNull();
  });

  it('pairs removed and added lines within change blocks', () => {
    const p = pairChangedLines(['context', 'del', 'del', 'add', 'context', 'add']);
    expect(p.get(1)).toBe(3);
    expect(p.get(3)).toBe(1);
    expect(p.has(2)).toBe(false);
    expect(p.has(5)).toBe(false);
  });
});

describe('highlighter', () => {
  it('picks languages by extension and name', () => {
    expect(languageFor('cmd/main.go')).toBe('go');
    expect(languageFor('web/src/x.tsx')).toBe('tsx');
    expect(languageFor('Dockerfile')).toBe('dockerfile');
    expect(languageFor('build/ci.Dockerfile')).toBe('dockerfile');
    expect(languageFor('policy.hujson')).toBe('json');
    expect(languageFor('Makefile')).toBe('sh');
    expect(languageFor('go.mod')).toBe('go');
    expect(languageFor('README')).toBe('text');
    expect(languageFor('a.constructor')).toBe('text');
  });

  it('renders escaped text with change markers', () => {
    const line = 'x := "<a>"';
    expect(renderLine(line, [{ start: 5, end: 10 }], 'ins')).toBe('x := <ins>&quot;&lt;a&gt;&quot;</ins>');
    expect(renderLine('a b c', [{ start: 0, end: 1 }, { start: 4, end: 5 }], 'del')).toBe('<del>a</del> b <del>c</del>');
    expect(renderLine('<b>', null, null)).toBe('&lt;b&gt;');
  });
});

const hunk = (old_start: number, new_start: number, n: number, header = ''): DiffHunk => ({
  header,
  old_start,
  new_start,
  old_lines: n,
  new_lines: n,
  lines: Array.from({ length: n }, (_, i) => ({ type: 'context' as const, old_line: old_start + i, new_line: new_start + i, content: `l${new_start + i}` })),
});

describe('diff helpers', () => {
  it('lays out split rows pairing dels with adds', () => {
    const lines = renderHunkLines(
      [
        { type: 'context', old_line: 1, new_line: 1, content: 'a' },
        { type: 'del', old_line: 2, content: 'b = 1' },
        { type: 'del', old_line: 3, content: 'c' },
        { type: 'add', new_line: 2, content: 'b = 2' },
      ],
    );
    expect(lines[1].html).toBe('b = <del>1</del>');
    expect(lines[3].html).toBe('b = <ins>2</ins>');
    const rows = toSplitRows(lines);
    expect(rows).toHaveLength(3);
    expect(rows[1].left?.old_line).toBe(2);
    expect(rows[1].right?.new_line).toBe(2);
    expect(rows[2].left?.old_line).toBe(3);
    expect(rows[2].right).toBeUndefined();
  });

  it('finds context gaps and splices expanded lines, merging touching hunks', () => {
    const file: DiffFile = {
      path: 'a.go',
      status: 'modified',
      is_binary: false,
      is_truncated: false,
      additions: 0,
      deletions: 0,
      hunks: [hunk(5, 5, 3), hunk(20, 22, 3)],
    };
    const gaps = contextGaps(file);
    expect(gaps).toEqual([
      { before: 0, start: 1, end: 4, offset: 0 },
      { before: 1, start: 8, end: 21, offset: 2 },
      { before: 2, start: 25, end: null, offset: 2 },
    ]);
    expect(expandRange(gaps[1], 'up')).toEqual({ start: 8, end: 21 });
    expect(expandRange(gaps[1], 'down')).toEqual({ start: 8, end: 21 });
    expect(expandRange(gaps[2], 'down')).toEqual({ start: 25, end: 44 });

    const fetched = Array.from({ length: 14 }, (_, i) => ({ line: 8 + i, content: `l${8 + i}` }));
    const merged = spliceContext(file.hunks!, gaps[1], contextLines(fetched, gaps[1].offset));
    expect(merged).toHaveLength(1);
    expect(merged[0].lines).toHaveLength(20);
    expect(merged[0].lines[3]).toEqual({ type: 'context', new_line: 8, old_line: 6, content: 'l8' });
    expect(contextGaps({ ...file, hunks: merged }, true)).toEqual([{ before: 0, start: 1, end: 4, offset: 0 }]);

    const top = spliceContext(file.hunks!, gaps[0], contextLines([{ line: 3, content: 'x' }, { line: 4, content: 'y' }], 0));
    expect(top[0].new_start).toBe(3);
    expect(top[0].lines[0].new_line).toBe(3);
  });

  it('has no gaps for added or deleted files', () => {
    const f: DiffFile = { path: 'n', status: 'added', is_binary: false, is_truncated: false, additions: 1, deletions: 0, hunks: [hunk(0, 1, 1)] };
    expect(contextGaps(f)).toEqual([]);
  });

  it('builds a compressed, dirs-first file tree', () => {
    const f = (path: string): DiffFile => ({ path, status: 'modified', is_binary: false, is_truncated: false, additions: 1, deletions: 0 });
    const tree = buildFileTree([f('README.md'), f('internal/app/x.go'), f('internal/app/y.go'), f('web/src/a.ts')]);
    expect(tree.map((n) => n.name)).toEqual(['internal/app', 'web/src', 'README.md']);
    expect(treeOrder(tree).map((x) => x.path)).toEqual(['internal/app/x.go', 'internal/app/y.go', 'web/src/a.ts', 'README.md']);
  });

  it('keys viewed state by repo, PR and head commit', () => {
    expect(viewedKey('org/r', 3, 'abc')).toBe('combine:viewed:org/r:3:abc');
  });
});

describe('code browser', () => {
  it('knows the folders above a path', () => {
    expect(foldersAbove('a/b/c.go')).toEqual(['a', 'a/b']);
    expect(foldersAbove('c.go')).toEqual([]);
  });
  it('splits a file into lines', () => {
    expect(toLines('a\r\nb\n')).toEqual(['a', 'b']);
    expect(toLines('a\n\n')).toEqual(['a', '']);
    expect(toLines('')).toEqual([]);
  });
  it('prefers the Markdown README, and lists folders first', () => {
    const entry = (name: string, kind: 'file' | 'folder' = 'file') => ({ name, path: name, kind });
    expect(findReadme([entry('README'), entry('readme.md')])?.name).toBe('readme.md');
    expect(findReadme([entry('README.md', 'folder')])).toBeUndefined();
    expect(sortEntries([entry('b_test'), entry('b.go'), entry('A'), entry('z', 'folder')]).map((e) => e.name)).toEqual(['z', 'A', 'b.go', 'b_test']);
  });
  it('opens a repository on Code', () => {
    expect(repoTab({})).toBe('code');
    expect(repoTab({ tab: 'nope' })).toBe('code');
    expect(repoTab({ tab: 'refs' })).toBe('refs');
  });
});
