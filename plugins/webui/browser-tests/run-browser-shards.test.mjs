import assert from 'node:assert/strict';
import test from 'node:test';
import {scalediskPlan} from './run-browser-shards.mjs';

test('phone-only browser runs skip scaled-disk and report why', () => {
  assert.deepEqual(scalediskPlan('browser', ['browser-tests/room.spec.ts', '--project=phone']), {
    required: false,
    project: 'desktop',
    args: [],
    status: 'skipped',
    reason: 'the run selects no desktop tests',
  });
});

test('desktop browser runs require scaled-disk on desktop without focused filters', () => {
  assert.deepEqual(scalediskPlan('browser', ['browser-tests/room.spec.ts', '--project=desktop', '--grep', 'one case']), {
    required: true,
    project: 'desktop',
    args: ['--project=desktop'],
    status: 'pending',
  });
});

test('mixed browser runs require one desktop scaled-disk check without either project selector', () => {
  assert.deepEqual(scalediskPlan('browser', ['browser-tests/room.spec.ts', '--project=desktop', '--project=phone', '--grep', 'one case']), {
    required: true,
    project: 'desktop',
    args: ['--project=desktop'],
    status: 'pending',
  });
});

test('non-browser suites do not own the scaled-disk check', () => {
  assert.deepEqual(scalediskPlan('catalog', ['--project=desktop']), {
    required: false,
    project: 'desktop',
    args: [],
    status: 'not-applicable',
    reason: 'the catalog suite does not own the scaled-disk check',
  });
});
