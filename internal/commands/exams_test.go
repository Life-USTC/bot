package commands

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/textutil"
)

func TestExamPublishedTimesInTextAndCard(t *testing.T) {
	for _, tc := range []struct {
		start, end any
		want       string
	}{
		{830, 1100, "08:30–11:00"},
		{2300, 100, "23:00–01:00 (+1)"},
		{2300, 0, "23:00–00:00 (+1)"},
		{0, 0, "00:00–00:00"},
		{900, nil, "09:00–…"},
		{nil, 1430, "…–14:30"},
		{nil, nil, "时间待定"},
		{"9:00", "09:00", "09:00–09:00"},
		{2500, "08:01", "…–08:01"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			exam := map[string]any{"examDate": "2026-12-13T16:00:00Z", "startTime": tc.start, "endTime": tc.end}
			item := subscriptionExam{exam: exam, section: map[string]any{"code": "CS3001.01"}}
			text := textutil.PlainMonospace(formatNumberedLine(1, formatExam(item)))
			if !strings.Contains(text, "2026-12-14\t"+tc.want+"\t") {
				t.Fatalf("unexpected text %q", text)
			}
			cells, ok := examRichTableCells(text)
			if !ok || len(cells) != 3 || cells[1] != "2026-12-14\u2029"+tc.want {
				t.Fatalf("unexpected card cells %q", cells)
			}
		})
	}
}

func TestSectionExamStillRequiresLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request before login: %s", r.URL.Path)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer server.Close()
	h := Handler{Life: life.NewClient(server.URL, server.Client())}
	reply, ok := h.Handle(t.Context(), Input{Text: "教学班 考试 321", Identity: testIdentity()})
	if !ok || !strings.Contains(reply, "登录") {
		t.Fatalf("expected a sign-in prompt, got %q", reply)
	}
}
