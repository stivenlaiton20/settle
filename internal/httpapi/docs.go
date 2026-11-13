package httpapi

import (
	_ "embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

// The specification is written by hand and compiled into the binary. A test
// compares the operations it lists with the routes the router registers, so
// a route that is added or renamed without updating the document fails the
// build instead of misleading a client.

//go:embed openapi.yaml
var openAPISpec []byte

//go:embed docs.html
var docsPage []byte

func serveSpec(c *gin.Context) {
	c.Data(http.StatusOK, "application/yaml; charset=utf-8", openAPISpec)
}

func serveDocs(c *gin.Context) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", docsPage)
}
