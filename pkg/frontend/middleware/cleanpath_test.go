package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	chiMiddlewares "github.com/go-chi/chi/v5/middleware"

	"github.com/Azure/ARO-RP/pkg/util/miseadapter"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func TestCleanPath(t *testing.T) {
	for _, tt := range []struct {
		name        string
		path        string
		rawPath     string
		wantPath    string
		wantRawPath string
	}{
		{
			name:     "canonical path is unchanged",
			path:     "/admin/clusters",
			wantPath: "/admin/clusters",
		},
		{
			name:     "double slash is collapsed",
			path:     "//admin/clusters",
			wantPath: "/admin/clusters",
		},
		{
			name:     "dot segment is removed",
			path:     "/./admin/clusters",
			wantPath: "/admin/clusters",
		},
		{
			name:     "dot dot segment is resolved",
			path:     "/x/../admin/clusters",
			wantPath: "/admin/clusters",
		},
		{
			name:     "trailing slash is removed, matching chi's routing",
			path:     "/admin/clusters/",
			wantPath: "/admin/clusters",
		},
		{
			name:        "escaped path is cleaned and kept consistent with Path",
			path:        "//admin/clusters/a/b",
			rawPath:     "//admin/clusters/a%2Fb",
			wantPath:    "/admin/clusters/a/b",
			wantRawPath: "/admin/clusters/a%2Fb",
		},
		{
			// Path is the decoded form, so it still shows "..", but the
			// escaped path chi routes on is left intact and isAdminPath
			// still fails closed on the decoded form.
			name:        "escaped dot segments are not path segments",
			path:        "/x/../admin/clusters",
			rawPath:     "/x/%2e%2e/admin/clusters",
			wantPath:    "/x/../admin/clusters",
			wantRawPath: "/x/%2e%2e/admin/clusters",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotRawPath string

			r := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
			r.URL.Path, r.URL.RawPath = tt.path, tt.rawPath

			CleanPath(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotRawPath = r.URL.Path, r.URL.RawPath
			})).ServeHTTP(httptest.NewRecorder(), r)

			if gotPath != tt.wantPath {
				t.Errorf("got Path %q, want %q", gotPath, tt.wantPath)
			}
			if gotRawPath != tt.wantRawPath {
				t.Errorf("got RawPath %q, want %q", gotRawPath, tt.wantRawPath)
			}
		})
	}
}

func TestIsAdminPath(t *testing.T) {
	for _, tt := range []struct {
		path string
		want bool
	}{
		{path: "/admin/clusters", want: true},
		{path: "//admin/clusters", want: true},
		{path: "/./admin/clusters", want: true},
		{path: "/x/../admin/clusters", want: true},
		{path: "/subscriptions/x/resourcegroups/admin", want: false},
		{path: "/subscriptions/x/resourcegroups/rg/providers/microsoft.redhatopenshift/openshiftclusters/admin", want: false},
		{path: "/", want: false},
		{path: "", want: false},
	} {
		t.Run(tt.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
			r.URL.Path = tt.path

			if got := isAdminPath(r); got != tt.want {
				t.Errorf("isAdminPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestNonCanonicalAdminPathsRequireAdminAuth mirrors the middleware chain
// that frontend.Run assembles, and asserts the invariant that any request the
// router dispatches to an /admin route is authenticated against AdminAuth and
// audited as an admin operation, however the path is spelled.
func TestNonCanonicalAdminPathsRequireAdminAuth(t *testing.T) {
	for _, path := range []string{
		"/admin/clusters",
		"//admin/clusters",
		"/./admin/clusters",
		"/x/../admin/clusters",
		"///admin/clusters",
		"/admin/../admin/clusters",
	} {
		for _, enforceMISE := range []bool{true, false} {
			t.Run(path, func(t *testing.T) {
				_, log := testlog.LogForTesting(t)

				var handlerReached, auditedAsAdmin bool

				// AdminAuth rejects; only the ARM credentials are accepted.
				auth := AuthMiddleware{
					Log:         log,
					EnableMISE:  true,
					EnforceMISE: enforceMISE,
					AdminAuth:   &MockClientAuthorizer{isAuthorized: false},
					ArmAuth:     &MockClientAuthorizer{isAuthorized: true},
					MiseAuth:    miseadapter.NewFakeAuthorizer(true, true),
				}

				router := chi.NewMux()
				router.Use(chiMiddlewares.CleanPath)
				registered := router.With(
					func(h http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							auditedAsAdmin = isAdminOp(r)
							h.ServeHTTP(w, r)
						})
					},
					auth.Authenticate,
				)
				registered.Get("/admin/clusters", func(w http.ResponseWriter, r *http.Request) {
					handlerReached = true
				})

				r := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
				r.URL.Path = path

				w := httptest.NewRecorder()
				Lowercase(CleanPath(router)).ServeHTTP(w, r)

				if handlerReached {
					t.Errorf("admin handler was reached without AdminAuth")
				}
				if w.Code != http.StatusForbidden {
					t.Errorf("got status %d, want %d", w.Code, http.StatusForbidden)
				}
				if !auditedAsAdmin {
					t.Errorf("request was not audited as an admin operation")
				}
			})
		}
	}
}
