package commands

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
)

func followUpText(text string) string {
	if strings.ContainsAny(text, "\r\n") {
		return ""
	}
	compact := strings.ToLower(strings.Join(strings.Fields(stripCQCodes(text)), ""))
	compact = strings.Trim(compact, "，,。！？!?；;")
	compact = trimFirstPrefix(compact, []string{"那么", "那就", "那"})
	return trimFirstSuffix(compact, []string{"呢", "呀", "吗", "吧"})
}

// PrivateDateReply replaces a date, never an operation or a target. A
// follow-up to a next-class reply asks for the schedule on the new date.
func PrivateDateReply(id CapabilityID, text string) (Invocation, bool) {
	target := followUpText(text)
	if target == "" || strings.Contains(target, ":") || isHelpToken(target) {
		return Invocation{}, false
	}
	switch id {
	case CapabilitySchedule, CapabilityNextClass:
		if target == "后天" {
			target = chinaNow().AddDate(0, 0, 2).Format("2006-01-02")
		}
		return NewInvocation(CapabilitySchedule, []string{target})
	case CapabilityCalendar:
		if _, ok := agendaDate([]string{target}, chinaNow()); ok {
			return NewInvocation(id, []string{target})
		}
	}
	return Invocation{}, false
}

// ReplyPageArgs builds a read-only continuation from an actual query. Preserve
// all filters, including term and completed status, without parsing the card.
func ReplyPageArgs(base Invocation, page int) []string {
	if page < 1 || base.Policy().Effect != EffectRead {
		return nil
	}
	var args []string
	switch base.ID() {
	case CapabilityNotify:
		if !firstArgIn(base.Args, "unread", "list") {
			return nil
		}
		args = []string{base.Args[0], strconv.Itoa(page)}
	case CapabilityHomework, CapabilityTodo, CapabilityExam:
		filters, _, err := extractListPage(base.Args)
		if err != nil {
			return nil
		}
		args = append(filters, fmt.Sprintf("第%d页", page))
	default:
		return nil
	}
	inv, ok := NewInvocation(base.ID(), args)
	if !ok || inv.Policy().Effect != EffectRead {
		return nil
	}
	return inv.Args
}

// A hint uses a number actually present on this page, including after a
// filter or sort. Keep it out of the data table and the model's result.
func addPrivateListHint(response *Response, id CapabilityID) {
	data, _ := response.Data.(map[string]any)
	if data == nil || response.Image == nil || response.Image.RichText == "" {
		return
	}
	switch id {
	case CapabilityHomework, CapabilityTodo:
		if data["operation"] != "list" {
			return
		}
	case CapabilityExam:
		if data["operation"] != "exams" {
			return
		}
	default:
		return
	}
	var hints []string
	items, _ := data["items"].([]map[string]any)
	for _, item := range items {
		n, _ := item["number"].(int)
		if n < 1 || lifedata.FirstString(item, "id") == "" {
			continue
		}
		done := item["completed"] == true
		if id == CapabilityHomework {
			done = lifedata.HomeworkCompleted(item)
			if !done && !lifedata.HomeworkPendingForDisplay(item, chinaNow()) {
				continue
			}
		}
		action := "完成"
		if done {
			action = "恢复"
		}
		hint := fmt.Sprintf("回复本条消息发「%s%d」", action, n)
		if id == CapabilityTodo {
			hint += fmt.Sprintf("或「查看%d」", n)
		}
		hints = append(hints, hint+"。")
		break
	}
	total, _ := data["total"].(int)
	number, _ := data["page"].(int)
	if page, ok := listPageFor(total, number); ok && page.total > 1 {
		hints = append(hints, fmt.Sprintf("第 %d/%d 页 · %s", page.number, page.total, replyPageHint(page.number, page.total)))
	}
	if len(hints) == 0 {
		return
	}
	extra := "\n\n" + strings.Join(hints, "\n")
	im := response.Image
	response.Image = responses.NewRichTextImage(im.Kind, im.RichText+extra, im.AltText+extra)
}

func replyPageHint(current, total int) string {
	var actions []string
	if current > 1 {
		actions = append(actions, "「上一页」")
	}
	if current < total {
		actions = append(actions, "「下一页」")
	}
	if len(actions) == 0 {
		return ""
	}
	return "回复" + strings.Join(actions, "或") + "翻页。"
}
