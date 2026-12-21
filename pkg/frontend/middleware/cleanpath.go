package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/Azure/ARO-RP/pkg/api"
)

// CleanPath normalises r.URL's path so that it agrees with the path chi
// routes on.
//
// chi's own CleanPath middleware normalises chi.RouteContext().RoutePath with
// path.Clean but deliberately leaves r.URL alone. Code downstream of the
// router reads r.URL.Path instead -- the "/admin" prefix checks in
// AuthMiddleware and LogMiddleware, and the resource ID derivation in the
// admin handlers -- so for a non-canonical request target the routed path and
// r.URL.Path disagree.
//
// Go's net/http server hands such targets to the handler verbatim, as there
// is no http.ServeMux in front of the router to rewrite them. Normalise here
// so that the router and everything after it share one view of the path.
func CleanPath(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// EscapedPath() returns RawPath when it is a valid encoding of Path,
		// which is the same path chi's CleanPath normalises, and otherwise a
		// re-encoding of Path.
		escaped := r.URL.EscapedPath()

		// Leave non-absolute targets ("*" for OPTIONS, authority-form for
		// CONNECT) alone; they match no route.
		if !strings.HasPrefix(escaped, "/") {
			h.ServeHTTP(w, r)
			return
		}

		cleaned, err := url.Parse(path.Clean(escaped))
		if err != nil {
			api.WriteError(w, http.StatusBadRequest, api.CloudErrorCodeInvalidParameter, "", "The requested path is invalid.")
			return
		}

		// Assign both halves so that readers of Path and readers of
		// RawPath/EscapedPath (chi included) see the same path.
		r.URL.Path, r.URL.RawPath = cleaned.Path, cleaned.RawPath

		h.ServeHTTP(w, r)
	})
}

// isAdminPath reports whether the request targets the privileged Geneva
// Actions /admin/* plane.
//
// CleanPath normalises r.URL.Path before the router runs, but path.Clean is
// applied again here so that the check does not silently depend on the
// middleware ordering staying correct.
func isAdminPath(r *http.Request) bool {
	p := strings.ToLower(r.URL.Path)

	return strings.HasPrefix(p, adminPathPrefix) ||
		strings.HasPrefix(path.Clean(p), adminPathPrefix)
}

const adminPathPrefix = "/admin"
