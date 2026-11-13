// Package httpapi exposes the ledger over HTTP.
//
// Handlers translate: JSON into ledger commands, ledger results into JSON,
// ledger errors into status codes. No rule about money is decided here.
package httpapi

import (
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"

	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/telemetry"
)

type Config struct {
	Ledger  *ledger.Service
	Log     *slog.Logger
	Metrics *telemetry.Metrics
	// APIKeys are the bearer tokens accepted on /v1. More than one can be
	// valid at a time so that a key can be rotated without a window in
	// which neither the old nor the new one works.
	APIKeys []string
	// Timeout bounds how long a request may run. Zero means no limit.
	Timeout time.Duration
	// Docs serves the OpenAPI document and a page to read it at /docs.
	Docs bool
}

const maxBodyBytes = 1 << 20

var configureGin sync.Once

func NewRouter(cfg Config) http.Handler {
	configureGin.Do(func() {
		gin.SetMode(gin.ReleaseMode)

		// A misspelled field in a request that moves money should be an
		// error, not a field that was silently left at its zero value.
		binding.EnableDecoderDisallowUnknownFields = true

		// Report validation failures under the JSON name the client sent
		// ("source_account_id"), not the Go field name.
		if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
			v.RegisterTagNameFunc(func(field reflect.StructField) string {
				name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
				if name == "" || name == "-" {
					return field.Name
				}
				return name
			})
		}
	})

	router := gin.New()
	router.HandleMethodNotAllowed = true
	// Behind a load balancer the peer address is the balancer. Until the
	// deployment says which proxies to trust, trust none of their headers.
	_ = router.SetTrustedProxies(nil)

	router.Use(
		requestID(),
		observe(cfg.Log, cfg.Metrics),
		recoverPanics(),
		limitBody(maxBodyBytes),
		deadline(cfg.Timeout),
	)
	router.NoRoute(func(c *gin.Context) {
		writeProblem(c, http.StatusNotFound, "not_found", "No such route", "")
	})
	router.NoMethod(func(c *gin.Context) {
		writeProblem(c, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed on this route", "")
	})

	if cfg.Docs {
		router.GET("/docs", serveDocs)
		router.GET("/openapi.yaml", serveSpec)
	}

	h := &handlers{ledger: cfg.Ledger, metrics: cfg.Metrics}
	v1 := router.Group("/v1", authenticate(cfg.APIKeys))
	{
		v1.POST("/accounts", h.createAccount)
		v1.GET("/accounts", h.listAccounts)
		v1.GET("/accounts/:id", h.getAccount)
		v1.GET("/accounts/:id/entries", h.listEntries)

		v1.POST("/transfers", h.createTransfer)
		v1.GET("/transfers/:id", h.getTransfer)
		v1.POST("/transfers/:id/reversal", h.reverseTransfer)

		v1.POST("/settlements", h.createSettlement)
	}
	return router
}

type handlers struct {
	ledger  *ledger.Service
	metrics *telemetry.Metrics
}
