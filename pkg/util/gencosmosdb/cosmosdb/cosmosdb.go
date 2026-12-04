package cosmosdb

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/textproto"
	"strconv"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/ugorji/go/codec"

	"k8s.io/apimachinery/pkg/util/wait"
)

// Options represents API options
type Options struct {
	NoETag              bool
	PreTriggers         []string
	PostTriggers        []string
	PartitionKeyRangeID string
	Continuation        string
}

// Error represents an error
type Error struct {
	StatusCode int
	Code       string `json:"code"`
	Message    string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("%d %s: %s", e.StatusCode, e.Code, e.Message)
}

// IsErrorStatusCode checks a Cosmos error's status through single-error wrappers.
// It returns false for joined errors, which callers must handle separately.
func IsErrorStatusCode(err error, statusCode int) bool {
	for err != nil {
		if serviceErr, ok := err.(*Error); ok {
			return serviceErr.StatusCode == statusCode
		}
		err = errors.Unwrap(err)
	}
	return false
}

// ErrETagRequired is the error returned if the ETag field is not populate on a
// PUT or DELETE operation
var ErrETagRequired = fmt.Errorf("ETag is required")

// ErrNotImplemented is the error returned if a fake function is not implemented
var ErrNotImplemented = fmt.Errorf("not implemented")

// RetryOnPreconditionFailed makes at most five attempts, retrying only precondition
// failures and returning the last conflict on exhaustion. Cancellation interrupts
// waits and stops subsequent attempts. The callback must be safe to repeat and
// reread and recompute any decisions that depend on the document version.
func RetryOnPreconditionFailed(ctx context.Context, f func(context.Context) error) error {
	backoff := wait.Backoff{
		Steps:    5,
		Duration: 100 * time.Millisecond,
		Factor:   2,
		Jitter:   0.1,
	}
	var lastErr error
	err := wait.ExponentialBackoffWithContext(ctx, backoff, func(ctx context.Context) (bool, error) {
		lastErr = f(ctx)
		if IsErrorStatusCode(lastErr, http.StatusPreconditionFailed) {
			return false, nil
		}
		return true, lastErr
	})
	if wait.Interrupted(err) && IsErrorStatusCode(lastErr, http.StatusPreconditionFailed) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return lastErr
	}
	return err
}

func (c *databaseClient) do(ctx context.Context, method, path, resourceType, resourceLink string, expectedStatusCode int, in, out any, headers http.Header) error {
	if c.maxRetries <= 0 {
		return nil
	}
	var resp *http.Response
	var responseErr error
	var delay time.Duration
	retry := 0
	err := wait.DelayFunc(func() time.Duration { return delay }).Until(ctx, true, true, func(ctx context.Context) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		resp, responseErr = c._do(ctx, method, path, resourceType, resourceLink, expectedStatusCode, in, out, headers)
		if !IsErrorStatusCode(responseErr, http.StatusTooManyRequests) || retry == c.maxRetries-1 {
			return true, nil
		}

		ms, err2 := strconv.ParseInt(resp.Header.Get("x-ms-retry-after-ms"), 10, 0)
		if err2 != nil {
			return false, err2
		}
		delay = time.Duration(ms) * time.Millisecond
		c.log.WithFields(logrus.Fields{
			"method":         method,
			"resource_type":  resourceType,
			"attempt":        retry + 1,
			"status_code":    http.StatusTooManyRequests,
			"retry_after_ms": ms,
		}).Warn("Cosmos request throttled; retrying")
		retry++
		return false, nil
	})
	if err != nil {
		return err
	}

	if resp != nil && headers != nil {
		for k := range headers {
			delete(headers, k)
		}
		maps.Copy(headers, resp.Header)
	}

	return responseErr
}

func (c *databaseClient) _do(ctx context.Context, method, path, resourceType, resourceLink string, expectedStatusCode int, in, out any, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.databaseHostname+"/"+path, nil)
	if err != nil {
		return nil, err
	}

	if in != nil {
		buf := &bytes.Buffer{}
		err := codec.NewEncoder(buf, c.jsonHandle).Encode(in)
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(buf)
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range headers {
		req.Header[textproto.CanonicalMIMEHeaderKey(k)] = v
	}

	req.Header.Set("x-ms-version", "2018-12-31")

	if c.authorizer != nil {
		err := c.authorizer.Authorize(ctx, req, resourceType, resourceLink)
		if err != nil {
			return nil, err
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		resp.Body.Read(nil)
		resp.Body.Close()
	}()

	d := codec.NewDecoder(resp.Body, c.jsonHandle)

	if resp.StatusCode != expectedStatusCode {
		err := &Error{}
		mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if mediaType == "application/json" {
			d.Decode(&err)
		}
		err.StatusCode = resp.StatusCode
		return resp, err
	}

	if out != nil {
		mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if mediaType == "application/json" {
			return resp, d.Decode(&out)
		}
		return nil, fmt.Errorf("%s %s: expected application/json Content-Type, got %q (status: %d)", method, path, resp.Header.Get("Content-Type"), resp.StatusCode)
	}

	return resp, nil
}
