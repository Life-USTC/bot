package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/responses"
)

func TestConversationCardsFollowCurrentMenuAndTopics(t *testing.T) {
	cards := make(map[string]*responses.Image)
	for _, f := range conversationCards() {
		img := f.build()
		if img == nil || f.input == "" || cards[f.name] != nil {
			t.Fatalf("invalid or duplicate fixture %q for %q", f.name, f.input)
		}
		cards[f.name] = img
	}
	for name, shared := range map[string]bool{"help-group": true} {
		card := cards[name]
		if card == nil || strings.Join(strings.Fields(card.AltText), " ") != strings.Join(strings.Fields(commands.HelpOverview(shared)), " ") || card.RichText == "" {
			t.Errorf("%s does not match current help", name)
		}
	}
	for _, d := range commands.CapabilityDescriptors() {
		if len(d.Help.Examples) == 0 {
			continue
		}
		img := cards["help-"+d.Help.Topic]
		if img == nil || !strings.HasPrefix(img.AltText, d.Help.Title+" 帮助") {
			t.Errorf("missing help for %s in topic %q", d.ID, d.Help.Topic)
		}
	}
	for _, name := range []string{"help-group", "help-shortcuts"} {
		for _, stale := range []string{"课程搜索", "教师搜索", "教学班搜索", "第二课堂搜索", "系统状态"} {
			if img := cards[name]; img == nil || strings.Contains(img.RichText+img.AltText, stale) {
				t.Errorf("unexpected %q in %s", stale, name)
			}
		}
	}
}

func TestConfirmationShowsHumanTargetAndDecision(t *testing.T) {
	img := confirmationImage()
	if img == nil || !strings.Contains(img.AltText, "提交实验报告") ||
		!strings.Contains(img.AltText, "确认") || !strings.Contains(img.AltText, "取消") ||
		strings.Contains(img.AltText, "id:sample") {
		t.Fatalf("invalid confirmation card: %+v", img)
	}
}

func TestPrivateExamplesRenderAsTextWithoutSidecar(t *testing.T) {
	for _, item := range textExamples() {
		t.Run(item.Name, func(t *testing.T) {
			dir := t.TempDir()
			if err := run("", dir, item.Name); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "index.html"))
			if err != nil {
				t.Fatal(err)
			}
			page := string(data)
			if item.Name == "host-cron" {
				if item.Link != "" || !strings.Contains(page, "cron 30 8 * * 1-5 晨会") {
					t.Fatal("missing copyable cron correction")
				}
			} else if item.Link == "" && (item.Section == actions || item.Section == help) && item.Name != "host-login" && item.Name != "host-calendar" {
				for _, line := range strings.Split(item.Text, "\n") {
					if item.Text == "" || !strings.Contains(page, line) {
						t.Fatalf("missing text %q", line)
					}
				}
			} else if !strings.HasPrefix(item.Link, "https://life.example.test/") || !strings.Contains(page, `href="`+item.Link+`"`) {
				t.Fatal("missing example link")
			}
			if strings.Contains(page, "<img ") ||
				strings.Count(page, "<article ") != 1 || strings.Count(page, "<section ") != 1 {
				t.Fatalf("expected a single copyable example for %q", item.Name)
			}
			if _, err := os.Stat(filepath.Join(dir, item.Name+".png")); !os.IsNotExist(err) {
				t.Fatalf("text link must stay outside the PNG set, stat error = %v", err)
			}
		})
	}
}

func TestGalleryEscapesTextAndKeepsReference(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "reference"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "reference", "test.png"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeGallery(dir, []example{
		{Name: "test", Title: "课表", File: "test.png", Section: daily},
		{Name: "example", Title: "示例", Text: "<script>example</script>", Section: actions},
	}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(page), "<script>") || !strings.Contains(string(page), "&lt;script&gt;") ||
		!strings.Contains(string(page), `href="reference/test.png"`) {
		t.Fatal("gallery must escape text and preserve optional historical originals")
	}
}
