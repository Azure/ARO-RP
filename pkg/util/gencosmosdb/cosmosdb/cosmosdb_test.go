package cosmosdb

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ugorji/go/codec"

	testlog "github.com/Azure/ARO-RP/test/util/log"
)

type testOutput struct {
	Message string `json:"message"`
}

type retryTransport func(*http.Request) (*http.Response, error)

func (f retryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDoThrottlingRetries(t *testing.T) {
	for _, tt := range []struct {
		name         string
		statuses     []int
		retryAfter   string
		retryAfters  []string
		cancelBefore bool
		cancelWait   bool
		wantError    error
		wantStatus   int
		wantAttempts int
		wantDuration time.Duration
		wantHeader   string
	}{
		{name: "success", statuses: []int{http.StatusOK}, wantAttempts: 1, wantHeader: "1"},
		{name: "server delay then success", statuses: []int{http.StatusTooManyRequests, http.StatusOK}, retryAfter: "250", wantAttempts: 2, wantDuration: 250 * time.Millisecond, wantHeader: "2"},
		{name: "updated server delay on each retry", statuses: []int{http.StatusTooManyRequests, http.StatusTooManyRequests, http.StatusOK}, retryAfters: []string{"100", "400", ""}, wantAttempts: 3, wantDuration: 500 * time.Millisecond, wantHeader: "3"},
		{name: "zero server delay", statuses: []int{http.StatusTooManyRequests, http.StatusOK}, retryAfter: "0", wantAttempts: 2, wantHeader: "2"},
		{name: "exhaustion has no final wait", statuses: []int{http.StatusTooManyRequests, http.StatusTooManyRequests, http.StatusTooManyRequests}, retryAfter: "250", wantStatus: http.StatusTooManyRequests, wantAttempts: 3, wantDuration: 500 * time.Millisecond, wantHeader: "3"},
		{name: "non-throttling error stops retries", statuses: []int{http.StatusInternalServerError}, wantStatus: http.StatusInternalServerError, wantAttempts: 1, wantHeader: "1"},
		{name: "failure after throttling", statuses: []int{http.StatusTooManyRequests, http.StatusForbidden}, retryAfter: "250", wantStatus: http.StatusForbidden, wantAttempts: 2, wantDuration: 250 * time.Millisecond, wantHeader: "2"},
		{name: "cancelled before request", cancelBefore: true, wantError: context.Canceled},
		{name: "cancelled during server delay", statuses: []int{http.StatusTooManyRequests}, retryAfter: "60000", cancelWait: true, wantError: context.Canceled, wantAttempts: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tt.cancelBefore {
					cancel()
				}
				attempts := 0
				hook, log := testlog.LogForTesting(t)
				client := &databaseClient{
					log:              log,
					jsonHandle:       &codec.JsonHandle{},
					databaseHostname: "test.documents.azure.com",
					maxRetries:       3,
					hc: &http.Client{Transport: retryTransport(func(r *http.Request) (*http.Response, error) {
						attempts++
						if attempts > len(tt.statuses) {
							t.Error("unexpected request")
							return nil, errors.New("unexpected request")
						}
						if r.Context() != ctx {
							t.Error("request did not preserve caller context")
						}
						if got := r.Header.Get("If-Match"); got != "version-1" {
							t.Errorf("If-Match: want version-1, got %q", got)
						}
						body, err := io.ReadAll(r.Body)
						if err != nil {
							return nil, err
						}
						if string(body) != `{"id":"billing-id"}` {
							t.Errorf("unexpected request body: %s", body)
						}
						retryAfter := tt.retryAfter
						if len(tt.retryAfters) != 0 {
							retryAfter = tt.retryAfters[attempts-1]
						}
						return &http.Response{
							StatusCode: tt.statuses[attempts-1],
							Header: http.Header{
								"Content-Type":        {"application/json"},
								"X-Ms-Retry-After-Ms": {retryAfter},
								"X-Test-Attempt":      {strconv.Itoa(attempts)},
							},
							Body: io.NopCloser(strings.NewReader(`{"code":"test-error","message":"sensitive-response-marker"}`)),
						}, nil
					})},
				}
				headers := http.Header{"If-Match": {"version-1"}}
				start := time.Now()
				var err error
				done := make(chan struct{})
				go func() {
					defer close(done)
					err = client.do(ctx, http.MethodPut, "test", "docs", "test", http.StatusOK, map[string]string{"id": "billing-id"}, nil, headers)
				}()
				if tt.cancelWait {
					synctest.Wait()
					cancel()
				}
				<-done
				if tt.wantStatus != 0 {
					if !IsErrorStatusCode(err, tt.wantStatus) {
						t.Errorf("want status %d, got %v", tt.wantStatus, err)
					}
				} else if !errors.Is(err, tt.wantError) {
					t.Errorf("want error %v, got %v", tt.wantError, err)
				}
				if attempts != tt.wantAttempts {
					t.Errorf("want %d attempts, got %d", tt.wantAttempts, attempts)
				}
				if elapsed := time.Since(start); elapsed != tt.wantDuration {
					t.Errorf("want duration %s, got %s", tt.wantDuration, elapsed)
				}
				if got := headers.Get("X-Test-Attempt"); got != tt.wantHeader {
					t.Errorf("response header: want %q, got %q", tt.wantHeader, got)
				}
				wantLogs := 0
				for i := 0; i < attempts && i < client.maxRetries-1; i++ {
					if tt.statuses[i] == http.StatusTooManyRequests {
						wantLogs++
					}
				}
				if got := len(hook.AllEntries()); got != wantLogs {
					t.Errorf("want %d retry logs, got %d", wantLogs, got)
				}
				for _, entry := range hook.AllEntries() {
					if strings.Contains(entry.Message, "sensitive-response-marker") || strings.Contains(fmt.Sprint(entry.Data), "sensitive-response-marker") {
						t.Error("retry log contains response message")
					}
					if entry.Message != "Cosmos request throttled; retrying" || entry.Data["status_code"] != http.StatusTooManyRequests || entry.Data["resource_type"] != "docs" {
						t.Errorf("retry log is missing throttling context: %v", entry)
					}
				}
			})
		})
	}
}

func TestIsErrorStatusCode(t *testing.T) {
	conflict := &Error{StatusCode: http.StatusPreconditionFailed}
	for _, tt := range []struct {
		name   string
		err    error
		status int
		want   bool
	}{
		{name: "nil", status: http.StatusPreconditionFailed},
		{name: "unrelated error", err: errors.New("operation failed"), status: http.StatusPreconditionFailed},
		{name: "direct match", err: conflict, status: http.StatusPreconditionFailed, want: true},
		{name: "different status", err: conflict, status: http.StatusNotFound},
		{name: "wrapped match", err: fmt.Errorf("replace: %w", conflict), status: http.StatusPreconditionFailed, want: true},
		{name: "nested wrapped match", err: fmt.Errorf("reconcile: %w", fmt.Errorf("replace: %w", conflict)), status: http.StatusPreconditionFailed, want: true},
		{name: "wrapped different status", err: fmt.Errorf("replace: %w", conflict), status: http.StatusNotFound},
		{name: "joined conflict and failure", err: errors.Join(conflict, errors.New("cleanup failed")), status: http.StatusPreconditionFailed},
		{name: "joined failure and conflict", err: errors.Join(errors.New("cleanup failed"), conflict), status: http.StatusPreconditionFailed},
		{name: "joined different Cosmos statuses", err: errors.Join(conflict, &Error{StatusCode: http.StatusNotFound}), status: http.StatusPreconditionFailed},
		{name: "joined conflicts", err: errors.Join(conflict, conflict), status: http.StatusPreconditionFailed},
		{name: "single joined cause", err: errors.Join(conflict), status: http.StatusPreconditionFailed},
		{name: "wrapped aggregate", err: fmt.Errorf("reconcile: %w", errors.Join(conflict, errors.New("cleanup failed"))), status: http.StatusPreconditionFailed},
		{name: "multiple wrapped causes", err: fmt.Errorf("replace: %w; cleanup: %w", conflict, errors.New("cleanup failed")), status: http.StatusPreconditionFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsErrorStatusCode(tt.err, tt.status); got != tt.want {
				t.Errorf("want status match %t, got %t", tt.want, got)
			}
		})
	}
}

func TestRetryOnPreconditionFailed(t *testing.T) {
	conflict := &Error{StatusCode: http.StatusPreconditionFailed}
	failure := errors.New("operation failed")
	wrappedConflict := fmt.Errorf("replacing billing document: %w", conflict)
	wrappedFailure := fmt.Errorf("reading billing document: %w", failure)
	joinedFailure := errors.Join(wrappedConflict, failure)
	wrappedJoinedFailure := fmt.Errorf("reconcile billing: %w", joinedFailure)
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
		{name: "wrapped non-conflict error", results: []error{wrappedFailure}, wantError: wrappedFailure, wantAttempts: 1},
		{name: "joined conflict is returned without retry", results: []error{joinedFailure}, wantError: joinedFailure, wantAttempts: 1},
		{name: "wrapped aggregate is returned without retry", results: []error{wrappedJoinedFailure}, wantError: wrappedJoinedFailure, wantAttempts: 1},
		{name: "wrapped conflict then success", results: []error{wrappedConflict, nil}, wantAttempts: 2, minDuration: 100 * time.Millisecond, maxDuration: 110 * time.Millisecond},
		{name: "wrapped conflict exhaustion preserves context", results: []error{wrappedConflict, wrappedConflict, wrappedConflict, wrappedConflict, wrappedConflict}, wantError: wrappedConflict, wantAttempts: 5, minDuration: 1500 * time.Millisecond, maxDuration: 1650 * time.Millisecond},
		{name: "conflicts then success", results: []error{conflict, conflict, nil}, wantAttempts: 3, minDuration: 300 * time.Millisecond, maxDuration: 330 * time.Millisecond},
		{name: "failure after conflict", results: []error{conflict, failure}, wantError: failure, wantAttempts: 2, minDuration: 100 * time.Millisecond, maxDuration: 110 * time.Millisecond},
		{name: "exhaustion has no final sleep", results: []error{conflict, conflict, conflict, conflict, conflict}, wantError: conflict, wantAttempts: 5, minDuration: 1500 * time.Millisecond, maxDuration: 1650 * time.Millisecond},
		{name: "cancelled before first attempt", cancelBefore: true, wantError: context.Canceled},
		{name: "cancelled during wait", results: []error{conflict}, cancelWait: true, wantError: context.Canceled, wantAttempts: 1},
		{name: "cancelled during wrapped conflict wait", results: []error{wrappedConflict}, cancelWait: true, wantError: context.Canceled, wantAttempts: 1},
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
