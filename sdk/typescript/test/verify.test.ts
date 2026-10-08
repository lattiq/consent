import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

import {
  canonicalize,
  type Evidence,
  type Jwks,
  verify,
} from '../src/index.ts';

const dir = new URL('../../testdata/', import.meta.url);
const evidenceText = readFileSync(new URL('evidence.json', dir), 'utf8');
const jwks = JSON.parse(
  readFileSync(new URL('jwks.json', dir), 'utf8')
) as Jwks;
const load = (text = evidenceText) => JSON.parse(text) as Evidence;

test('the fixture export verifies', async () => {
  const report = await verify(load(), jwks);
  assert.deepEqual(report.failures, []);
  assert.equal(report.ok, true);
});

test('the report names the six checks in order', async () => {
  const report = await verify(load(), jwks);
  assert.deepEqual(report.checks, [
    'signature',
    'event_hashes',
    'chain_links',
    'chain_head',
    'artefact_signature',
    'notice_hashes',
  ]);
});

test('a tampered artefact fails its own signature', async () => {
  const doc = load();
  doc.artefact.config_version += 1;
  const report = await verify(doc, jwks);
  assert.ok(report.failures.some(f => f.check === 'artefact_signature'));
});

test('a notice text that does not hash to its claim is rejected', async () => {
  const doc = load();
  doc.notices[0]!.text += ' ';
  const report = await verify(doc, jwks);
  assert.ok(report.failures.some(f => f.check === 'notice_hashes'));
});

test('a one-byte mutation is rejected', async () => {
  const mutated = evidenceText.replace('"channel": "app"', '"channel": "apq"');
  assert.notEqual(mutated, evidenceText);
  const report = await verify(load(mutated), jwks);
  assert.equal(report.ok, false);
  assert.ok(report.failures.some(f => f.check === 'signature'));
  assert.ok(
    report.failures.some(
      f => f.check === 'event_hashes' || f.check === 'chain_links'
    )
  );
});

test('a truncated chain fails the head check', async () => {
  const doc = load();
  doc.events.pop();
  const report = await verify(doc, jwks);
  assert.ok(report.failures.some(f => f.check === 'chain_head'));
});

test('a key retired before exported_at is rejected', async () => {
  const retired: Jwks = {
    keys: jwks.keys.map(k => ({ ...k, retired_at: '2026-10-08T04:00:00Z' })),
  };
  const report = await verify(load(), retired);
  assert.match(report.failures[0]?.message ?? '', /not valid at/);
});

test('an unknown kid is rejected', async () => {
  const report = await verify(load(), { keys: [] });
  assert.match(report.failures[0]?.message ?? '', /unknown kid/);
});

test('canonicalize sorts keys by UTF-16 units and rejects floats', () => {
  assert.equal(
    canonicalize({ b: 1, a: [true, null, 'x\n'], '\u{1F600}': 0, '～': 2 }),
    '{"a":[true,null,"x\\n"],"b":1,"\u{1F600}":0,"～":2}'
  );
  assert.throws(() => canonicalize({ a: 1.5 }), RangeError);
  assert.throws(() => canonicalize({ a: 2 ** 53 }), RangeError);
});
