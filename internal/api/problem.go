package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gafeh/ledgerd/internal/ledger"
	"github.com/gafeh/ledgerd/internal/money"
	"github.com/gafeh/ledgerd/internal/store"
)

// problem is an RFC 9457 problem detail document.
type problem struct {
	Type     string            `json:"type"`
	Title    string            `json:"title"`
	Status   int               `json:"status"`
	Detail   string            `json:"detail,omitempty"`
	Residual map[string]string `json:"residual,omitempty"`
}

const problemBase = "https://github.com/gafeh/ledgerd/docs/errors#"

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func writeProblem(w http.ResponseWriter, p problem) {
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

func badRequest(w http.ResponseWriter, detail string) {
	writeProblem(w, problem{
		Type:   problemBase + "malformed-request",
		Title:  "Malformed request",
		Status: http.StatusBadRequest,
		Detail: detail,
	})
}

// writeError maps a domain error onto a status code. Anything it does
// not recognise is a bug on our side, so it logs and returns 500 with
// no internal detail in the body.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var unbalanced *ledger.UnbalancedError
	if errors.As(err, &unbalanced) {
		writeProblem(w, problem{
			Type:     problemBase + "unbalanced-transaction",
			Title:    "Transaction does not balance",
			Status:   http.StatusUnprocessableEntity,
			Detail:   unbalanced.Error(),
			Residual: unbalanced.Residuals,
		})
		return
	}

	type mapping struct {
		target error
		status int
		slug   string
		title  string
	}
	for _, m := range []mapping{
		{store.ErrAccountNotFound, http.StatusNotFound, "account-not-found", "Account not found"},
		{store.ErrTransactionNotFound, http.StatusNotFound, "transaction-not-found", "Transaction not found"},
		{store.ErrInsufficientFunds, http.StatusConflict, "insufficient-funds", "Insufficient funds"},
		{store.ErrDuplicateReference, http.StatusConflict, "duplicate-reference", "Reference already used"},
		{store.ErrDuplicateName, http.StatusConflict, "duplicate-account-name", "Account name already used"},
		{store.ErrIdempotencyConflict, http.StatusConflict, "idempotency-conflict", "Idempotency key reused with a different request"},
		{store.ErrImmutable, http.StatusConflict, "immutable-history", "Ledger history is immutable"},
		{store.ErrUnbalanced, http.StatusUnprocessableEntity, "unbalanced-transaction", "Transaction does not balance"},
		{store.ErrCurrencyMismatch, http.StatusUnprocessableEntity, "currency-mismatch", "Posting currency does not match the account"},
		{store.ErrInvalidAccountType, http.StatusUnprocessableEntity, "invalid-account-type", "Unknown account type"},
		{ledger.ErrTooFewPostings, http.StatusUnprocessableEntity, "too-few-postings", "A transaction needs at least two postings"},

		{ledger.ErrZeroPosting, http.StatusUnprocessableEntity, "zero-posting", "A posting may not be zero"},
		{ledger.ErrMissingAccount, http.StatusUnprocessableEntity, "missing-account", "A posting needs an account id"},
		{ledger.ErrNoCurrency, http.StatusUnprocessableEntity, "missing-currency", "A posting needs a currency"},
		{money.ErrUnknownCurrency, http.StatusUnprocessableEntity, "unknown-currency", "Unknown currency"},
		{money.ErrCurrencyMismatch, http.StatusUnprocessableEntity, "currency-mismatch", "Currency mismatch"},
		{money.ErrTooPrecise, http.StatusUnprocessableEntity, "amount-too-precise", "Amount has more precision than the currency allows"},
		{money.ErrBadFormat, http.StatusUnprocessableEntity, "malformed-amount", "Malformed amount"},
		{money.ErrOverflow, http.StatusUnprocessableEntity, "amount-out-of-range", "Amount out of range"},
	} {
		if errors.Is(err, m.target) {
			writeProblem(w, problem{
				Type:   problemBase + m.slug,
				Title:  m.title,
				Status: m.status,
				Detail: err.Error(),
			})
			return
		}
	}

	s.log.ErrorContext(r.Context(), "unhandled error",
		slog.String("path", r.URL.Path),
		slog.String("method", r.Method),
		slog.Any("err", err))
	writeProblem(w, problem{
		Type:   problemBase + "internal",
		Title:  "Internal error",
		Status: http.StatusInternalServerError,
	})
}
