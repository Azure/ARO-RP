package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"net/http"
	"strings"
)

// Lowercase lowercases r.URL's path, keeping a copy of the path as the caller
// spelled it under ContextKeyOriginalPath so that a created cluster's resource
// ID can echo back the caller's casing.
//
// It must run inside CleanPath, which normalises r.URL first. The captured
// path is then the case-preserving counterpart of r.URL.Path with no further
// work: cleaning it here instead would mean cleaning the decoded path while
// CleanPath cleans the escaped one, and the two do not agree for a target
// containing an encoded separator.
func Lowercase(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), ContextKeyOriginalPath, r.URL.Path))

		// Lower both halves. Lowering Path alone would leave RawPath an
		// invalid encoding of it, so EscapedPath() -- which chi routes on --
		// would fall back to re-encoding Path and lose the distinction
		// between an encoded separator and a real one. Percent-encodings
		// survive lowercasing because their hex digits are case-insensitive.
		r.URL.Path = strings.ToLower(r.URL.Path)
		r.URL.RawPath = strings.ToLower(r.URL.RawPath)

		h.ServeHTTP(w, r)
	})
}
