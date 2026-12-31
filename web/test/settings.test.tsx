// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../src/index';
import { clearResourceCache } from '../src/lib/resource';
import { formatTokenFiles, parseTokenFiles } from '../src/lib/token-files';

window.scrollTo = () => {};

const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));
const reply = (body: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(body), { status }));

let el: HTMLElement;

async function open(route: string, answer: (path: string, init?: RequestInit) => Promise<Response> | undefined) {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation((url: string, init?: RequestInit) => answer(url.replace(/^.*\/api\/v1/, ''), init) ?? reply([])),
  );
  el = document.createElement('div');
  document.body.append(el);
  mount(el, { fort: 'main', apiBase: '', connected: true, route });
  await tick();
}

afterEach(() => {
  unmount(el);
  el.remove();
  clearResourceCache();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('server settings link', () => {
  const link = () => [...el.querySelectorAll('a')].find((a) => a.textContent?.includes('Server settings'));

  it.each([
    ['shown to an administrator', () => reply({ policy_admin: true }), true],
    ['hidden from others', () => reply({ policy_admin: false }), false],
    ['hidden when the caller is unknown', () => reply({ error: 'unauthorized' }, 401), false],
  ])('is %s', async (_, user, shown) => {
    await open('/combine', (path) => (path === '/user' ? user() : undefined));
    expect(el.querySelector('h1')?.textContent).toBe('Pull requests');
    expect(!!link()).toBe(shown);
  });
});

describe('token file rows', () => {
  const KEY = 'upstream_token_files';
  const field = (label: string) => el.querySelector(`void-input[aria-label="${label}"]`) as (HTMLElement & { value: string }) | null;
  const button = (name: string) =>
    [...el.querySelectorAll<HTMLElement>('void-button')].find((b) => (b.getAttribute('aria-label') ?? b.textContent?.trim()) === name)!;
  const click = async (name: string) => {
    button(name).dispatchEvent(new MouseEvent('click', { bubbles: true }));
    await tick();
  };
  const type = async (label: string, value: string) => {
    field(label)!.dispatchEvent(new CustomEvent('void-input', { bubbles: true, detail: { value } }));
    await tick();
  };

  it('edits one row per owner and sends the same list as before', async () => {
    const sent: string[] = [];
    const setting = { key: KEY, value: 'acme=/s/acme,kazw=/s/kazw,/s/default', source: 'database', default: '', description: '', value_type: 'SETTING_VALUE_TYPE_TEXT' };
    await open('/combine/settings', (path, init) => {
      if (path === '/settings') return reply({ settings: [setting] });
      if (path !== `/settings/${KEY}`) return undefined;
      const { value } = JSON.parse(String(init?.body)) as { value: string };
      sent.push(value);
      return reply({ ...setting, value });
    });
    await click(`Edit ${KEY}`);
    expect(el.querySelectorAll('.cmb-token-file')).toHaveLength(3);

    const second = field('Token file 2');
    await type('Token file 2', '/s/new');
    expect(field('Token file 2')).toBe(second); // typing keeps the field, and so the focus
    await click('Remove row 1');
    expect(el.querySelectorAll('.cmb-token-file')).toHaveLength(2);
    expect(field('Token file 1')).toBe(second);
    await click('Add row');
    await type('Owner 3', 'Work-Fort');
    await type('Token file 3', '/s/wf');
    await click('Add row'); // left empty
    await click('Save');
    expect(sent).toEqual(['kazw=/s/new,/s/default,Work-Fort=/s/wf']);
    expect(el.querySelector('.cmb-token-file')).toBeNull();
    expect(el.textContent).toContain(sent[0]);
  });

  it('converts between the value and rows', () => {
    const value = 'acme=/s/acme,/s/default';
    expect(parseTokenFiles(value)).toEqual([
      { owner: 'acme', path: '/s/acme' },
      { owner: '', path: '/s/default' },
    ]);
    expect(formatTokenFiles(parseTokenFiles(value))).toBe(value);
    expect(parseTokenFiles('')).toEqual([]);
    // An incomplete row is sent, so that the server refuses it instead of it getting lost.
    expect(formatTokenFiles([{ owner: ' acme ', path: '' }, { owner: '', path: ' ' }])).toBe('acme=');
  });
});
