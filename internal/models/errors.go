// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

package models

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/RamboRogers/cyberdata/v2/internal/store"
)

// Only local text and numeric status codes may cross the provider boundary.
// Request URLs, response bodies and decoder errors can contain private data.
type providerError struct {
	code       string
	message    string
	cause      error
	retryAfter time.Duration
}

func (e *providerError) Error() string { return e.message }
func (e *providerError) Unwrap() error { return e.cause }

func ErrorCode(err error) string {
	var e *providerError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &e):
		return e.code
	case errors.Is(err, context.DeadlineExceeded):
		return "model_timeout"
	case errors.Is(err, store.ErrRevisionConflict):
		return "model_policy"
	case errors.Is(err, ErrBatchRejected):
		return "model_rejected"
	case errors.Is(err, store.ErrDimMismatch):
		return "model_response"
	default:
		return "model_unavailable"
	}
}

// Retryable governs delayed retries. A different, authorized model may still
// handle a request rejected permanently by this particular provider.
func Retryable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, store.ErrRevisionConflict) {
		return false
	}
	switch ErrorCode(err) {
	case "model_busy", "model_network", "model_timeout", "model_rate_limit", "model_server", "model_unavailable":
		return true
	}
	return false
}

func RetryAfter(err error) time.Duration {
	var e *providerError
	if errors.As(err, &e) {
		return e.retryAfter
	}
	return 0
}

func retryDelay(header string) time.Duration {
	const limit = 15 * time.Minute
	header = strings.TrimSpace(header)
	if seconds, err := strconv.ParseUint(header, 10, 64); err == nil {
		return time.Duration(min(seconds, uint64(limit/time.Second))) * time.Second
	}
	if when, err := http.ParseTime(header); err == nil {
		return max(0, min(time.Until(when), limit))
	}
	return 0
}

func statusError(resp *http.Response, embeddings bool) error {
	status := resp.StatusCode
	e := &providerError{code: "model_rejected", message: fmt.Sprintf("provider HTTP %d", status)}
	switch status {
	case http.StatusRequestTimeout:
		e.code = "model_timeout"
	case http.StatusTooManyRequests:
		e.code = "model_rate_limit"
		e.retryAfter = retryDelay(resp.Header.Get("Retry-After"))
	case http.StatusUnauthorized, http.StatusForbidden:
		e.code = "model_auth"
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		if embeddings {
			e.cause = ErrBatchRejected
		}
	default:
		if status >= 500 && status < 600 {
			e.code = "model_server"
			if status == http.StatusServiceUnavailable {
				e.retryAfter = retryDelay(resp.Header.Get("Retry-After"))
			}
		}
	}
	return e
}

func transportError(err error) error {
	var network net.Error
	var e *providerError
	switch {
	case errors.As(err, &e):
		return e
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return &providerError{code: "model_timeout", message: "model request timed out", cause: context.DeadlineExceeded}
	default:
		return &providerError{code: "model_network", message: "cannot reach the model server. Check its address and local network access"}
	}
}
