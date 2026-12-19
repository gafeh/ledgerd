package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gafeh/ledgerd/internal/api"
	"github.com/gafeh/ledgerd/internal/store"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	dsn := os.Getenv("LEDGER_TEST_DSN")
	if dsn == "" {
		t.Skip("set LEDGER_TEST_DSN to run api tests")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(api.New(st, log))
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, srv *httptest.Server, method, path, body string, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = bytes.NewBufferString(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	out := map[string]any{}
	raw, _ := io.ReadAll(resp.Body)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s: body is not JSON: %s", method, path, raw)
		}
	}
	return resp.StatusCode, out, resp.Header
}

func uniq(prefix string) string { return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()) }

func createAccount(t *testing.T, srv *httptest.Server, kind, currency string, allowNegative bool) string {
	t.Helper()
	body := fmt.Sprintf(`{"name":%q,"type":%q,"currency":%q,"allow_negative":%t}`,
		uniq("acct:"+kind), kind, currency, allowNegative)
	status, out, _ := do(t, srv, "POST", "/v1/accounts", body, nil)
	if status != http.StatusCreated {
		t.Fatalf("create account: status %d body %v", status, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("create account returned no id: %v", out)
	}
	return id
}

func balanceOf(t *testing.T, srv *httptest.Server, id string) string {
	t.Helper()
	status, out, _ := do(t, srv, "GET", "/v1/accounts/"+id, "", nil)
	if status != http.StatusOK {
		t.Fatalf("get account: status %d", status)
	}
	bal, _ := out["balance"].(map[string]any)
	amount, _ := bal["amount"].(string)
	return amount
}

func TestHealthAndReady(t *testing.T) {
	srv := newServer(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		if status, _, _ := do(t, srv, "GET", path, "", nil); status != http.StatusOK {
			t.Errorf("%s status = %d", path, status)
		}
	}
}

func TestTransferLifecycle(t *testing.T) {
	srv := newServer(t)
	from := createAccount(t, srv, "equity", "USD", true)
	to := createAccount(t, srv, "asset", "USD", false)

	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,
		"amount":{"amount":"125.50","currency":"USD"},"reference":%q,"narration":"payroll"}`,
		from, to, uniq("ref"))

	status, out, hdr := do(t, srv, "POST", "/v1/transfers", body, nil)
	if status != http.StatusCreated {
		t.Fatalf("status = %d body %v", status, out)
	}
	if hdr.Get("Location") == "" {
		t.Error("no Location header on 201")
	}
	txID, _ := out["id"].(string)

	if got := balanceOf(t, srv, to); got != "125.50" {
		t.Errorf("destination balance = %s, want 125.50", got)
	}
	if got := balanceOf(t, srv, from); got != "-125.50" {
		t.Errorf("source balance = %s, want -125.50", got)
	}

	status, fetched, _ := do(t, srv, "GET", "/v1/transactions/"+txID, "", nil)
	if status != http.StatusOK {
		t.Fatalf("fetch status = %d", status)
	}
	if postings, _ := fetched["postings"].([]any); len(postings) != 2 {
		t.Errorf("fetched %d postings, want 2", len(postings))
	}

	status, entries, _ := do(t, srv, "GET", "/v1/accounts/"+to+"/entries", "", nil)
	if status != http.StatusOK {
		t.Fatalf("entries status = %d", status)
	}
	list, _ := entries["entries"].([]any)
	if len(list) != 1 {
		t.Fatalf("got %d entries, want 1", len(list))
	}
	first, _ := list[0].(map[string]any)
	running, _ := first["running_balance"].(map[string]any)
	if running["amount"] != "125.50" {
		t.Errorf("running balance = %v, want 125.50", running["amount"])
	}
}

func TestIdempotencyHeader(t *testing.T) {
	srv := newServer(t)
	from := createAccount(t, srv, "equity", "USD", true)
	to := createAccount(t, srv, "asset", "USD", false)

	key := uniq("key")
	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,
		"amount":{"amount":"20.00","currency":"USD"},"reference":%q}`, from, to, uniq("ref"))

	status, first, _ := do(t, srv, "POST", "/v1/transfers", body, map[string]string{"Idempotency-Key": key})
	if status != http.StatusCreated {
		t.Fatalf("first status = %d body %v", status, first)
	}

	status, second, hdr := do(t, srv, "POST", "/v1/transfers", body, map[string]string{"Idempotency-Key": key})
	if status != http.StatusOK {
		t.Fatalf("replay status = %d, want 200", status)
	}
	if hdr.Get("Idempotency-Replayed") != "true" {
		t.Error("replay did not set Idempotency-Replayed")
	}
	if first["id"] != second["id"] {
		t.Errorf("replay id = %v, want %v", second["id"], first["id"])
	}
	if got := balanceOf(t, srv, to); got != "20.00" {
		t.Fatalf("balance = %s, want 20.00", got)
	}
}

func TestUnbalancedTransactionReturnsResidual(t *testing.T) {
	srv := newServer(t)
	a := createAccount(t, srv, "equity", "USD", true)
	b := createAccount(t, srv, "asset", "USD", false)

	body := fmt.Sprintf(`{"reference":%q,"postings":[
		{"account_id":%q,"amount":{"amount":"100.00","currency":"USD"}},
		{"account_id":%q,"amount":{"amount":"-99.99","currency":"USD"}}]}`, uniq("ref"), b, a)

	status, out, _ := do(t, srv, "POST", "/v1/transactions", body, nil)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d body %v", status, out)
	}
	residual, _ := out["residual"].(map[string]any)
	if residual["USD"] != "0.01" {
		t.Errorf("residual = %v, want USD 0.01", residual)
	}
}

func TestErrorStatuses(t *testing.T) {
	srv := newServer(t)
	from := createAccount(t, srv, "asset", "USD", false) // starts empty
	to := createAccount(t, srv, "asset", "USD", false)

	cases := []struct {
		name, path, body string
		want             int
	}{
		{
			"insufficient funds", "/v1/transfers",
			fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":{"amount":"1.00","currency":"USD"}}`, from, to),
			http.StatusConflict,
		},
		{
			"over-precise amount", "/v1/transfers",
			fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":{"amount":"1.005","currency":"USD"}}`, from, to),
			http.StatusBadRequest,
		},
		{
			"unknown field", "/v1/transfers",
			fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"ammount":{"amount":"1.00","currency":"USD"}}`, from, to),
			http.StatusBadRequest,
		},
		{
			"same account twice", "/v1/transfers",
			fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount":{"amount":"1.00","currency":"USD"}}`, from, from),
			http.StatusBadRequest,
		},
		{
			"unknown currency", "/v1/accounts",
			fmt.Sprintf(`{"name":%q,"type":"asset","currency":"XYZ"}`, uniq("acct")),
			http.StatusUnprocessableEntity,
		},
		{
			"bad account type", "/v1/accounts",
			fmt.Sprintf(`{"name":%q,"type":"vault","currency":"USD"}`, uniq("acct")),
			http.StatusUnprocessableEntity,
		},
	}
	for _, c := range cases {
		status, out, _ := do(t, srv, "POST", c.path, c.body, nil)
		if status != c.want {
			t.Errorf("%s: status = %d, want %d, body %v", c.name, status, c.want, out)
		}
	}

	if status, _, _ := do(t, srv, "GET", "/v1/accounts/00000000-0000-0000-0000-000000000000", "", nil); status != http.StatusNotFound {
		t.Errorf("missing account status = %d, want 404", status)
	}
}
func TestReconciliationEndpoints(t *testing.T) {
	srv := newServer(t)
	from := createAccount(t, srv, "equity", "USD", true)
	to := createAccount(t, srv, "asset", "USD", false)

	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,
		"amount":{"amount":"9.99","currency":"USD"},"reference":%q}`, from, to, uniq("ref"))
	if status, out, _ := do(t, srv, "POST", "/v1/transfers", body, nil); status != http.StatusCreated {
		t.Fatalf("seed transfer: status %d body %v", status, out)
	}

	status, rec, _ := do(t, srv, "GET", "/v1/reconciliation", "", nil)
	if status != http.StatusOK {
		t.Fatalf("reconciliation status = %d", status)
	}
	if rec["balanced"] != true {
		t.Fatalf("balanced = %v, body %v", rec["balanced"], rec)
	}
	if drift, _ := rec["balance_drift"].([]any); len(drift) != 0 {
		t.Errorf("drift = %v, want none", drift)
	}

	req, err := http.NewRequest("GET", srv.URL+"/v1/reconciliation/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("status probe = %d, want 204", resp.StatusCode)
	}

	status, tb, _ := do(t, srv, "GET", "/v1/trial-balance", "", nil)
	if status != http.StatusOK {
		t.Fatalf("trial balance status = %d", status)
	}
	if tb["balanced"] != true {
		t.Errorf("trial balance balanced = %v", tb["balanced"])
	}
}
