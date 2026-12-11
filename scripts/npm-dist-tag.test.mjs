// node --test scripts/npm-dist-tag.test.mjs
//
// `latest` is what `npm install @qualflare/cli` hands out. On 2026-12-10 a backfill of
// 0.8.0 was published after 0.9.0 with the default tag, and `latest` went back to 0.8.0
// until the next release. These pin the rule that prevents that.

import assert from 'node:assert/strict';
import { test } from 'node:test';

import { distTag } from './npm-dist-tag.mjs';

test('a newer release takes latest', () => {
  assert.equal(distTag('0.9.2', '0.9.1'), 'latest');
});

test('an older release published after a newer one does not take latest', () => {
  assert.equal(distTag('0.8.0', '0.9.0'), 'backfill');
});

test('versions compare as numbers, not text', () => {
  assert.equal(distTag('0.10.0', '0.9.1'), 'latest');
  assert.equal(distTag('0.9.0', '0.10.0'), 'backfill');
  assert.equal(distTag('1.0.0', '0.99.99'), 'latest');
});

test('re-running the release that is already latest keeps latest', () => {
  assert.equal(distTag('0.9.1', '0.9.1'), 'latest');
});

test('the first release, with nothing on latest yet, takes latest', () => {
  assert.equal(distTag('0.1.0', ''), 'latest');
});

test('a prerelease goes to next, whatever latest is', () => {
  assert.equal(distTag('0.9.2-rc.1', '0.9.1'), 'next');
  assert.equal(distTag('0.8.0-rc.1', '0.9.1'), 'next');
});

test('a malformed version is refused rather than guessed', () => {
  assert.throws(() => distTag('0.9', '0.9.1'), /version/);
  assert.throws(() => distTag('0.9.2', 'latest'), /version/);
});
