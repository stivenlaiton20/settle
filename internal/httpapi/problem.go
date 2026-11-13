package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"

	"github.com/stivenlaiton20/settle/internal/ledger"
)

// problem is an RFC 9457 problem document with three extension members:
// a stable machine-readable code, the request id, and per-field errors.
// Clients should branch on code; title and detail are for people.
type problem struct {
	Type      string       `json:"type"`
	Title     string       `json:"title"`
	Status    int          `json:"status"`
	Code      string       `json:"code"`
	Detail    string       `json:"detail,omitempty"`
	RequestID string       `json:"request_id,omitempty"`
	Errors    []fieldError `json:"errors,omitempty"`
}

type fieldError struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

const problemContentType = "application/problem+json"

func writeProblem(c *gin.Context, status int, code, title, detail string, fields ...fieldError) {
	body, err := json.Marshal(problem{
		Type:      "about:blank",
		Title:     title,
		Status:    status,
		Code:      code,
		Detail:    detail,
		RequestID: c.GetString(requestIDKey),
		Errors:    fields,
	})
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	c.Abort()
	c.Data(status, problemContentType, body)
}

// statusClientClosedRequest is the de facto code for a request whose client
// disconnected before the answer was ready. Nobody receives it; it exists so
// the access log and the metrics do not count the request as a server error.
const statusClientClosedRequest = 499

type mapping struct {
	target error
	status int
	code   string
	title  string
}

var domainErrors = []mapping{
	{ledger.ErrAccountNotFound, http.StatusNotFound, "account_not_found", "Account not found"},
	{ledger.ErrTransferNotFound, http.StatusNotFound, "transfer_not_found", "Transfer not found"},
	{ledger.ErrInsufficientFunds, http.StatusUnprocessableEntity, "insufficient_funds", "Insufficient funds"},
	{ledger.ErrCurrencyMismatch, http.StatusUnprocessableEntity, "currency_mismatch", "Currency mismatch"},
	{ledger.ErrIdempotencyKeyReused, http.StatusConflict, "idempotency_key_reused", "Idempotency key reused"},
	{ledger.ErrAlreadyReversed, http.StatusConflict, "already_reversed", "Transfer already reversed"},
	{ledger.ErrNotReversible, http.StatusConflict, "not_reversible", "Transfer cannot be reversed"},
}

// writeError answers with the problem document for an error returned by the
// ledger. Errors the ledger defines are the caller's to fix and are
// described in full. Anything else is ours: it is logged with its cause and
// reported to the caller as an opaque 500.
func writeError(c *gin.Context, err error) {
	var invalid *ledger.ValidationError
	if errors.As(err, &invalid) {
		writeProblem(c, http.StatusUnprocessableEntity, "invalid_request", "Invalid request", "",
			fieldError{Field: invalid.Field, Reason: invalid.Reason})
		return
	}
	for _, m := range domainErrors {
		if errors.Is(err, m.target) {
			writeProblem(c, m.status, m.code, m.title, err.Error())
			return
		}
	}

	switch {
	case errors.Is(err, context.Canceled):
		c.AbortWithStatus(statusClientClosedRequest)
	case errors.Is(err, context.DeadlineExceeded):
		logger(c).Warn("request timed out", "error", err)
		writeProblem(c, http.StatusGatewayTimeout, "timeout", "Request timed out",
			"The request did not complete in time and had no effect. It is safe to retry with the same Idempotency-Key.")
	default:
		logger(c).Error("request failed", "error", err)
		writeProblem(c, http.StatusInternalServerError, "internal_error", "Internal error", "")
	}
}

// bindJSON decodes and validates a request body. It answers the request and
// returns false when the body is unusable.
func bindJSON(c *gin.Context, dst any) bool {
	err := c.ShouldBindJSON(dst)
	if err == nil {
		return true
	}

	var (
		validation validator.ValidationErrors
		wrongType  *json.UnmarshalTypeError
		syntax     *json.SyntaxError
		tooLarge   *http.MaxBytesError
	)
	switch {
	case errors.As(err, &validation):
		fields := make([]fieldError, len(validation))
		for i, failure := range validation {
			fields[i] = fieldError{Field: fieldPath(failure), Reason: reason(failure)}
		}
		writeProblem(c, http.StatusBadRequest, "invalid_body", "Invalid request body", "", fields...)
	case errors.As(err, &wrongType):
		writeProblem(c, http.StatusBadRequest, "invalid_body", "Invalid request body", "",
			fieldError{Field: wrongType.Field, Reason: "must be of type " + jsonTypeName(wrongType)})
	case errors.As(err, &tooLarge):
		writeProblem(c, http.StatusRequestEntityTooLarge, "body_too_large", "Request body too large",
			fmt.Sprintf("The body must be at most %d bytes.", tooLarge.Limit))
	case errors.As(err, &syntax), errors.Is(err, io.ErrUnexpectedEOF):
		writeProblem(c, http.StatusBadRequest, "invalid_body", "Invalid request body", "The body is not valid JSON.")
	case errors.Is(err, io.EOF):
		writeProblem(c, http.StatusBadRequest, "invalid_body", "Invalid request body", "The body is empty.")
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		// encoding/json reports this one as a plain string.
		field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		writeProblem(c, http.StatusBadRequest, "invalid_body", "Invalid request body", "",
			fieldError{Field: field, Reason: "is not a known field"})
	default:
		writeProblem(c, http.StatusBadRequest, "invalid_body", "Invalid request body", "")
	}
	return false
}

// fieldPath drops the request type from the validator's namespace:
// "createSettlementRequest.splits[0].weight" becomes "splits[0].weight".
func fieldPath(failure validator.FieldError) string {
	_, path, found := strings.Cut(failure.Namespace(), ".")
	if !found {
		return failure.Field()
	}
	return path
}

func reason(failure validator.FieldError) string {
	switch failure.Tag() {
	case "required":
		return "is required"
	case "uuid":
		return "must be a UUID"
	case "gt":
		return "must be greater than " + failure.Param()
	case "min":
		return "must have at least " + failure.Param() + " items"
	case "max":
		if failure.Kind() == reflect.String {
			return "must be at most " + failure.Param() + " characters"
		}
		return "must have at most " + failure.Param() + " items"
	case "oneof":
		return "must be one of: " + strings.ReplaceAll(failure.Param(), " ", ", ")
	case "iso4217":
		return "must be an ISO 4217 currency code"
	default:
		return "is invalid"
	}
}

func jsonTypeName(err *json.UnmarshalTypeError) string {
	switch err.Type.Kind() {
	case reflect.String:
		return "string"
	case reflect.Slice:
		return "array"
	case reflect.Struct:
		return "object"
	case reflect.Bool:
		return "boolean"
	default:
		return "integer"
	}
}
