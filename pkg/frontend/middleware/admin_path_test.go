package middleware

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	chiMiddlewares "github.com/go-chi/chi/v5/middleware"

	"github.com/Azure/ARO-RP/pkg/util/miseadapter"
	testlog "github.com/Azure/ARO-RP/test/util/log"
)

func TestHasAdminPrefix(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "/admin", want: true},
		{path: "/admin/", want: true},
		{path: "/admin/clusters", want: true},
		{path: "//admin/clusters", want: true},
		{path: "/./admin/clusters", want: true},
		{path: "/x/../admin/clusters", want: true},
		{path: "/ADMIN/clusters", want: true},
		{path: "/subscriptions/admin", want: false},
		{path: "/subscriptions/x/resourcegroups/admin/providers/y", want: false},
		{path: "/administrator", want: false},
		{path: "/", want: false},
		{path: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := hasAdminPrefix(tt.path); got != tt.want {
				t.Errorf("hasAdminPrefix(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestIsAdminPath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "canonical", path: "/admin/clusters", want: true},
		{name: "double slash", path: "//admin/clusters", want: true},
		{name: "dot segment", path: "/./admin/clusters", want: true},
		{name: "parent segment", path: "/x/../admin/clusters", want: true},
		{name: "arm resource named admin", path: "/subscriptions/sub/resourcegroups/admin/providers/Microsoft.RedHatOpenShift/openShiftClusters/c", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://localhost"+tt.path, nil)
			if got := isAdminPath(r); got != tt.want {
				t.Errorf("isAdminPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestCleanPathDoesNotBypassAdminAuth verifies that non-canonical /admin paths
// still require AdminAuth after chi CleanPath normalizes the route for
// dispatch. This is the MSRC-219904 regression.
func TestCleanPathDoesNotBypassAdminAuth(t *testing.T) {
	_, log := testlog.LogForTesting(t)

	adminAuth := &MockClientAuthorizer{isAuthorized: false}
	armAuth := &MockClientAuthorizer{isAuthorized: true}
	miseAuth := miseadapter.NewFakeAuthorizer(true, true)

	auth := AuthMiddleware{
		Log:         log,
		EnableMISE:  true,
		EnforceMISE: true,
		AdminAuth:   adminAuth,
		ArmAuth:     armAuth,
		MiseAuth:    miseAuth,
	}

	router := chi.NewRouter()
	router.Use(chiMiddlewares.CleanPath)
	router.Use(auth.Authenticate)
	router.Get("/admin/clusters", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	router.Get("/subscriptions/{subscriptionId}/resourcegroups/{resourceGroupName}/providers/{resourceProviderNamespace}/{resourceType}/{resourceName}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	server := httptest.NewTLSServer(router)
	defer server.Close()

	client := server.Client()
	// httptest TLS server presents a test cert; skip verify for the client.
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec

	tests := []struct {
		name       string
		path       string
		wantStatus int
	}{
		{name: "canonical admin denied without AdminAuth", path: "/admin/clusters", wantStatus: http.StatusForbidden},
		{name: "double slash admin denied", path: "//admin/clusters", wantStatus: http.StatusForbidden},
		{name: "dot segment admin denied", path: "/./admin/clusters", wantStatus: http.StatusForbidden},
		{name: "parent segment admin denied", path: "/x/../admin/clusters", wantStatus: http.StatusForbidden},
		{
			name:       "arm path with admin resource group still uses Arm/MISE auth",
			path:       "/subscriptions/sub/resourcegroups/admin/providers/Microsoft.RedHatOpenShift/openShiftClusters/cluster",
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("path %q: got status %d, want %d", tt.path, resp.StatusCode, tt.wantStatus)
			}
		})
	}
}
