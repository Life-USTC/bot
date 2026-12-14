package commands

import (
	"strings"
	"unicode"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const todoNoteCueLimit = 14

// Match what the user can already distinguish by row and completion heading.
// Only items on this page can contribute a note to the card or its alternative.
func todoListNoteCard(response Response) *responses.Image {
	data, _ := response.Data.(map[string]any)
	items, _ := data["items"].([]map[string]any)
	if data["operation"] != "list" || len(items) < 2 {
		return nil
	}
	type rowKey struct {
		label     string
		completed bool
	}
	type row struct {
		number int
		label  string
		note   string
	}
	groups := make(map[rowKey][]row)
	for _, item := range items {
		if strings.TrimSpace(lifedata.FirstString(item, "title")) == "" {
			continue
		}
		number, _ := item["number"].(int)
		completed, _ := item["completed"].(bool)
		label := formatTodo(item)
		key := rowKey{label: textutil.PlainMonospace(label), completed: completed}
		groups[key] = append(groups[key], row{number: number, label: label, note: lifedata.FirstString(item, "content")})
	}

	replacements := make(map[string]string)
	needsWeb := false
	for _, rows := range groups {
		if len(rows) < 2 {
			continue
		}
		counts := make(map[string]int, len(rows))
		for i := range rows {
			rows[i].note = todoNoteCue(rows[i].note)
			counts[rows[i].note]++
		}
		for _, row := range rows {
			if row.note == "" || counts[row.note] > 1 {
				needsWeb = true
				continue
			}
			line := formatNumberedLine(row.number, row.label)
			replacements[line] = formatNumberedLine(row.number, row.label+" · "+row.note)
		}
	}
	if len(replacements) == 0 && !needsWeb {
		return nil
	}
	lines := strings.Split(response.Text, "\n")
	for i, line := range lines {
		if replacement, ok := replacements[line]; ok {
			lines[i] = replacement
		}
	}
	if needsWeb {
		lines = append(lines, "", "如仍无法区分，请在网页查看完整待办。")
	}
	return richTextImage("todo", imageTitle(response.Text, "待办"), strings.Join(lines, "\n"))
}

func todoNoteCue(note string) string {
	note = textutil.PlainMonospace(strings.ReplaceAll(note, "|", "｜"))
	note = strings.Join(strings.FieldsFunc(note, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	}), " ")
	remaining := todoNoteCueLimit
	for i := range note {
		if remaining == 0 {
			return strings.TrimSpace(note[:i]) + "…"
		}
		remaining--
	}
	return note
}
