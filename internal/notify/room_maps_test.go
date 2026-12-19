package notify

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/responses"
)

type diagramTransport func(*http.Request) (*http.Response, error)

func (f diagramTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func diagramPNG(t *testing.T, marker int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 8))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	if marker > 0 {
		img.SetRGBA(marker, 4, color.RGBA{255, 0, 0, 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReminderMapsGroupExactFloorAndKeepOverviewDistinct(t *testing.T) {
	const base = "https://static.life-ustc.tiankaima.dev/imgs/"
	plain := diagramPNG(t, 0)
	files := map[string][]byte{"base.png": plain, "5201.png": diagramPNG(t, 1), "5202.png": diagramPNG(t, 2), "5303.png": diagramPNG(t, 3)}
	var reads, downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("nonpublic map request %s", r.URL)
		}
		code := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/catalog/rooms/"), "/map")
		room := life.RoomMap{Code: code, Building: "五教", Floor: "2", Status: "highlighted", ImageURL: base + code + ".png", SourceImageURL: base + "base.png"}
		switch code {
		case "5303":
			room.Floor = "3"
		case "5401":
			room.Status = "overview"
			room.ImageURL = base + "base.png"
		case "5402":
			room.ImageURL = base + "missing.png"
		case "5403":
			room.Code = "another"
		case "GT-Z999":
			room.Status = "unavailable"
		}
		_ = json.NewEncoder(w).Encode(room)
	}))
	defer server.Close()
	m := ReminderMaps{Life: life.NewClient(server.URL, server.Client()), Client: &http.Client{Transport: diagramTransport(func(r *http.Request) (*http.Response, error) {
		downloads.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || !strings.HasPrefix(r.URL.String(), base) {
			t.Errorf("unexpected asset request %s", r.URL)
		}
		data, ok := files[strings.TrimPrefix(r.URL.String(), base)]
		status := http.StatusOK
		if !ok {
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}}
	got := m.Load(t.Context(), []string{"5201", "5202", "5303", "5401", "5402", "5403", "GT-Z999", "named hall 101"})
	if len(got) != 3 || got[0].Caption != "5201、5202 · 五教 2 层（仅部分地点有图）" || got[1].Caption != "5303 · 五教 3 层" ||
		!strings.Contains(got[2].Caption, "5401、5402") || !strings.Contains(got[2].Caption, "未标出") || reads.Load() != 7 || downloads.Load() != 7 {
		t.Fatalf("panels=%d, reads=%d, assets=%d", len(got), reads.Load(), downloads.Load())
	}
	combined, err := png.Decode(bytes.NewReader(got[0].PNG))
	if err != nil {
		t.Fatal(err)
	}
	for x := range 16 {
		wanted := color.RGBA{255, 255, 255, 255}
		if x == 1 || x == 2 {
			wanted = color.RGBA{255, 0, 0, 255}
		}
		if color.RGBAModel.Convert(combined.At(x, 4)) != wanted {
			t.Fatalf("wrong room at x=%d", x)
		}
	}
	if !bytes.Equal(got[1].PNG, files["5303.png"]) || !bytes.Equal(got[2].PNG, plain) {
		t.Fatal("wrong floor or overview")
	}
	if mergeHighlights(plain, [][]byte{plain}) != nil || mergeHighlights(plain, [][]byte{[]byte("broken")}) != nil {
		t.Fatal("unverified base was used")
	}
}

func TestReminderMapDownloadsArePublicAndBounded(t *testing.T) {
	truncated := diagramPNG(t, 0)
	var calls atomic.Int32
	m := ReminderMaps{Client: &http.Client{Transport: diagramTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		response := &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}
		switch r.URL.Path {
		case "/imgs/redirect.png":
			response.StatusCode = http.StatusFound
			response.Header = http.Header{"Location": []string{"https://elsewhere.test/other.png"}}
		case "/imgs/truncated.png":
			response.Body = io.NopCloser(bytes.NewReader(truncated[:len(truncated)-10]))
		case "/imgs/large.png":
			response.ContentLength = maxMapBytes + 1
		default:
			response.Body = io.NopCloser(strings.NewReader("not an image"))
		}
		return response, nil
	})}}
	for _, raw := range []string{"https://elsewhere.test/imgs/5201.png", "http://static.life-ustc.tiankaima.dev/imgs/5201.png",
		"https://static.life-ustc.tiankaima.dev/imgs/../secrets.png", "https://static.life-ustc.tiankaima.dev/imgs/redirect.png",
		"https://static.life-ustc.tiankaima.dev/imgs/large.png", "https://static.life-ustc.tiankaima.dev/imgs/invalid.png",
		"https://static.life-ustc.tiankaima.dev/imgs/truncated.png"} {
		if m.download(t.Context(), raw) != nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("followed redirect or fetched invalid address, calls=%d", calls.Load())
	}
}

func TestChangeMapsUseOnlyNewArrangements(t *testing.T) {
	f := newFeed(t, true)
	exam := f.countdown("exam_changed", "exam")
	exam.Location = "５２０１、5201、5303、西区机房 408"
	exam.Body = "原安排  5202\n新安排  5201、5303"
	exam.Href = "/catalog/sections/123#exams"
	class := f.countdown("schedule_changed", "section")
	class.RoomCode = "3A204"
	class.Href = "/catalog/sections/123#schedule"
	f.feed(class, exam)
	f.poll.tick(t.Context())
	received := f.accept(t)
	if len(received) != 2 {
		t.Fatalf("got %d pushes for two changes", len(received))
	}
	for i, want := range [][]string{{"5201", "5303"}, {"3A204"}} {
		parts := received[i].Content.Parts
		if len(parts) != 1 || parts[0].Attachment == nil || !strings.Contains(parts[0].Text, "/catalog/sections/123#") {
			t.Fatalf("not one linked message: %+v", parts)
		}
		img, err := responses.DecodeImageIntent(parts[0].Attachment.RenderPayload)
		if err != nil || img.Kind != responses.ChangeMapKind || !slices.Equal(img.RoomCodes, want) {
			t.Fatalf("invalid change overlay: %v %v", img, err)
		}
	}
	class.RoomCode = ""
	exam.Location = ""
	if changedVenueMap(class, f.now) != nil || changedVenueMap(exam, f.now) != nil {
		t.Fatal("inferred a custom venue or withdrawn exam from its text")
	}
	exam.Location = "5201"
	if changedVenueMap(exam, f.now.Add(time.Hour)) != nil {
		t.Fatal("attached obsolete map")
	}
}

func TestLargeExamKeepsEveryRoomAndBoundsTheDiagrams(t *testing.T) {
	var metadata, downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		metadata.Add(1)
		code := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/catalog/rooms/"), "/map")
		_ = json.NewEncoder(w).Encode(life.RoomMap{Code: code, Building: "五教", Floor: code[1:2], Status: "highlighted", ImageURL: "https://static.life-ustc.tiankaima.dev/imgs/" + code + ".png"})
	}))
	defer server.Close()
	png := diagramPNG(t, 3)
	assets := &http.Client{Transport: diagramTransport(func(r *http.Request) (*http.Response, error) {
		downloads.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(png))}, nil
	})}
	const rooms = "5101、5201、5301、5401、5501、5601、5701、5801、5901、外校报告厅"
	img := examReminderImage("12-20 14:00–16:00", "数学分析", rooms, "数学分析考试")
	maps := ReminderMaps{Life: life.NewClient(server.URL, server.Client()), Client: assets}
	got := maps.Load(t.Context(), img.RoomCodes)
	if !strings.Contains(img.RichText, rooms) || len(img.RoomCodes) != 9 || metadata.Load() != maxMapRooms || downloads.Load() != maxMapRooms ||
		len(got) != maxMapPanels || !strings.Contains(got[0].Caption, "仅部分地点有图") || !strings.Contains(got[3].Caption, "5401") {
		t.Fatalf("rooms=%v diagrams=%d metadata=%d downloads=%d", img.RoomCodes, len(got), metadata.Load(), downloads.Load())
	}
}
