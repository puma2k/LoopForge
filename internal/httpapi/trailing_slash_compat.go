package httpapi

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

// apiTrailingSlash405 lists methods that master-era (net/http) subtree handlers returned 405 for
// when the path matched an /api/<entity>/ subtree (subtree handlers only supported some methods;
// others went method(w)→405 JSON first, then 404 for empty/multi-segment ids). For entities not
// listed, the subtree handler always responded with http.NotFound (404 text) for any request.
var apiTrailingSlash405 = map[string][]string{
	"users":        {"GET", "POST", "PUT", "DELETE", "PATCH"},
	"repositories": {"POST", "PUT", "DELETE", "PATCH"},
	"projects":     {"POST", "PUT", "DELETE", "PATCH"},
	"tasks":        {"POST", "PUT", "DELETE", "PATCH"},
	"auth/tokens":  {"GET", "POST", "PUT", "PATCH"},
	"otel":         {"GET", "PUT", "DELETE", "PATCH"},
}

// masterTrailingSlashCompat reproduces master subtree-handler behavior for trailing-slash /api
// requests so both gateways (net/http prefix mount vs gin exact routing) stay consistent on the
// edge path. Returns true when a response has already been written.
func masterTrailingSlashCompat(c *gin.Context, s *Server) bool {
	p := c.Request.URL.Path
	if !strings.HasPrefix(p, "/api/") || !strings.HasSuffix(p, "/") {
		return false
	}
	entity := trailingSlashEntity(strings.TrimPrefix(p, "/api/"))
	// master authToken handler: non-DELETE is always 405; DELETE continues past the method check
	// into login checks (401 if logged out; 400 "Token ID cannot be empty" if logged in with empty id).
	if entity == "auth/tokens" {
		if c.Request.Method != http.MethodDelete {
			c.JSON(http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		} else if _, logged := s.requestUser(c.Request, false); logged {
			c.JSON(http.StatusBadRequest, map[string]string{"error": "Token ID cannot be empty"})
		} else {
			c.JSON(http.StatusUnauthorized, map[string]string{"error": "Please log in first and then manage your personal Token"})
		}
		return true
	}
	methods, ok := apiTrailingSlash405[entity]
	if ok && slices.Contains(methods, c.Request.Method) {
		c.JSON(http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return true
	}
	// Other situations (method is supported but id is empty/contains multiple segments, or entity has no 405 semantics):
	// The master subtree handler always responds to http.NotFound (404 text/plain) for empty/multi-segment IDs.
	// Typical: otel's POST /api/otel/ (non-/v1/traces path) → 404 text.
	http.NotFound(c.Writer, c.Request)
	return true
}

// trailingSlashEntity parses the compatibility table key from the path after "/api/": the first segment is taken by default;
// "auth/tokens" This type of two-segment subtree uses two segments as keys (/api/auth/ itself has no subtree registration,
// Taking the first segment will miss), and it is only used when the two segments of keys exist in apiTrailingSlash405.
func trailingSlashEntity(rest string) string {
	entity, tail, found := strings.Cut(rest, "/")
	if !found || tail == "" {
		return entity
	}
	second, _, _ := strings.Cut(tail, "/")
	if _, ok := apiTrailingSlash405[entity+"/"+second]; ok {
		return entity + "/" + second
	}
	return entity
}
