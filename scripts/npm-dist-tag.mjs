#!/usr/bin/env node
// Choose the npm dist-tag for a publish of the @qualflare/cli set.
//
//   node scripts/npm-dist-tag.mjs <version> [<current latest>]
//
// `latest` is what `npm install @qualflare/cli` hands out, so it only moves forward:
//   - a prerelease goes to `next`, so nobody is handed a release candidate;
//   - a release older than the current `latest` goes to `backfill`. On 2026-12-10 a
//     backfill of 0.8.0 published after 0.9.0 took `latest` back to 0.8.0;
//   - anything else, including a re-run of the current `latest`, takes `latest`.

import process from 'node:process';
import { pathToFileURL } from 'node:url';

const RELEASE = /^(\d+)\.(\d+)\.(\d+)(?:-[0-9A-Za-z.-]+)?$/;

function parse(version) {
  const m = RELEASE.exec(version);
  if (!m) throw new Error(`not a version: '${version}' (expected x.y.z or x.y.z-pre)`);
  return { parts: m.slice(1, 4).map(Number), prerelease: version.includes('-') };
}

export function distTag(version, currentLatest) {
  const next = parse(version);
  if (next.prerelease) return 'next';
  if (!currentLatest) return 'latest';
  const current = parse(currentLatest);
  for (let i = 0; i < 3; i++) {
    if (next.parts[i] !== current.parts[i]) {
      return next.parts[i] > current.parts[i] ? 'latest' : 'backfill';
    }
  }
  return 'latest';
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    console.log(distTag(process.argv[2] ?? '', process.argv[3] ?? ''));
  } catch (err) {
    console.error(`error: ${err.message}`);
    process.exit(1);
  }
}
