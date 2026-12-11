#!/usr/bin/env python3
"""A tiny fake merchant (think: BookMyShow clone) that embeds SandyPay with checkout.js.

    python3 scripts/demo_merchant.py      # then open http://127.0.0.1:3000

It plays the merchant's backend: creates the order and checkout session with the
secret API key (never sent to the browser), and verifies the payment server-side.
"""
import http.server
import json
import time
import urllib.request

API = "http://127.0.0.1:8080"
KEY = "sk_test_sandypay_local_only"  # local sandbox key only

PAGE = """<!doctype html><html><head><meta charset="utf-8"><title>Demo cinema</title>
<style>body{font-family:system-ui;max-width:520px;margin:60px auto;padding:0 20px}
button{height:44px;padding:0 20px;border:0;border-radius:9px;background:#18181b;color:#fff;font:inherit;cursor:pointer}
#log{margin-top:20px;white-space:pre-wrap;font:13px ui-monospace,monospace;color:#3f3f46}</style></head>
<body><h1>Interstellar · Seat F12</h1><p>₹350.00 · Demo cinema (SandyPay sandbox)</p>
<button id="buy">Pay with SandyPay</button><div id="log"></div>
<script src="%(api)s/checkout.js"></script>
<script>
const log = (m) => document.getElementById('log').textContent += m + '\\n';
document.getElementById('buy').onclick = async () => {
  const { checkout_url } = await (await fetch('/create', { method: 'POST' })).json();
  log('checkout opened');
  SandyPay.open({
    checkoutUrl: checkout_url,
    onSuccess: async (d) => {
      log('browser says succeeded: ' + d.payment_id + ' (not trusted yet)');
      const v = await (await fetch('/verify?payment_id=' + d.payment_id)).json();
      log('server verified: ' + v.status + ' → ' + (v.status === 'succeeded' ? 'SEAT CONFIRMED' : 'not confirmed'));
    },
    onFailure: (d) => log('attempt failed: ' + d.failure_reason + ' (customer can retry)'),
    onClose: () => log('customer closed checkout'),
  });
};
</script></body></html>""" % {"api": API}


def call(method, path, body=None, idem=None):
    req = urllib.request.Request(API + path, method=method, data=json.dumps(body).encode() if body else None)
    req.add_header("Authorization", "Bearer " + KEY)
    req.add_header("Content-Type", "application/json")
    if idem:
        req.add_header("Idempotency-Key", idem)
    with urllib.request.urlopen(req, timeout=10) as r:
        return json.load(r)


class Handler(http.server.BaseHTTPRequestHandler):
    def send(self, code, ctype, body):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/":
            return self.send(200, "text/html; charset=utf-8", PAGE.encode())
        if self.path.startswith("/verify?payment_id="):
            pid = self.path.split("=", 1)[1]
            if not pid.startswith("pay_") or not pid[4:].isalnum():
                return self.send(400, "application/json", b'{"error":"bad id"}')
            return self.send(200, "application/json", json.dumps(call("GET", "/v1/payments/" + pid)).encode())
        self.send(404, "text/plain", b"not found")

    def do_POST(self):
        if self.path != "/create":
            return self.send(404, "text/plain", b"not found")
        booking = "booking_%d" % int(time.time() * 1000)
        order = call("POST", "/v1/orders", {"amount_minor": 35000, "currency": "INR", "receipt": booking}, idem=booking)
        session = call("POST", "/v1/checkout/sessions", {"order_id": order["id"]})
        self.send(200, "application/json", json.dumps({"checkout_url": session["checkout_url"]}).encode())


if __name__ == "__main__":
    print("demo merchant on http://127.0.0.1:3000")
    http.server.ThreadingHTTPServer(("127.0.0.1", 3000), Handler).serve_forever()