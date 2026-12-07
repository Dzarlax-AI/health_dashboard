package ai

import (
	"context"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"time"
)

const (
	maxHTTPAttempts = 3
	maxRetryDelay   = 5 * time.Second
)

type requestBuilder func() (*http.Request, error)

type singleAttemptKey struct{}

// WithSingleAttempt makes the adapters send at most one HTTP request for the
// call: a retry after a request that may have reached the provider would be a
// second generation.
func WithSingleAttempt(ctx context.Context) context.Context {
	return context.WithValue(ctx, singleAttemptKey{}, true)
}

func httpAttempts(ctx context.Context) int {
	if single, _ := ctx.Value(singleAttemptKey{}).(bool); single {
		return 1
	}
	return maxHTTPAttempts
}

func doRequestWithRetry(ctx context.Context, client *http.Client, build requestBuilder) (*http.Response, int, time.Duration, error) {
	started := time.Now()
	maxAttempts := httpAttempts(ctx)
	if maxAttempts == 1 {
		// A followed 307/308 would resend the POST: a second send.
		c := *client
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &c
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		req, err := build()
		if err != nil {
			return nil, attempt, time.Since(started), err
		}
		resp, err := client.Do(req)
		if err == nil && (!retryableHTTPStatus(resp.StatusCode) || attempt == maxAttempts) {
			return resp, attempt, time.Since(started), nil
		}
		if err != nil && ctx.Err() != nil {
			return nil, attempt, time.Since(started), ctx.Err()
		}
		if err != nil && attempt == maxAttempts {
			return nil, attempt, time.Since(started), err
		}
		var retryAfter time.Duration
		if resp != nil {
			retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}
		if retryAfter <= 0 {
			base := 200 * time.Millisecond
			retryAfter = base*time.Duration(1<<(attempt-1)) +
				time.Duration(rand.Intn(100))*time.Millisecond
		}
		if retryAfter > maxRetryDelay {
			retryAfter = maxRetryDelay
		}
		timer := time.NewTimer(retryAfter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, attempt, time.Since(started), ctx.Err()
		case <-timer.C:
		}
	}
	panic("unreachable")
}

func retryableHTTPStatus(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		status >= http.StatusInternalServerError
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}
