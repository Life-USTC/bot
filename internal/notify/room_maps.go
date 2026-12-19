package notify

import (
	"bytes"
	"context"
	"image"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/textutil"
	"golang.org/x/sync/errgroup"
)

// A single delivery can carry one image on either QQ transport. Keep the
// complete timetable and room list in that image even if every map fails.
type ReminderMaps struct {
	Life   *life.Client
	Client *http.Client
}

const (
	maxMapRooms  = 8
	maxMapPanels = 4
	maxMapBytes  = 1 << 20
)

type roomDiagram struct {
	room life.RoomMap
	data []byte
}

func (m ReminderMaps) Load(ctx context.Context, codes []string) []responses.RoomMapPanel {
	if m.Life == nil || m.Client == nil || len(codes) == 0 {
		return nil
	}
	// The whole optional lookup shares one budget, even for a large exam.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	diagrams := make([]roomDiagram, min(len(codes), maxMapRooms))
	var group errgroup.Group
	group.SetLimit(3)
	for i := range diagrams {
		group.Go(func() error {
			code := publishedRoomCode(codes[i])
			if code == "" || ctx.Err() != nil {
				return nil
			}
			room, err := m.Life.RoomMap(ctx, code)
			if err != nil || life.NormalizeRoomCode(room.Code) != code || (room.Status != "highlighted" && room.Status != "overview") {
				return nil
			}
			data := m.download(ctx, room.ImageURL)
			if data == nil && room.SourceImageURL != room.ImageURL {
				data = m.download(ctx, room.SourceImageURL)
				room.Status = "overview"
			}
			if len(data) > 0 {
				room.Code = code
				diagrams[i] = roomDiagram{room, data}
			}
			return nil
		})
	}
	_ = group.Wait()
	var panels []responses.RoomMapPanel
	covered := 0
	for i, diagram := range diagrams {
		if len(diagram.data) == 0 || len(panels) >= maxMapPanels {
			continue
		}
		room := diagram.room
		label := room.Code
		data := diagram.data
		overview := room.Status == "overview"
		var same []int
		for j := i + 1; j < len(diagrams); j++ {
			next := diagrams[j].room
			if len(diagrams[j].data) == 0 || next.Status != room.Status {
				continue
			}
			if overview && bytes.Equal(data, diagrams[j].data) ||
				!overview && room.SourceImageURL != "" && next.SourceImageURL == room.SourceImageURL && next.Floor == room.Floor && next.Building == room.Building {
				same = append(same, j)
			}
		}
		if !overview && len(same) > 0 {
			highlights := [][]byte{data}
			for _, j := range same {
				highlights = append(highlights, diagrams[j].data)
			}
			if merged := mergeHighlights(m.download(ctx, room.SourceImageURL), highlights); merged != nil {
				data = merged
			} else {
				same = nil // Keep separate labeled diagrams when the base can't be verified.
			}
		}
		for _, j := range same {
			label += "、" + diagrams[j].room.Code
			diagrams[j].data = nil
		}
		if overview {
			label += " · 楼层或建筑概览，未标出具体位置"
		} else {
			floor := strings.TrimSpace(room.Floor)
			if floor != "" {
				floor += " 层"
			}
			label = textutil.JoinNonEmpty(" · ", label, textutil.JoinNonEmpty(" ", room.Building, floor))
		}
		covered += 1 + len(same)
		panels = append(panels, responses.RoomMapPanel{Caption: label, PNG: data})
	}
	if len(panels) > 0 && covered < len(codes) {
		panels[0].Caption += "（仅部分地点有图）"
	}
	return panels
}

// Only the public catalog's static PNG origin is used. Never forward a
// session, accept off-site redirects or let optional diagrams grow unbounded.
func (m ReminderMaps) download(ctx context.Context, raw string) []byte {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "static.life-ustc.tiankaima.dev" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/imgs/") || path.Clean(u.Path) != u.Path || path.Ext(u.Path) != ".png" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil
	}
	client := http.Client{Transport: m.Client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxMapBytes {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMapBytes+1))
	if err != nil || len(data) > maxMapBytes {
		return nil
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > 8_000_000 {
		return nil
	}
	// An intact header alone does not make a usable diagram. Drop a
	// truncated panel here so other rooms can still be drawn.
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return nil
	}
	return data
}

// The catalog draws each room on the same white-backed floor plan. Reuse
// those exact changed pixels. Never infer a position from a room number.
func mergeHighlights(source []byte, highlights [][]byte) []byte {
	base, err := png.Decode(bytes.NewReader(source))
	if err != nil {
		return nil
	}
	bounds := base.Bounds()
	plain := image.NewRGBA(bounds)
	draw.Draw(plain, bounds, image.White, image.Point{}, draw.Src)
	draw.Draw(plain, bounds, base, bounds.Min, draw.Over)
	combined := image.NewRGBA(bounds)
	copy(combined.Pix, plain.Pix)
	for _, data := range highlights {
		layer, err := png.Decode(bytes.NewReader(data))
		if err != nil || layer.Bounds() != bounds {
			return nil
		}
		rgba, ok := layer.(*image.RGBA)
		if !ok {
			rgba = image.NewRGBA(bounds)
			draw.Draw(rgba, bounds, layer, bounds.Min, draw.Src)
		}
		changed := 0
		for y := 0; y < bounds.Dy(); y++ {
			for x := 0; x < bounds.Dx(); x++ {
				pixel := rgba.RGBAAt(x, y)
				if pixel != plain.RGBAAt(x, y) {
					combined.SetRGBA(x, y, pixel)
					changed++
				}
			}
		}
		// A revised or unrelated floor plan cannot be used as an overlay.
		if changed == 0 || changed > bounds.Dx()*bounds.Dy()/3 {
			return nil
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, combined); err != nil || b.Len() > maxMapBytes {
		return nil
	}
	return b.Bytes()
}
