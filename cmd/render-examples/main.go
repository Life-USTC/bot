// Command render-examples renders Bot replies and Typst card fixtures.
// It checks content-sized dimensions, writes PNGs, and builds a gallery that
// shows each card at its natural height.
//
// Usage:
//
//	go run ./cmd/render-examples -endpoint http://127.0.0.1:9123/render -out examples/
package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Life-USTC/Bot/internal/responses"
)

// The fixtures range from an intrinsic bus table to a full seven-day grid.
// These bounds include their paper margins at the default 3x raster scale.
const (
	exampleMinWidth  = 268 * 3
	exampleMaxWidth  = 864 * 3
	exampleMinHeight = 120 * 3
	// The request number a delivered card would carry. Fixed so a rerun of
	// the gallery differs only where layout did.
	exampleRef = "4471"
)

type fixture struct {
	name, title, section, input string
	build                       func() *responses.Image
	now                         func() time.Time
}

func fixtureNow() time.Time {
	return time.Date(2026, 10, 21, 15, 4, 0, 0, time.FixedZone("CST", 8*60*60))
}

// Public-data snapshots are embedded so local and CI renders are reproducible.
func fixtures() []fixture {
	cards := []fixture{
		{"grid-week", "周课表", daily, "课表", gridWeekImage, fixtureNow},
		{"grid-day", "日课表", daily, "今天课表", gridDayImage, fixtureNow},
		{"grid-role-badges", "周课表 · 个人身份标记", daily, "课表", gridRoleImage, fixtureNow},
		{"weather", "多城市天气", daily, "天气", weatherImage, fixtureNow},
		{"weather-campus", "单校区天气", daily, "本部天气", campusWeatherImage, fixtureNow},
		{"bus-single", "校车 · 东西区往返", daily, "东区到西区", busSingleImage, fixtureNow},
		{"bus-all", "校车 · 工作日全部路线", daily, "校车", busAllImage, fixtureNow},
		{"bus-weekend", "校车 · 周六全部路线", daily, "周六校车", busWeekendImage, func() time.Time { return fixtureNow().AddDate(0, 0, 3) }},
		{"notify-class", "课前提醒", reminders, "", classReminderImage, fixtureNow},
		{"notify-exam", "考前提醒", reminders, "", func() *responses.Image {
			return responses.NewExamReminderCardImage("10-22 09:00–11:00", "概率论 · MATH101.01 · 2026 年秋季学期", "5201、5202", "概率论考试安排")
		}, fixtureNow},
		{"notify-homework", "作业提醒", reminders, "", homeworkReminderImage, fixtureNow},
		{"notify-todo", "待办提醒", reminders, "", todoReminderImage, fixtureNow},
		{"rich-table", "表格 · 高亮行", typography, "", richTableImage, fixtureNow},
		{"rich-text", "长段落 · 自动换行", typography, "", richTextImage, fixtureNow},
	}
	return append(conversationCards(), cards...)
}

// The reminder fixtures use the production card builder so the gallery shows
// exactly what the notification poller sends. Their first column is a short
// timestamp and their last is a long title, which is the case a fixed
// "widest column first" table split used to mangle.
func classReminderImage() *responses.Image {
	return responses.NewReminderCardImage("class_reminder", "课前提醒",
		[]string{"地点", "时间", "课程"},
		[]string{"3A204", "15:55-17:30", "数理方程 (MATH1006.05)"},
		"课前提醒：\n3A204\t15:55-17:30\t数理方程 (MATH1006.05)")
}

func homeworkReminderImage() *responses.Image {
	return responses.NewReminderCardImage("homework_reminder", "作业提醒",
		[]string{"截止", "课程", "作业"},
		[]string{"2026-10-22 23:59", "计算机组成原理 (CS1002.02)", "第三次作业：流水线冒险分析与 Cache 命中率计算"},
		"作业提醒：\n计算机组成原理 第三次作业，2026-10-22 23:59 截止")
}

func todoReminderImage() *responses.Image {
	return responses.NewReminderCardImage("todo_reminder", "待办提醒",
		[]string{"截止", "待办"},
		[]string{"2026-10-21 23:59", "提交数据库实验报告"},
		"待办提醒：\n提交数据库实验报告\n截止 2026-10-21 23:59")
}

// richTableImage is a non-bus rich card: todo kind with a section heading, a
// table, and a ✨-highlighted row.
func richTableImage() *responses.Image {
	return responses.NewRichTextImage("todo", `# 待办

## 本周待办
| 任务 | 截止 |
| --- | --- |
| 提交数据库实验报告 | 07-10 |
| 写完文献综述初稿 | 07-12 | ✨ |
| 还图书馆的书 | 07-15 |`, "待办：提交数据库实验报告等 3 项")
}

// This is a wrapping stress case, separate from the actual help menu.
func richTextImage() *responses.Image {
	return responses.NewRichTextImage("help", "# 段落换行测试\n\n"+
		strings.Repeat("这是一段用于触发自动换行的较长的说明文字，", 8), "段落换行测试")
}

func campusWeatherImage() *responses.Image {
	card := weatherImage().Weather
	card.Locations = card.Locations[:1]
	card.Locations[0].Name = "本部"
	return responses.NewWeatherCardImage(card, "本部：晴 32°（25~35°）")
}

// weatherImage is a two-location weather card: the first location has 24
// hourly points, seven days and one alert. The second is dry with a shorter
// forecast to exercise uneven columns and explicit zero probabilities.
func weatherImage() *responses.Image {
	hourly := make([]responses.WeatherCardHourPoint, 24)
	for i := range hourly {
		temperature := 26.0 + 6*math.Sin(float64(i-9)/24*2*math.Pi)
		probability := 0.0
		if i == 16 {
			probability = 95.0
		} else if i >= 14 && i <= 19 {
			probability = 60.0
		}
		hourly[i] = responses.WeatherCardHourPoint{
			Label:                    fmt.Sprintf("%02d:00", (15+i)%24),
			Temperature:              math.Round(temperature*10) / 10,
			PrecipitationProbability: &probability,
		}
	}
	dryHourly := make([]responses.WeatherCardHourPoint, 24)
	for i := range dryHourly {
		dryHourly[i] = responses.WeatherCardHourPoint{
			Label:                    fmt.Sprintf("%02d:00", (15+i)%24),
			PrecipitationProbability: new(0.0),
			Temperature:              math.Round((18.0+5*math.Sin(float64(i-9)/24*2*math.Pi))*10) / 10,
		}
	}
	card := &responses.WeatherCard{
		Meta: "更新于 15:04 · 数据来源：和风天气",
		Locations: []responses.WeatherCardLocation{
			{
				Name: "合肥",
				Current: responses.WeatherCardCurrent{
					Temperature:     new(32.4),
					ObservationText: "15:00 实测",
					FeelsLikeText:   "体感 34°",
					ConditionText:   "晴",
					Icon:            "sun",
					High:            35,
					Low:             25,
					HasRange:        true,
					HumidityText:    "62%",
					WindText:        "东南风 3 级",
				},
				Hourly:     hourly,
				HourlyNote: "07:00 小雨 降水概率最高 95% · 2.7 mm",
				Daily: []responses.WeatherCardDayPoint{
					{Label: "今天", Low: 25, High: 35, ConditionText: "晴", Icon: "sun"},
					{Label: "周四", Low: 24, High: 33, ConditionText: "多云", Icon: "cloud-sun"},
					{Label: "周五", Low: 23, High: 31, ConditionText: "雷阵雨", Icon: "cloud-lightning"},
					{Label: "周六", Low: 22, High: 30, ConditionText: "小雨", Icon: "cloud-rain"},
					{Label: "周日", Low: 23, High: 32, ConditionText: "多云", Icon: "cloud-sun"},
					{Label: "周一", Low: 22, High: 29, ConditionText: "阴", Icon: "cloudy"},
					{Label: "周二", Low: 21, High: 27, ConditionText: "小雨", Icon: "cloud-rain"},
				},
				Alerts: []string{"模拟高温预警（黄色）\n示例预警内容，仅供检查版式。"},
			},
			{
				Name: "北京",
				Current: responses.WeatherCardCurrent{
					Temperature:     new(21.8),
					ObservationText: "模型估算",
					ConditionText:   "多云",
					Icon:            "cloud-sun",
					High:            26,
					Low:             16,
					HasRange:        true,
					HumidityText:    "38%",
					WindText:        "北风 2 级",
				},
				Hourly: dryHourly,
				Daily: []responses.WeatherCardDayPoint{
					{Label: "今天", Low: 16, High: 26, ConditionText: "多云", Icon: "cloud-sun"},
					{Label: "周四", Low: 15, High: 25, ConditionText: "晴", Icon: "sun"},
					{Label: "周五", Low: 16, High: 27, ConditionText: "晴", Icon: "sun"},
					{Label: "周六", Low: 17, High: 28, ConditionText: "多云", Icon: "cloud-sun"},
					{Label: "周日", Low: 16, High: 26, ConditionText: "阴", Icon: "cloudy"},
				},
			},
		},
	}
	return responses.NewWeatherCardImage(card, "合肥：晴 32°（25~35°）\n北京：多云 22°（16~26°）")
}

func main() {
	endpoint := flag.String("endpoint", envOr("BOT_RENDER_ENDPOINT", "http://127.0.0.1:9123/render"), "renderd endpoint URL")
	out := flag.String("out", "examples", "output directory for PNGs and a comparison gallery")
	only := flag.String("only", "", "only run fixtures whose name has this prefix (e.g. -only bus)")
	flag.Parse()

	if err := run(*endpoint, *out, *only); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(endpoint, out, only string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	renderer := responses.RemoteRenderer{Endpoint: endpoint}
	var failures []error
	var examples []example
	matched := 0
	for _, f := range fixtures() {
		if only != "" && !strings.HasPrefix(f.name, only) {
			continue
		}
		matched++
		renderer.Now = f.now
		img := f.build()
		if img == nil {
			failures = append(failures, fmt.Errorf("%s fixture build failed", f.name))
			continue
		}
		// Delivery stamps the outbound record's number on every card it
		// renders; the gallery uses a fixed one so its footers stay stable.
		img.Ref = exampleRef
		png, width, height, err := renderer.RenderPNG(img)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", f.name, err))
			continue
		}
		if width < exampleMinWidth || width > exampleMaxWidth {
			failures = append(failures, fmt.Errorf("%s: image width %d, want between %d and %d (at default 3x scale)", f.name, width, exampleMinWidth, exampleMaxWidth))
			continue
		}
		if height < exampleMinHeight {
			failures = append(failures, fmt.Errorf("%s: image height %d, want at least %d (a card is never this short)", f.name, height, exampleMinHeight))
			continue
		}
		filename := f.name + ".png"
		if err := writePNG(out, filename, png); err != nil {
			failures = append(failures, err)
			continue
		}
		examples = append(examples, example{Name: f.name, Title: f.title, Section: f.section, Input: f.input, File: filename, Width: width, Height: height})
		fmt.Printf("%s: %dx%d (%d bytes)\n", f.name, width, height, len(png))
	}
	for _, item := range textExamples() {
		if strings.HasPrefix(item.Name, only) {
			matched++
			examples = append(examples, item)
			fmt.Printf("%s: text\n", item.Name)
		}
	}
	if matched == 0 {
		return fmt.Errorf("no fixtures match %q", only)
	}
	if err := errors.Join(failures...); err != nil {
		return err
	}
	return writeGallery(out, examples)
}

func writePNG(dir, name string, data []byte) error {
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
