// SPDX-License-Identifier: Apache-2.0
// Standalone harness: `pnpm dev` (and the embedded /ui/index.html). Scope
// normally provides the theme and registers @voidable/ui; here we load both.
//
// Query parameters: ?theme=light|dark, ?api=<base>, ?fort=<name>,
// ?connected=false. Other parameters are passed to the app as the route.
import '@voidable/theme';
import '@voidable/ui';
import { mount } from './index';

const params = new URLSearchParams(window.location.search);
const theme = params.get('theme') ?? sessionStorage.getItem('combine-dev-theme');
if (theme) sessionStorage.setItem('combine-dev-theme', theme);
if (theme === 'light' || theme === 'dark') document.documentElement.setAttribute('data-theme', theme);

const root = document.getElementById('root')!;
const path = window.location.pathname.replace(/^\/ui(?=\/|$)/, '');
const route = path.startsWith('/combine') || path.startsWith('/forts/') ? `${path}${window.location.search}` : '/combine';

mount(root, {
  fort: params.get('fort') ?? undefined,
  apiBase: params.get('api') ?? '',
  connected: params.get('connected') !== 'false',
  route,
});
