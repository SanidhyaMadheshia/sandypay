/* SandyPay checkout.js: open the hosted checkout in a modal on the merchant's page.
 *
 *   <script src="http://127.0.0.1:8080/checkout.js"></script>
 *   SandyPay.open({
 *     checkoutUrl,                       // from POST /v1/checkout/sessions (your server)
 *     onSuccess: ({ payment_id, order_id }) => verifyOnServer(payment_id),
 *     onFailure: ({ payment_id, failure_reason }) => {},  // each failed attempt; modal stays open
 *     onClose:   () => {},
 *   });
 *
 * The callback is a UX hint only. Confirm the payment on your server with
 * GET /v1/payments/{id} or the payment.succeeded webhook before fulfilling.
 */
(function () {
  'use strict';
  var script = document.currentScript;
  // Only trust messages from the server that served this file.
  var origin = script ? new URL(script.src).origin : location.origin;

  function open(opts) {
    if (!opts || !opts.checkoutUrl) throw new Error('SandyPay.open: checkoutUrl is required');
    if (new URL(opts.checkoutUrl, location.href).origin !== origin) {
      throw new Error('SandyPay.open: checkoutUrl must be on ' + origin);
    }
    var overlay = document.createElement('div');
    overlay.setAttribute('role', 'dialog');
    overlay.setAttribute('aria-modal', 'true');
    overlay.setAttribute('aria-label', 'SandyPay checkout');
    overlay.style.cssText = 'position:fixed;inset:0;z-index:2147483647;background:rgba(9,9,11,.55);display:grid;place-items:center;padding:16px';
    var frame = document.createElement('iframe');
    frame.src = opts.checkoutUrl;
    frame.title = 'SandyPay checkout';
    frame.style.cssText = 'width:100%;max-width:440px;height:min(720px,92vh);border:0;border-radius:16px;background:#fff;box-shadow:0 20px 60px rgba(0,0,0,.25)';
    var close = document.createElement('button');
    close.type = 'button';
    close.textContent = '×';
    close.setAttribute('aria-label', 'Close checkout');
    close.style.cssText = 'position:fixed;top:12px;right:16px;width:40px;height:40px;border:0;border-radius:999px;background:#fff;color:#18181b;font:24px/40px system-ui;text-align:center;padding:0;cursor:pointer;box-shadow:0 2px 8px rgba(0,0,0,.2)';
    overlay.append(frame, close);

    var done = false;
    function teardown() {
      window.removeEventListener('message', onMessage);
      document.removeEventListener('keydown', onKey);
      overlay.remove();
    }
    function finish(cb, data) {
      if (done) return;
      done = true;
      setTimeout(function () { teardown(); if (cb) cb(data); }, 900); // let the customer see the result
    }
    function onMessage(e) {
      if (e.origin !== origin || e.source !== frame.contentWindow) return;
      var d = e.data || {};
      if (d.type !== 'sandypay.payment') return;
      if (d.status === 'succeeded') finish(opts.onSuccess, d);
      else if (d.status === 'failed' && opts.onFailure) opts.onFailure(d); // modal stays open so the customer can retry
    }
    function onKey(e) { if (e.key === 'Escape') dismiss(); }
    function dismiss() { if (!done) { done = true; teardown(); if (opts.onClose) opts.onClose(); } }

    close.onclick = dismiss;
    window.addEventListener('message', onMessage);
    document.addEventListener('keydown', onKey);
    document.body.append(overlay);
    frame.focus();
    return { close: dismiss };
  }

  window.SandyPay = { open: open };
})();