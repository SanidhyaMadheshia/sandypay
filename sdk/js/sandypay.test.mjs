// Run: node --test sdk/js/sandypay.test.mjs
import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import { test } from 'node:test';

import { SandyPay, verifyWebhook } from './sandypay.mjs';

const sign = (secret, body, ts) => `t=${ts},v1=${createHmac('sha256', secret).update(`${ts}.`).update(body).digest('hex')}`;

test('verifyWebhook accepts a valid signature and rejects tampering, wrong secret, and replay', () => {
  const body = Buffer.from('{"id":"evt_1","type":"payment.succeeded"}');
  const now = Date.now();
  const ts = Math.floor(now / 1000);
  assert.equal(verifyWebhook('whsec_x', sign('whsec_x', body, ts), body, now).id, 'evt_1');
  assert.throws(() => verifyWebhook('whsec_x', sign('whsec_x', body, ts), Buffer.from('{"id":"evt_2"}'), now));
  assert.throws(() => verifyWebhook('whsec_other', sign('whsec_x', body, ts), body, now));
  assert.throws(() => verifyWebhook('whsec_x', sign('whsec_x', body, ts - 3600), body, now));
  assert.throws(() => verifyWebhook('whsec_x', 'garbage', body, now));
});

test('client requires an API key', () => {
  assert.throws(() => new SandyPay({}));
});