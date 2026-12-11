// node --test scripts/publish-npm-packages.test.mjs
//
// Runs publish-npm-packages.sh against a stand-in `npm` that records its calls, so the
// dist-tag the script really passes to `npm publish` is what gets checked.

import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const SCRIPT = path.join(path.dirname(fileURLToPath(import.meta.url)), 'publish-npm-packages.sh');

// latest: what the registry says @qualflare/cli's `latest` is, or null for a failed lookup.
function run(version, latest) {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qf-npm-publish-'));
  for (const name of ['cli-darwin-arm64', 'cli']) {
    const dir = path.join(tmp, 'dist', 'npm', '@qualflare', name);
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(path.join(dir, 'package.json'), JSON.stringify({ name: `@qualflare/${name}`, version }));
  }
  const bin = path.join(tmp, 'bin');
  fs.mkdirSync(bin);
  const log = path.join(tmp, 'npm.log');
  fs.writeFileSync(
    path.join(bin, 'npm'),
    `#!/bin/sh
echo "$*" >> "${log}"
case "$1 $3" in
  "view dist-tags.latest") ${latest === null ? 'exit 1' : `echo "${latest}"`} ;;
  "view version") exit 1 ;;
esac
exit 0
`,
    { mode: 0o755 },
  );
  const res = spawnSync('bash', [SCRIPT, version], {
    cwd: tmp,
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
    encoding: 'utf8',
  });
  const calls = fs.existsSync(log) ? fs.readFileSync(log, 'utf8').trim().split('\n') : [];
  fs.rmSync(tmp, { recursive: true, force: true });
  return { status: res.status, output: res.stdout + res.stderr, publishes: calls.filter((c) => c.startsWith('publish ')) };
}

test('an older release is published under backfill, so latest stays put', () => {
  const r = run('0.8.0', '0.9.1');
  assert.equal(r.status, 0, r.output);
  assert.equal(r.publishes.length, 2, r.output);
  for (const call of r.publishes) assert.match(call, /--tag backfill(\s|$)/);
});

test('a newer release is published under latest, platform packages first', () => {
  const r = run('0.9.2', '0.9.1');
  assert.equal(r.status, 0, r.output);
  assert.equal(r.publishes.length, 2, r.output);
  for (const call of r.publishes) assert.match(call, /--tag latest(\s|$)/);
  assert.match(r.publishes[0], /cli-darwin-arm64/);
  assert.match(r.publishes[1], /@qualflare\/cli(\s|$)/);
});

test('a failed lookup of latest publishes nothing', () => {
  const r = run('0.9.2', null);
  assert.notEqual(r.status, 0, r.output);
  assert.equal(r.publishes.length, 0, r.output);
});
