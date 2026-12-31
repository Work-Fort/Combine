// SPDX-License-Identifier: Apache-2.0
// The files of the mock repositories, in the wire form of
// workfort.combine.v1 (revision_read.proto).

export const MASTER_SHA = 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678';
export const TAG_SHA = '0f1e2d3c4b5a69788796a5b4c3d2e1f001234567';
const REPO_ID = 'repo-1';

export const SYNCER = 'internal/sync/syncer.go';
export const DEEP_FILE = 'web/src/components/review/threads/inline-thread.tsx';

const SYNCER_GO = `// Package sync keeps repositories up to date.
package sync

import (
	"context"
	"fmt"
)

const maxTries = 5

// Syncer copies one upstream repository.
type Syncer struct {
	url    string
	client *Client
	store  *Store
}

// Fetch downloads the newest version and saves it.
func (s *Syncer) Fetch(ctx context.Context) error {
	res, err := s.fetchWithRetry(ctx, s.url)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", s.url, err)
	}
	defer res.Body.Close()
	return s.store.Save(ctx, res.Body)
}

// fetchWithRetry asks again when the forge is busy.
func (s *Syncer) fetchWithRetry(ctx context.Context, url string) (*Response, error) {
	var last error
	for try := 0; try < maxTries; try++ {
		res, err := s.client.Get(ctx, url)
		if err == nil && res.StatusCode != 429 {
			return res, nil
		}
		last = err
		if err := wait(ctx, backoff(try)); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("gave up after %d tries: %w", maxTries, last)
}
`;

const README = `# Combine

Git hosting and forge integration for WorkFort.

## Start

\`\`\`sh
mise run build
\`\`\`

- Hosts Git repositories
- Syncs with an upstream forge

<script>window.hacked = true</script>
`;

/** A red dot. All files are strings of bytes. */
const PNG = atob('iVBORw0KGgoAAAANSUhEUgAAAAUAAAAFCAYAAACNbyblAAAAHElEQVQI12P4//8/w38GIAXDIBKE0DHxgljNBAAO9TXL0Y4OHwAAAABJRU5ErkJggg==');

const MASTER: Record<string, string> = {
  'README.md': README,
  'LICENSE.md': '# Licence\n',
  'go.mod': 'module example.test/combine\n\ngo 1.26\n',
  'mise.toml': '[tools]\ngo = "1.26"\n',
  'cmd/main.go': 'package main\n\nfunc main() {}\n',
  'docs/README.md': '# How the docs are organized\n',
  'docs/logo.png': PNG,
  'docs/broken.png': 'not a picture',
  'internal/domain/repo.go': 'package domain\n',
  'internal/sync/backoff.go': 'package sync\n',
  [SYNCER]: SYNCER_GO,
  'internal/sync/syncer_test.go': 'package sync\n',
  'internal/testdata/long.go': Array.from({ length: 400 }, (_, i) => `var line${i + 1} = ${i + 1}`).join('\n') + '\n',
  'internal/testdata/html.txt': '<img src=x onerror="window.hacked = true">\n',
  'internal/testdata/pack.bin': '\0\x01\x02\x03\0',
  'internal/testdata/dump.sql': 'x'.repeat(300_000),
  [DEEP_FILE]: 'export const InlineThread = () => null;\n',
};

const TAGGED: Record<string, string> = { 'README.md': '# Combine 0.21\n', 'go.mod': 'module example.test/combine\n', 'internal/sync/syncer.go': 'package sync // 0.21\n' };

const COMMITS: Record<string, Record<string, string>> = { [MASTER_SHA]: MASTER, [TAG_SHA]: TAGGED };

export interface MockAnswer {
  status?: number;
  body?: unknown;
  file?: { contentType: string; data: string };
}

const refuse = (status: number, code: string): MockAnswer => ({ status, body: { code, error: code } });

function treeOf(files: Record<string, unknown>, folder: string) {
  const prefix = folder ? `${folder}/` : '';
  const entries = new Map<string, object>();
  for (const path of Object.keys(files)) {
    if (!path.startsWith(prefix)) continue;
    const [name, ...below] = path.slice(prefix.length).split('/');
    entries.set(name, { name, path: prefix + name, kind: `REVISION_TREE_ENTRY_KIND_${below.length ? 'DIRECTORY' : 'FILE'}` });
  }
  return [...entries.values()];
}

/** Answers the reads of files; undefined for any other path. */
export function answerCode(path: string, q: URLSearchParams, empty: boolean): MockAnswer | undefined {
  const m = path.match(/^\/repos\/(.+)\/(?:revisions\/(resolve)|revisions\/([0-9a-f]{40})\/(tree|file|download)|(paths))$/);
  if (!m) return undefined;
  const ref = q.get('ref') ?? '';
  if (m[2]) {
    if (empty) return refuse(404, 'revision_not_found');
    const sha = { '': MASTER_SHA, master: MASTER_SHA, 'feat/combine-ui': MASTER_SHA, 'v0.21.0': TAG_SHA }[ref] ?? (COMMITS[ref] && ref);
    return sha ? { body: { repo_id: REPO_ID, repo: m[1], ref, commit_sha: sha } } : refuse(404, 'revision_not_found');
  }
  if (m[5]) {
    const files = COMMITS[ref];
    const text = (q.get('q') ?? '').toLowerCase();
    return files ? { body: { ref, commit_sha: ref, paths: Object.keys(files).filter((p) => p.toLowerCase().includes(text)).sort() } } : refuse(404, 'ref_not_found');
  }
  const files = COMMITS[m[3]];
  if (!files || q.get('repo_id') !== REPO_ID) return refuse(404, 'revision_not_found');
  const at = q.get('path') ?? '';
  const folder = !at || Object.keys(files).some((p) => p.startsWith(`${at}/`));
  if (m[4] === 'tree') return folder ? { body: { repo_id: REPO_ID, commit_sha: m[3], path: at, entries: treeOf(files, at) } } : refuse(404, 'path_not_found');
  if (folder) return refuse(400, 'not_a_file');
  if (!(at in files)) return refuse(404, 'path_not_found');
  const data = files[at];
  if (m[4] === 'download') return { file: { contentType: q.get('inline') === '1' && data === PNG ? 'image/png' : 'application/octet-stream', data } };
  const window = data.slice(0, Math.min(Number(q.get('max_bytes')) || 65536, 256 << 10));
  return {
    body: {
      total_size_bytes: String(data.length),
      content: btoa(window),
      ...(window.length === data.length && { eof: true }),
      ...(data.includes('\0') && { is_binary: true }),
    },
  };
}
