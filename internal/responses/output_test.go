package responses

import (
	"context"
	"strings"
	"testing"
)

func TestRenderTextAttachmentRequiresInjectedRenderer(t *testing.T) {
	if _, err := RenderTextAttachment(context.Background(), nil, "error", "宿主错误", ""); err == nil {
		t.Fatal("expected missing renderer error")
	}
}

func TestTextCardTitleDoesNotExposeImplementationKind(t *testing.T) {
	image := NewTextCardImage("agent_confirmation", "请确认操作")
	if image == nil || image.Title != "操作确认" || image.Title == image.Kind {
		t.Fatalf("image = %#v", image)
	}
}

func TestCatalogCardKeepsAlignedTextAndCompactRows(t *testing.T) {
	for _, tc := range []struct{ kind, text, want string }{
		{"course_search", "课程：\n- 001129        \t解析几何与线性代数(上)", "# 课程\n\n001129 解析几何与线性代数(上)"},
		{"teacher_by_id", "老师：\n- T001          \t张三 数学科学学院 教授", "# 老师\n\nT001 张三 数学科学学院 教授"},
		{"section_search", "教学班：\n- ATMS4003.01   \tPython数据可视化 2026年春季学期", "# 教学班\n\n## ATMS4003.01\nPython数据可视化 2026年春季学期"},
		{"section", "教学班：\n- 0001          \t | 名称 |\n- 0002          \t## 另一项", "# 教学班\n\n0001 | 名称 |\n0002 ## 另一项"},
		{"subscription", "班级收藏：\n还没有收藏班级。\n「收藏 MATH1001.01」", "# 我的班级\n\n还没有收藏班级。\n「收藏 MATH1001.01」"},
		{"subscription", "已匹配：\n- CONT5103P.01  \t随机过程理论\n\n未匹配：\n- BAD000.01", "# 我的班级\n\n已匹配：\nCONT5103P.01 随机过程理论\n\n未匹配：\n- BAD000.01"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			image := NewTextCardImage(tc.kind, tc.text)
			if image.AltText != tc.text || strings.Join(image.Lines, "\n") != tc.text {
				t.Fatalf("text changed: %#v", image)
			}
			if image.RichText != tc.want {
				t.Fatalf("card = %q, want %q", image.RichText, tc.want)
			}
			if err := ValidateImage(image); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExtendedSectionSearchSharesOneCardBlock(t *testing.T) {
	text := strings.TrimSpace("教学班：\n" + strings.Repeat("- Math01B.02    \t解析几何\n", 75))
	doc := parseRichText(NewTextCardImage("section_search", text).RichText)
	if len(doc.Blocks) != 1 || len(doc.Blocks[0].Lines) != 75 {
		t.Fatalf("extended search split into %d blocks", len(doc.Blocks))
	}
}

func TestPrivateSubscriptionCardKeepsSectionIDsTogether(t *testing.T) {
	const row = "- MATH1001.01   \t数学分析（旁听） · JW ID 123456\n"
	text := "班级收藏：\n2026年秋季学期：\n" + row + "- CS101.01      \t# Imported · JW ID 987654"
	image := NewTextCardImage("subscription", text)
	if image.AltText != text || !strings.Contains(image.RichText, "• 数学分析（旁听）\nJW ID 123456 · MATH1001.01") ||
		!strings.Contains(image.RichText, "• # Imported\nJW ID 987654 · CS101.01") {
		t.Fatalf("subscription card = %+v", image)
	}
	for _, count := range []int{33, 75, 100, 300} {
		large := "日程订阅：\n2026年秋季学期：\n" + strings.Repeat(row, count)
		card := NewTextCardImage("subscription", large)
		doc := parseRichText(card.RichText)
		if len(doc.Blocks) != 1 || len(doc.Blocks[0].Lines) != count+1 ||
			strings.Count(card.RichText, "\nJW ID 123456 · MATH1001.01 · 数学分析（旁听）") != count {
			t.Errorf("lost compact rows for %d subscriptions", count)
		}
	}
}

func TestCatalogCardLeavesUnrelatedTextAlone(t *testing.T) {
	for _, tc := range []struct{ kind, text string }{
		{"message", "- 001006        \t解析几何"},
		{"course", "课程：\n- 名称待定"},
		{"teacher", "查不到：\t网络错误"},
		{"subscription", "提示：\n- 不是 编号\t需保留原文"},
	} {
		image := NewTextCardImage(tc.kind, tc.text)
		if image.RichText != "# "+textCardTitle(tc.kind)+"\n\n"+tc.text {
			t.Errorf("unexpected change to %q: %q", tc.kind, image.RichText)
		}
	}
}

func TestNotificationSettingsUseOneHeadingAndKeepAltText(t *testing.T) {
	const text = "通知设置：\n课前提醒：开\n教务变更：关\n\n发送“通知 未读”查看消息中心。"
	img := NewTextCardImage("notify", text)
	if img.Title != "通知设置" || strings.Count(img.RichText, "通知设置") != 1 || img.AltText != text || !strings.Contains(img.RichText, "教务变更：关") {
		t.Fatalf("settings card = %+v", img)
	}
	for kind, heading := range map[string]string{"notify": "QQ 通知设置", "reminder": "周期提醒", "notification.recurring": "周期提醒："} {
		raw := heading + "\n整理实验记录"
		img := NewTextCardImage(kind, raw)
		if img.Title != strings.TrimSuffix(heading, "：") || strings.Count(img.RichText, img.Title) != 1 || img.AltText != raw {
			t.Errorf("duplicate channel heading %+v", img)
		}
	}
	empty := NewTextCardImage("notify", "没有未读消息。")
	if empty.Title != "通知" || !strings.Contains(empty.RichText, "没有未读消息。") {
		t.Fatalf("empty inbox = %+v", empty)
	}
}

func TestBusTextCardsSurviveQueuedDelivery(t *testing.T) {
	for _, tc := range []struct{ title, text string }{
		{"校车偏好", "校车偏好：\n路线：东区 → 西区\n已发车：显示\n南区：不显示"},
		{"已更新校车偏好", "已更新校车偏好：\n路线：未设置\n已发车：不显示\n南区：显示"},
		{"校车", "当前时刻表没有匹配的站点。发送「校车」核对站名。"},
	} {
		payload, err := EncodeImageIntent(NewTextCardImage("bus", tc.text))
		if err != nil {
			t.Fatal(err)
		}
		image, err := DecodeImageIntent(payload)
		if err != nil {
			t.Fatal(err)
		}
		kind, raw, err := (RemoteRenderer{}).buildRenderRequest(image)
		if err != nil || kind != "rich" {
			t.Errorf("render %q = %q, %v", tc.text, kind, err)
			continue
		}
		card := raw.(remoteRichPayload)
		if image.AltText != tc.text || card.Title != tc.title || len(card.Blocks) != 1 || strings.Join(card.Blocks[0].Lines, "\n") != strings.TrimPrefix(tc.text, tc.title+"：\n") {
			t.Errorf("lost shuttle text: %#v, alt %q", card, image.AltText)
		}
	}
	if err := ValidateImage(NewRichTextImage("bus", "# 校车\n\n损坏的时刻表", "校车")); err == nil {
		t.Fatal("accepted a timetable without a table")
	}
}

func TestTextCardUsesFontSupportedRoomCodes(t *testing.T) {
	const text = "09:45–11:20 · 𝟹𝙰𝟸𝟶𝟺"
	image := NewTextCardImage("section_schedules", text)
	_, payload, err := (RemoteRenderer{}).buildRenderRequest(image)
	if err != nil {
		t.Fatal(err)
	}
	card := payload.(remoteRichPayload)
	if image.AltText != text || card.Blocks[0].Lines[0] != "09:45–11:20 · 3A204" {
		t.Fatalf("room in card = %#v, alt = %q", card, image.AltText)
	}
}
