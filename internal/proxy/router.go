package proxy

import (
	"net/http"
	"strings"
)

// RouteMatch is returned when a request URL matches a registered plugin endpoint.
type RouteMatch struct {
	Plugin   Plugin
	Endpoint EndpointDef
}

// Router maps incoming request paths to registered plugin endpoints.
// Phase 1: O(n) scan over all endpoint patterns. Replace with trie for production.
type Router struct {
	routes []routeEntry
}

type routeEntry struct {
	plugin   Plugin
	endpoint EndpointDef
	// baseURL is the upstream host for this plugin (e.g. "api.stripe.com").
	baseURL string
}

// NewRouter builds a router from a set of registered plugins and their base URLs.
func NewRouter(plugins map[string]Plugin, baseURLs map[string]string) *Router {
	r := &Router{}
	for _, p := range plugins {
		base := baseURLs[p.Name()]
		for _, ep := range p.Endpoints() {
			r.routes = append(r.routes, routeEntry{plugin: p, endpoint: ep, baseURL: base})
		}
	}
	return r
}

// Match resolves the incoming HTTP request to a plugin + endpoint definition.
// Returns (nil, false) if the request does not match any registered endpoint.
func (r *Router) Match(req *http.Request) (*RouteMatch, bool) {
	method := req.Method
	path := req.URL.Path

	for _, route := range r.routes {
		ep := route.endpoint
		if !methodMatches(ep.Method, method) {
			continue
		}
		if !pathMatches(ep.Pattern, path) {
			continue
		}
		return &RouteMatch{Plugin: route.plugin, Endpoint: ep}, true
	}
	return nil, false
}

// methodMatches reports whether a rule method matches the request method.
func methodMatches(ruleMethod, reqMethod string) bool {
	return ruleMethod == "*" || strings.EqualFold(ruleMethod, reqMethod)
}

// pathMatches checks whether a URL path matches an endpoint pattern.
// Supports named params (:id) and exact matches.
func pathMatches(pattern, path string) bool {
	patParts := strings.Split(strings.Trim(pattern, "/"), "/")
	pathParts := strings.Split(strings.Trim(path, "/"), "/")

	if len(patParts) != len(pathParts) {
		return false
	}
	for i, pp := range patParts {
		if pp == pathParts[i] {
			continue
		}
		if strings.HasPrefix(pp, ":") {
			// Named param — matches any non-empty segment.
			if pathParts[i] == "" {
				return false
			}
			continue
		}
		return false
	}
	return true
}
