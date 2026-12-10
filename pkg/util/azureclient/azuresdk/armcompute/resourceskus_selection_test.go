package armcompute_test

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

// Selection-level tests for computeskus.SelectVMSkusInCurrentRegion against the
// real streaming client, using the HTTP test harness exported in export_test.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	sdkcompute "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v7"

	"github.com/Azure/ARO-RP/pkg/util/azureclient/azuresdk/armcompute"
	"github.com/Azure/ARO-RP/pkg/util/computeskus"
)

const (
	testLocation = "eastus"

	// selectionTimeout bounds every selection, so a retry that blocked on the
	// List semaphore would fail the test instead of hanging it.
	selectionTimeout = 30 * time.Second
)

// vmSKU returns a VM SKU available in testLocation. marker is stored in Tier
// so that tests can tell which listing attempt a returned SKU came from.
func vmSKU(name, marker string) sdkcompute.ResourceSKU {
	return sdkcompute.ResourceSKU{
		Name:         new(name),
		ResourceType: new("virtualMachines"),
		Tier:         new(marker),
		Locations:    []*string{new(testLocation)},
		LocationInfo: []*sdkcompute.ResourceSKULocationInfo{{Location: new(testLocation)}},
	}
}

// pageBody returns the wire encoding of a single (last) ResourceSKUs page.
func pageBody(t *testing.T, skus ...sdkcompute.ResourceSKU) []byte {
	t.Helper()
	b, err := json.Marshal(armcompute.SKUPage{Value: skus})
	require.NoError(t, err)
	return b
}

// cutInside returns an offset into body such that body[:offset] ends inside
// the SKU called name, after every SKU before it is complete.
func cutInside(t *testing.T, body []byte, name string) int {
	t.Helper()
	i := bytes.Index(body, []byte(strconv.Quote(name)))
	require.Positive(t, i)
	return i
}

// appendElement returns a copy of a single-page body with raw appended as one
// more element of its "value" array.
func appendElement(t *testing.T, body []byte, raw string) []byte {
	t.Helper()
	require.True(t, bytes.HasSuffix(body, []byte("]}")))
	return slices.Concat(body[:len(body)-len("]}")], []byte(","+raw+"]}"))
}

// writeTruncated sends an HTTP 200 that advertises the full body length but
// only writes body[:cut]; the client sees the body end early with
// io.ErrUnexpectedEOF.
func writeTruncated(w http.ResponseWriter, body []byte, cut int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body[:cut])
}

// writeBody sends an intact HTTP 200 with body.
func writeBody(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// requestLog records the "page" query parameter of every request served (""
// for the first page of a listing).
type requestLog struct {
	mu       sync.Mutex
	pages    []string
	attempts int
}

// record logs r and returns the 1-based listing attempt it belongs to, i.e.
// the number of first-page requests seen so far.
func (l *requestLog) record(r *http.Request) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	page := r.URL.Query().Get("page")
	l.pages = append(l.pages, page)
	if page == "" {
		l.attempts++
	}
	return l.attempts
}

func (l *requestLog) requests() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.pages)
}

// tiers maps each selected SKU name to its Tier marker.
func tiers(skus map[string]*sdkcompute.ResourceSKU) map[string]string {
	if skus == nil {
		return nil
	}
	m := map[string]string{}
	for name, sku := range skus {
		m[name] = *sku.Tier
	}
	return m
}

func TestSelectVMSkusInCurrentRegion_TruncatedResponses(t *testing.T) {
	sku1First, sku2First := vmSKU("sku1", "attempt-1"), vmSKU("sku2", "attempt-1")
	sku1Retry, sku2Retry := vmSKU("sku1", "attempt-2"), vmSKU("sku2", "attempt-2")

	// Bodies are built here, not in the handlers, because require must not be
	// called from the test server's goroutines.
	firstBody := pageBody(t, sku1First, sku2First)
	firstCut := cutInside(t, firstBody, "sku2")
	retryBody := pageBody(t, sku1Retry, sku2Retry)
	retryWithoutSKU1Body := pageBody(t, sku2Retry)
	lastPageBody := pageBody(t, sku2First)
	lastPageCut := cutInside(t, lastPageBody, "sku2")

	// Two-page listings. The first attempt's second page is an empty
	// placeholder that only makes ServePages emit a nextLink on page 0; that
	// page is served truncated (lastPageBody) instead.
	firstAttemptPages := armcompute.ServePages([]armcompute.SKUPage{
		{Value: []sdkcompute.ResourceSKU{sku1First}},
		{},
	})
	retryPages := armcompute.ServePages([]armcompute.SKUPage{
		{Value: []sdkcompute.ResourceSKU{sku1Retry}},
		{Value: []sdkcompute.ResourceSKU{sku2Retry}},
	})

	// A complete first SKU followed by a missing array element.
	syntaxErrorBody := appendElement(t, pageBody(t, sku1First), ",")
	// A complete first SKU followed by one whose name has the wrong type.
	typeMismatchBody := appendElement(t, pageBody(t, sku1First), `{"name":5}`)

	for _, tt := range []struct {
		name     string
		skuNames []string
		// serve answers one request; attempt is the 1-based listing attempt.
		serve           func(attempt int, w http.ResponseWriter, r *http.Request)
		wantRequests    []string
		wantTiers       map[string]string
		wantErrIs       []error
		wantNotErrIs    []error
		wantSyntaxError bool
		wantStatusCode  *int
	}{
		{
			name:     "intact response completes in one request",
			skuNames: []string{"sku1", "sku2"},
			serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
				writeBody(w, firstBody)
			},
			wantRequests: []string{""},
			wantTiers:    map[string]string{"sku1": "attempt-1", "sku2": "attempt-1"},
		},
		{
			name:     "all requested SKUs found before truncation completes in one request",
			skuNames: []string{"sku1"},
			serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
				writeTruncated(w, firstBody, firstCut)
			},
			wantRequests: []string{""},
			wantTiers:    map[string]string{"sku1": "attempt-1"},
		},
		{
			name:     "truncated response is retried and the retry's SKUs are returned",
			skuNames: []string{"sku1", "sku2"},
			serve: func(attempt int, w http.ResponseWriter, _ *http.Request) {
				if attempt == 1 {
					writeTruncated(w, firstBody, firstCut)
					return
				}
				writeBody(w, retryBody)
			},
			wantRequests: []string{"", ""},
			wantTiers:    map[string]string{"sku1": "attempt-2", "sku2": "attempt-2"},
		},
		{
			name:     "SKUs collected by the truncated attempt are discarded",
			skuNames: []string{"sku1", "sku2"},
			serve: func(attempt int, w http.ResponseWriter, _ *http.Request) {
				if attempt == 1 {
					writeTruncated(w, firstBody, firstCut)
					return
				}
				// sku1 was yielded by the first attempt but is absent now.
				writeBody(w, retryWithoutSKU1Body)
			},
			wantRequests: []string{"", ""},
			wantTiers:    map[string]string{"sku2": "attempt-2"},
		},
		{
			name:     "retry restarts from the first page",
			skuNames: []string{"sku1", "sku2"},
			serve: func(attempt int, w http.ResponseWriter, r *http.Request) {
				switch {
				case attempt == 1 && r.URL.Query().Get("page") == "1":
					writeTruncated(w, lastPageBody, lastPageCut)
				case attempt == 1:
					firstAttemptPages(w, r)
				default:
					retryPages(w, r)
				}
			},
			wantRequests: []string{"", "1", "", "1"},
			wantTiers:    map[string]string{"sku1": "attempt-2", "sku2": "attempt-2"},
		},
		{
			// Budget exhaustion and per-retry logging are asserted at the
			// computeskus level, where the backoff is injectable; paying the
			// real SDK-equivalent delays here would make this suite wait
			// seconds for nothing the transport adds.
			name:     "HTTP 410 is not retried",
			skuNames: []string{"sku1", "sku2"},
			serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusGone)
			},
			wantRequests:   []string{""},
			wantErrIs:      []error{computeskus.ErrListVMResourceSKUs},
			wantNotErrIs:   []error{armcompute.ErrDecodingSKUPage, io.ErrUnexpectedEOF},
			wantStatusCode: new(410),
		},
		{
			name:     "JSON syntax error is not retried",
			skuNames: []string{"sku1", "sku2"},
			serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
				writeBody(w, syntaxErrorBody)
			},
			wantRequests:    []string{""},
			wantErrIs:       []error{computeskus.ErrListVMResourceSKUs, armcompute.ErrDecodingSKUPage},
			wantNotErrIs:    []error{io.ErrUnexpectedEOF},
			wantSyntaxError: true,
		},
		{
			name:     "type mismatch is not retried",
			skuNames: []string{"sku1", "sku2"},
			serve: func(_ int, w http.ResponseWriter, _ *http.Request) {
				writeBody(w, typeMismatchBody)
			},
			wantRequests: []string{""},
			wantErrIs:    []error{computeskus.ErrListVMResourceSKUs, armcompute.ErrDecodingSKUPage},
			wantNotErrIs: []error{io.ErrUnexpectedEOF},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var reqs requestLog
			srv := armcompute.NewTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				tt.serve(reqs.record(r), w, r)
			})

			ctx, cancel := context.WithTimeout(t.Context(), selectionTimeout)
			defer cancel()

			// nil log: retry-warning logging is asserted at the computeskus level.
			got, err := computeskus.SelectVMSkusInCurrentRegion(ctx, nil, armcompute.NewTestClient(t, srv), testLocation, tt.skuNames)

			require.Equal(t, tt.wantRequests, reqs.requests(), "selection error: %v", err)

			if tt.wantErrIs == nil {
				require.NoError(t, err)
				require.Equal(t, tt.wantTiers, tiers(got))
				return
			}

			require.Error(t, err)
			require.Nil(t, got)
			for _, target := range tt.wantErrIs {
				require.ErrorIs(t, err, target)
			}
			for _, target := range tt.wantNotErrIs {
				require.NotErrorIs(t, err, target)
			}
			if tt.wantStatusCode != nil {
				var respErr *azcore.ResponseError
				require.ErrorAs(t, err, &respErr)
				require.Equal(t, *tt.wantStatusCode, respErr.StatusCode)
			}
			if tt.wantSyntaxError {
				var syntaxErr *json.SyntaxError
				require.ErrorAs(t, err, &syntaxErr)
			}
		})
	}
}

// cancelOnListError cancels a context as soon as the wrapped client's List
// yields an error: after a listing attempt has failed, but before
// SelectVMSkusInCurrentRegion decides whether to retry. It also counts List
// calls, i.e. listing attempts.
type cancelOnListError struct {
	armcompute.ResourceSKUsClient
	cancel context.CancelFunc
	calls  int
}

func (c *cancelOnListError) List(ctx context.Context, filter string, includeExtendedLocations bool) iter.Seq2[sdkcompute.ResourceSKU, error] {
	c.calls++
	return func(yield func(sdkcompute.ResourceSKU, error) bool) {
		for sku, err := range c.ResourceSKUsClient.List(ctx, filter, includeExtendedLocations) {
			if err != nil {
				c.cancel()
			}
			if !yield(sku, err) {
				return
			}
		}
	}
}

func TestSelectVMSkusInCurrentRegion_NoRetryAfterContextCanceled(t *testing.T) {
	body := pageBody(t, vmSKU("sku1", "attempt-1"), vmSKU("sku2", "attempt-1"))
	cut := cutInside(t, body, "sku2")

	var reqs requestLog
	srv := armcompute.NewTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		reqs.record(r)
		writeTruncated(w, body, cut)
	})

	ctx, cancel := context.WithTimeout(t.Context(), selectionTimeout)
	defer cancel()

	client := &cancelOnListError{ResourceSKUsClient: armcompute.NewTestClient(t, srv), cancel: cancel}

	got, err := computeskus.SelectVMSkusInCurrentRegion(ctx, nil, client, testLocation, []string{"sku1", "sku2"})

	require.ErrorIs(t, ctx.Err(), context.Canceled)
	// A retry would be a second List call. With ctx already canceled it would
	// fail in the List semaphore before reaching the server, and its error
	// (context.Canceled) would replace the first attempt's.
	require.Equal(t, 1, client.calls, "selection error: %v", err)
	require.Equal(t, []string{""}, reqs.requests())
	require.Nil(t, got)
	require.ErrorIs(t, err, computeskus.ErrListVMResourceSKUs)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NotErrorIs(t, err, context.Canceled)
}
