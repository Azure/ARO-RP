package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	chiMiddlewares "github.com/go-chi/chi/v5/middleware"

	"github.com/Azure/ARO-RP/pkg/util/miseadapter"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

// TestCleanPathLowercaseAgree pins the invariant the two middlewares exist to
// maintain: whatever the request target, ContextKeyOriginalPath is r.URL.Path
// with the caller's casing restored, and a target differing only in case
// routes to the same place.
//
// This holds only while CleanPath runs outside Lowercase. With the order
// reversed, Lowercase lowers Path without RawPath, so EscapedPath() stops
// returning RawPath and CleanPath normalises a re-encoded path in which an
// encoded separator has become a real one.
// TestLowercaseEscapedRoutingPath records what Lowercase does to a target
// whose percent-escapes survive cleaning.
//
// chi routes on r.URL.RawPath verbatim whenever it is set, so lowering Path
// alone would leave the router matching a mixed-case path while everything
// after it reads a lowercased one -- case-insensitive routing would silently
// not apply to any target containing an escape.
//
// Escapes are preserved, not decoded. An escaped separator has to stay
// escaped to remain a single path segment, and ARO has never decoded escaped
// unreserved characters either: "%2D" does not become "-" here, so a target
// spelling a resource group "My%2DRG" reaches parameter validation and is
// rejected there, as it was before.
func TestLowercaseEscapedRoutingPath(t *testing.T) {
	for _, tt := range []struct {
		name        string
		target      string
		wantPath    string
		wantRawPath string
	}{
		{
			name:        "escaped separator is preserved, not decoded",
			target:      "/subscriptions/s/resourceGroups/a%2Fb/x",
			wantPath:    "/subscriptions/s/resourcegroups/a/b/x",
			wantRawPath: "/subscriptions/s/resourcegroups/a%2fb/x",
		},
		{
			name:        "escaped unreserved character is preserved, not decoded",
			target:      "/subscriptions/s/resourceGroups/My%2DRG/x",
			wantPath:    "/subscriptions/s/resourcegroups/my-rg/x",
			wantRawPath: "/subscriptions/s/resourcegroups/my%2drg/x",
		},
		{
			name:     "no escapes leaves RawPath unset",
			target:   "/subscriptions/s/resourceGroups/MyRG/x",
			wantPath: "/subscriptions/s/resourcegroups/myrg/x",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotRawPath string

			CleanPath(Lowercase(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotRawPath = r.URL.Path, r.URL.RawPath
			}))).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://localhost"+tt.target, nil))

			if gotPath != tt.wantPath {
				t.Errorf("got r.URL.Path %q, want %q", gotPath, tt.wantPath)
			}
			if gotRawPath != tt.wantRawPath {
				t.Errorf("got r.URL.RawPath %q, want %q", gotRawPath, tt.wantRawPath)
			}
		})
	}
}

func TestCleanPathLowercaseAgree(t *testing.T) {
	for _, tt := range []struct {
		name             string
		target           string
		wantPath         string
		wantOriginalPath string
	}{
		{
			name:             "trailing slash",
			target:           "/openshiftclusters/MyCluster/",
			wantPath:         "/openshiftclusters/mycluster",
			wantOriginalPath: "/openshiftclusters/MyCluster",
		},
		{
			name:             "dot segments",
			target:           "/openshiftclusters/x/../MyCluster",
			wantPath:         "/openshiftclusters/mycluster",
			wantOriginalPath: "/openshiftclusters/MyCluster",
		},
		{
			// The encoded separator is one segment, so ".." removes it
			// whole. Cleaning the decoded path instead would keep "unused".
			name:             "encoded separator",
			target:           "/openshiftclusters/unused%2Fchild/../cluster",
			wantPath:         "/openshiftclusters/cluster",
			wantOriginalPath: "/openshiftclusters/cluster",
		},
		{
			// Same target, mixed case: must route identically.
			name:             "encoded separator, mixed case",
			target:           "/openShiftClusters/unused%2Fchild/../Cluster",
			wantPath:         "/openshiftclusters/cluster",
			wantOriginalPath: "/openShiftClusters/Cluster",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotOriginalPath string

			h := CleanPath(Lowercase(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotOriginalPath, _ = r.Context().Value(ContextKeyOriginalPath).(string)
			})))

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "http://localhost"+tt.target, nil))

			if gotPath != tt.wantPath {
				t.Errorf("got r.URL.Path %q, want %q", gotPath, tt.wantPath)
			}
			if gotOriginalPath != tt.wantOriginalPath {
				t.Errorf("got original path %q, want %q", gotOriginalPath, tt.wantOriginalPath)
			}
			if !strings.EqualFold(gotPath, gotOriginalPath) {
				t.Errorf("original path %q and r.URL.Path %q differ by more than case", gotOriginalPath, gotPath)
			}
		})
	}
}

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
				CleanPath(Lowercase(router)).ServeHTTP(w, r)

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
