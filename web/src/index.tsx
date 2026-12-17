// SPDX-License-Identifier: Apache-2.0
// Module-federation entry of the Combine UI (exposed as `combine/index`).
import { render } from '@solidjs/web';
import { setAPIBase } from './client';
import { App } from './components/app';

export interface MountProps {
  fort?: string;
  apiBase?: string;
  connected: boolean;
  route?: string;
}

const roots = new WeakMap<HTMLElement, () => void>();

export function mount(el: HTMLElement, props: MountProps) {
  unmount(el);
  setAPIBase(props.apiBase ?? '');
  const dispose = render(() => <App connected={props.connected} route={props.route} fort={props.fort} />, el);
  roots.set(el, dispose);
}

export function unmount(el: HTMLElement) {
  const dispose = roots.get(el);
  if (dispose) {
    dispose();
    roots.delete(el);
  }
}

export const manifest = {
  name: 'combine' as const,
  label: 'Combine' as const,
  route: '/combine' as const,
  display: 'menu' as const,
};
