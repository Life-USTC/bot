package health

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Life-USTC/Bot/internal/activity"
)

type Store interface {
	Ping(context.Context) error
}

type ChannelStatus struct {
	Available *bool  `json:"available,omitempty"`
	Transport string `json:"transport"`
	Login     string `json:"login,omitempty"`
}

type MessageActivityReader interface {
	MessageActivitySince(context.Context, time.Time) ([]activity.Counter, error)
}

func NewHandler(store Store, channels ...func() map[string]ChannelStatus) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /live", func(w http.ResponseWriter, r *http.Request) {
		if err := store.Ping(r.Context()); err != nil {
			http.Error(w, "sqlite unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	if len(channels) > 0 {
		mux.HandleFunc("GET /channels", func(w http.ResponseWriter, r *http.Request) {
			statuses := channels[0]()
			statusCode := http.StatusOK
			for _, status := range statuses {
				if status.Available != nil && !*status.Available {
					statusCode = http.StatusServiceUnavailable
					break
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(statusCode)
			_ = json.NewEncoder(w).Encode(statuses)
		})
	}
	if reader, ok := store.(MessageActivityReader); ok {
		mux.HandleFunc("GET /activity", func(w http.ResponseWriter, r *http.Request) {
			hours := 24
			if raw := r.URL.Query().Get("hours"); raw != "" {
				var err error
				hours, err = strconv.Atoi(raw)
				if err != nil || hours < 1 || hours > 24*90 {
					http.Error(w, "hours must be between 1 and 2160", http.StatusBadRequest)
					return
				}
			}
			since := time.Now().UTC().Truncate(time.Hour).Add(-time.Duration(hours-1) * time.Hour)
			counts, err := reader.MessageActivitySince(r.Context(), since)
			if err != nil {
				http.Error(w, "message activity unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(counts)
		})
	}
	return mux
}

func Probe(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("parse health address: %w", err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	endpoint := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/live"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health endpoint returned %s", resp.Status)
	}
	return nil
}
