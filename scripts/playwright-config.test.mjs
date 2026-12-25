import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';

function configFor(ci) {
  const result = spawnSync(
    process.execPath,
    [
      '--input-type=module',
      '-e',
      "import config from './web/playwright.config.ts'; console.log(JSON.stringify(config));",
    ],
    {
      cwd: new URL('..', import.meta.url),
      env: { ...process.env, CI: ci },
      encoding: 'utf8',
      windowsHide: true,
    },
  );
  assert.equal(result.status, 0, result.stderr);
  return JSON.parse(result.stdout);
}

test('CI keeps one worker per isolated server without parallelizing stateful tests within a file', () => {
  const config = configFor('true');
  assert.equal(config.workers, 1);
  assert.equal(config.fullyParallel, false);
  assert.equal(config.retries, 1);
  assert.equal(config.webServer.reuseExistingServer, false);
});

test('local browser runs keep one worker and reuse the development server', () => {
  const config = configFor('');
  assert.equal(config.workers, 1);
  assert.equal(config.fullyParallel, false);
  assert.equal(config.retries, 0);
  assert.equal(config.webServer.reuseExistingServer, true);
});

test('browser checks use four independent shards and preserve every shard result', () => {
  const workflow = readFileSync(new URL('../.github/workflows/code-check.yml', import.meta.url), 'utf8');
  const browser = workflow.split(/\r?\n  browser:\r?\n/)[1];
  assert.ok(browser);
  assert.match(browser, /fail-fast: false/);
  assert.match(browser, /shard: \[1, 2, 3, 4\]/);
  assert.ok(browser.includes('pnpm test:e2e --shard=${{ matrix.shard }}/4'));
  assert.ok(browser.includes('name: browser-results-${{ matrix.shard }}'));
  assert.match(browser, /if: always\(\)/);
});

test('both CI browser entry points install only the Chromium headless shell and its system dependencies', () => {
  for (const name of ['code-check.yml', 'release.yml']) {
    const workflow = readFileSync(new URL(`../.github/workflows/${name}`, import.meta.url), 'utf8');
    assert.match(workflow, /playwright install --with-deps --only-shell chromium/);
  }
});
