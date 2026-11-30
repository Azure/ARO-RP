package cosmosdb

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ugorji/go/codec"
)

type testOutput struct {
	Message string `json:"message"`
}

func TestRetryOnPreconditionFailed(t *testing.T) {
	conflict := &Error{StatusCode: http.StatusPreconditionFailed}
	failure := errors.New("operation failed")
	for _, tt := range []struct {
		name         string
		results      []error
		cancelBefore bool
		cancelWait   bool
		wantError    error
		wantAttempts int
		minDuration  time.Duration
		maxDuration  time.Duration
	}{
		{name: "success", results: []error{nil}, wantAttempts: 1},
		{name: "non-conflict error", results: []error{failure}, wantError: failure, wantAttempts: 1},
		{name: "conflicts then success", results: []error{conflict, conflict, nil}, wantAttempts: 3, minDuration: 300 * time.Millisecond, maxDuration: 330 * time.Millisecond},
		{name: "failure after conflict", results: []error{conflict, failure}, wantError: failure, wantAttempts: 2, minDuration: 100 * time.Millisecond, maxDuration: 110 * time.Millisecond},
		{name: "exhaustion has no final sleep", results: []error{conflict, conflict, conflict, conflict, conflict}, wantError: conflict, wantAttempts: 5, minDuration: 1500 * time.Millisecond, maxDuration: 1650 * time.Millisecond},
		{name: "cancelled before first attempt", cancelBefore: true, wantError: context.Canceled},
		{name: "cancelled during wait", results: []error{conflict}, cancelWait: true, wantError: context.Canceled, wantAttempts: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tt.cancelBefore {
					cancel()
				}
				attempts := 0
				start := time.Now()
				var err error
				done := make(chan struct{})
				go func() {
					defer close(done)
					err = RetryOnPreconditionFailed(ctx, func(retryCtx context.Context) error {
						if retryCtx != ctx {
							t.Error("callback did not receive the supplied context")
						}
						attempts++
						if attempts > len(tt.results) {
							t.Error("unexpected retry")
							return failure
						}
						return tt.results[attempts-1]
					})
				}()
				if tt.cancelWait {
					synctest.Wait()
					cancel()
				}
				<-done
				if !errors.Is(err, tt.wantError) {
					t.Errorf("want error %v, got %v", tt.wantError, err)
				}
				if attempts != tt.wantAttempts {
					t.Errorf("want %d attempts, got %d", tt.wantAttempts, attempts)
				}
				if elapsed := time.Since(start); elapsed < tt.minDuration || elapsed > tt.maxDuration {
					t.Errorf("want duration between %s and %s, got %s", tt.minDuration, tt.maxDuration, elapsed)
				}
			})
		})
	}
}

func TestDoContentType(t *testing.T) {
	tests := []struct {
		name               string
		contentType        string
		statusCode         int
		expectedStatusCode int
		responseBody       string
		expectError        bool
		errorContains      string
	}{
		{
			name:               "success path: valid application/json",
			contentType:        "application/json",
			statusCode:         200,
			expectedStatusCode: 200,
			responseBody:       `{"message": "success"}`,
			expectError:        false,
		},
		{
			name:               "success path: application/json with charset",
			contentType:        "application/json; charset=utf-8",
			statusCode:         200,
			expectedStatusCode: 200,
			responseBody:       `{"message": "success"}`,
			expectError:        false,
		},
		{
			name:               "success path: missing Content-Type",
			contentType:        "",
			statusCode:         200,
			expectedStatusCode: 200,
			responseBody:       `{"message": "success"}`,
			expectError:        true,
			errorContains:      "expected application/json Content-Type",
		},
		{
			name:               "success path: wrong Content-Type",
			contentType:        "text/plain",
			statusCode:         200,
			expectedStatusCode: 200,
			responseBody:       `{"message": "success"}`,
			expectError:        true,
			errorContains:      "expected application/json Content-Type",
		},
		{
			name:               "error path: valid application/json",
			contentType:        "application/json",
			statusCode:         404,
			expectedStatusCode: 200,
			responseBody:       `{"code": "NotFound", "message": "Resource not found"}`,
			expectError:        true,
		},
		{
			name:               "error path: application/json with charset",
			contentType:        "application/json; charset=utf-8",
			statusCode:         404,
			expectedStatusCode: 200,
			responseBody:       `{"code": "NotFound", "message": "Resource not found"}`,
			expectError:        true,
		},
		{
			name:               "error path: missing Content-Type",
			contentType:        "",
			statusCode:         404,
			expectedStatusCode: 200,
			responseBody:       `plain error`,
			expectError:        true,
		},
		{
			name:               "error path: wrong Content-Type",
			contentType:        "text/plain",
			statusCode:         500,
			expectedStatusCode: 200,
			responseBody:       `internal server error`,
			expectError:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.contentType != "" {
					w.Header().Set("Content-Type", tt.contentType)
				}
				w.WriteHeader(tt.statusCode)
				io.WriteString(w, tt.responseBody)
			}))
			defer server.Close()

			hostname := strings.TrimPrefix(server.URL, "https://")
			client := &databaseClient{
				jsonHandle:       &codec.JsonHandle{},
				databaseHostname: hostname,
				hc:               server.Client(),
			}

			var out testOutput
			result, err := client._do(context.Background(), "GET", "test", "dbs", "resource-id", tt.expectedStatusCode, nil, &out, nil)

			if tt.expectError {
				if err == nil {
					t.Errorf("expected error but got none")
				}
				if tt.errorContains != "" && err != nil {
					if !strings.Contains(err.Error(), tt.errorContains) {
						t.Errorf("error %q does not contain %q", err.Error(), tt.errorContains)
					}
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				if result == nil {
					t.Errorf("expected result but got nil")
				}
				if out.Message != "success" {
					t.Errorf("expected message 'success', got %q", out.Message)
				}
			}
		})
	}
}
