// Package testplatform provides the same stateful HTTP fixture for command,
// coordinator and model tests. It does not send messages or run a scheduler.
package testplatform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

type Reminders struct {
	Auth    *auth.Manager
	Life    *life.Client
	mu      sync.Mutex
	weather life.WeatherReminders
	qq      life.QQPreference
	rule    *life.Reminder
}

func New(t *testing.T, db *store.Store, id store.Identity) *Reminders {
	t.Helper()
	p := &Reminders{
		weather: life.WeatherReminders{DailyTime: "07:00", DailyCampus: "both", RainCampus: "ustc-main"},
		qq:      life.QQPreference{Channel: "qq", Version: 1, Categories: []string{"class", "exam", "homework", "young", "todo"}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Error("missing user authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		p.mu.Lock()
		defer p.mu.Unlock()
		respond := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/workspace/weather-reminders":
			respond(p.weather)
		case "PUT /api/workspace/weather-reminders":
			var next life.WeatherReminders
			if err := json.NewDecoder(r.Body).Decode(&next); err != nil || next.Version != p.weather.Version {
				w.WriteHeader(http.StatusConflict)
				return
			}
			next.Version++
			p.weather = next
			respond(next)
		case "GET /api/workspace/notification-preferences":
			respond(map[string]any{"channels": []life.QQPreference{{Channel: "inbox", Categories: []string{"todo"}, Version: 1}, p.qq}})
		case "PUT /api/workspace/notification-preferences":
			var next life.QQPreference
			if err := json.NewDecoder(r.Body).Decode(&next); err != nil || next.Channel != "qq" || next.Categories == nil || next.Version != p.qq.Version {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if slices.Contains(next.Categories, "changes") {
				next.ChangesSince = p.qq.ChangesSince
				if next.ChangesSince == nil {
					now := time.Now().UTC()
					next.ChangesSince = &now
				}
			}
			next.Version++
			p.qq = next
			respond(next)
		case "GET /api/workspace/reminders":
			rows := []life.Reminder{}
			if p.rule != nil {
				rows = append(rows, *p.rule)
			}
			respond(map[string]any{"data": rows, "pagination": map[string]int{"page": 1, "pageSize": 100, "total": len(rows), "totalPages": 1}})
		case "POST /api/workspace/reminders":
			var rule life.Reminder
			if err := json.NewDecoder(r.Body).Decode(&rule); err != nil || p.rule != nil {
				t.Errorf("unexpected create: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if rule.Frequency == "cron" {
				if rule.CronExpression == nil || rule.TimeOfDay != "" || rule.Weekday != nil {
					t.Error("incomplete cron draft")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				rule.TimeOfDay = "09:00"
			}
			rule.Id, rule.Version = 42, 1
			next := time.Date(2030, 1, 4, 1, 0, 0, 0, time.UTC)
			if !rule.Paused {
				rule.NextAt = &next
			}
			p.rule = &rule
			respond(rule)
		case "DELETE /api/workspace/reminders/42":
			if p.rule == nil || r.URL.Query().Get("version") != strconv.Itoa(int(p.rule.Version)) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			p.rule = nil
			respond(map[string]any{"success": true, "id": 42})
		default:
			t.Errorf("unexpected platform request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	if err := db.SaveCredential(t.Context(), id, store.Credential{ClientID: "device", AccessToken: "access", ExpiresAt: time.Now().Add(time.Hour), Resource: server.URL, Scope: auth.RequestedScope()}); err != nil {
		t.Fatal(err)
	}
	p.Life = life.NewClient(server.URL, server.Client())
	p.Auth = &auth.Manager{Store: db, Server: server.URL, HTTPClient: server.Client()}
	return p
}

func (p *Reminders) Weather() life.WeatherReminders {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.weather
}

func (p *Reminders) SetWeather(w life.WeatherReminders) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.weather = w
}

func (p *Reminders) QQ() life.QQPreference {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.qq
}

func (p *Reminders) Rule() (life.Reminder, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rule == nil {
		return life.Reminder{}, false
	}
	return *p.rule, true
}
