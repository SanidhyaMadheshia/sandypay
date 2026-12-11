// SandyPay sandbox client for Node 18+ (uses built-in fetch and node:crypto; no dependencies).
import { createHmac, timingSafeEqual } from 'node:crypto';

export class SandyPayError extends Error {
  constructor(status, code, message) {
    super(`sandypay: ${status} ${code}: ${message}`);
    this.status = status;
    this.code = code;
  }
}

export class SandyPay {
  constructor({ baseUrl = 'http://127.0.0.1:8080', apiKey }) {
    if (!apiKey) throw new Error('apiKey is required');
    this.baseUrl = baseUrl.replace(/\/+$/, '');
    this.apiKey = apiKey;
  }

  /** Safe to retry with the same idempotencyKey. amountMinor is paise (49900 = ₹499). */
  createOrder({ idempotencyKey, amountMinor, receipt = '' }) {
    return this.#request('POST', '/v1/orders', { amount_minor: amountMinor, currency: 'INR', receipt }, idempotencyKey);
  }

  /** Returns { id, checkout_url, ... }; redirect the customer to checkout_url. */
  createCheckoutSession({ orderId, returnUrl = '' }) {
    return this.#request('POST', '/v1/checkout/sessions', { order_id: orderId, return_url: returnUrl });
  }

  /** Source of truth. Never fulfil from a browser redirect alone. */
  getPayment(paymentId) {
    return this.#request('GET', `/v1/payments/${encodeURIComponent(paymentId)}`);
  }

  /** Safe to retry with the same idempotencyKey. */
  refund({ idempotencyKey, paymentId, amountMinor, reason = '' }) {
    return this.#request('POST', `/v1/payments/${encodeURIComponent(paymentId)}/refunds`,
      { amount_minor: amountMinor, reason }, idempotencyKey);
  }

  async #request(method, path, body, idempotencyKey) {
    const headers = { Authorization: `Bearer ${this.apiKey}`, 'Content-Type': 'application/json' };
    if (idempotencyKey) headers['Idempotency-Key'] = idempotencyKey;
    const res = await fetch(this.baseUrl + path, {
      method, headers, body: body ? JSON.stringify(body) : undefined, signal: AbortSignal.timeout(10_000),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new SandyPayError(res.status, data.error?.code ?? 'unknown', data.error?.message ?? res.statusText);
    return data;
  }
}

/**
 * Verify a webhook against the RAW body (Buffer or string, exactly as received).
 * Returns the parsed event, or throws. Dedupe on event.id: delivery is at-least-once.
 */
export function verifyWebhook(secret, signatureHeader, rawBody, now = Date.now()) {
  const parts = Object.fromEntries(String(signatureHeader ?? '').split(',').map((p) => p.split('=')));
  const ts = Number(parts.t);
  if (!Number.isInteger(ts) || !parts.v1) throw new Error('sandypay: invalid webhook signature');
  if (Math.abs(now / 1000 - ts) > 300) throw new Error('sandypay: stale webhook timestamp');
  const expected = createHmac('sha256', secret).update(`${parts.t}.`).update(rawBody).digest('hex');
  const a = Buffer.from(expected);
  const b = Buffer.from(parts.v1);
  if (a.length !== b.length || !timingSafeEqual(a, b)) throw new Error('sandypay: invalid webhook signature');
  return JSON.parse(rawBody.toString());
}