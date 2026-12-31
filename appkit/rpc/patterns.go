package rpc

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// These patterns are used only for setup checks. Vanguard and ServeMux
// remain the only HTTP request matchers.
type routePattern struct {
	visibility   Visibility // empty for direct RPC paths
	method, path string
	raw          bool
}

func (r rawRoute) routePattern() routePattern {
	method, path := "", r.pattern
	if i := strings.IndexAny(path, " \t"); i >= 0 {
		method, path = path[:i], path[i+1:]
	}
	// ServeMux has already checked the syntax. Ignore any host qualifier:
	// a different Host header must not change listener ownership.
	path = path[strings.IndexByte(path, '/'):]
	if strings.HasSuffix(path, "/") {
		path += "**"
	}
	return routePattern{r.visibility, method, path, true}
}

var pathVariable = regexp.MustCompile(`\{[^{}]+\}`)

// Expand {field=projects/*/items/*} into its literal and wildcard segments.
func expandTemplate(path string) string {
	return pathVariable.ReplaceAllStringFunc(path, func(variable string) string {
		if _, pattern, found := strings.Cut(variable[1:len(variable)-1], "="); found {
			return pattern
		}
		if strings.HasSuffix(variable, "...}") {
			return "**"
		}
		if variable == "{$}" {
			return ""
		}
		return "*"
	})
}

func validatePatterns(patterns []routePattern) error {
	for _, path := range []string{
		"/healthz", "/readyz", "/metrics", "/debug", "/debug/**",
		"/openapi", "/openapi/**", "/openapi.json", "/swagger", "/swagger/**", "/swagger.json",
	} {
		patterns = append(patterns, routePattern{visibility: "admin", path: path})
	}
	segments := make([][]string, len(patterns))
	for i, p := range patterns {
		segments[i] = strings.Split(strings.TrimPrefix(expandTemplate(p.path), "/"), "/")
		for j, seg := range segments[i] {
			if decoded, err := url.PathUnescape(seg); err == nil {
				segments[i][j] = decoded
			}
		}
		for j, q := range patterns[:i] {
			// Each native router handles conflicts within its own table.
			if p.visibility == q.visibility && p.raw == q.raw {
				continue
			}
			if !p.accepts(q.method) && !q.accepts(p.method) {
				continue
			}
			if pathsOverlap(segments[i], segments[j], p.raw, q.raw) {
				return fmt.Errorf("ambiguous or reserved HTTP routes %q and %q", p.path, q.path)
			}
		}
	}
	return nil
}

func (p routePattern) accepts(method string) bool {
	return p.method == "" || p.method == "*" || p.method == method ||
		(p.raw && p.method == http.MethodGet && method == http.MethodHead)
}

func pathsOverlap(a, b []string, rawA, rawB bool) bool {
	for i := range min(len(a), len(b)) {
		x, y := a[i], b[i]
		if strings.HasPrefix(x, "**") || strings.HasPrefix(y, "**") {
			return true
		}
		if x == y || x == "*" || y == "*" {
			continue
		}
		// A wildcard with a custom verb matches only that suffix.
		if strings.HasPrefix(x, "*:") && strings.HasSuffix(y, x[1:]) ||
			strings.HasPrefix(y, "*:") && strings.HasSuffix(x, y[1:]) {
			continue
		}
		return false
	}
	// ServeMux redirects a subtree root to its slash-terminated path.
	return len(a) == len(b) ||
		(rawA && len(a) == len(b)+1 && a[len(b)] == "**") ||
		(rawB && len(b) == len(a)+1 && b[len(a)] == "**")
}
