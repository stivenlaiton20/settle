package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-yaml"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stivenlaiton20/settle/internal/httpapi"
	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/pgtest"
	"github.com/stivenlaiton20/settle/internal/postgres"
	"github.com/stivenlaiton20/settle/internal/telemetry"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

const testKey = "test-key"

type api struct {
	t       *testing.T
	server  *httptest.Server
	router  http.Handler
	pool    *pgxpool.Pool
	store   *postgres.Store
	metrics *telemetry.Metrics
}

func newAPI(t *testing.T, timeout time.Duration) *api {
	t.Helper()
	pool := pgtest.NewPool(t)
	store := postgres.NewStore(pool)
	metrics := telemetry.NewMetrics()
	router := httpapi.NewRouter(httpapi.Config{
		Ledger:  ledger.NewService(store),
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Metrics: metrics,
		APIKeys: []string{testKey, "second-key"},
		Timeout: timeout,
		Docs:    true,
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return &api{t: t, server: server, router: router, pool: pool, store: store, metrics: metrics}
}

type response struct {
	status int
	header http.Header
	body   map[string]any
}

// call sends an authenticated request. Extra headers are given as pairs.
func (a *api) call(method, path string, body any, headers ...string) response {
	a.t.Helper()
	return a.send(method, path, body, append([]string{"Authorization", "Bearer " + testKey}, headers...)...)
}

func (a *api) send(method, path string, body any, headers ...string) response {
	a.t.Helper()
	var payload io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		payload = strings.NewReader(b)
	default:
		encoded, err := json.Marshal(b)
		if err != nil {
			a.t.Fatalf("encoding request: %v", err)
		}
		payload = bytes.NewReader(encoded)
	}

	req, err := http.NewRequest(method, a.server.URL+path, payload)
	if err != nil {
		a.t.Fatalf("building request: %v", err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()

	raw, _ := io.ReadAll(res.Body)
	out := response{status: res.StatusCode, header: res.Header}
	if len(raw) > 0 && strings.Contains(res.Header.Get("Content-Type"), "json") {
		if err := json.Unmarshal(raw, &out.body); err != nil {
			a.t.Fatalf("%s %s returned a body that is not JSON: %s", method, path, raw)
		}
	}
	return out
}

func (a *api) openAccount(name, kind string) string {
	a.t.Helper()
	res := a.call("POST", "/v1/accounts", map[string]any{"name": name, "kind": kind, "currency": "USD"})
	if res.status != http.StatusCreated {
		a.t.Fatalf("opening account: status %d, body %v", res.status, res.body)
	}
	return res.body["id"].(string)
}

func (a *api) transfer(key, from, to string, amount int) response {
	a.t.Helper()
	return a.call("POST", "/v1/transfers", map[string]any{
		"source_account_id":      from,
		"destination_account_id": to,
		"amount":                 amount,
		"currency":               "USD",
	}, "Idempotency-Key", key)
}

func (a *api) balance(id string) float64 {
	a.t.Helper()
	res := a.call("GET", "/v1/accounts/"+id, nil)
	return res.body["balance"].(map[string]any)["amount"].(float64)
}

// marketplace opens a bank and two customers, the first one funded.
func (a *api) marketplace(funds int) (bank, alice, bruno string) {
	a.t.Helper()
	bank = a.openAccount("Bank", "system")
	alice = a.openAccount("Alice", "customer")
	bruno = a.openAccount("Bruno", "customer")
	if res := a.transfer("funding", bank, alice, funds); res.status != http.StatusCreated {
		a.t.Fatalf("funding: status %d, body %v", res.status, res.body)
	}
	return bank, alice, bruno
}

func expectProblem(t *testing.T, res response, status int, code string) {
	t.Helper()
	if res.status != status {
		t.Fatalf("status = %d, want %d (body %v)", res.status, status, res.body)
	}
	if got := res.header.Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	if got := res.body["code"]; got != code {
		t.Errorf("code = %v, want %q", got, code)
	}
	if res.body["request_id"] == "" || res.body["request_id"] == nil {
		t.Error("problem document carries no request_id")
	}
}

func fieldErrors(res response) map[string]string {
	out := map[string]string{}
	list, _ := res.body["errors"].([]any)
	for _, item := range list {
		entry := item.(map[string]any)
		out[entry["field"].(string)] = entry["reason"].(string)
	}
	return out
}

func TestRequestsWithoutAValidKeyAreRefused(t *testing.T) {
	a := newAPI(t, 0)

	missing := a.send("GET", "/v1/accounts", nil)
	expectProblem(t, missing, http.StatusUnauthorized, "unauthorized")
	if missing.header.Get("WWW-Authenticate") == "" {
		t.Error("401 without a WWW-Authenticate header")
	}

	wrong := a.send("GET", "/v1/accounts", nil, "Authorization", "Bearer nope")
	expectProblem(t, wrong, http.StatusUnauthorized, "unauthorized")

	basic := a.send("GET", "/v1/accounts", nil, "Authorization", "Basic "+testKey)
	expectProblem(t, basic, http.StatusUnauthorized, "unauthorized")

	for _, key := range []string{testKey, "second-key"} {
		if res := a.send("GET", "/v1/accounts", nil, "Authorization", "Bearer "+key); res.status != http.StatusOK {
			t.Errorf("key %q: status %d, want 200", key, res.status)
		}
	}
}

func TestOpenAndReadAnAccount(t *testing.T) {
	a := newAPI(t, 0)

	created := a.call("POST", "/v1/accounts", map[string]any{
		"name": "Seller: Casa Lumen", "kind": "customer", "currency": "USD",
	})
	if created.status != http.StatusCreated {
		t.Fatalf("status = %d, body %v", created.status, created.body)
	}
	id := created.body["id"].(string)
	if got := created.header.Get("Location"); got != "/v1/accounts/"+id {
		t.Errorf("Location = %q", got)
	}

	read := a.call("GET", "/v1/accounts/"+id, nil)
	if read.status != http.StatusOK || read.body["name"] != "Seller: Casa Lumen" || read.body["kind"] != "customer" {
		t.Errorf("unexpected account: status %d, body %v", read.status, read.body)
	}
	balance := read.body["balance"].(map[string]any)
	if balance["amount"] != float64(0) || balance["currency"] != "USD" {
		t.Errorf("balance = %v, want 0 USD", balance)
	}

	expectProblem(t, a.call("GET", "/v1/accounts/0198c0de-0000-7000-8000-000000000000", nil),
		http.StatusNotFound, "account_not_found")
	expectProblem(t, a.call("GET", "/v1/accounts/not-a-uuid", nil),
		http.StatusBadRequest, "invalid_id")
}

func TestATransferIsCreatedOnceAndReplayedAfterwards(t *testing.T) {
	a := newAPI(t, 0)
	_, alice, bruno := a.marketplace(100_00)

	first := a.transfer("order-1", alice, bruno, 40_00)
	if first.status != http.StatusCreated {
		t.Fatalf("status = %d, body %v", first.status, first.body)
	}
	id := first.body["id"].(string)
	if got := first.header.Get("Location"); got != "/v1/transfers/"+id {
		t.Errorf("Location = %q", got)
	}
	if first.header.Get("Idempotent-Replayed") != "" {
		t.Error("a new transfer was marked as a replay")
	}

	second := a.transfer("order-1", alice, bruno, 40_00)
	if second.status != http.StatusOK || second.header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("replay: status %d, Idempotent-Replayed %q", second.status, second.header.Get("Idempotent-Replayed"))
	}
	if second.body["id"] != id {
		t.Errorf("replay returned transfer %v, want %s", second.body["id"], id)
	}
	if got := a.balance(alice); got != 60_00 {
		t.Errorf("source balance = %v, want 6000", got)
	}

	expectProblem(t, a.transfer("order-1", alice, bruno, 40_01), http.StatusConflict, "idempotency_key_reused")

	read := a.call("GET", "/v1/transfers/"+id, nil)
	if read.status != http.StatusOK || len(read.body["entries"].([]any)) != 2 {
		t.Errorf("reading the transfer: status %d, body %v", read.status, read.body)
	}
}

func TestATransferTheLedgerRefusesExplainsWhy(t *testing.T) {
	a := newAPI(t, 0)
	_, alice, bruno := a.marketplace(10_00)

	expectProblem(t, a.transfer("order-1", alice, bruno, 10_01), http.StatusUnprocessableEntity, "insufficient_funds")

	unknown := "0198c0de-0000-7000-8000-000000000000"
	expectProblem(t, a.transfer("order-2", alice, unknown, 1_00), http.StatusNotFound, "account_not_found")

	withoutKey := a.call("POST", "/v1/transfers", map[string]any{
		"source_account_id": alice, "destination_account_id": bruno, "amount": 1_00, "currency": "USD",
	})
	expectProblem(t, withoutKey, http.StatusUnprocessableEntity, "invalid_request")
	if got := fieldErrors(withoutKey)["Idempotency-Key"]; got != "header is required" {
		t.Errorf("Idempotency-Key error = %q", got)
	}

	sameAccount := a.transfer("order-3", alice, alice, 1_00)
	expectProblem(t, sameAccount, http.StatusUnprocessableEntity, "invalid_request")

	unsupported := a.call("POST", "/v1/transfers", map[string]any{
		"source_account_id": alice, "destination_account_id": bruno, "amount": 1_00, "currency": "JPY",
	}, "Idempotency-Key", "order-4")
	expectProblem(t, unsupported, http.StatusUnprocessableEntity, "unsupported_currency")
}

func TestAMalformedBodyNamesEveryFieldAtFault(t *testing.T) {
	a := newAPI(t, 0)

	shape := a.call("POST", "/v1/transfers", map[string]any{
		"source_account_id": "nope", "amount": -5, "currency": "dollars",
	}, "Idempotency-Key", "k")
	expectProblem(t, shape, http.StatusBadRequest, "invalid_body")
	want := map[string]string{
		"source_account_id":      "must be a UUID",
		"destination_account_id": "is required",
		"amount":                 "must be greater than 0",
		"currency":               "must be an ISO 4217 currency code",
	}
	got := fieldErrors(shape)
	for field, reason := range want {
		if got[field] != reason {
			t.Errorf("%s: got %q, want %q", field, got[field], reason)
		}
	}

	nested := a.call("POST", "/v1/settlements", map[string]any{
		"source_account_id": "0198c0de-0000-7000-8000-000000000000",
		"amount":            100,
		"currency":          "USD",
		"splits":            []map[string]any{{"account_id": "0198c0de-0000-7000-8000-000000000001", "weight": 0}},
	}, "Idempotency-Key", "k")
	expectProblem(t, nested, http.StatusBadRequest, "invalid_body")
	if got := fieldErrors(nested)["splits[0].weight"]; got != "is required" {
		t.Errorf("splits[0].weight error = %q", got)
	}

	typo := a.call("POST", "/v1/accounts", `{"name":"A","kind":"customer","currency":"USD","curency":"EUR"}`)
	expectProblem(t, typo, http.StatusBadRequest, "invalid_body")
	if got := fieldErrors(typo)["curency"]; got != "is not a known field" {
		t.Errorf("unknown field error = %q", got)
	}

	wrongType := a.call("POST", "/v1/accounts", `{"name":42,"kind":"customer","currency":"USD"}`)
	expectProblem(t, wrongType, http.StatusBadRequest, "invalid_body")
	if got := fieldErrors(wrongType)["name"]; got != "must be of type string" {
		t.Errorf("wrong type error = %q", got)
	}

	expectProblem(t, a.call("POST", "/v1/accounts", `{"name":`), http.StatusBadRequest, "invalid_body")
	expectProblem(t, a.call("POST", "/v1/accounts", nil), http.StatusBadRequest, "invalid_body")

	huge := `{"name":"` + strings.Repeat("x", 2<<20) + `"}`
	expectProblem(t, a.call("POST", "/v1/accounts", huge), http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestSettlementAndItsReversal(t *testing.T) {
	a := newAPI(t, 0)
	_, buyer, seller := a.marketplace(100_00)
	courier := a.openAccount("Courier", "customer")
	fees := a.openAccount("Platform fees", "system")

	settled := a.call("POST", "/v1/settlements", map[string]any{
		"source_account_id": buyer,
		"amount":            100_00,
		"currency":          "USD",
		"reference":         "order-1",
		"splits": []map[string]any{
			{"account_id": seller, "weight": 1},
			{"account_id": courier, "weight": 1},
			{"account_id": fees, "weight": 1},
		},
	}, "Idempotency-Key", "order-1:settle")
	if settled.status != http.StatusCreated || settled.body["kind"] != "settlement" {
		t.Fatalf("settlement: status %d, body %v", settled.status, settled.body)
	}
	if s, c, f := a.balance(seller), a.balance(courier), a.balance(fees); s != 33_34 || c != 33_33 || f != 33_33 {
		t.Errorf("shares = %v, %v, %v; want 3334, 3333, 3333", s, c, f)
	}

	path := "/v1/transfers/" + settled.body["id"].(string) + "/reversal"
	reversed := a.call("POST", path, nil, "Idempotency-Key", "order-1:refund")
	if reversed.status != http.StatusCreated || reversed.body["kind"] != "reversal" {
		t.Fatalf("reversal: status %d, body %v", reversed.status, reversed.body)
	}
	if reversed.body["reverses"] != settled.body["id"] {
		t.Errorf("reverses = %v, want %v", reversed.body["reverses"], settled.body["id"])
	}
	if got := a.balance(buyer); got != 100_00 {
		t.Errorf("buyer balance after refund = %v, want 10000", got)
	}

	expectProblem(t, a.call("POST", path, nil, "Idempotency-Key", "order-1:refund-again"),
		http.StatusConflict, "already_reversed")
	expectProblem(t, a.call("POST", "/v1/transfers/"+reversed.body["id"].(string)+"/reversal", nil, "Idempotency-Key", "undo"),
		http.StatusConflict, "not_reversible")
}

func TestStatementIsPagedWithACursor(t *testing.T) {
	a := newAPI(t, 0)
	bank, alice, _ := a.marketplace(1_00)
	for _, key := range []string{"d2", "d3", "d4"} {
		a.transfer(key, bank, alice, 1_00)
	}

	var balances []float64
	path := "/v1/accounts/" + alice + "/entries?limit=3"
	for pages := 0; ; pages++ {
		if pages > 2 {
			t.Fatal("pagination did not terminate")
		}
		page := a.call("GET", path, nil)
		if page.status != http.StatusOK {
			t.Fatalf("status = %d, body %v", page.status, page.body)
		}
		for _, item := range page.body["data"].([]any) {
			after := item.(map[string]any)["balance_after"].(map[string]any)
			balances = append(balances, after["amount"].(float64))
		}
		cursor, more := page.body["next_cursor"].(string)
		if !more {
			break
		}
		path = "/v1/accounts/" + alice + "/entries?limit=3&cursor=" + cursor
	}

	want := []float64{400, 300, 200, 100}
	if len(balances) != len(want) {
		t.Fatalf("running balances = %v, want %v", balances, want)
	}
	for i := range want {
		if balances[i] != want[i] {
			t.Fatalf("running balances = %v, want %v", balances, want)
		}
	}

	empty := a.call("GET", "/v1/accounts/"+a.openAccount("Empty", "customer")+"/entries", nil)
	if data, ok := empty.body["data"].([]any); !ok || len(data) != 0 {
		t.Errorf("an empty statement must encode data as [], got %v", empty.body["data"])
	}

	expectProblem(t, a.call("GET", "/v1/accounts/"+alice+"/entries?limit=0", nil), http.StatusBadRequest, "invalid_query")
	expectProblem(t, a.call("GET", "/v1/accounts/"+alice+"/entries?cursor=abc", nil), http.StatusBadRequest, "invalid_query")
	expectProblem(t, a.call("GET", "/v1/accounts?cursor=abc", nil), http.StatusBadRequest, "invalid_query")
}

func TestRoutingErrorsAreProblemDocumentsToo(t *testing.T) {
	a := newAPI(t, 0)

	expectProblem(t, a.call("GET", "/v2/accounts", nil), http.StatusNotFound, "not_found")
	expectProblem(t, a.call("DELETE", "/v1/accounts", nil), http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestRequestIDIsEchoedOrReplaced(t *testing.T) {
	a := newAPI(t, 0)

	kept := a.call("GET", "/v1/accounts", nil, "X-Request-ID", "checkout-7f3a.retry_2")
	if got := kept.header.Get("X-Request-ID"); got != "checkout-7f3a.retry_2" {
		t.Errorf("a plain request id was not kept: %q", got)
	}

	hostile := "id\twith spaces and \"quotes\""
	replaced := a.call("GET", "/v1/accounts", nil, "X-Request-ID", hostile)
	if got := replaced.header.Get("X-Request-ID"); got == hostile || got == "" {
		t.Errorf("an unsafe request id was not replaced: %q", got)
	}

	failed := a.call("GET", "/v1/accounts/not-a-uuid", nil, "X-Request-ID", "trace-1")
	if failed.body["request_id"] != "trace-1" {
		t.Errorf("problem request_id = %v, want trace-1", failed.body["request_id"])
	}
}

// A transfer that cannot get its row locks before the deadline must give up,
// leave nothing behind, and be safe to retry with the same key.
func TestATransferStuckBehindALockTimesOutWithoutEffect(t *testing.T) {
	a := newAPI(t, 300*time.Millisecond)
	_, alice, bruno := a.marketplace(100_00)
	ctx := context.Background()

	blocker, err := a.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer blocker.Rollback(ctx)
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, alice); err != nil {
		t.Fatalf("locking the account: %v", err)
	}

	stuck := a.transfer("order-1", alice, bruno, 40_00)
	expectProblem(t, stuck, http.StatusGatewayTimeout, "timeout")

	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("releasing the lock: %v", err)
	}
	if got := a.balance(alice); got != 100_00 {
		t.Errorf("the timed-out transfer moved money: balance = %v, want 10000", got)
	}

	retry := a.transfer("order-1", alice, bruno, 40_00)
	if retry.status != http.StatusCreated {
		t.Errorf("retry with the same key: status %d, want 201 (body %v)", retry.status, retry.body)
	}
}

func TestAdminEndpoints(t *testing.T) {
	a := newAPI(t, 0)
	a.call("GET", "/v1/accounts", nil)

	readiness := httpapi.NewReadiness(a.store.Ping)
	admin := httptest.NewServer(httpapi.NewAdminHandler(a.metrics.Handler(), readiness))
	defer admin.Close()

	get := func(path string) (int, string) {
		t.Helper()
		res, err := http.Get(admin.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}

	if status, _ := get("/healthz"); status != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", status)
	}
	if status, _ := get("/readyz"); status != http.StatusOK {
		t.Errorf("/readyz = %d, want 200", status)
	}

	status, metrics := get("/metrics")
	wantSeries := `settle_http_request_duration_seconds_count{method="GET",route="/v1/accounts",status="200"} 1`
	if status != http.StatusOK || !strings.Contains(metrics, wantSeries) {
		t.Errorf("/metrics = %d, and does not contain %s", status, wantSeries)
	}

	readiness.Drain()
	if status, _ := get("/readyz"); status != http.StatusServiceUnavailable {
		t.Errorf("/readyz while draining = %d, want 503", status)
	}
	if status, _ := get("/healthz"); status != http.StatusOK {
		t.Errorf("/healthz while draining = %d, want 200: draining is not a reason to be restarted", status)
	}
}

// The OpenAPI document is written by hand. This keeps it honest: every
// operation it lists must be a route, and every route under /v1 must be
// listed.
func TestSpecListsExactlyTheRoutesThatExist(t *testing.T) {
	a := newAPI(t, 0)

	res, err := http.Get(a.server.URL + "/openapi.yaml")
	if err != nil {
		t.Fatalf("fetching the spec: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)

	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("the spec is not valid YAML: %v", err)
	}

	var documented []string
	for path, operations := range spec.Paths {
		for method := range operations {
			route := strings.NewReplacer("{id}", ":id").Replace(path)
			documented = append(documented, strings.ToUpper(method)+" "+route)
		}
	}

	var registered []string
	for _, route := range a.router.(*gin.Engine).Routes() {
		if strings.HasPrefix(route.Path, "/v1/") {
			registered = append(registered, route.Method+" "+route.Path)
		}
	}

	sort.Strings(documented)
	sort.Strings(registered)
	if strings.Join(documented, "\n") != strings.Join(registered, "\n") {
		t.Errorf("spec and router disagree.\n\ndocumented:\n%s\n\nregistered:\n%s",
			strings.Join(documented, "\n"), strings.Join(registered, "\n"))
	}

	page := a.send("GET", "/docs", nil)
	if page.status != http.StatusOK {
		t.Errorf("/docs = %d, want 200", page.status)
	}
}
