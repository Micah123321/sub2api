import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';

const temp = await fs.mkdtemp(path.join(os.tmpdir(), 'xboard-bundle-'));
const token = 'synthetic-bridge-smoke-token-00000000000000';
const adminKey = 'synthetic-admin-key';
Object.assign(process.env, {
  NODE_ENV: 'test', SQLITE_PATH: path.join(temp, 'fixture.sqlite'),
  PLUGIN_SECRET: 'synthetic-secret-000000000000000000000000',
  SUB2API_BASE_URL: 'http://127.0.0.1:1',
  XBOARD_REWARDS_TOKEN: token, XBOARD_REWARDS_ADMIN_API_KEY: adminKey,
  FREE_AUTO_ACTIVE_ENABLED: 'false', PLUS_RATE_LIMIT_REFRESH_ENABLED: 'false',
  PLUS_USAGE_ALERTS_ENABLED: 'false', PLUS_EXPIRY_ENABLED: 'false'
});

const ref = 'fixture-' + 'x'.repeat(192);
const base = '/api/integrations/xboard/rewards';
const fixture = { external_ref: ref, id: 1, code: 'SYNTHETIC-NOT-REDEEMABLE',
  type: 'balance', value: 10, status: 'unused', expires_at: null, used_at: null };
const originalFetch = globalThis.fetch;
let app, db, config;
let current = null;
let mode = 'normal';
let upstreamCalls = 0;
const checks = [];

globalThis.fetch = async (url, options) => {
  upstreamCalls++;
  const endpoint = new URL(url);
  const expectedPath = '/api/v1/admin/redeem-codes/external-rewards';
  assert.equal(endpoint.origin, 'http://127.0.0.1:1');
  assert.equal(options.headers['x-api-key'], adminKey);
  assert.equal(options.headers['Idempotency-Key'], ref);
  assert.equal(options.headers.Authorization, undefined);
  assert.equal(options.headers.cookie, undefined);
  assert.equal(options.redirect, 'error');
  if (mode === 'network-error') throw new Error('Synthetic transport failure');
  if (mode === 'conflict') return Response.json({ message: 'Synthetic conflict' }, { status: 409 });
  if (mode === 'wrong-reference') return Response.json({ code: 0, data: { ...fixture, external_ref: 'other' } });
  if (mode === 'wrong-amount') return Response.json({ code: 0, data: { ...fixture, value: 11 } });
  if (mode.startsWith('unconfirmed-expiration-')) return Response.json({ code: 0, data: { ...fixture, status: mode.slice('unconfirmed-expiration-'.length) } });
  if (endpoint.pathname === expectedPath) {
    assert.equal(options.method, 'POST');
    assert.deepEqual(JSON.parse(options.body), { external_ref: ref, amount_usd: '10.00' });
    current ??= { ...fixture };
  } else if (endpoint.pathname === expectedPath + '/' + ref + '/expire') {
    assert.equal(options.method, 'POST');
    assert.equal(options.body, undefined);
    if (current) current = { ...current, status: 'expired' };
  } else {
    assert.equal(endpoint.pathname, expectedPath + '/' + ref);
    assert.equal(options.method, 'GET');
    assert.equal(options.body, undefined);
  }
  return current ? Response.json({ code: 0, data: current })
    : Response.json({ code: 404, reason: 'REDEEM_CODE_NOT_FOUND', message: 'Synthetic reference absent' }, { status: 404 });
};

try {
  ({ config } = await import('../dist/server/config.js'));
  // Exercise the compiled environment parser; assigning to config would hide a missing key.
  assert.equal(config.XBOARD_REWARDS_TOKEN, token, 'Compiled integration token parser is missing');
  assert.equal(config.XBOARD_REWARDS_ADMIN_API_KEY, adminKey, 'Compiled integration key parser is missing');
  checks.push('compiled environment parser retains both integration credentials');
  ({ db } = await import('../dist/server/database.js'));
  const { buildApp } = await import('../dist/server/app.js');
  app = await buildApp();
  app.log.level = 'silent';
  const headers = { authorization: 'Bearer ' + token };
  const payload = { external_ref: ref, amount_usd: '10.00' };
  const issue = () => app.inject({ method: 'POST', url: base, headers, payload });
  const lookup = () => app.inject({ method: 'GET', url: base + '/' + ref, headers });
  const expire = () => app.inject({ method: 'POST', url: base + '/' + ref + '/expire', headers });

  for (const [method, url] of [['POST', base], ['GET', base + '/' + ref], ['POST', base + '/' + ref + '/expire']]) {
    assert.equal((await app.inject({ method, url })).statusCode, 401);
  }
  assert.equal(upstreamCalls, 0);
  checks.push('all three compiled routes require dedicated credentials before upstream access');
  const missing = await lookup();
  assert.equal(missing.statusCode, 404);
  assert.equal(missing.json().error.code, 'EXTERNAL_REWARD_NOT_FOUND');
  checks.push('missing reference is an upstream error rather than an absent local route');

  const beforeInvalidInput = upstreamCalls;
  for (const amount of ['0', '1.001']) {
    assert.equal((await app.inject({ method: 'POST', url: base, headers, payload: { ...payload, amount_usd: amount } })).statusCode, 400);
  }
  assert.equal((await app.inject({ method: 'POST', url: base + '/' + ref + '/expire', headers, payload: {} })).statusCode, 400);
  assert.equal(upstreamCalls, beforeInvalidInput);
  checks.push('invalid monetary precision, zero amount and expiration body are rejected before upstream access');

  for (let i = 0; i < 2; i++) {
    const issued = await issue();
    assert.equal(issued.statusCode, 200);
    assert.deepEqual(issued.json().data, fixture);
  }
  const found = await lookup();
  assert.equal(found.statusCode, 200);
  assert.deepEqual(found.json().data, fixture);
  checks.push('200-character reference, issuance replay and lookup preserve the same result');

  for (const failure of ['wrong-reference', 'wrong-amount', 'conflict', 'network-error']) {
    mode = failure;
    const failed = await issue();
    assert.equal(failed.statusCode, failure === 'conflict' ? 409 : 502);
    for (const secret of [token, adminKey, fixture.code]) assert.ok(!failed.body.includes(secret));
  }
  checks.push('reference and amount mismatches, conflicts and network failures stay errors');
  for (const status of ['unused', 'used']) {
    mode = 'unconfirmed-expiration-' + status;
    assert.equal((await expire()).statusCode, 502);
  }
  checks.push('expiration requires confirmed expired status from upstream');
  mode = 'normal';
  for (let i = 0; i < 2; i++) {
    const expired = await expire();
    assert.equal(expired.statusCode, 200);
    assert.deepEqual(expired.json().data, { ...fixture, status: 'expired' });
  }
  assert.equal((await lookup()).json().data.status, 'expired');
  checks.push('compiled expiration route is repeatable and subsequent lookup confirms expiration');
  assert.equal((await app.inject({ method: 'GET', url: '/api/health' })).statusCode, 200);
  checks.push('unrelated health route remains available');
  console.log(JSON.stringify({ passed: true, checks, synthetic: true, upstream_network_requests: 0 }));
} finally {
  globalThis.fetch = originalFetch;
  if (app) await app.close();
  if (db) db.close();
  await fs.rm(temp, { recursive: true, force: true });
}
