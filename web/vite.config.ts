import { defineConfig } from 'vite';
import solid from '@solidjs/vite-plugin';
import { federation } from '@module-federation/vite';

// The dev server proxies /api to a running Combine (COMBINE_URL, default
// http://127.0.0.1:23232) so `pnpm dev` works against real data.
const combineURL = process.env.COMBINE_URL ?? 'http://127.0.0.1:23232';

export default defineConfig({
  plugins: [
    solid(),
    federation({
      name: 'combine',
      filename: 'remoteEntry.js',
      exposes: {
        './index': './src/index.tsx',
      },
      // Solid is intentionally not shared: each remote bundles its own copy
      // (Solid 2 permanently unshared, #workfort#1092).
      shared: {
        '@voidable/ui': { singleton: true },
      },
    }),
  ],
  server: {
    proxy: { '/api': { target: combineURL, changeOrigin: true } },
  },
  // Relative asset URLs: the build is served under /ui/ by Combine and
  // loaded through Scope's proxy from yet another prefix.
  base: './',
  build: { target: 'esnext', outDir: 'dist' },
});
