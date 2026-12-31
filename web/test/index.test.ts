// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import { manifest, mount, unmount } from '../src/index';
import { APIError, api, getAPIBase, setAPIBase } from '../src/client';

window.scrollTo = () => {};

const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));

describe('combine remote contract', () => {
  afterEach(() => {
    setAPIBase('');
    vi.unstubAllGlobals();
    window.history.replaceState(null, '', '/');
  });

  it('exports the ServiceModule manifest', () => {
    expect(manifest).toEqual({ name: 'combine', label: 'Combine', route: '/combine', display: 'menu' });
  });

  it('mounts with apiBase and route, follows deep links and unmounts cleanly', async () => {
    const fetchMock = vi.fn().mockImplementation((url: string) => {
      if (url.endsWith('/api/v1/repos/org/repo')) {
        return Promise.resolve(new Response(JSON.stringify({ name: 'org/repo', description: 'Tools', default_branch: 'main' }), { status: 200 }));
      }
      if (url.includes('/api/v1/repos?') || url.endsWith('/api/v1/repos')) {
        return Promise.resolve(new Response(JSON.stringify([{ name: 'org/repo', description: 'Tools', default_branch: 'main' }]), { status: 200 }));
      }
      if (url.includes('/api/v1/pulls')) return Promise.resolve(new Response('[]', { status: 200 }));
      return Promise.resolve(new Response('[]', { status: 200 }));
    });
    vi.stubGlobal('fetch', fetchMock);

    const el = document.createElement('div');
    mount(el, { fort: 'main', apiBase: '/forts/main/api/combine/', connected: false, route: '/forts/main/combine/repositories' });
    expect(getAPIBase()).toBe('/forts/main/api/combine');
    await tick();
    expect(el.querySelector('void-banner')?.getAttribute('color')).toBe('warning');
    expect(fetchMock).toHaveBeenCalledWith(
      '/forts/main/api/combine/api/v1/repos',
      expect.objectContaining({ credentials: 'same-origin' }),
    );
    expect(el.textContent).toContain('org/repo');

    // An in-app link pushes a fort-prefixed URL with the raw repo slash.
    const link = [...el.querySelectorAll('a')].find((a) => a.textContent?.includes('org/repo'))!;
    expect(link.getAttribute('href')).toBe('/forts/main/combine/repos/org/repo');
    link.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }));
    await tick();
    expect(window.location.pathname).toBe('/forts/main/combine/repos/org/repo');
    expect(el.querySelector('h1')?.textContent).toBe('org/repo');

    // Deep links for other services are ignored; Combine ones navigate.
    window.dispatchEvent(new CustomEvent('workfort:deep-link', { detail: { serviceRoute: '/flow', path: '/combine' } }));
    await tick();
    expect(el.querySelector('h1')?.textContent).toBe('org/repo');
    window.dispatchEvent(new CustomEvent('workfort:deep-link', { detail: { serviceRoute: '/combine', path: '/combine' } }));
    await tick();
    expect(el.querySelector('h1')?.textContent).toBe('Pull requests');

    unmount(el);
    expect(el.children.length).toBe(0);
  });

  it('turns error bodies into APIError with status', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: 'no_merge_base' }), { status: 422 })));
    await expect(api.get('/repos/x/compare')).rejects.toMatchObject({ status: 422, message: 'no_merge_base' });
    await expect(api.get('/x')).rejects.toBeInstanceOf(APIError);
  });

  it('reads the total of a page from X-Total-Count', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(() =>
        Promise.resolve(new Response(JSON.stringify([{ number: 1 }]), { status: 200, headers: { 'X-Total-Count': '42' } })),
      ),
    );
    await expect(api.page('/pulls')).resolves.toEqual({ items: [{ number: 1 }], total: 42 });
    vi.stubGlobal('fetch', vi.fn().mockImplementation(() => Promise.resolve(new Response('[]', { status: 200 }))));
    await expect(api.page('/pulls')).resolves.toEqual({ items: [], total: undefined });
  });
});
