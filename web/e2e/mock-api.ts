// SPDX-License-Identifier: Apache-2.0
// A stateful in-memory Combine API for Playwright (page.route). It serves the
// same JSON shapes as internal/infra/httpapi.
import type { Page, Route } from '@playwright/test';
import { answerCode } from './mock-code';
import type { DiffFile, DiffHunk, DiffLine, Review, StructuredDiff } from '../src/types';

declare const Buffer: { from: (text: string, encoding: 'latin1') => never };

const HEAD = 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678';
const BASE = '0f1e2d3c4b5a69788796a5b4c3d2e1f001234567';
const MB = '9988776655443322110000aabbccddeeff001122';

/** The new side of internal/infra/httpapi/health.go (served by /blobs/lines). */
export const HEALTH_GO: string[] = [
  'package web',
  '',
  'import (',
  '\t"crypto/sha256"',
  '\t"encoding/hex"',
  '\t"io/fs"',
  '\t"net/http"',
  '\t"strings"',
  ')',
  '',
  '// uiManifest is the service discovery manifest returned by GET /ui/health.',
  'const (',
  '\tuiName    = "combine"',
  '\tuiLabel   = "Combine"',
  '\tuiRoute   = "/combine"',
  '\tuiDisplay = "menu"',
  ')',
  '',
  'func handleHealth(w http.ResponseWriter, r *http.Request) {',
  '\tstore := domain.StoreFromContext(r.Context())',
  '\tstatus := "healthy"',
  '\tcode := http.StatusOK',
  '',
  '\tif store == nil || store.Ping(r.Context()) != nil {',
  '\t\tstatus = "unhealthy"',
  '\t\tcode = http.StatusServiceUnavailable',
  '\t}',
  '',
  '\twriteJSON(w, code, map[string]string{"status": status})',
  '}',
  '',
  '/* registerUIRoutes mounts GET /ui/health and the static UI at /ui/*.',
  '   Without remoteEntry.js the health check answers 503. */',
  'func registerUIRoutes(router *mux.Router, fsys fs.FS, ver string) {',
  '\thasRemoteEntry := uiFileExists(fsys, "remoteEntry.js")',
  '\tver = strings.TrimSpace(ver)',
  '\tif ver == "" {',
  '\t\tver = "dev"',
  '\t}',
  '\tstatus, code := "unavailable", http.StatusServiceUnavailable',
  '\tif hasRemoteEntry {',
  '\t\tstatus, code = "ok", http.StatusOK',
  '\t}',
  '\t_ = status',
  '\t_ = code',
  '}',
  '',
  'func computeUIHash(fsys fs.FS) string {',
  '\th := sha256.New()',
  '\t_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {',
  '\t\tif err != nil || d.IsDir() {',
  '\t\t\treturn nil',
  '\t\t}',
  '\t\treturn nil',
  '\t})',
  '\treturn hex.EncodeToString(h.Sum(nil))[:16]',
  '}',
  '',
  'func uiFileExists(fsys fs.FS, name string) bool {',
  '\tf, err := fsys.Open(name)',
  '\tif err != nil {',
  '\t\treturn false',
  '\t}',
  '\t_ = f.Close()',
  '\treturn true',
  '}',
];

type Op = ['c' | 'a', number] | ['d', string];

function hunk(head: string[], oldStart: number, newStart: number, ops: Op[], fn = ''): DiffHunk {
  let o = oldStart;
  let n = newStart;
  const lines: DiffLine[] = ops.map((op) => {
    if (op[0] === 'd') return { type: 'del', old_line: o++, content: op[1] };
    if (op[0] === 'a') return { type: 'add', new_line: n++, content: head[op[1] - 1] };
    return { type: 'context', old_line: o++, new_line: n++, content: head[op[1] - 1] };
  });
  const oldLines = lines.filter((l) => l.type !== 'add').length;
  const newLines = lines.filter((l) => l.type !== 'del').length;
  return {
    header: `@@ -${oldStart},${oldLines} +${newStart},${newLines} @@${fn ? ` ${fn}` : ''}`,
    old_start: oldStart,
    old_lines: oldLines,
    new_start: newStart,
    new_lines: newLines,
    lines,
  };
}

const ROUTES_TS = [
  "// SPDX-License-Identifier: Apache-2.0",
  "export type Route = { kind: 'home' } | { kind: 'repo'; repo: string };",
  '',
  '/** Parses a Combine path. */',
  'export function parse(path: string): Route | null {',
  "  if (!path.startsWith('/combine')) return null;",
  "  const rest = path.slice('/combine/repos/'.length);",
  "  return rest ? { kind: 'repo', repo: decodeURIComponent(rest) } : { kind: 'home' };",
  '}',
  '',
  'export const MAX_SEGMENTS = 16;',
];

export function prDiff(): StructuredDiff {
  const health: DiffFile = {
    path: 'internal/infra/httpapi/health.go',
    status: 'modified',
    is_binary: false,
    is_truncated: false,
    additions: 8,
    deletions: 4,
    old_sha: BASE,
    new_sha: HEAD,
    hunks: [
      hunk(
        HEALTH_GO,
        10,
        10,
        [
          ['c', 10],
          ['d', '// uiManifest is Combine\'s headless service manifest.'],
          ['a', 11],
          ['c', 12],
          ['d', '\tuiName    = "combine-headless"'],
          ['d', '\tuiStatus  = 267'],
          ['a', 13],
          ['a', 14],
          ['a', 15],
          ['a', 16],
          ['c', 17],
          ['c', 18],
          ['c', 19],
        ],
        'package web',
      ),
      hunk(
        HEALTH_GO,
        29,
        31,
        [
          ['c', 31],
          ['a', 32],
          ['a', 33],
          ['c', 34],
          ['c', 35],
          ['d', '\tver = ver'],
          ['a', 36],
          ['c', 37],
          ['c', 38],
          ['c', 39],
        ],
        'func handleHealth(w http.ResponseWriter, r *http.Request) {',
      ),
    ],
  };
  const routes: DiffFile = {
    path: 'web/src/lib/routes.ts',
    status: 'added',
    is_binary: false,
    is_truncated: false,
    additions: ROUTES_TS.length,
    deletions: 0,
    hunks: [
      {
        header: `@@ -0,0 +1,${ROUTES_TS.length} @@`,
        old_start: 0,
        old_lines: 0,
        new_start: 1,
        new_lines: ROUTES_TS.length,
        lines: ROUTES_TS.map((content, i) => ({ type: 'add' as const, new_line: i + 1, content })),
      },
    ],
  };
  const deleted: DiffFile = {
    path: 'docs/headless-ui.md',
    status: 'deleted',
    is_binary: false,
    is_truncated: false,
    additions: 0,
    deletions: 3,
    hunks: [
      {
        header: '@@ -1,3 +0,0 @@',
        old_start: 1,
        old_lines: 3,
        new_start: 0,
        new_lines: 0,
        lines: [
          { type: 'del', old_line: 1, content: '# Headless UI' },
          { type: 'del', old_line: 2, content: '' },
          { type: 'del', old_line: 3, content: 'Combine answers 267 on /ui/health.' },
        ],
      },
    ],
  };
  const renamed: DiffFile = {
    path: 'internal/app/backend/forge_ci.go',
    old_path: 'internal/app/forge_ci.go',
    status: 'renamed',
    is_binary: false,
    is_truncated: false,
    additions: 0,
    deletions: 0,
    hunks: [],
  };
  const binary: DiffFile = {
    path: 'web/public/combine-logo.png',
    status: 'added',
    is_binary: true,
    is_truncated: false,
    additions: 0,
    deletions: 0,
  };
  const truncated: DiffFile = {
    path: 'internal/domain/zz_generated.go',
    status: 'modified',
    is_binary: false,
    is_truncated: true,
    additions: 4200,
    deletions: 3900,
  };
  return {
    base_sha: BASE,
    head_sha: HEAD,
    merge_base_sha: MB,
    truncated: true,
    total_files: 7,
    files: [health, routes, deleted, renamed, binary, truncated],
  };
}

export function fullGenerated(): StructuredDiff {
  return {
    base_sha: BASE,
    head_sha: HEAD,
    truncated: false,
    total_files: 1,
    files: [
      {
        path: 'internal/domain/zz_generated.go',
        status: 'modified',
        is_binary: false,
        is_truncated: false,
        additions: 1,
        deletions: 1,
        hunks: [
          {
            header: '@@ -1,3 +1,3 @@',
            old_start: 1,
            old_lines: 3,
            new_start: 1,
            new_lines: 3,
            lines: [
              { type: 'context', old_line: 1, new_line: 1, content: '// Code generated by stringer. DO NOT EDIT.' },
              { type: 'del', old_line: 2, content: 'const _Kind_name = "AddedModified"' },
              { type: 'add', new_line: 2, content: 'const _Kind_name = "AddedModifiedRenamed"' },
              { type: 'context', old_line: 3, new_line: 3, content: '' },
            ],
          },
        ],
      },
    ],
  };
}

const now = Date.parse('2026-12-17T20:00:00Z');
const ago = (h: number) => new Date(now - h * 3600_000).toISOString();

/** A workfort.combine.v1.Setting as the server sends it. */
export interface MockSetting {
  key: string;
  value: string;
  source: string;
  default: string;
  description: string;
  value_type: string;
}

/** An issue of Combine (status) or of the upstream (state), with its comments. */
export interface MockIssue {
  number: number;
  title: string;
  body: string;
  status?: string;
  state?: string;
  author: unknown;
  comments: unknown[];
  [field: string]: unknown;
}

interface MockWebhook {
  id: number;
  url: string;
  events: string[];
  content_type: string;
  format: string;
  active: boolean;
  created_at: string;
  updated_at: string;
}

/** The clone address in the answers of the API. Not the host of the page, as in a fort. */
export const cloneURL = (repo: string) => `https://git.example.test/${repo}.git`;

export function createState() {
  const repos = [
    {
      name: 'combine',
      description: 'Git hosting and forge integration for WorkFort',
      project_name: 'workfort',
      private: false,
      mirror: false,
      hidden: false,
      upstream_url: 'https://github.com/Work-Fort/Combine.git',
      upstream_sync_mode: 'auto',
      upstream_last_sync_at: ago(0.2),
      upstream_last_sync_status: 'ok',
      upstream_events: true,
      allow_squash_merge: true,
      allow_merge_commit: true,
      allow_rebase_merge: false,
      created_at: ago(2000),
      updated_at: ago(1),
      default_branch: 'master',
      http_url: cloneURL('combine'),
      ssh_url: 'ssh://git.example.test:23231/combine.git',
    },
    {
      name: 'org/tools',
      description: 'Shared developer tooling',
      project_name: 'org',
      private: true,
      mirror: false,
      hidden: false,
      upstream_events: false,
      allow_squash_merge: true,
      allow_merge_commit: true,
      allow_rebase_merge: true,
      created_at: ago(900),
      updated_at: ago(30),
      default_branch: 'main',
      http_url: cloneURL('org/tools'),
    },
    {
      name: 'documentation',
      description: '',
      project_name: '',
      private: false,
      mirror: false,
      hidden: false,
      upstream_url: 'git@github.com:Work-Fort/Documentation.git',
      upstream_last_sync_status: 'error',
      upstream_last_sync_error: 'authentication failed',
      upstream_events: false,
      allow_squash_merge: true,
      allow_merge_commit: true,
      allow_rebase_merge: true,
      created_at: ago(500),
      updated_at: ago(200),
      default_branch: 'main',
    },
  ];
  const pr = {
    number: 7,
    title: 'feat(ui): Combine web UI with diff and review workspace',
    body: 'Adds the SolidJS 2 MFE under web/.\n\n- structured diffs with word-level changes\n- inline review threads\n- CI checks tab',
    source_branch: 'feat/combine-ui',
    target_branch: 'master',
    status: 'open',
    mergeable: true,
    author: { id: 'u1', username: 'combine-dev' },
    created_at: ago(5),
    updated_at: ago(0.5),
    base_sha: BASE,
    head_sha: HEAD,
    merge_base_sha: MB,
  } as Record<string, unknown>;
  const reviews: Review[] = [
    {
      id: 1,
      author: { id: 'u2', username: 'combine-lead' },
      state: 'changes_requested',
      body: 'Nice start. One naming nit inline.',
      comments: [
        { id: 11, path: 'internal/infra/httpapi/health.go', line: 13, side: 'right', body: 'Keep the name aligned with the manifest route.', created_at: ago(2) },
      ],
      created_at: ago(2),
    },
  ];
  const user = { id: 'u1', username: 'combine-dev' };
  const comment = (id: number, author: unknown, body: string) => ({ id, author, body, created_at: ago(3) });
  const issues: MockIssue[] = [
    { number: 14, title: 'Log pane jumps to the top', body: 'Scroll down, then wait.', status: 'in_progress', author: user, labels: ['ui'], created_at: ago(9), updated_at: ago(2), comments: [comment(1, user, 'Seen on Firefox too.')] },
    { number: 12, title: 'Show the size of each repository', body: '', status: 'open', author: user, created_at: ago(20), updated_at: ago(8), comments: [] },
    { number: 9, title: 'Sync stops after a restart', body: '', status: 'closed', author: user, created_at: ago(90), updated_at: ago(50), comments: [] },
  ];
  const upstreamIssues: MockIssue[] = [
    { number: 61, title: 'Clone over HTTPS is slow', body: 'Takes a minute.', state: 'open', author: 'octo-contrib', url: 'https://github.com/Work-Fort/Combine/issues/61', created_at: ago(40), updated_at: ago(7), comments: [comment(5, 'combine-lead', 'Which version?')] },
    { number: 58, title: 'Typo in the README', body: '', state: 'closed', author: 'octo-contrib', url: 'https://github.com/Work-Fort/Combine/issues/58', created_at: ago(70), updated_at: ago(60), comments: [] },
  ];
  const webhooks: MockWebhook[] = [
    { id: 3, url: 'https://hooks.example.test/deploy', events: ['push', 'pull_request_merged'], content_type: 'json', format: 'standard', active: true, created_at: '2026-12-01T10:00:00Z', updated_at: ago(5) },
    { id: 4, url: 'https://chat.example.test/a/long/path/for/a/room/that/does/not/fit/on/a/phone', events: ['issue_opened'], content_type: 'form', format: 'legacy', active: false, created_at: '2026-12-02T10:00:00Z', updated_at: ago(9) },
  ];
  return { webhooks, webhookRequests: [] as { method: string; path: string; body?: unknown }[], refuseWebhooks: undefined as { status: number; error: string } | undefined, redeliverAnswer: undefined as unknown, issues, upstreamIssues, upstreamPR: upstreamPR() as Record<string, unknown>, changes: [] as { method: string; path: string; body?: unknown }[], refuseChange: undefined as { status: number; error: string } | undefined, repos, pr, reviews, submitted: [] as unknown[], /** The reader's own, in the wire form. */ reviewState: {} as { head_sha?: string; viewed_files?: string[]; drafts?: unknown[] }, refuseReviewState: 0, merged: [] as unknown[], reruns: 0, fullLoads: [] as string[], forbidClose: '', repoRequests: [] as { method: string; path: string; body?: unknown }[], refuseRepoChange: undefined as { status: number; error: string } | undefined, syncStatus: 200, /** No repository has a commit. */ empty: false, settings: undefined as MockSetting[] | undefined };
}

export type MockState = ReturnType<typeof createState>;

const commits = [
  { sha: HEAD, short_sha: HEAD.slice(0, 7), message: 'feat(ui): diff workspace with void-diff and void-tree\n\nAdds the splitter layout.', author: 'combine-dev', author_email: 'dev@example.invalid', date: ago(1), parents: [MB] },
  { sha: MB, short_sha: MB.slice(0, 7), message: 'feat(ui): scaffold the SolidJS 2 MFE', author: 'combine-dev', author_email: 'dev@example.invalid', date: ago(4), parents: [BASE] },
];

const INT64 = ['number', 'id', 'check_id', 'run_id', 'job_id', 'pr'];

/** A body in the wire form of the repository API: 64-bit integers as strings, without empty fields. */
function wire(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(wire);
  if (!v || typeof v !== 'object') return v;
  const out: Record<string, unknown> = {};
  for (const [k, x] of Object.entries(v)) {
    if (x === undefined || x === null || x === '' || x === 0 || (x === false && k !== 'mergeable') || (Array.isArray(x) && !x.length)) continue;
    out[k] = typeof x === 'number' && INT64.includes(k) ? String(x) : wire(x);
  }
  return out;
}

function json(route: Route, body: unknown, status = 200) {
  return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
}

const IMAGE_IDS = { factory_id: 'fac_1', namespace_id: 'ns_1', image_repo_id: 'img_1' };
export const BUILT_DIGEST = `sha256:${'a1'.repeat(32)}`;
export const PUSHED_DIGEST = `sha256:${'b2'.repeat(32)}`;
const IMAGE_NAME = 'registry.example.test/workfort/combine';

/** The images of combine, in wire form: one that a verified build published, and one that somebody pushed. */
function containerImages() {
  const tag = (name: string, more = {}) => ({ name, pull_ref: `${IMAGE_NAME}:${name}`, ...more });
  return [
    {
      ...IMAGE_IDS,
      digest: BUILT_DIGEST,
      media_type: 'application/vnd.oci.image.index.v1+json',
      size_bytes: '84213760',
      pushed_at: ago(2),
      pushed_by: 'nexus',
      pull_ref: `${IMAGE_NAME}@${BUILT_DIGEST}`,
      tags: [tag('0.21.0', { protected: true }), tag('latest')],
      platforms: [
        { digest: `sha256:${'c3'.repeat(32)}`, os: 'linux', architecture: 'amd64', size_bytes: '42500000' },
        { digest: `sha256:${'d4'.repeat(32)}`, os: 'linux', architecture: 'arm64', variant: 'v8', size_bytes: '41713760' },
      ],
    },
    {
      ...IMAGE_IDS,
      digest: PUSHED_DIGEST,
      media_type: 'application/vnd.oci.image.manifest.v1+json',
      size_bytes: '42000000',
      pushed_at: ago(30),
      pushed_by: 'combine-dev',
      pull_ref: `${IMAGE_NAME}@${PUSHED_DIGEST}`,
      client_metadata: { labels: { 'org.opencontainers.image.revision': MB } },
    },
  ];
}

function buildReceipt() {
  return {
    ...IMAGE_IDS,
    receipt_id: 'rcpt_1',
    repo_id: '1',
    commit_sha: HEAD,
    build_job_id: 'job-81',
    attempt: 1,
    output_key: 'image',
    workflow_ref: 'workflows/image.yml',
    workflow_revision: BASE,
    builder_identity: 'combine-builder',
    digest: BUILT_DIGEST,
    verified_at: ago(2),
  };
}

const FILLER = [
  ['fix(sync): retry rate-limited upstream fetches', 'fix/sync-retry', 'combine-dev'],
  ['docs: describe the pull request index filters', 'docs/pr-index', 'docs-bot'],
  ['feat(ci): show job durations in the checks tab', 'feat/ci-durations', 'combine-lead'],
  ['chore(deps): bump vite to 8.0.3', 'chore/vite', 'renovate'],
  // Longer than one line at every width: it must stay inside its cell.
  [
    'refactor(store): share the LIKE escaper between the SQLite and PostgreSQL pull request, repository and review comment searches so that percent signs and underscores match literally everywhere',
    'refactor/share-like-escaper-between-the-sqlite-and-postgres-searches',
    'combine-dev',
  ],
] as const;
const FILLER_REPOS = ['combine', 'org/tools', 'documentation'] as const;
const REVIEW_STATES = [undefined, 'approved', 'changes_requested', 'commented'] as const;

/** The pull requests of GET /pulls: #7 and #3 of the fixture, then open fillers. */
export function indexPulls(state: MockState): Record<string, unknown>[] {
  const fillers = Array.from({ length: 30 }, (_, i) => {
    const [title, branch, author] = FILLER[i % FILLER.length];
    return {
      ...state.pr,
      repo: FILLER_REPOS[i % FILLER_REPOS.length],
      number: 100 + i,
      title,
      source_branch: `${branch}-${i}`,
      target_branch: i % 3 === 1 ? 'main' : 'master',
      author: { id: `f${i}`, username: author },
      status: 'open',
      review_state: REVIEW_STATES[i % REVIEW_STATES.length],
      head_sha: `${(i + 16).toString(16).padStart(2, '0')}${HEAD.slice(2)}`,
      updated_at: ago(1 + i * 2),
    };
  });
  return [
    { ...state.pr, repo: 'combine', review_state: 'changes_requested' },
    { ...state.pr, repo: 'org/tools', number: 3, title: 'chore: bump golangci-lint', status: 'merged', source_branch: 'chore/lint', target_branch: 'main', head_sha: undefined, updated_at: ago(30) },
    ...fillers,
  ].map((x) => ({ ...x, ci_state: ciState(x) }));
}

/** The ci_state of a GET /pulls entry: open ones of combine, the repository with an upstream. */
function ciState(x: Record<string, unknown>): string | undefined {
  if (x.repo !== 'combine' || x.status !== 'open' || typeof x.head_sha !== 'string') return undefined;
  const s = ciSummary(x.head_sha);
  return s.failed ? 'failing' : s.pending ? 'pending' : s.total ? 'success' : undefined;
}

/** The checks summary of a commit: #7's head fails, the fillers vary. */
function ciSummary(sha: string | null) {
  if (!sha || sha === HEAD) return { total: 3, passed: 2, failed: 1, pending: 0, other: 0 };
  // % 9 / 3, so the combine fillers (every third) still cycle through all three.
  switch (Math.floor((parseInt(sha.slice(0, 2), 16) % 9) / 3)) {
    case 0:
      return { total: 3, passed: 3, failed: 0, pending: 0, other: 0 };
    case 1:
      return { total: 3, passed: 1, failed: 0, pending: 2, other: 0 };
    default:
      return { total: 3, passed: 2, failed: 1, pending: 0, other: 0 };
  }
}

/** Installs the mock API on a page. Returns the mutable state. */
export async function installMockAPI(page: Page, state: MockState = createState()): Promise<MockState> {
  await page.route('**/api/v1/**', async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = decodeURIComponent(url.pathname.replace(/^.*\/api\/v1/, ''));
    const q = url.searchParams;
    const method = req.method();
    const body = req.postDataJSON?.() as Record<string, unknown> | undefined;
    let m: RegExpMatchArray | null;

    // Repository changes: create, import, sync, update and delete.
    if (method !== 'GET' && /^\/repos(\/import|\/[^/]+|\/org\/tools|\/.+\/sync)?$/.test(p)) {
      state.repoRequests.push({ method, path: p, body: body ?? undefined });
      if (state.refuseRepoChange) return json(route, { error: state.refuseRepoChange.error }, state.refuseRepoChange.status);
      if (method === 'POST' && p.endsWith('/sync')) return json(route, { repo: p.slice('/repos/'.length, -'/sync'.length) }, state.syncStatus);
      if (method === 'POST') {
        if (state.repos.some((x) => x.name === body?.name)) return json(route, { error: 'repository already exists' }, 409);
        const repo = { ...state.repos[1], project_name: '', ...body, http_url: cloneURL(String(body?.name)), created_at: ago(0), updated_at: ago(0) } as (typeof state.repos)[number];
        state.repos.push(repo);
        return json(route, p === '/repos/import' ? { repo, sync: { repo: repo.name, upstream_url: repo.upstream_url } } : repo, 201);
      }
      const i = state.repos.findIndex((x) => `/repos/${x.name}` === p);
      if (i < 0) return json(route, { error: 'repository not found' }, 404);
      if (method === 'DELETE') {
        state.repos.splice(i, 1);
        return route.fulfill({ status: 204 });
      }
      // A new object: the page compares answers, and the server ignores unknown fields.
      const { default_branch: _, ...known } = body ?? {};
      state.repos[i] = { ...state.repos[i], ...known };
      return json(route, state.repos[i]);
    }
    // Changes to issues and pull requests, and CI requests.
    if (method !== 'GET' && /\/(issues(\/.+)?|pulls(\/\d+)?|upstream\/prs\/\d+|ci\/runs\/\d+\/cancel|ci\/workflows\/[^/]+\/dispatch)$/.test(p)) {
      state.changes.push({ method, path: p, body: body ?? undefined });
      if (state.refuseChange) return json(route, { error: state.refuseChange.error }, state.refuseChange.status);
    }
    if ((m = p.match(/^\/repos\/(.+?)(\/upstream)?\/issues(?:\/(\d+)(?:\/(comments|close|reopen))?)?$/))) {
      const [, , up, number, action] = m;
      const list = up ? state.upstreamIssues : state.issues;
      const key = up ? 'state' : 'status';
      if (!number) {
        if (method === 'POST') {
          const issue: MockIssue = { number: 15, title: '', body: '', status: 'open', author: { id: 'u1', username: 'combine-dev' }, created_at: ago(0), updated_at: ago(0), comments: [], ...body };
          list.unshift(issue);
          return json(route, wire({ ...issue, comments: undefined }), 201);
        }
        const found = list.filter((i) => !q.get(key) || i[key] === q.get(key)).map((i) => ({ ...i, comments: undefined }));
        return json(route, wire(up ? { repo: 'combine', upstream: 'Work-Fort/Combine', issues: found } : found));
      }
      const issue = list.find((i) => i.number === Number(number));
      if (!issue) return json(route, { error: 'issue not found' }, 404);
      if (action === 'comments') {
        if (method === 'GET') return json(route, wire(issue.comments));
        const added = { id: 90 + issue.comments.length, author: up ? 'combine-bot' : { id: 'u1', username: 'combine-dev' }, body: body?.body, created_at: ago(0) };
        issue.comments.push(added);
        return json(route, wire(added), 201);
      }
      if (action) issue.state = action === 'close' ? 'closed' : 'open';
      else if (method === 'PATCH') Object.assign(issue, body);
      // Only the answer for a single upstream issue has its comments.
      return json(route, wire({ ...issue, comments: up && method === 'GET' ? issue.comments : undefined }));
    }
    if ((m = p.match(/^\/repos\/(.+)\/webhooks(?:\/(\d+)(\/deliveries(?:\/[^/]+)?\/redeliver)?)?$/))) {
      const [, , id, redeliver] = m;
      if (method !== 'GET') state.webhookRequests.push({ method, path: p + url.search, body: body ?? undefined });
      if (state.refuseWebhooks) return json(route, { error: state.refuseWebhooks.error }, state.refuseWebhooks.status);
      if (!id) {
        if (method === 'GET') return json(route, wire(state.webhooks));
        const created = { content_type: 'json', ...body, id: 5, created_at: ago(0), updated_at: ago(0) } as MockWebhook;
        state.webhooks.push(created);
        return json(route, wire(created), 201);
      }
      const i = state.webhooks.findIndex((w) => w.id === Number(id));
      if (i < 0) return json(route, { error: 'webhook not found' }, 404);
      if (redeliver) return json(route, state.redeliverAnswer ?? (redeliver === '/deliveries/redeliver' ? { sent: 2 } : { success: true, response_status: 200 }));
      if (method === 'DELETE') {
        state.webhooks.splice(i, 1);
        return route.fulfill({ status: 204 });
      }
      if (method === 'PATCH') state.webhooks[i] = { ...state.webhooks[i], ...body };
      return json(route, wire(state.webhooks[i]));
    }
    if (p === '/repos') return json(route, state.repos);
    if (p === '/user') return json(route, { username: 'combine-dev', policy_admin: !!state.settings });
    if (p === '/settings') return state.settings ? json(route, { settings: state.settings }) : json(route, { error: 'forbidden', code: 'forbidden' }, 403);
    if ((m = p.match(/^\/settings\/(\w+)$/)) && method === 'PUT') {
      const s = state.settings?.find((x) => x.key === m![1]);
      if (!s) return json(route, { error: 'setting not found', code: 'setting_not_found' }, 404);
      if (/=[^/]/.test(String(body?.value))) return json(route, { error: `invalid setting: ${s.key}: must be an absolute path`, code: 'invalid_setting' }, 400);
      Object.assign(s, { value: body?.value, source: 'database' });
      return json(route, s);
    }
    if (p === '/pulls') {
      const status = q.get('status') ?? 'open';
      const repo = q.get('repo') ?? '';
      const term = (q.get('q') ?? '').toLowerCase();
      const limit = Number(q.get('limit') ?? 50);
      const pageN = Number(q.get('page') ?? 1);
      const matches = indexPulls(state).filter(
        (x) =>
          (status === 'all' || x.status === status) &&
          (!repo || x.repo === repo) &&
          (!term ||
            [x.title, x.source_branch, x.target_branch, (x.author as { username: string }).username].some((v) =>
              String(v).toLowerCase().includes(term),
            )),
      );
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        headers: { 'X-Total-Count': String(matches.length) },
        body: JSON.stringify(matches.slice((pageN - 1) * limit, pageN * limit)),
      });
    }
    if ((m = p.match(/^\/repos\/(.+)\/pulls\/(\d+)\/diff$/))) {
      if (q.get('path') === 'internal/domain/zz_generated.go' && q.get('full') === 'true') return json(route, fullGenerated());
      return json(route, prDiff());
    }
    if ((m = p.match(/^\/repos\/(.+)\/pulls\/(\d+)\/commits$/))) return json(route, commits);
    if (/^\/repos\/.+\/pulls\/\d+\/review-state$/.test(p)) {
      if (state.refuseReviewState) return json(route, { error: 'refused' }, state.refuseReviewState);
      if (method === 'PUT') state.reviewState = body ?? {};
      return json(route, state.reviewState);
    }
    if ((m = p.match(/^\/repos\/(.+)\/pulls\/(\d+)\/reviews$/))) {
      if (method === 'POST') {
        state.submitted.push(body);
        delete state.reviewState.drafts;
        const r: Review = {
          id: state.reviews.length + 1,
          author: { id: 'u1', username: 'combine-dev' },
          state: (body?.state as Review['state']) ?? 'commented',
          body: (body?.body as string) ?? '',
          comments: ((body?.comments as { path: string; line: number; side: 'left' | 'right'; body: string }[]) ?? []).map((c, i) => ({ ...c, id: 100 + i, created_at: ago(0) })),
          created_at: ago(0),
        };
        state.reviews.push(r);
        return json(route, r, 201);
      }
      return json(route, state.reviews);
    }
    if ((m = p.match(/^\/repos\/(.+)\/pulls\/(\d+)\/merge$/))) {
      state.merged.push(body);
      Object.assign(state.pr, { status: 'merged', merged_at: ago(0), merged_by: { id: 'u1', username: 'combine-dev' }, merge_method: body?.merge_method });
      return json(route, wire(state.pr));
    }
    if ((m = p.match(/^\/repos\/(.+)\/pulls\/(\d+)$/))) {
      if (Number(m[2]) !== state.pr.number) return json(route, { error: 'pull request not found' }, 404);
      if (method === 'PATCH') Object.assign(state.pr, body);
      return json(route, wire(state.pr));
    }
    if (method === 'POST' && /^\/repos\/.+\/pulls$/.test(p)) {
      Object.assign(state.pr, { ...body, number: 8, status: 'open' });
      return json(route, wire(state.pr), 201);
    }
    if ((m = p.match(/^\/repos\/(.+)\/pulls$/))) return json(route, wire(state.pr.status === 'open' ? [state.pr] : []));
    const code = method === 'GET' ? answerCode(p, q, state.empty) : undefined;
    if (code?.file) return route.fulfill({ contentType: code.file.contentType, body: Buffer.from(code.file.data, 'latin1') });
    if (code) return json(route, code.body, code.status);
    if (state.empty && /^\/repos\/.+\/(branches|tags)$/.test(p)) return json(route, []);
    if ((m = p.match(/^\/repos\/(.+)\/branches$/))) {
      return json(route, [
        { name: 'master', sha: BASE, is_default: true },
        { name: 'feat/combine-ui', sha: HEAD, is_default: false },
        { name: 'orphan', sha: MB, is_default: false },
      ]);
    }
    if (/^\/repos\/combine\/image-repositories$/.test(p)) return json(route, { repositories: [{ ...IMAGE_IDS, name: 'combine', full_name: 'workfort/combine' }] });
    if (/^\/repos\/combine\/image-repositories\/fac_1\/img_1\/images$/.test(p)) return json(route, { factory_id: 'fac_1', images: containerImages() });
    if (/^\/repos\/combine\/build-receipts$/.test(p)) return json(route, { receipts: [buildReceipt()] });
    if (/^\/repos\/.+\/(image-repositories|build-receipts)$/.test(p)) return json(route, {});
    if ((m = p.match(/^\/repos\/(.+)\/tags$/))) return json(route, [{ name: 'v0.21.0', sha: BASE }, { name: 'v0.20.0', sha: MB }]);
    if ((m = p.match(/^\/repos\/(.+)\/commits\/([^/]+)$/))) {
      const c = commits.find((x) => x.sha.startsWith(m![2])) ?? commits[0];
      return json(route, { commit: c, diff: { ...prDiff(), truncated: false, total_files: 2, files: prDiff().files.slice(0, 2) } });
    }
    if ((m = p.match(/^\/repos\/(.+)\/commits$/))) return json(route, { ref: 'master', page: 1, limit: 30, has_more: false, commits });
    if ((m = p.match(/^\/repos\/(.+)\/compare$/))) {
      if (q.get('head') === 'orphan' && q.get('mode') !== 'two_dot') return json(route, { error: 'no_merge_base' }, 422);
      return json(route, {
        base_ref: q.get('base') || 'master',
        head_ref: q.get('head'),
        mode: q.get('mode') ?? 'three_dot',
        base_sha: BASE,
        head_sha: HEAD,
        merge_base_sha: MB,
        total_commits: commits.length,
        commits,
        diff: { ...prDiff(), truncated: false, total_files: 3, files: prDiff().files.slice(0, 3) },
      });
    }
    if ((m = p.match(/^\/repos\/(.+)\/blobs\/lines$/))) {
      const start = Number(q.get('start'));
      const end = Math.min(Number(q.get('end')), HEALTH_GO.length);
      const lines = [];
      for (let i = start; i <= end; i++) lines.push({ line: i, content: HEALTH_GO[i - 1] });
      return json(route, { ref: q.get('ref'), resolved_sha: HEAD, path: q.get('path'), total_lines: HEALTH_GO.length, is_binary: false, eof: end >= HEALTH_GO.length, lines });
    }
    if ((m = p.match(/^\/repos\/(.+)\/upstream\/prs\/(\d+)\/diff$/))) {
      if (q.get('path') === 'internal/domain/zz_generated.go' && q.get('full') === 'true') {
        state.fullLoads.push(`${url.pathname}${url.search}`);
        return json(route, fullGenerated());
      }
      const files = prDiff().files;
      return json(route, { ...prDiff(), truncated: true, total_files: 4, files: [files[0], files[1], files[5]] });
    }
    if ((m = p.match(/^\/repos\/(.+)\/upstream\/prs\/(\d+)\/(review|merge|close)$/))) {
      if (m[3] === 'close' && state.forbidClose) return json(route, { error: state.forbidClose }, 403);
      if (m[3] === 'merge') return json(route, wire({ sha: HEAD, merged: true, message: 'Pull Request successfully merged' }));
      if (m[3] === 'close') return json(route, wire({ ...state.upstreamPR, state: 'closed' }));
      return json(route, wire({ id: 5, state: body?.event, body: body?.body }));
    }
    if ((m = p.match(/^\/repos\/(.+)\/upstream\/prs\/(\d+)$/))) {
      if (method === 'PATCH') {
        const { base, ...rest } = body ?? {};
        Object.assign(state.upstreamPR, rest, base ? { target_branch: base } : {});
      }
      return json(route, wire(state.upstreamPR));
    }
    if ((m = p.match(/^\/repos\/(.+)\/upstream\/prs$/))) {
      return json(route, wire({ repo: m[1], upstream: 'Work-Fort/Combine', state: 'open', pull_requests: [state.upstreamPR] }));
    }
    if ((m = p.match(/^\/repos\/(.+)\/ci\/checks$/))) {
      if (m[1] !== 'combine') return json(route, { error: 'repository has no upstream' }, 400);
      return json(route, wire({
        repo: 'combine',
        upstream: 'Work-Fort/Combine',
        sha: q.get('sha'),
        summary: ciSummary(q.get('sha')),
        checks: [
          { name: 'ci', state: 'success', status: 'completed', conclusion: 'success', check_id: 1, run_id: 555, job_id: 98, app: 'github-actions', completed_at: ago(0.4) },
          { name: 'e2e-postgres', state: 'failure', status: 'completed', conclusion: 'failure', check_id: 2, run_id: 555, job_id: 99, app: 'github-actions', completed_at: ago(0.3) },
          { name: 'container-smoke', state: 'success', status: 'completed', conclusion: 'success', check_id: 3, run_id: 556, job_id: 100, app: 'github-actions', completed_at: ago(0.3) },
        ],
      }));
    }
    if ((m = p.match(/^\/repos\/(.+)\/ci\/jobs\/(\d+)\/log$/))) {
      return json(route, wire({
        repo: 'combine',
        job: { id: Number(m[2]), run_id: 555, name: 'e2e-postgres', status: 'completed', conclusion: 'failure' },
        steps: [],
        full: q.get('full') === 'true',
        log: '=== RUN   TestHealth\n    combine_test.go:127: GET /ui/health: status 267, want 503\n--- FAIL: TestHealth (0.41s)\nFAIL',
        excerpt: ['--- FAIL: TestHealth (0.41s)', '    combine_test.go:127: GET /ui/health: status 267, want 503'],
        truncated: false,
      }));
    }
    if ((m = p.match(/^\/repos\/(.+)\/ci\/runs\/(\d+)\/cancel$/))) return json(route, { repo: m[1], run_id: Number(m[2]), force: false }, 202);
    if ((m = p.match(/^\/repos\/(.+)\/ci\/workflows\/([^/]+)\/dispatch$/))) {
      return json(route, { repo: m[1], workflow: m[2], ref: body?.ref ?? 'master', run_id: 901 }, 202);
    }
    if ((m = p.match(/^\/repos\/(.+)\/ci\/runs\/(\d+)\/rerun-failed$/))) {
      state.reruns++;
      return json(route, { repo: 'combine', run_id: Number(m[2]), head_sha: HEAD, reruns: state.reruns, max_reruns: 3 }, 202);
    }
    if ((m = p.match(/^\/repos\/(.+)$/))) {
      const r = state.repos.find((x) => x.name === m![1]);
      return r ? json(route, r) : json(route, { error: 'repository not found' }, 404);
    }
    return json(route, { error: `no mock for ${method} ${p}` }, 404);
  });
  return state;
}

function upstreamPR() {
  return {
    number: 42,
    title: 'fix(httpapi): serve /ui/health with ui_hash',
    body: 'Upstream contribution from a fork.',
    state: 'open',
    merged: false,
    draft: false,
    author: 'octo-contrib',
    author_association: 'CONTRIBUTOR',
    source_branch: 'fix/ui-hash',
    target_branch: 'master',
    head_sha: HEAD,
    base_sha: BASE,
    url: 'https://github.com/Work-Fort/Combine/pull/42',
    head_repo: 'octo-contrib/Combine',
    mergeable: true,
    created_at: ago(20),
    updated_at: ago(3),
  };
}
