// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { parseInline, parseMarkdown, safeURL, type Block, type Inline } from '../src/lib/markdown';

/** A tree in short form, to compare. */
const inl = (nodes: Inline[]): string =>
  nodes
    .map((n) => {
      if (n.type === 'text') return n.text;
      if (n.type === 'break') return '|';
      if (n.type === 'code') return `code(${n.text})`;
      if (n.type === 'link') return `link(${n.href} ${inl(n.children)})`;
      return `${n.type}(${inl(n.children)})`;
    })
    .join('');
const blk = (nodes: Block[]): string =>
  nodes
    .map((b) => {
      switch (b.type) {
        case 'paragraph':
          return `p(${inl(b.children)})`;
        case 'heading':
          return `h${b.level}(${inl(b.children)})`;
        case 'code':
          return `pre(${b.text})`;
        case 'quote':
          return `quote(${blk(b.children)})`;
        case 'rule':
          return 'hr';
        case 'list':
          return `${b.ordered ? `ol${b.start}` : 'ul'}[${b.items.map(blk).join(', ')}]`;
      }
    })
    .join(' ');
const md = (s: string) => blk(parseMarkdown(s));

describe('parseMarkdown', () => {
  it.each([
    ['Intro.\n\n- a\n- b', 'p(Intro.) ul[p(a), p(b)]'],
    ['Intro:\n- a\n* b', 'p(Intro:) ul[p(a), p(b)]'],
    ['3. a\n4. b', 'ol3[p(a), p(b)]'],
    ['1. a\n  - x\n  - y\n2. b', 'ol1[p(a) ul[p(x), p(y)], p(b)]'],
    ['- a\n  ```\n  - code\n  ```\n- b', 'ul[p(a) pre(- code), p(b)]'],
    ['- a\nwraps\n\ntext', 'ul[p(a|wraps)] p(text)'],
    ['Released in\n2026. Fine', 'p(Released in|2026. Fine)'],
    ['# One #\n### C#', 'h1(One) h3(C#)'],
    ['#7 is not a heading', 'p(#7 is not a heading)'],
    ['```go\na\n\n  b\n```\nc', 'pre(a\n\n  b) p(c)'],
    ['```\nopen', 'pre(open)'],
    ['> a\n> - b\n\n---', 'quote(p(a) ul[p(b)]) hr'],
    ['a\r\nb', 'p(a|b)'],
    ['', ''],
    ['<b>x</b>', 'p(<b>x</b>)'],
  ])('%j', (src, want) => expect(md(src)).toBe(want));
});

describe('parseInline', () => {
  it.each([
    ['**a *b*** and _c_', 'strong(a em(b)) and em(c)'],
    ['snake_case_name and 2 * 3 * 4', 'snake_case_name and 2 * 3 * 4'],
    ['__init__ ~~old~~', 'strong(init) del(old)'],
    ['`**x**` ``a`b``', 'code(**x**) code(a`b)'],
    ['\\*x\\*', '*x*'],
    ['[a `b`](https://x.test/p_(1)?q=1)', 'link(https://x.test/p_(1)?q=1 a code(b))'],
    ['see https://x.test/a, or (https://x.test/b).', 'see link(https://x.test/a https://x.test/a), or (link(https://x.test/b https://x.test/b)).'],
    ['[x](javascript:alert(1)) [y](/rel) [z](data:text/html,1)', '[x](javascript:alert(1)) [y](/rel) [z](data:text/html,1)'],
    ['[https://a.test](https://b.test)', 'link(https://b.test/ https://a.test)'],
  ])('%j', (src, want) => expect(inl(parseInline(src))).toBe(want));

  it('stays fast on markers without an end', () => {
    const start = performance.now();
    for (const s of ['*a', '**a', '`', '[', '[a](', '_a ', '~~a', '> ', '- ', '*a`']) parseMarkdown(s.repeat(5000));
    expect(performance.now() - start).toBeLessThan(5000);
  });
});

describe('safeURL', () => {
  it.each(['javascript:alert(1)', 'JaVaScRiPt:alert(1)', '//x.test', 'data:text/html,x', 'http://', 'ftp://x.test'])('refuses %j', (u) =>
    expect(safeURL(u)).toBeUndefined(),
  );
  it('takes http and https', () => {
    expect(safeURL('HTTPS://x.test/a')).toBe('https://x.test/a');
    expect(safeURL('http://x.test/a')).toBe('http://x.test/a');
  });
});
