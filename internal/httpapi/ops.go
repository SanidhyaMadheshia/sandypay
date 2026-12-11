package httpapi

import (
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"sandypay/internal/fakebank"
	"sandypay/internal/payment"
	"sandypay/internal/postgres"
)

var (
	pinPattern    = regexp.MustCompile(`^[0-9]{4,6}$`)
	returnPattern = regexp.MustCompile(`^/checkout/cs_[a-f0-9]+$`) // only our checkout pages: no open redirect

	//go:embed dashboard.html
	dashboardHTML []byte

	//go:embed checkout.js
	checkoutJS []byte

	threeDSTemplate = template.Must(template.New("3ds").Parse(threeDSHTML))
)

func (s *Server) listPayments(w http.ResponseWriter, r *http.Request) {
	payments, err := s.db.ListPayments(r.Context(), r.Context().Value(merchantKey).(string), limitParam(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"payments": payments})
}

func (s *Server) listSettlements(w http.ResponseWriter, r *http.Request) {
	settlements, err := s.db.Settlements(r.Context(), r.Context().Value(merchantKey).(string), limitParam(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settlements": settlements})
}

func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	report, err := s.db.Report(r.Context(), r.Context().Value(merchantKey).(string))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func limitParam(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < 1 || n > 100 {
		return 50
	}
	return n
}

func (s *Server) dashboard(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	noFraming(w)
	_, _ = w.Write(dashboardHTML)
}

func (s *Server) checkoutScript(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(checkoutJS)
}

// createBankAccount is open in the sandbox so wallet users can make test accounts.
func (s *Server) createBankAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		VPA          string `json:"vpa"`
		HolderName   string `json:"holder_name"`
		PIN          string `json:"pin"`
		BalanceMinor int64  `json:"balance_minor"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	req.VPA = strings.ToLower(strings.TrimSpace(req.VPA))
	req.HolderName = strings.TrimSpace(req.HolderName)
	fields := map[string]string{}
	if !payment.ValidVPA(req.VPA) || !strings.HasSuffix(req.VPA, "@sandypay") || fakebank.IsTestVPA(req.VPA) {
		fields["vpa"] = "must be name@sandypay and not a reserved test VPA"
	}
	if req.HolderName == "" || len(req.HolderName) > 60 {
		fields["holder_name"] = "must be 1..60 characters"
	}
	if !pinPattern.MatchString(req.PIN) {
		fields["pin"] = "must be 4-6 digits"
	}
	if req.BalanceMinor < 0 || req.BalanceMinor > 10_000_000 {
		fields["balance_minor"] = "must be between 0 and 10000000"
	}
	if len(fields) > 0 {
		s.fail(w, r, &payment.ValidationError{Fields: fields})
		return
	}
	account, err := s.db.CreateBankAccount(r.Context(), req.VPA, req.HolderName, req.PIN, req.BalanceMinor)
	if errors.Is(err, postgres.ErrAccountExists) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"code": "account_exists", "message": err.Error()}})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, account)
}

// bankBalance uses POST so the PIN never lands in URLs or access logs.
func (s *Server) bankBalance(w http.ResponseWriter, r *http.Request) {
	var req struct {
		VPA string `json:"vpa"`
		PIN string `json:"pin"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	account, err := s.db.BankAccount(r.Context(), strings.ToLower(strings.TrimSpace(req.VPA)), req.PIN)
	if errors.Is(err, postgres.ErrBadPIN) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "invalid_credentials", "message": err.Error()}})
		return
	}
	if errors.Is(err, postgres.ErrLocked) {
		writeJSON(w, http.StatusLocked, map[string]any{"error": map[string]string{"code": "account_locked", "message": err.Error()}})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, account)
}

type threeDSData struct {
	PaymentID string
	Amount    string
	Return    string
	Status    string
	Reason    string
	Error     string
}

func (s *Server) threeDSPage(w http.ResponseWriter, r *http.Request) {
	p, err := s.service.GetPaymentByID(r.Context(), r.PathValue("paymentID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ret := r.URL.Query().Get("return")
	if !returnPattern.MatchString(ret) {
		ret = ""
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = threeDSTemplate.Execute(w, threeDSData{
		PaymentID: p.ID, Amount: rupees(p.AmountMinor), Return: ret,
		Status: string(p.Status), Reason: p.FailureReason,
	})
}

func (s *Server) threeDSSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	p, err := s.service.SubmitOTP(r.Context(), r.PathValue("paymentID"), r.PostForm.Get("otp"))
	if errors.Is(err, payment.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	ret := r.PostForm.Get("return")
	if !returnPattern.MatchString(ret) {
		ret = ""
	}
	if errors.Is(err, payment.ErrInvalidOTP) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = threeDSTemplate.Execute(w, threeDSData{
			PaymentID: p.ID, Amount: rupees(p.AmountMinor), Return: ret, Status: string(p.Status),
			Error: "Incorrect OTP. " + strconv.Itoa(payment.MaxOTPAttempts-p.OTPAttempts) + " attempt(s) left.",
		})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if ret != "" {
		http.Redirect(w, r, ret, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/bank/3ds/"+p.ID, http.StatusSeeOther)
}

func rupees(minor int64) string {
	return "₹" + strconv.FormatInt(minor/100, 10) + "." + strconv.FormatInt(minor%100/10, 10) + strconv.FormatInt(minor%10, 10)
}

const threeDSHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>SandyBank Secure</title>
<style>
  body{margin:0;min-height:100vh;display:grid;place-items:center;background:#f5f5f4;font-family:ui-sans-serif,system-ui,sans-serif;color:#18181b;padding:24px}
  main{width:100%;max-width:380px;background:#fff;border:1px solid #e4e4e7;border-radius:16px;padding:24px}
  .brand{font-weight:650}.muted{color:#71717a;font-size:13px}
  h1{font-size:26px;margin:20px 0 4px}
  label{display:block;font-size:13px;font-weight:550;margin:20px 0 7px}
  input{width:100%;height:42px;border:1px solid #d4d4d8;border-radius:9px;padding:0 12px;font:inherit;letter-spacing:.3em;box-sizing:border-box}
  button{width:100%;height:44px;margin-top:16px;border:0;border-radius:9px;background:#18181b;color:#fff;font:inherit;font-weight:600}
  .ok{color:#15803d}.bad{color:#b91c1c}
</style></head>
<body><main>
  <div class="brand">SandyBank Secure <span class="muted">· sandbox 3-D Secure</span></div>
  <h1>{{.Amount}}</h1>
  {{if eq .Status "requires_action"}}
  <div class="muted">Enter the OTP sent to your phone. Test OTP: <b>123456</b></div>
  {{if .Error}}<p class="bad">{{.Error}}</p>{{end}}
  <form method="post">
    <label for="otp">One-time password</label>
    <input id="otp" name="otp" inputmode="numeric" autocomplete="one-time-code" maxlength="6" required autofocus>
    <input type="hidden" name="return" value="{{.Return}}">
    <button type="submit">Verify and pay</button>
  </form>
  {{else if eq .Status "succeeded"}}<p class="ok">Authentication complete. Payment successful.</p>
  {{else}}<p class="bad">Payment {{.Status}}{{if .Reason}}: {{.Reason}}{{end}}</p>{{end}}
</main></body></html>`

type vpaPIN struct {
	VPA     string `json:"vpa"`
	PIN     string `json:"pin"`
	Approve bool   `json:"approve"`
}

// listCollectRequests is the wallet's inbox; POST keeps the PIN out of URLs and logs.
func (s *Server) listCollectRequests(w http.ResponseWriter, r *http.Request) {
	var req vpaPIN
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	list, err := s.db.CollectRequests(r.Context(), strings.ToLower(strings.TrimSpace(req.VPA)), req.PIN)
	if s.bankAuthError(w, err) {
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": list})
}

func (s *Server) respondCollect(w http.ResponseWriter, r *http.Request) {
	var req vpaPIN
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, &payment.ValidationError{Fields: map[string]string{"body": "must be valid JSON with known fields"}})
		return
	}
	p, err := s.service.RespondCollect(r.Context(), r.PathValue("paymentID"), req.VPA, req.PIN, req.Approve)
	switch {
	case errors.Is(err, payment.ErrWrongPIN):
		err = postgres.ErrBadPIN
	case errors.Is(err, payment.ErrAccountLocked):
		err = postgres.ErrLocked
	case errors.Is(err, payment.ErrNotCollectRequest), errors.Is(err, payment.ErrNotFound):
		s.fail(w, r, payment.ErrNotFound)
		return
	}
	if s.bankAuthError(w, err) {
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePayment(w, p)
}

// bankAuthError writes the response for a PIN failure and reports whether it did.
func (s *Server) bankAuthError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, postgres.ErrBadPIN):
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "invalid_credentials", "message": err.Error()}})
	case errors.Is(err, postgres.ErrLocked):
		writeJSON(w, http.StatusLocked, map[string]any{"error": map[string]string{"code": "account_locked", "message": err.Error()}})
	default:
		return false
	}
	return true
}

// noFraming blocks clickjacking on pages that never belong inside another site.
func noFraming(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
}
