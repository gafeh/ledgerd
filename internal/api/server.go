// Package api exposes the ledger over HTTP.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
	"github.com/gafeh/ledgerd/internal/store"
	"github.com/gafeh/ledgerd/web"
)

const maxBodyBytes = 64 << 10

// Server routes HTTP requests onto the store.
type Server struct {
	store   *store.Store
	log     *slog.Logger
	handler http.Handler
}

// New builds the router and wraps it in the middleware chain.
func New(st *store.Store, log *slog.Logger) *Server {
	s := &Server{store: st, log: log}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /v1/currencies", s.handleCurrencies)
	mux.HandleFunc("POST /v1/accounts", s.handleCreateAccount)
	mux.HandleFunc("GET /v1/accounts", s.handleListAccounts)
	mux.HandleFunc("GET /v1/accounts/{id}", s.handleGetAccount)
	mux.HandleFunc("GET /v1/accounts/{id}/entries", s.handleListEntries)
	mux.HandleFunc("POST /v1/transfers", s.handleTransfer)
	mux.HandleFunc("POST /v1/transactions", s.handleCreateTransaction)
	mux.HandleFunc("GET /v1/transactions", s.handleListTransactions)
	mux.HandleFunc("GET /v1/transactions/{id}", s.handleGetTransaction)
	mux.HandleFunc("GET /v1/reconciliation", s.handleReconcile)
	mux.HandleFunc("GET /v1/reconciliation/status", s.handleReconcileStatus)
	mux.HandleFunc("GET /v1/trial-balance", s.handleTrialBalance)

	// The console. This pattern is the least specific, so it only
	// catches what the API routes above did not.
	mux.Handle("GET /", http.FileServerFS(web.FS))

	s.handler = s.recoverPanic(s.logRequests(mux))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.log.Info("request",
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", rec.status),
			slog.Duration("took", time.Since(started)))
	})
}

func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.log.Error("panic", slog.Any("value", v), slog.String("path", r.URL.Path))
				writeProblem(w, problem{
					Type:   problemBase + "internal",
					Title:  "Internal error",
					Status: http.StatusInternalServerError,
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// decode reads a strict JSON body: size limited, unknown fields rejected,
// exactly one JSON value.
func decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("body must contain exactly one JSON object")
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeProblem(w, problem{
			Type:   problemBase + "database-unavailable",
			Title:  "Database unavailable",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleCurrencies(w http.ResponseWriter, _ *http.Request) {
	type item struct {
		Code  string `json:"code"`
		Scale int    `json:"scale"`
	}
	codes := money.Codes()
	out := make([]item, 0, len(codes))
	for _, code := range codes {
		c, err := money.Lookup(code)
		if err != nil {
			continue
		}
		out = append(out, item{Code: c.Code, Scale: c.Scale})
	}
	writeJSON(w, http.StatusOK, map[string]any{"currencies": out})
}

type createAccountRequest struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Currency      string `json:"currency"`
	AllowNegative bool   `json:"allow_negative"`
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	var req createAccountRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, err.Error())
		return
	}
	if req.Name == "" {
		badRequest(w, "name is required")
		return
	}

	account, err := s.store.CreateAccount(r.Context(), req.Name,
		ledger.AccountType(req.Type), req.Currency, req.AllowNegative)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/accounts/"+account.ID)
	writeJSON(w, http.StatusCreated, account)
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	balances, err := s.store.ListAccounts(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if balances == nil {
		balances = []store.Balance{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": balances})
}

func (s *Server) handleGetAccount(w http.ResponseWriter, r *http.Request) {
	b, err := s.store.GetAccount(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleListEntries(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			badRequest(w, "limit must be an integer between 1 and 500")
			return
		}
		limit = n
	}

	entries, err := s.store.ListEntries(r.Context(), r.PathValue("id"), limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

type transferRequest struct {
	FromAccountID string       `json:"from_account_id"`
	ToAccountID   string       `json:"to_account_id"`
	Amount        money.Amount `json:"amount"`
	Reference     string       `json:"reference"`
	Narration     string       `json:"narration"`
}

func (s *Server) handleTransfer(w http.ResponseWriter, r *http.Request) {
	var req transferRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, err.Error())
		return
	}
	if req.FromAccountID == "" || req.ToAccountID == "" {
		badRequest(w, "from_account_id and to_account_id are required")
		return
	}
	if req.FromAccountID == req.ToAccountID {
		badRequest(w, "from_account_id and to_account_id must differ")
		return
	}

	tx, err := ledger.Transfer(req.FromAccountID, req.ToAccountID, req.Amount, req.Reference, req.Narration)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.commit(w, r, tx)
}

type postingRequest struct {
	AccountID string       `json:"account_id"`
	Amount    money.Amount `json:"amount"`
}

type createTransactionRequest struct {
	Reference string           `json:"reference"`
	Narration string           `json:"narration"`
	Postings  []postingRequest `json:"postings"`
}

func (s *Server) handleCreateTransaction(w http.ResponseWriter, r *http.Request) {
	var req createTransactionRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, err.Error())
		return
	}

	tx := ledger.Transaction{Reference: req.Reference, Narration: req.Narration}
	for _, p := range req.Postings {
		tx.Postings = append(tx.Postings, ledger.Posting{AccountID: p.AccountID, Amount: p.Amount})
	}
	if err := tx.Validate(); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.commit(w, r, tx)
}

func (s *Server) commit(w http.ResponseWriter, r *http.Request, tx ledger.Transaction) {
	key := r.Header.Get("Idempotency-Key")
	saved, replayed, err := s.store.CreateTransaction(r.Context(), key, tx)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
		writeJSON(w, http.StatusOK, saved)
		return
	}
	w.Header().Set("Location", "/v1/transactions/"+saved.ID)
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Server) handleListTransactions(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			badRequest(w, "limit must be an integer between 1 and 200")
			return
		}
		limit = n
	}

	txs, err := s.store.ListTransactions(r.Context(), limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"transactions": txs})
}

func (s *Server) handleGetTransaction(w http.ResponseWriter, r *http.Request) {
	tx, err := s.store.GetTransaction(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tx)
}

// handleReconcile always returns 200 with the full report. Producing an
// accurate report is a success even when the news is bad, and a caller
// needs the body to act on it. Monitors use the status endpoint below.
func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	rec, err := s.store.Reconcile(ctx)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if !rec.Balanced {
		s.log.ErrorContext(ctx, "ledger does not balance",
			slog.Int("drifted_accounts", len(rec.BalanceDrift)),
			slog.Int("unbalanced_transactions", len(rec.UnbalancedTransactions)))
	}
	writeJSON(w, http.StatusOK, rec)
}

// handleReconcileStatus is the probe form: 204 when the books balance,
// 503 when they do not. Point an uptime check at this.
func (s *Server) handleReconcileStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	rec, err := s.store.Reconcile(ctx)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if !rec.Balanced {
		writeProblem(w, problem{
			Type:   problemBase + "ledger-out-of-balance",
			Title:  "Ledger does not balance",
			Status: http.StatusServiceUnavailable,
			Detail: fmt.Sprintf("%d drifted account(s), %d unbalanced transaction(s)",
				len(rec.BalanceDrift), len(rec.UnbalancedTransactions)),
		})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTrialBalance(w http.ResponseWriter, r *http.Request) {
	tb, err := s.store.TrialBalance(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tb)
}
