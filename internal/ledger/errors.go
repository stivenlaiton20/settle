package ledger

import (
	"errors"
	"fmt"
)

var (
	ErrInvalid              = errors.New("invalid request")
	ErrAccountNotFound      = errors.New("account not found")
	ErrTransferNotFound     = errors.New("transfer not found")
	ErrInsufficientFunds    = errors.New("insufficient funds")
	ErrCurrencyMismatch     = errors.New("account currency does not match the posting")
	ErrIdempotencyKeyReused = errors.New("idempotency key was already used with a different request")
	ErrAlreadyReversed      = errors.New("transfer has already been reversed")
	ErrNotReversible        = errors.New("a reversal cannot itself be reversed")
)

// ValidationError names the field that made a request unacceptable, so the
// caller can be told what to fix rather than only that something is wrong.
type ValidationError struct {
	Field  string
	Reason string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Reason)
}

func (e *ValidationError) Unwrap() error { return ErrInvalid }

func invalid(field, format string, args ...any) error {
	return &ValidationError{Field: field, Reason: fmt.Sprintf(format, args...)}
}
