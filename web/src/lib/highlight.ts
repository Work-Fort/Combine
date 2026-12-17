// SPDX-License-Identifier: Apache-2.0
// A small client-side syntax highlighter: no grammar downloads, no network.
// It tokenizes one line at a time (carrying block-comment state across lines)
// into spans styled with the --void-color-syntax-* tokens, and merges the
// word-diff ranges in as native <ins>/<del>.
import type { Range } from './worddiff';

export type TokenClass = 'keyword' | 'string' | 'comment' | 'number' | 'function' | 'type' | 'operator' | 'punctuation';

export interface Token {
  start: number;
  end: number;
  cls: TokenClass;
}

interface Lang {
  keywords: Set<string>;
  types?: Set<string>;
  lineComment?: string[];
  block?: [string, string];
  quotes: string[];
  /** Capitalized identifiers are types (Go, TS, Rust, Java...). */
  capitalTypes?: boolean;
}

export interface HighlightState {
  inBlock: boolean;
}

const words = (s: string) => new Set(s.split(/\s+/).filter(Boolean));

const C_LIKE_OPS = true;

const LANGS: Record<string, Lang> = {
  go: {
    keywords: words('break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota'),
    types: words('bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr any'),
    lineComment: ['//'],
    block: ['/*', '*/'],
    quotes: ['"', "'", '`'],
    capitalTypes: true,
  },
  ts: {
    keywords: words('abstract as async await break case catch class const continue debugger default delete do else enum export extends false finally for from function get if implements import in instanceof interface let new null of private protected public readonly return set static super switch this throw true try type typeof undefined var void while with yield satisfies keyof declare namespace module'),
    types: words('string number boolean any unknown never object symbol bigint void'),
    lineComment: ['//'],
    block: ['/*', '*/'],
    quotes: ['"', "'", '`'],
    capitalTypes: true,
  },
  py: {
    keywords: words('and as assert async await break class continue def del elif else except False finally for from global if import in is lambda None nonlocal not or pass raise return True try while with yield match case self'),
    types: words('int float str bool list dict set tuple bytes object'),
    lineComment: ['#'],
    quotes: ['"', "'"],
    capitalTypes: true,
  },
  rust: {
    keywords: words('as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while'),
    types: words('i8 i16 i32 i64 i128 isize u8 u16 u32 u64 u128 usize f32 f64 bool char str String Vec Option Result Box'),
    lineComment: ['//'],
    block: ['/*', '*/'],
    quotes: ['"'],
    capitalTypes: true,
  },
  java: {
    keywords: words('abstract assert break case catch class const continue default do else enum extends final finally for goto if implements import instanceof interface native new package private protected public return static strictfp super switch synchronized this throw throws transient try volatile while true false null var val fun when object override suspend'),
    types: words('boolean byte char double float int long short void String'),
    lineComment: ['//'],
    block: ['/*', '*/'],
    quotes: ['"', "'"],
    capitalTypes: true,
  },
  c: {
    keywords: words('auto break case const continue default do else enum extern for goto if inline register restrict return sizeof static struct switch typedef union volatile while class namespace template typename public private protected virtual override new delete this true false nullptr using'),
    types: words('char double float int long short signed unsigned void bool size_t uint8_t uint16_t uint32_t uint64_t int8_t int16_t int32_t int64_t'),
    lineComment: ['//'],
    block: ['/*', '*/'],
    quotes: ['"', "'"],
  },
  sh: {
    keywords: words('if then else elif fi for while until do done case esac in function return local export readonly set unset shift exit source alias echo'),
    lineComment: ['#'],
    quotes: ['"', "'"],
  },
  yaml: { keywords: words('true false null yes no on off'), lineComment: ['#'], quotes: ['"', "'"] },
  toml: { keywords: words('true false'), lineComment: ['#'], quotes: ['"', "'"] },
  json: { keywords: words('true false null'), quotes: ['"'] },
  css: { keywords: words('important media supports import layer keyframes from to'), block: ['/*', '*/'], quotes: ['"', "'"] },
  sql: {
    keywords: words('select from where insert into values update set delete create table alter drop index primary key foreign references not null default unique and or on join left right inner outer group by order having limit offset as begin commit rollback if exists constraint check returning SELECT FROM WHERE INSERT INTO VALUES UPDATE SET DELETE CREATE TABLE ALTER DROP INDEX PRIMARY KEY FOREIGN REFERENCES NOT NULL DEFAULT UNIQUE AND OR ON JOIN LEFT RIGHT INNER OUTER GROUP BY ORDER HAVING LIMIT OFFSET AS BEGIN COMMIT ROLLBACK IF EXISTS CONSTRAINT CHECK RETURNING'),
    types: words('integer int bigint text varchar boolean timestamp timestamptz serial bigserial jsonb blob real INTEGER INT BIGINT TEXT VARCHAR BOOLEAN TIMESTAMP TIMESTAMPTZ SERIAL BIGSERIAL JSONB BLOB REAL'),
    lineComment: ['--'],
    block: ['/*', '*/'],
    quotes: ["'", '"'],
  },
  proto: {
    keywords: words('syntax package import option message enum service rpc returns repeated optional oneof map reserved true false stream'),
    types: words('string bool bytes int32 int64 uint32 uint64 sint32 sint64 fixed32 fixed64 double float'),
    lineComment: ['//'],
    block: ['/*', '*/'],
    quotes: ['"', "'"],
    capitalTypes: true,
  },
  docker: {
    keywords: words('FROM AS RUN CMD LABEL EXPOSE ENV ADD COPY ENTRYPOINT VOLUME USER WORKDIR ARG ONBUILD STOPSIGNAL HEALTHCHECK SHELL'),
    lineComment: ['#'],
    quotes: ['"', "'"],
  },
  html: { keywords: words(''), block: ['<!--', '-->'], quotes: ['"', "'"] },
};

const EXT: Record<string, string> = {
  go: 'go',
  ts: 'ts', tsx: 'ts', js: 'ts', jsx: 'ts', mjs: 'ts', cjs: 'ts', mts: 'ts', cts: 'ts',
  py: 'py', pyi: 'py',
  rs: 'rust',
  java: 'java', kt: 'java', kts: 'java', scala: 'java', cs: 'java', swift: 'java', dart: 'java',
  c: 'c', h: 'c', cc: 'c', cpp: 'c', cxx: 'c', hpp: 'c', hh: 'c', m: 'c',
  sh: 'sh', bash: 'sh', zsh: 'sh', fish: 'sh',
  yaml: 'yaml', yml: 'yaml',
  toml: 'toml', ini: 'toml', cfg: 'toml', conf: 'toml', hujson: 'json',
  json: 'json', jsonc: 'json', json5: 'json',
  css: 'css', scss: 'css', less: 'css',
  sql: 'sql',
  proto: 'proto',
  html: 'html', htm: 'html', xml: 'html', svg: 'html', vue: 'html', svelte: 'html',
};

/** Picks a language from a file path; null for plain text. */
export function languageFor(path: string): string | null {
  const base = path.split('/').pop() ?? path;
  const lower = base.toLowerCase();
  if (lower === 'dockerfile' || lower.endsWith('.dockerfile') || lower.startsWith('dockerfile.')) return 'docker';
  if (lower === 'makefile' || lower === '.bashrc' || lower === '.profile' || lower.endsWith('.env')) return 'sh';
  if (lower === 'go.mod' || lower === 'go.sum') return 'go';
  const dot = lower.lastIndexOf('.');
  if (dot < 0) return null;
  return EXT[lower.slice(dot + 1)] ?? null;
}

const OPERATORS = '+-*/%=<>!&|^~?:';
const PUNCT = '()[]{},;.@#\\$';

/** Tokenizes one line, updating `state` for block comments spanning lines. */
export function tokenize(line: string, lang: string | null, state: HighlightState = { inBlock: false }): Token[] {
  const L = lang ? LANGS[lang] : undefined;
  if (!L) return [];
  const out: Token[] = [];
  let i = 0;
  const n = line.length;

  if (state.inBlock && L.block) {
    const close = line.indexOf(L.block[1]);
    if (close < 0) {
      if (n > 0) out.push({ start: 0, end: n, cls: 'comment' });
      return out;
    }
    i = close + L.block[1].length;
    out.push({ start: 0, end: i, cls: 'comment' });
    state.inBlock = false;
  }

  while (i < n) {
    const ch = line[i];
    const rest = line.startsWith.bind(line);
    // Comments.
    if (L.lineComment?.some((c) => rest(c, i))) {
      // A '#' inside shell words like $# or a#b is not a comment.
      if (!(line[i] === '#' && i > 0 && /[\w$]/.test(line[i - 1]))) {
        out.push({ start: i, end: n, cls: 'comment' });
        break;
      }
    }
    if (L.block && rest(L.block[0], i)) {
      const close = line.indexOf(L.block[1], i + L.block[0].length);
      if (close < 0) {
        out.push({ start: i, end: n, cls: 'comment' });
        state.inBlock = true;
        break;
      }
      const end = close + L.block[1].length;
      out.push({ start: i, end, cls: 'comment' });
      i = end;
      continue;
    }
    // Strings.
    if (L.quotes.includes(ch)) {
      let j = i + 1;
      while (j < n && line[j] !== ch) {
        if (line[j] === '\\' && ch !== '`') j++;
        j++;
      }
      const end = Math.min(n, j + 1);
      // YAML/TOML keys in quotes are still strings; JSON keys too.
      out.push({ start: i, end, cls: 'string' });
      i = end;
      continue;
    }
    // Numbers.
    if (/[0-9]/.test(ch) && !(i > 0 && /[\w$]/.test(line[i - 1]))) {
      const m = /^(0[xX][0-9a-fA-F_]+|0[bB][01_]+|0[oO][0-7_]+|\d[\d_]*(\.\d[\d_]*)?([eE][+-]?\d+)?[a-zA-Z]*)/.exec(line.slice(i));
      const len = m ? m[0].length : 1;
      out.push({ start: i, end: i + len, cls: 'number' });
      i += len;
      continue;
    }
    // Identifiers.
    if (/[A-Za-z_$]/.test(ch)) {
      let j = i + 1;
      while (j < n && /[\w$-]/.test(line[j]) && !(line[j] === '-' && lang !== 'css' && lang !== 'yaml' && lang !== 'html')) j++;
      const word = line.slice(i, j);
      let k = j;
      while (k < n && line[k] === ' ') k++;
      let cls: TokenClass | null = null;
      if (L.keywords.has(word)) cls = 'keyword';
      else if (L.types?.has(word)) cls = 'type';
      else if (line[k] === '(') cls = 'function';
      else if (L.capitalTypes && /^[A-Z][a-z0-9]/.test(word)) cls = 'type';
      if (cls) out.push({ start: i, end: j, cls });
      i = j;
      continue;
    }
    if (C_LIKE_OPS && OPERATORS.includes(ch)) {
      let j = i + 1;
      while (j < n && OPERATORS.includes(line[j])) j++;
      out.push({ start: i, end: j, cls: 'operator' });
      i = j;
      continue;
    }
    if (PUNCT.includes(ch)) {
      out.push({ start: i, end: i + 1, cls: 'punctuation' });
      i++;
      continue;
    }
    i++;
  }
  return out;
}

export function escapeHTML(s: string): string {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

/**
 * Renders a line as HTML: syntax spans (`<span class="tok-keyword">`) with
 * the changed ranges wrapped in `<ins>` (added line) or `<del>` (removed
 * line). Everything is escaped.
 */
export function renderLine(text: string, tokens: Token[], changed: Range[] | null | undefined, mark: 'ins' | 'del' | null): string {
  if (!tokens.length && (!changed || !changed.length || !mark)) return escapeHTML(text);
  const cuts = new Set<number>([0, text.length]);
  for (const t of tokens) {
    cuts.add(t.start);
    cuts.add(t.end);
  }
  const ranges = mark ? (changed ?? []) : [];
  for (const r of ranges) {
    cuts.add(r.start);
    cuts.add(r.end);
  }
  const points = [...cuts].filter((p) => p >= 0 && p <= text.length).sort((a, b) => a - b);
  let html = '';
  let open = false;
  let ti = 0;
  let ri = 0;
  for (let p = 0; p < points.length - 1; p++) {
    const a = points[p];
    const b = points[p + 1];
    if (a === b) continue;
    while (ti < tokens.length && tokens[ti].end <= a) ti++;
    while (ri < ranges.length && ranges[ri].end <= a) ri++;
    const tok = ti < tokens.length && tokens[ti].start <= a ? tokens[ti] : null;
    const inChange = ri < ranges.length && ranges[ri].start <= a;
    if (inChange && !open) {
      html += `<${mark}>`;
      open = true;
    } else if (!inChange && open) {
      html += `</${mark}>`;
      open = false;
    }
    const seg = escapeHTML(text.slice(a, b));
    html += tok ? `<span class="tok-${tok.cls}">${seg}</span>` : seg;
  }
  if (open) html += `</${mark}>`;
  return html;
}
