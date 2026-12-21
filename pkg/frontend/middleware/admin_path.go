package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"
)

// hasAdminPrefix reports whether p refers to the Geneva Actions /admin plane
// after path cleaning. Matching is segment-based (/admin or /admin/...) so
// resource names that merely contain the substring "admin" are not treated as
// admin routes.
func hasAdminPrefix(p string) bool {
	if p == "" {
		return false
	}

	cleaned := path.Clean(strings.ToLower(p))
	return cleaned == "/admin" || strings.HasPrefix(cleaned, "/admin/")
}

// isAdminPath reports whether r targets the privileged /admin API plane.
//
// chi's CleanPath middleware normalizes chi.RouteContext.RoutePath for dispatch
// without mutating r.URL.Path. Auth and audit checks must therefore evaluate
// both the raw request path (after path.Clean) and chi's cleaned route path so
// non-canonical forms such as //admin/*, /./admin/*, and /x/../admin/* are not
// misclassified as ARM traffic.
func isAdminPath(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}

	if hasAdminPrefix(r.URL.Path) {
		return true
	}
	if r.URL.RawPath != "" && hasAdminPrefix(r.URL.RawPath) {
		return true
	}

	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if hasAdminPrefix(rctx.RoutePath) {
			return true
		}
		if hasAdminPrefix(rctx.RoutePattern()) {
			return true
		}
	}

	return false
}
