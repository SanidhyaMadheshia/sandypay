package httpapi

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"

	"github.com/skip2/go-qrcode"

	"sandypay/internal/payment"
)

type checkoutPageData struct {
	SessionID string
	Amount    string
	Receipt   string
	ReturnURL string
}

var checkoutTemplate = template.Must(template.New("checkout").Parse(checkoutHTML))

func (s *Server) createCheckoutSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrderID   string `json:"order_id"`
		ReturnURL string `json:"return_url"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	merchantID := r.Context().Value(merchantKey).(string)
	session, err := s.checkout.CreateSession(r.Context(), merchantID, req.OrderID, req.ReturnURL)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	session.URL = requestBaseURL(r) + "/checkout/" + session.ID
	writeJSON(w, http.StatusCreated, session)
}

func (s *Server) getCheckoutSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.checkout.Get(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	session.URL = requestBaseURL(r) + "/checkout/" + session.ID
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) checkoutPay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AttemptID  string `json:"attempt_id"`
		Method     string `json:"method"`
		VPA        string `json:"vpa"`
		PIN        string `json:"pin"`
		Instrument string `json:"instrument"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	p, err := s.checkout.Pay(r.Context(), r.PathValue("sessionID"), req.AttemptID, payment.PaymentRequest{
		Method: req.Method, VPA: req.VPA, PIN: req.PIN, Instrument: req.Instrument,
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePayment(w, p)
}

func (s *Server) checkoutPage(w http.ResponseWriter, r *http.Request) {
	session, err := s.checkout.Get(r.Context(), r.PathValue("sessionID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = checkoutTemplate.Execute(w, checkoutPageData{
		SessionID: session.ID,
		Amount:    fmt.Sprintf("₹%d.%02d", session.AmountMinor/100, session.AmountMinor%100),
		Receipt:   session.Receipt,
		ReturnURL: session.ReturnURL,
	})
}

func (s *Server) checkoutQR(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionID")
	if _, err := s.checkout.Get(r.Context(), sessionID); err != nil {
		http.NotFound(w, r)
		return
	}
	content := "sandypay://pay?session=" + url.QueryEscape(sessionID)
	png, err := qrcode.Encode(content, qrcode.Medium, 256)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

const checkoutHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>SandyPay Checkout</title>
  <style>
    :root { color-scheme: light; font-family: Inter, ui-sans-serif, system-ui, sans-serif; }
    * { box-sizing: border-box; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #f5f5f4; color: #18181b; padding: 24px; }
    main { width: 100%; max-width: 420px; background: white; border: 1px solid #e4e4e7; border-radius: 16px; padding: 24px; box-shadow: 0 8px 30px rgba(0,0,0,.06); }
    .brand { font-size: 14px; font-weight: 650; letter-spacing: -.01em; }
    .sandbox { float: right; font-size: 11px; border: 1px solid #d4d4d8; border-radius: 999px; padding: 3px 8px; color: #52525b; }
    h1 { font-size: 28px; margin: 28px 0 4px; letter-spacing: -.04em; }
    .muted { color: #71717a; font-size: 13px; }
    label { display: block; font-size: 13px; font-weight: 550; margin: 20px 0 7px; }
    select, input { width: 100%; height: 42px; border: 1px solid #d4d4d8; border-radius: 9px; padding: 0 12px; font: inherit; background: white; }
    button { width: 100%; height: 44px; margin-top: 20px; border: 0; border-radius: 9px; background: #18181b; color: white; font: inherit; font-weight: 600; cursor: pointer; }
    button:disabled { opacity: .55; cursor: wait; }
    .qr { display: grid; place-items: center; margin-top: 22px; padding-top: 18px; border-top: 1px solid #e4e4e7; }
    .qr img { width: 160px; height: 160px; }
    #status { min-height: 20px; margin-top: 16px; font-size: 14px; line-height: 1.5; }
    .success { color: #15803d; } .failed { color: #b91c1c; }
    a { color: #18181b; }
  </style>
</head>
<body data-return="{{.ReturnURL}}">
<main>
  <div class="brand">SandyPay <span class="sandbox">sandbox</span></div>
  <h1>{{.Amount}}</h1>
  <div class="muted">Receipt {{.Receipt}} · test payment only</div>

  <label for="method">Payment method</label>
  <select id="method">
    <option value="upi">UPI</option>
    <option value="card">Test card token</option>
    <option value="netbanking">Test netbanking</option>
  </select>

  <label for="instrument" id="instrument-label">UPI VPA</label>
  <input id="instrument" value="success@sandypay" autocomplete="off">

  <label for="pin">UPI PIN <span class="muted">(only for wallet VPAs)</span></label>
  <input id="pin" type="password" inputmode="numeric" autocomplete="off">

  <button id="pay">Pay {{.Amount}}</button>
  <div id="status" role="status" aria-live="polite"></div>

  <div class="qr">
    <img src="/checkout/{{.SessionID}}/qr.png" alt="QR code to pay with the SandyPay app">
    <div class="muted">Scan with the SandyPay app</div>
  </div>
</main>
<script>
  const sessionId = {{.SessionID}};
  const method = document.getElementById('method');
  const instrument = document.getElementById('instrument');
  const label = document.getElementById('instrument-label');
  const button = document.getElementById('pay');
  const statusEl = document.getElementById('status');
  const defaults = {
    upi: ['UPI VPA', 'success@sandypay'],
    card: ['Sandbox card token', 'tok_success'],
    netbanking: ['Sandbox bank', 'testbank_success']
  };
  method.onchange = () => {
    label.textContent = defaults[method.value][0];
    instrument.value = defaults[method.value][1];
  };
  const attemptKey = 'sandypay_attempt_' + sessionId;
  let attemptId = sessionStorage.getItem(attemptKey);
  if (!attemptId) {
    attemptId = crypto.randomUUID();
    sessionStorage.setItem(attemptKey, attemptId);
  }
  const embedded = window.parent !== window;
  // Only ids and status are sent, so the wildcard origin reveals nothing a session holder can't already see.
  function notifyParent(payment) {
    if (embedded) window.parent.postMessage({ type: 'sandypay.payment', payment_id: payment.id, order_id: payment.order_id,
      status: payment.status, failure_reason: payment.failure_reason || '' }, '*');
  }
  function show(payment) {
    if (payment.status === 'requires_action') {
      statusEl.textContent = 'Redirecting to your bank for OTP…';
      location.href = '/bank/3ds/' + payment.id + '?return=' + encodeURIComponent('/checkout/' + sessionId);
      return;
    }
    notifyParent(payment);
    statusEl.className = payment.status === 'succeeded' ? 'success' : payment.status === 'failed' ? 'failed' : '';
    if (payment.status === 'succeeded') {
      statusEl.textContent = 'Payment successful.';
      const ret = document.body.dataset.return;
      if (ret && !embedded) {
        statusEl.textContent = 'Payment successful. Redirecting…';
        const u = new URL(ret);
        u.searchParams.set('payment_id', payment.id);
        u.searchParams.set('order_id', payment.order_id);
        u.searchParams.set('status', payment.status);
        setTimeout(() => location.href = u.toString(), 1200);
      }
    } else if (payment.status === 'failed') {
      statusEl.textContent = 'Payment failed: ' + (payment.failure_reason || 'declined');
      attemptId = crypto.randomUUID();
      sessionStorage.setItem(attemptKey, attemptId);
      button.disabled = false;
    } else {
      statusEl.textContent = 'Payment pending. Waiting for bank confirmation…';
    }
  }
  async function poll() {
    const res = await fetch('/v1/checkout/' + sessionId);
    if (!res.ok) return;
    const session = await res.json();
    if (session.payment_status) {
      show({id: session.payment_id, order_id: session.order_id, status: session.payment_status, failure_reason: session.failure_reason});
    }
    if (session.status === 'open') setTimeout(poll, 1500);
  }
  button.onclick = async () => {
    button.disabled = true;
    statusEl.className = '';
    statusEl.textContent = 'Processing…';
    const body = { attempt_id: attemptId, method: method.value };
    if (method.value === 'upi') {
      body.vpa = instrument.value;
      body.pin = document.getElementById('pin').value;
    } else {
      body.instrument = instrument.value;
    }
    try {
      const res = await fetch('/v1/checkout/' + sessionId + '/pay', {
        method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)
      });
      const data = await res.json();
      if (!res.ok) {
        statusEl.className = 'failed';
        statusEl.textContent = data.error?.message || 'Payment could not be started';
        button.disabled = false;
        return;
      }
      show(data);
      if (data.status === 'pending' || data.status === 'processing') setTimeout(poll, 1000);
    } catch (e) {
      statusEl.className = 'failed';
      statusEl.textContent = 'Network error. Retry with the same attempt.';
      button.disabled = false;
    }
  };
  poll();
</script>
</body>
</html>`
