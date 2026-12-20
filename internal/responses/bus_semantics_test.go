package responses

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBusRenderTitleParse(t *testing.T) {
	if got := busRenderTitle(NewTextImage("bus", "校车 东区 → 西区", "x")); got != "东区 → 西区" {
		t.Fatalf("title = %q", got)
	}
	if got := busRenderTitle(NewTextImage("bus", "校车", "x")); got != "校车" {
		t.Fatalf("title = %q", got)
	}
}

// Endpoint emphasis is a bus-timetable signal carried from the Markdown
// header into the render payload. It used to be asserted through the deleted
// layout engine; it is parsing plus the bus check, so assert those.
func TestParseRichTextEmphasizesOnlyMarkedBusEndpoints(t *testing.T) {
	doc := parseRichText("# 校车\n\n| **东区** | 北区 | **西区** |\n| --- | --- | --- |\n| 14:30 | 14:35 | 14:45 |")
	table := doc.Blocks[0].Table
	if got := table.Header; len(got) != 3 || got[0] != "东区" || got[1] != "北区" || got[2] != "西区" {
		t.Fatalf("header = %#v", got)
	}
	if got := table.HeaderEmphasis; len(got) != 3 || !got[0] || got[1] || !got[2] {
		t.Fatalf("header emphasis = %#v, want only the endpoints", got)
	}
}

func TestParseRichTextLeavesAllRoutesHeadersUnemphasized(t *testing.T) {
	doc := parseRichText("# 校车\n\n| 东区 | 北区 | 西区 |\n| --- | --- | --- |\n| 14:30 | 14:35 | 14:45 |")
	for index, emphasized := range doc.Blocks[0].Table.HeaderEmphasis {
		if emphasized {
			t.Fatalf("all-routes header %d emphasized", index)
		}
	}
}

// Only a bus document gets the bus timetable treatment: a class table that
// happens to hold clock values must not gain next-bus metadata or an even
// column split.
func TestRichDocumentIsBusOnlyForBusTables(t *testing.T) {
	bus := parseRichText("# 校车\n\n| **东区** | 西区 |\n| --- | --- |\n| 14:30 | 14:40 |")
	if !richDocumentIsBus(bus) {
		t.Fatal("bus timetable not recognized")
	}
	schedule := parseRichText("# 课表\n\n| 时间 | 课程 | 教室 |\n| --- | --- | --- |\n| 14:30 | Database Systems | 3A204 |")
	if richDocumentIsBus(schedule) {
		t.Fatal("class table treated as a bus timetable")
	}
}
func testBusImage() *Image {
	return NewTextImage("bus", "校车 东区 → 西区", strings.Join([]string{
		"东区\t西区\t先研院\t高新区",
		"14:30\t14:40\t14:52\t15:05",
		"16:00\t16:10\t16:22\t16:35",
		"",
		"东区\t北区\t西区",
		"15:30\t15:35\t15:40\t✨",
		"15:50\t15:55\t16:00",
	}, "\n"))
}

func testBusAllImage() *Image {
	return NewTextImage("bus", "校车", strings.Join([]string{
		"东区	西区	先研院	高新区",
		"14:30	14:40	14:52	15:05",
		"16:00	16:10	16:22	16:35",
		"",
		"东区	北区	西区",
		"15:30	15:35	15:40	✨",
		"15:50	15:55	16:00",
		"",
		"西区	北区	东区",
		"15:40	15:45	16:00",
		"16:10	16:15	16:30",
	}, "\n"))
}

func TestBusCardRefreshesMarkedEstimateAtRender(t *testing.T) {
	card := NewRichTextImage("bus", `# 校车 · 先研院 → 高新区

| 西区 | **先研院** | **高新区** |
| --- | --- | --- |
| 07:00 | 约07:20 | 07:40 | ✨ |
| 13:00 | 约13:20 | 13:40 |
| 15:00 | | 15:40 |
`, "")
	card.Bus = &BusSchedule{From: "先研院", To: "高新区", ServiceDate: "2026-12-12"}
	for _, tc := range []struct{ at, next string }{
		{"2026-12-12T07:20:00+08:00", "约07:20"},
		{"2026-12-12T07:20:00.001+08:00", "约13:20"},
		{"2026-12-12T13:21:00+08:00", ""},
		{"2026-12-13T07:00:00+08:00", ""},
	} {
		t.Run(tc.at, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			r := RemoteRenderer{Now: func() time.Time { return now }}
			payload := r.buildBusRequest(card, parseRichText(card.RichText))
			if payload.NextTime != tc.next {
				t.Fatalf("got next %q, want %q", payload.NextTime, tc.next)
			}
			for _, row := range payload.Tables[0].Rows {
				if row.Highlight != (tc.next != "" && row.Cells[1] == tc.next) {
					t.Errorf("wrong highlight %+v", row)
				}
			}
		})
	}
}

func TestBusCardRefreshesBoardingTimeAtRender(t *testing.T) {
	card := NewRichTextImage("bus", `# 校车 · 西区 → 高新区

| 东区 | **西区** | **高新区** |
| --- | --- | --- |
| 06:20 | 06:30 | 07:00 | ✨ |
| 06:50 | 07:00 | 07:40 |
| 07:10 | | 08:00 |

| **高新区** | **西区** | 东区 |
| --- | --- | --- |
| 06:57 | 07:25 | 07:36 |
`, "")
	card.Bus = &BusSchedule{From: "西区", To: "高新区", ServiceDate: "2026-12-14"}
	saved, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	var restored Image
	if err := json.Unmarshal(saved, &restored); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at, next, wait        string
		departed, highlighted bool
	}{
		{"2026-12-13T22:55:00Z", "07:00", "5 分钟", false, true},
		{"2026-12-14T07:00:00+08:00", "07:00", "现在", false, true},
		{"2026-12-14T07:00:01+08:00", "", "", true, false},
		{"2026-12-14T23:55:00+08:00", "", "", true, false},
		{"2026-12-15T06:55:00+08:00", "", "", false, false},
	} {
		t.Run(tc.at, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			renderer := RemoteRenderer{Now: func() time.Time { return now }}
			payload := renderer.buildBusRequest(&restored, parseRichText(restored.RichText))
			if payload.NextTime != tc.next || payload.NextWait != tc.wait {
				t.Errorf("got next %q, wait %q", payload.NextTime, payload.NextWait)
			}
			for ti, table := range payload.Tables {
				for ri, row := range table.Rows {
					selected := ti == 0 && ri == 1
					if row.Highlight != (selected && tc.highlighted) || (selected && row.Departed != tc.departed) {
						t.Errorf("table %d, row %d = %#v", ti, ri, row)
					}
				}
			}
		})
	}
}

func TestBusCardKeepsSectionStartsOnRetry(t *testing.T) {
	card := NewRichTextImage("bus", "# 校车\n\n| 状态 |\n| --- |\n| 停运 |\n\n"+
		"| 东区 | 西区 |\n| --- | --- |\n| 08:00 | 08:10 |\n\n"+
		"| 西区 | 东区 |\n| --- | --- |\n| 09:00 | 09:10 |", "")
	card.Bus = &BusSchedule{SectionStarts: []int{1}}
	intent, err := EncodeImageIntent(card)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := DecodeImageIntent(intent)
	if err != nil {
		t.Fatal(err)
	}
	payload := RemoteRenderer{}.buildBusRequest(restored, parseRichText(restored.RichText))
	tables := payload.Tables
	if len(tables) != 3 || tables[0].StartRow || !tables[1].StartRow || tables[2].StartRow {
		t.Fatalf("unexpected table breaks: %+v", tables)
	}
}
