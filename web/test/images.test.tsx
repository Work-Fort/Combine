// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../src/index';
import { formatBytes, platformName, receiptsOf } from '../src/lib/images';
import { clearResourceCache } from '../src/lib/resource';
import type { BuildReceipt, ContainerImage } from '../src/types';

window.scrollTo = () => {};

const A = `sha256:${'a'.repeat(64)}`;
const B = `sha256:${'b'.repeat(64)}`;
const COMMIT = 'c'.repeat(40);
const FORGED = 'f'.repeat(40);
const ids = { factory_id: 'fac_1', namespace_id: 'ns_1', image_repo_id: 'img_1' };
const image = (digest: string, more = {}) => ({ ...ids, digest, size_bytes: '52428800', pull_ref: `registry.example.test/team/app@${digest}`, ...more });
const receipt = (more = {}) => ({
  ...ids, receipt_id: 'rcpt_1', digest: A, commit_sha: COMMIT, build_job_id: 'job-1', attempt: 1,
  workflow_ref: 'build.yml', workflow_revision: COMMIT, builder_identity: 'builder-1', ...more,
});

const reply = (body: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(body), { status }));
let el: HTMLElement;
let calls: string[];

async function open(answers: Record<string, () => Promise<Response>>) {
  calls = [];
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation((url: string) => {
      const path = url.replace(/^.*\/api\/v1/, '');
      calls.push(path);
      if (path === '/repos/org/app') return reply({ name: 'org/app', private: true });
      const key = Object.keys(answers).find((k) => path.startsWith(`/repos/org/app${k}`));
      return key ? answers[key]() : reply([]);
    }),
  );
  el = document.createElement('div');
  document.body.append(el);
  mount(el, { fort: 'main', apiBase: '', connected: true, route: '/combine/repos/org/app?tab=images' });
  await new Promise((r) => setTimeout(r, 50));
}

const section = () => el.querySelector('void-section[aria-label="Container images"]');
const row = (digest: string) => el.querySelector(`void-row[data-digest="${digest}"]`)!;
const repositories = () => reply({ repositories: [{ ...ids, name: 'app', full_name: 'team/app' }] });

afterEach(() => {
  unmount(el);
  el.remove();
  clearResourceCache();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('container images', () => {
  it('shows tags, platforms and verified builds apart from what the uploader wrote', async () => {
    const copied: string[] = [];
    vi.stubGlobal('navigator', Object.assign(Object.create(navigator), { clipboard: { writeText: async (t: string) => void copied.push(t) } }));
    await open({
      '/image-repositories/fac_1/img_1/images': () =>
        reply({
          images: [
            image(A, {
              tags: [
                { name: 'v1.0.0', pull_ref: 'registry.example.test/team/app:v1.0.0', protected: true },
                { name: 'latest', pull_ref: 'registry.example.test/team/app:latest' },
              ],
              platforms: [{ digest: B, os: 'linux', architecture: 'arm64', variant: 'v8', size_bytes: '1000' }],
            }),
            image(B, { client_metadata: { labels: { 'org.opencontainers.image.revision': FORGED } } }),
          ],
        }),
      '/image-repositories': repositories,
      '/build-receipts': () => reply({ receipts: [receipt()] }),
    });

    const built = row(A);
    expect(built.querySelector('[data-receipt="rcpt_1"]')?.textContent).toContain('verified build');
    expect(built.querySelector(`a[href$="/commits/${COMMIT}"]`)).toBeTruthy();
    expect([...built.querySelectorAll('[aria-label="Tags"] li')].map((t) => t.textContent!.includes('protected'))).toEqual([true, false]);
    expect(built.querySelector('[aria-label="Platforms"]')?.textContent).toContain('linux/arm64/v8');
    expect(built.textContent).toContain('52.4 MB');
    for (const b of built.querySelectorAll<HTMLElement>('void-button')) b.click();
    await new Promise((r) => setTimeout(r));
    expect(copied).toEqual([`registry.example.test/team/app@${A}`, 'registry.example.test/team/app:v1.0.0', 'registry.example.test/team/app:latest']);

    // A label is never a receipt.
    const claimed = row(B);
    expect(claimed.textContent).toContain('No verified build');
    expect(claimed.querySelector('[data-receipt]')).toBeNull();
    expect(claimed.querySelector('void-collapsible')?.textContent).toContain(FORGED);
    expect(claimed.querySelector(`a[href*="${FORGED}"]`)).toBeNull();
  });

  it("doesn't call a build unverified if the receipts can't be read", async () => {
    await open({
      '/image-repositories/fac_1/img_1/images': () => reply({ images: [image(A)] }),
      '/image-repositories': repositories,
      '/build-receipts': () => reply({ message: 'later' }, 503),
    });
    expect(row(A).textContent).not.toContain('No verified build');
    expect(row(A).textContent).toContain('could not all be read');
  });

  it('loads further pages', async () => {
    let page = 0;
    await open({
      '/image-repositories/fac_1/img_1/images': () => reply(page++ ? { images: [image(B)] } : { images: [image(A)], next_page_token: 'n1' }),
      '/image-repositories': repositories,
      '/build-receipts': () => reply({}),
    });
    const more = () => [...section()!.querySelectorAll<HTMLElement>('void-button')].find((b) => b.textContent === 'Show more images');
    more()!.click();
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.some((c) => c.includes('page_token=n1'))).toBe(true);
    expect(row(A)).toBeTruthy();
    expect(row(B)).toBeTruthy();
    expect(more()).toBeUndefined();
  });

  it('says so if there are none, and is hidden without a sign-in', async () => {
    await open({ '/image-repositories': () => reply({}) });
    expect(section()?.textContent).toContain('No container images');
    expect(calls.some((c) => c.includes('build-receipts'))).toBe(false);
    unmount(el);
    el.remove();
    clearResourceCache();
    await open({ '/image-repositories': () => reply({ message: 'Sign in first.' }, 401) });
    expect(section()).toBeNull();
  });
});

it('matches receipts by all IDs and the digest', () => {
  const i = image(A) as unknown as ContainerImage;
  const others = [{ factory_id: 'fac_2' }, { namespace_id: 'ns_2' }, { image_repo_id: 'img_2' }, { digest: B }].map((o) => receipt(o));
  expect(receiptsOf(i, [...others, receipt()] as BuildReceipt[])).toEqual([receipt()]);
});

it('formats sizes and platforms', () => {
  expect([0, 999, 1000, 999_960, 1_500_000_000].map(formatBytes)).toEqual(['0 B', '999 B', '1.0 kB', '1.0 MB', '1.5 GB']);
  expect(platformName({ os: 'linux', architecture: 'amd64', variant: '' })).toBe('linux/amd64');
});
