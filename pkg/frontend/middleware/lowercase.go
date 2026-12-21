package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"net/http"
	"path"
	"strings"
)

func Lowercase(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ContextKeyOriginalPath carries the request path with its original
		// casing, so that a created cluster's resource ID echoes back the
		// casing the caller used. It is normalised with path.Clean for the
		// same reason CleanPath normalises r.URL.Path: the two are compared
		// against each other downstream -- putOrPatchOpenShiftCluster derives
		// the resource ID from this value and the static validator checks it
		// against r.URL.Path -- so they have to agree on everything but case.
		originalPath := r.URL.Path
		if strings.HasPrefix(originalPath, "/") {
			originalPath = path.Clean(originalPath)
		}

		r = r.WithContext(context.WithValue(r.Context(), ContextKeyOriginalPath, originalPath))
		r.URL.Path = strings.ToLower(r.URL.Path)

		h.ServeHTTP(w, r)
	})
}
