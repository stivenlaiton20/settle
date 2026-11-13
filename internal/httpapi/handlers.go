package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/money"
	"github.com/stivenlaiton20/settle/internal/telemetry"
)

const idempotencyKeyHeader = "Idempotency-Key"

func (h *handlers) createAccount(c *gin.Context) {
	var req createAccountRequest
	if !bindJSON(c, &req) {
		return
	}
	currency, ok := parseCurrency(c, req.Currency)
	if !ok {
		return
	}

	account, err := h.ledger.OpenAccount(c.Request.Context(), req.Name, ledger.AccountKind(req.Kind), currency)
	if err != nil {
		writeError(c, err)
		return
	}
	c.Header("Location", "/v1/accounts/"+account.ID.String())
	c.JSON(http.StatusCreated, toAccountBody(account))
}

func (h *handlers) getAccount(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	account, err := h.ledger.Account(c.Request.Context(), id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, toAccountBody(account))
}

func (h *handlers) listAccounts(c *gin.Context) {
	limit, ok := queryLimit(c)
	if !ok {
		return
	}
	after := uuid.Nil
	if cursor := c.Query("cursor"); cursor != "" {
		parsed, err := uuid.Parse(cursor)
		if err != nil {
			writeInvalidCursor(c)
			return
		}
		after = parsed
	}

	page, err := h.ledger.Accounts(c.Request.Context(), after, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, toAccountList(page))
}

func (h *handlers) listEntries(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	limit, ok := queryLimit(c)
	if !ok {
		return
	}
	var before int64
	if cursor := c.Query("cursor"); cursor != "" {
		parsed, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || parsed <= 0 {
			writeInvalidCursor(c)
			return
		}
		before = parsed
	}

	page, err := h.ledger.Statement(c.Request.Context(), id, before, limit)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, toEntryList(page))
}

func (h *handlers) createTransfer(c *gin.Context) {
	var req createTransferRequest
	if !bindJSON(c, &req) {
		return
	}
	amount, ok := parseAmount(c, req.Amount, req.Currency)
	if !ok {
		return
	}

	result, err := h.ledger.Transfer(c.Request.Context(), ledger.TransferCommand{
		IdempotencyKey: c.GetHeader(idempotencyKeyHeader),
		// The binding has already checked that both are UUIDs.
		Source:      uuid.MustParse(req.SourceAccountID),
		Destination: uuid.MustParse(req.DestinationAccountID),
		Amount:      amount,
		Reference:   req.Reference,
	})
	h.respondPosted(c, ledger.KindTransfer, result, err)
}

func (h *handlers) createSettlement(c *gin.Context) {
	var req createSettlementRequest
	if !bindJSON(c, &req) {
		return
	}
	amount, ok := parseAmount(c, req.Amount, req.Currency)
	if !ok {
		return
	}

	splits := make([]ledger.Split, len(req.Splits))
	for i, split := range req.Splits {
		splits[i] = ledger.Split{AccountID: uuid.MustParse(split.AccountID), Weight: split.Weight}
	}
	result, err := h.ledger.Settle(c.Request.Context(), ledger.SettleCommand{
		IdempotencyKey: c.GetHeader(idempotencyKeyHeader),
		Source:         uuid.MustParse(req.SourceAccountID),
		Amount:         amount,
		Splits:         splits,
		Reference:      req.Reference,
	})
	h.respondPosted(c, ledger.KindSettlement, result, err)
}

func (h *handlers) reverseTransfer(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	result, err := h.ledger.Reverse(c.Request.Context(), ledger.ReverseCommand{
		IdempotencyKey: c.GetHeader(idempotencyKeyHeader),
		TransferID:     id,
	})
	h.respondPosted(c, ledger.KindReversal, result, err)
}

func (h *handlers) getTransfer(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	transfer, err := h.ledger.TransferByID(c.Request.Context(), id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, toTransferBody(transfer))
}

// respondPosted answers a request that tried to write to the ledger. A new
// transfer is 201. A replay is 200 with Idempotent-Replayed set, so a client
// that cares can tell that its first attempt had in fact succeeded.
func (h *handlers) respondPosted(c *gin.Context, kind ledger.TransferKind, result ledger.Result, err error) {
	if err != nil {
		outcome := telemetry.OutcomeError
		if isRefusal(err) {
			outcome = telemetry.OutcomeRefused
		}
		h.metrics.CountPosting(string(kind), outcome)
		writeError(c, err)
		return
	}

	status, outcome := http.StatusCreated, telemetry.OutcomePosted
	if result.Replayed {
		status, outcome = http.StatusOK, telemetry.OutcomeReplayed
		c.Header("Idempotent-Replayed", "true")
	}
	h.metrics.CountPosting(string(kind), outcome)
	c.Header("Location", "/v1/transfers/"+result.Transfer.ID.String())
	c.JSON(status, toTransferBody(result.Transfer))
}

// isRefusal reports whether the ledger turned the request down by its own
// rules, as opposed to failing while trying to carry it out.
func isRefusal(err error) bool {
	if errors.Is(err, ledger.ErrInvalid) {
		return true
	}
	for _, m := range domainErrors {
		if errors.Is(err, m.target) {
			return true
		}
	}
	return false
}

func pathID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		writeProblem(c, http.StatusBadRequest, "invalid_id", "Invalid identifier",
			"The identifier in the path is not a UUID.")
		return uuid.Nil, false
	}
	return id, true
}

func queryLimit(c *gin.Context) (int, bool) {
	raw := c.Query("limit")
	if raw == "" {
		return 0, true
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 {
		writeProblem(c, http.StatusBadRequest, "invalid_query", "Invalid query parameter", "",
			fieldError{Field: "limit", Reason: "must be a positive integer"})
		return 0, false
	}
	return limit, true
}

func writeInvalidCursor(c *gin.Context) {
	writeProblem(c, http.StatusBadRequest, "invalid_query", "Invalid query parameter", "",
		fieldError{Field: "cursor", Reason: "is not a cursor returned by this endpoint"})
}

func parseCurrency(c *gin.Context, code string) (money.Currency, bool) {
	currency, err := money.ParseCurrency(code)
	if err != nil {
		writeProblem(c, http.StatusUnprocessableEntity, "unsupported_currency", "Unsupported currency", "",
			fieldError{Field: "currency", Reason: "is not a currency this ledger supports"})
		return money.Currency{}, false
	}
	return currency, true
}

func parseAmount(c *gin.Context, minor int64, code string) (money.Money, bool) {
	currency, ok := parseCurrency(c, code)
	if !ok {
		return money.Money{}, false
	}
	amount, err := money.New(minor, currency)
	if err != nil {
		writeError(c, err)
		return money.Money{}, false
	}
	return amount, true
}
