// Run: node --experimental-strip-types lib/session.check.ts
import assert from 'node:assert/strict';

import { formatAmount, parseSessionId } from './session.ts';

assert.equal(parseSessionId('sandypay://pay?session=cs_abc123'), 'cs_abc123');
assert.equal(parseSessionId('http://127.0.0.1:8080/checkout/cs_abc123'), 'cs_abc123');
assert.equal(parseSessionId('  cs_abc123 '), 'cs_abc123');
assert.equal(parseSessionId('upi://pay?pa=x@y'), null);
assert.equal(parseSessionId('%E0%A4%A'), null);
assert.equal(formatAmount(49900), '₹499.00');
assert.equal(formatAmount(5), '₹0.05');
console.log('session helpers ok');