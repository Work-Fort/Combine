// SPDX-License-Identifier: Apache-2.0
// A small Markdown parser for descriptions and comments. It gives a tree, not
// HTML: components/markdown.tsx makes elements of it, so whatever is not
// Markdown (raw HTML too) stays text.

export type Inline =
  | { type: 'text'; text: string }
  | { type: 'code'; text: string }
  | { type: 'break' }
  | { type: 'strong' | 'em' | 'del'; children: Inline[] }
  | { type: 'link'; href: string; children: Inline[] };

export type Block =
  | { type: 'paragraph'; children: Inline[] }
  | { type: 'heading'; level: number; children: Inline[] }
  | { type: 'code'; text: string }
  | { type: 'quote'; children: Block[] }
  | { type: 'list'; ordered: boolean; start: number; loose: boolean; items: Block[][] }
  | { type: 'rule' };

/** Deeper nesting than this stays text. */
const MAX_DEPTH = 12;

/** The URL of a link that may be followed: absolute, and http or https. */
export function safeURL(raw: string): string | undefined {
  if (!/^https?:\/\//i.test(raw)) return undefined;
  try {
    const u = new URL(raw);
    return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : undefined;
  } catch {
    return undefined;
  }
}

// The alternatives have bounded lengths, so that a long text without an end
// marker can't make parsing slow.
const INLINE = new RegExp(
  [
    /\\(?<escaped>[!-/:-@[-`{-~])/,
    /(?<!`)(?<ticks>`{1,8})(?!`)(?<code>[^]{1,2000}?)(?<!`)\k<ticks>(?!`)/,
    /!?\[(?<label>(?:\\[^]|[^[\]\\]){0,500})\]\(<?(?<href>(?:[^\s()<>]|\([^\s()<>]{0,200}\)){1,2000})>?(?:\s{1,9}"[^"]{0,300}")?\)/,
    /<(?<auto>https?:\/\/[^\s<>]{1,2000})>/,
    /(?<![A-Za-z0-9])(?<bare>https?:\/\/[^\s<>`]{1,2000})/,
    /\*\*(?!\s)(?<strong>(?:`[^`]{0,300}`|[^`]){1,1000}?)(?<!\s)\*\*(?!\*)/,
    /(?<!\w)__(?!\s)(?<strong2>(?:`[^`]{0,300}`|[^`]){1,1000}?)(?<!\s)__(?!\w)/,
    /~~(?!\s)(?<del>(?:`[^`]{0,300}`|[^`]){1,1000}?)(?<!\s)~~/,
    /\*(?![\s*])(?<em>(?:`[^`]{0,300}`|\*\*[^*]{1,300}\*\*|[^*`]){1,1000}?)(?<!\s)\*(?!\*)/,
    /(?<!\w)_(?![\s_])(?<em2>(?:`[^`]{0,300}`|[^`]){1,1000}?)(?<!\s)_(?!\w)/,
    /(?<br> *\n)/,
  ]
    .map((r) => r.source)
    .join('|'),
  'gi',
);

/** Splits what ends a sentence, or closes a bracket around the URL, off a bare URL. */
function trimURL(url: string): string {
  let end = url.length;
  for (; end > 0; end--) {
    const c = url[end - 1];
    if (/[.,;:!?'"*_~\]]/.test(c)) continue;
    if (c === ')' && !url.slice(0, end).includes('(')) continue;
    break;
  }
  return url.slice(0, end);
}

export function parseInline(src: string, depth = 0): Inline[] {
  const out: Inline[] = [];
  const text = (s: string) => {
    if (!s) return;
    const last = out.at(-1);
    if (last?.type === 'text') last.text += s;
    else out.push({ type: 'text', text: s });
  };
  if (depth > MAX_DEPTH) {
    text(src);
    return out;
  }
  const nested = (s: string) => parseInline(s, depth + 1);
  let at = 0;
  const re = new RegExp(INLINE);
  for (let m = re.exec(src); m; m = re.exec(src)) {
    text(src.slice(at, m.index));
    at = m.index + m[0].length;
    const g = m.groups!;
    const strong = g.strong ?? g.strong2;
    const em = g.em ?? g.em2;
    if (g.escaped !== undefined) text(g.escaped);
    else if (g.code !== undefined) {
      const code = g.code.replace(/\n/g, ' ');
      out.push({ type: 'code', text: /^ .*\S.* $/.test(code) ? code.slice(1, -1) : code });
    } else if (g.href !== undefined) {
      const href = safeURL(g.href);
      if (href) out.push({ type: 'link', href, children: g.label ? nested(g.label).flatMap((c) => (c.type === 'link' ? c.children : [c])) : [{ type: 'text', text: g.href }] });
      else text(m[0]);
    } else if (g.auto !== undefined || g.bare !== undefined) {
      const url = g.auto ?? trimURL(g.bare);
      const href = safeURL(url);
      if (href) out.push({ type: 'link', href, children: [{ type: 'text', text: url }] });
      else text(m[0]);
      if (href && g.bare !== undefined) re.lastIndex = at = m.index + url.length;
    } else if (strong !== undefined) out.push({ type: 'strong', children: nested(strong) });
    else if (g.del !== undefined) out.push({ type: 'del', children: nested(g.del) });
    else if (em !== undefined) out.push({ type: 'em', children: nested(em) });
    else out.push({ type: 'break' });
  }
  text(src.slice(at));
  return out;
}

const FENCE = /^ {0,3}(`{3,}|~{3,})([^`]*)$/;
const HEADING = /^ {0,3}(#{1,6})(?:[ \t]+(.*))?$/;
const RULE = /^ {0,3}(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$/;
const QUOTE = /^ {0,3}> ?/;
const ITEM = /^( *)([-*+]|(\d{1,9})[.)])(?: +(.*))?$/;

const indentOf = (line: string) => line.length - line.trimStart().length;

/** Whether a line ends the paragraph before it. */
function interrupts(line: string): boolean {
  if (FENCE.test(line) || HEADING.test(line) || RULE.test(line) || QUOTE.test(line)) return true;
  const item = ITEM.exec(line);
  // "2026. " at the start of a wrapped line is not a list.
  return !!item && !!item[4] && (item[3] === undefined || item[3] === '1');
}

export function parseMarkdown(src: string): Block[] {
  return parseBlocks(src.replace(/\r\n?/g, '\n').replace(/\t/g, '    ').split('\n'), 0);
}

function parseBlocks(lines: string[], depth: number): Block[] {
  if (depth > MAX_DEPTH) return [{ type: 'paragraph', children: [{ type: 'text', text: lines.join('\n') }] }];
  const out: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) {
      i++;
      continue;
    }

    const fence = FENCE.exec(line);
    if (fence) {
      const indent = indentOf(line);
      const body: string[] = [];
      for (i++; i < lines.length; i++) {
        const end = lines[i].trim();
        if (end.length >= fence[1].length && end === fence[1][0].repeat(end.length)) break;
        body.push(lines[i].slice(Math.min(indent, indentOf(lines[i]))));
      }
      i++;
      out.push({ type: 'code', text: body.join('\n') });
      continue;
    }

    const heading = HEADING.exec(line);
    if (heading) {
      const title = (heading[2] ?? '').trim().replace(/(?<![^ ])#+$/, '').trim();
      out.push({ type: 'heading', level: heading[1].length, children: parseInline(title) });
      i++;
      continue;
    }

    if (RULE.test(line)) {
      out.push({ type: 'rule' });
      i++;
      continue;
    }

    if (QUOTE.test(line)) {
      const body: string[] = [];
      for (; i < lines.length && lines[i].trim() && (QUOTE.test(lines[i]) || !interrupts(lines[i])); i++) body.push(lines[i].replace(QUOTE, ''));
      out.push({ type: 'quote', children: parseBlocks(body, depth + 1) });
      continue;
    }

    if (ITEM.test(line)) {
      const { list, next } = parseList(lines, i, depth);
      out.push(list);
      i = next;
      continue;
    }

    const body = [line.trim()];
    for (i++; i < lines.length && lines[i].trim() && !interrupts(lines[i]); i++) body.push(lines[i].trim());
    out.push({ type: 'paragraph', children: parseInline(body.join('\n')) });
  }
  return out;
}

function parseList(lines: string[], from: number, depth: number): { list: Block; next: number } {
  const first = ITEM.exec(lines[from])!;
  const base = first[1].length;
  const ordered = first[3] !== undefined;
  const items: string[][] = [];
  let content = 0;
  let loose = false;
  let blank = false;
  let i = from;
  for (; i < lines.length; i++) {
    const line = lines[i];
    if (!line.trim()) {
      blank = true;
      items.at(-1)?.push('');
      continue;
    }
    const indent = indentOf(line);
    const item = ITEM.exec(line);
    // A list two spaces in is nested, also below "1. ".
    const inside = items.length > 0 && (indent >= content || (!!item && indent >= base + 2));
    if (inside) {
      if (blank) loose = true;
      items.at(-1)!.push(line.slice(Math.min(indent, content)));
    } else if (item && !RULE.test(line) && (item[3] !== undefined) === ordered) {
      if (blank) loose = true;
      content = indent + item[2].length + 1;
      items.push([item[4] ?? '']);
    } else if (blank || interrupts(line)) break;
    else items.at(-1)!.push(line.trim());
    blank = false;
  }
  return {
    list: { type: 'list', ordered, start: ordered ? Number(first[3]) : 1, loose, items: items.map((l) => parseBlocks(l, depth + 1)) },
    next: i,
  };
}
