package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/stivenlaiton20/settle/internal/telemetry"
)

const (
	requestIDHeader = "X-Request-ID"
	requestIDKey    = "request_id"
	loggerKey       = "logger"
)

// requestID gives every request an identifier that appears in the response,
// in every log line and in every error body, so a caller reporting a problem
// can hand over one string that finds the whole story.
//
// An identifier supplied by the caller is kept when it is short and plain;
// anything else is replaced, because the value is written to the logs.
func requestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader(requestIDHeader)
		if !plainToken(id, 64) {
			id = uuid.NewString()
		}
		c.Set(requestIDKey, id)
		c.Header(requestIDHeader, id)
		c.Next()
	}
}

func plainToken(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		alphanumeric := ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
		if !alphanumeric && ch != '-' && ch != '_' && ch != '.' {
			return false
		}
	}
	return true
}

// observe writes one log line and one metric sample per request.
func observe(log *slog.Logger, metrics *telemetry.Metrics) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		requestLog := log.With("request_id", c.GetString(requestIDKey))
		c.Set(loggerKey, requestLog)

		c.Next()

		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		status := c.Writer.Status()
		elapsed := time.Since(start)
		metrics.ObserveRequest(c.Request.Method, route, status, elapsed)

		level := slog.LevelInfo
		if status >= http.StatusInternalServerError {
			level = slog.LevelError
		}
		requestLog.Log(c.Request.Context(), level, "request",
			"method", c.Request.Method,
			"route", route,
			"status", status,
			"duration_ms", elapsed.Milliseconds(),
			"bytes", c.Writer.Size(),
		)
	}
}

func logger(c *gin.Context) *slog.Logger {
	if l, ok := c.Get(loggerKey); ok {
		return l.(*slog.Logger)
	}
	return slog.Default()
}

// recoverPanics turns a panic in a handler into a 500 for that one request.
// The stack goes to the log and never to the client.
func recoverPanics() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			// The client hung up mid-response. There is nobody to answer.
			if err, ok := recovered.(error); ok && isBrokenPipe(err) {
				c.Abort()
				return
			}
			logger(c).Error("panic in handler",
				"panic", fmt.Sprint(recovered),
				"stack", string(debug.Stack()),
			)
			writeProblem(c, http.StatusInternalServerError, "internal_error", "Internal error", "")
		}()
		c.Next()
	}
}

func isBrokenPipe(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "broken pipe") || strings.Contains(message, "connection reset by peer")
}

func limitBody(max int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, max)
		c.Next()
	}
}

// deadline cancels the request context after the given time. The database
// driver watches that context, so a query that outlives the deadline is
// abandoned and its transaction rolled back, instead of holding row locks
// for a caller that has already given up.
func deadline(timeout time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		if timeout <= 0 {
			c.Next()
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// authenticate accepts a request that carries one of the configured API keys
// as a bearer token.
//
// Keys are compared as SHA-256 digests in constant time, and against every
// configured key regardless of an earlier match. How long the comparison
// takes therefore says nothing about how much of a guess was right or which
// key it resembled.
func authenticate(keys []string) gin.HandlerFunc {
	digests := make([][sha256.Size]byte, len(keys))
	for i, key := range keys {
		digests[i] = sha256.Sum256([]byte(key))
	}

	return func(c *gin.Context) {
		token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		presented := sha256.Sum256([]byte(token))

		match := 0
		for _, digest := range digests {
			match |= subtle.ConstantTimeCompare(presented[:], digest[:])
		}
		if !ok || match != 1 {
			c.Header("WWW-Authenticate", `Bearer realm="settle"`)
			writeProblem(c, http.StatusUnauthorized, "unauthorized", "Missing or invalid API key", "")
			return
		}
		c.Next()
	}
}
