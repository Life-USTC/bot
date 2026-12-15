package life

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCalendarPageRetryKeepsTheOriginalRequestDeadline(t *testing.T) {
	const complete = `{"data":[],"pagination":{"page":1,"pageSize":100,"total":0,"totalPages":1}}`
	started := time.Now()
	var deadlines []time.Time
	httpClient := &http.Client{Timeout: 4 * time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Error("calendar attempt had no request deadline")
		}
		deadlines = append(deadlines, deadline)
		if len(deadlines) == 1 {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"1"}},
				Body:       http.NoBody,
			}, nil
		}
		if time.Since(started) < time.Second {
			t.Error("calendar retried before the requested delay")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(complete))}, nil
	})}
	page, err := NewClient("https://calendar.invalid", httpClient).ListPersonalCalendarEvents(t.Context(), "synthetic", "2027-01-01", "2027-01-01", 1, 100)
	if err != nil || page.Data == nil || len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("page %+v, request deadlines %v, error %v", page, deadlines, err)
	}
}

func TestCalendarPageStopsForRetryAfterBudgetAndTerminalResponses(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		retryAfter     string
		requestTimeout time.Duration
	}{
		{"delay seconds beyond request timeout", http.StatusTooManyRequests, "60", time.Second},
		{"HTTP date beyond caller deadline", http.StatusServiceUnavailable, time.Now().Add(time.Minute).UTC().Format(http.TimeFormat), 4 * time.Second},
		{"long wait without a client or a caller deadline", http.StatusServiceUnavailable, "60", 0},
		{"unauthorized", http.StatusUnauthorized, "0", time.Second},
		{"not found", http.StatusNotFound, "0", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.requestTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			} else {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				watchdog := time.AfterFunc(2*time.Second, cancel)
				defer watchdog.Stop()
			}
			requests := 0
			httpClient := &http.Client{Timeout: tc.requestTimeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				requests++
				return &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Retry-After": {tc.retryAfter}},
					Body:       http.NoBody,
				}, nil
			})}
			_, err := NewClient("https://calendar.invalid", httpClient).ListPersonalCalendarEvents(ctx, "synthetic", "2027-01-01", "2027-01-01", 1, 100)
			status, ok := errors.AsType[HTTPError](err)
			if requests != 1 || !ok || status.StatusCode != tc.status || ctx.Err() != nil {
				t.Fatalf("requests = %d, context error = %v, HTTP error = %v", requests, ctx.Err(), err)
			}
		})
	}
}

func TestCalendarPageCancellationSuppressesRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requests := 0
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		cancel()
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
	})}
	_, err := NewClient("https://calendar.invalid", httpClient).ListPersonalCalendarEvents(ctx, "synthetic", "2027-01-01", "2027-01-01", 1, 100)
	if requests != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("requests = %d, error = %v", requests, err)
	}
}

func TestTodoWriteStillSendsOnlyOneRequestOnServiceUnavailable(t *testing.T) {
	requests := 0
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != "/api/workspace/todos" {
			t.Errorf("unexpected write %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
	})}
	_, err := NewClient("https://calendar.invalid", httpClient).CreateTodo(t.Context(), "synthetic", "Test task")
	status, ok := errors.AsType[HTTPError](err)
	if requests != 1 || !ok || status.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("requests = %d, error = %v", requests, err)
	}
}
