import { fileURLToPath } from 'node:url';
import { generateSW } from 'workbox-build';
import { productionManifest } from './pwa-asset-graph.mjs';

// The complete docs search index exceeds Workbox's 2 MiB default. Keep offline
// search available, with an explicit ceiling and fatal warnings. The ceiling
// was 3 MiB (#679), then 4 MiB (#814), and is 6 MiB since the index passed
// 4 MiB (ci-dev run 47655095545).
export const precacheCeilingBytes = 6 * 1024 * 1024;

// Fails the build well before a precached file reaches the ceiling, so the
// next raise is a decision rather than a red dev.
export function precacheHeadroomWarnings(manifest, ceiling = precacheCeilingBytes) {
  const limit = Math.floor(ceiling * 0.9);
  return manifest
    .filter(({ size }) => size > limit)
    .map(({ url, size }) => `${url} is ${size} bytes, over 90% (${limit} bytes) of the ${ceiling}-byte precache ceiling in scripts/build-pwa.mjs; shrink the file or raise the ceiling as a deliberate decision`);
}

export async function buildPwa(distUrl, graph) {
  const dist = fileURLToPath(distUrl);
  const { count, size, warnings } = await generateSW({
    cleanupOutdatedCaches: true,
    clientsClaim: true,
    globDirectory: dist,
    globIgnores: ['sw.js', 'prototypes/**/*', 'prototype/**/*'],
    globPatterns: ['**/*.{css,html,js,json,png,svg,txt,webmanifest,woff,woff2}'],
    manifestTransforms: [async (manifest) => {
      const production = await productionManifest(manifest, distUrl, graph);
      return { manifest: production, warnings: precacheHeadroomWarnings(production) };
    }],
    ignoreURLParametersMatching: [/^deployment$/, /^utm_/, /^fbclid$/],
    inlineWorkboxRuntime: true,
    maximumFileSizeToCacheInBytes: precacheCeilingBytes,
    skipWaiting: true,
    sourcemap: false,
    swDest: fileURLToPath(new URL('sw.js', distUrl)),
  });

  if (warnings.length > 0) {
    throw new Error(`PWA build warnings:\n${warnings.join('\n')}`);
  }
  if (count === 0) {
    throw new Error('PWA build produced an empty precache manifest');
  }

  console.log(`PWA precached ${count} files (${size} bytes)`);
}
