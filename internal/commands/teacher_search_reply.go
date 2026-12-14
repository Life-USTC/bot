package commands

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Life-USTC/Bot/internal/lifedata"
)

const (
	teacherSearchHeading      = "老师："
	teacherSearchContinuation = "老师（续）："
	teacherSearchReplyBytes   = 1900
	teacherSearchMaxReplies   = 5
	// Twenty compact rows and their separators fit under one reply heading.
	// The catalog caps a teacher search at 100 rows.
	teacherSearchCompactRowBytes = 92
)

func (h Handler) teacherSearchReply(teachers []map[string]any) string {
	if len(teachers) == 0 {
		return h.notFound("没找到老师。")
	}
	lines := []string{teacherSearchHeading}
	rows := make([]string, 0, len(teachers))
	compact := make([]string, 0, len(teachers))
	var hasAction bool
	for _, teacher := range teachers {
		line := formatTeacher(teacher)
		lines = append(lines, line)
		var action string
		id, ok := parseIntArg(lifedata.FirstString(teacher, "id"))
		if ok && id > 0 {
			action = "\n  老师 查看 " + strconv.FormatInt(id, 10)
			hasAction = true
		}
		label := strings.Join(strings.Fields(strings.TrimPrefix(line, "- ")), " ")
		rows = append(rows, "- "+label+action)
		compact = append(compact, compactTeacherSearchRow(teacher, action))
	}
	if !hasAction {
		return strings.Join(lines, "\n")
	}
	message := teacherSearchHeading + "\n" + strings.Join(rows, "\n")
	if len(TeacherSearchTextBatches(message)) > 0 {
		return h.copyableAction(message)
	}
	return h.copyableAction(teacherSearchHeading + "\n" + strings.Join(compact, "\n"))
}

func compactTeacherSearchRow(teacher map[string]any, action string) string {
	name := lifedata.FirstString(teacher, "namePrimary", "nameCn", "name")
	code := lifedata.FirstString(teacher, "code", "teacherId", "id")
	identity := "- " + strings.Join(strings.Fields(name+" "+code), " ")
	maxLabelBytes := teacherSearchCompactRowBytes - len(action)
	if len(identity) > maxLabelBytes {
		end := maxLabelBytes - len("…")
		for !utf8.RuneStart(identity[end]) {
			end--
		}
		identity = strings.TrimSpace(identity[:end]) + "…"
	}
	return identity + action
}

// TeacherSearchTextBatches packs entire teacher rows and their copyable
// commands. QQ allows five replies to an incoming message. A nil result means
// the text is not a teacher listing or the full labels need the compact form.
func TeacherSearchTextBatches(text string) []string {
	list, ok := strings.CutPrefix(text, teacherSearchHeading+"\n- ")
	if !ok {
		return nil
	}
	var batches []string
	batch := teacherSearchHeading
	for _, row := range strings.Split(list, "\n- ") {
		const rowPrefix = "\n- "
		if len(batch)+len(rowPrefix)+len(row) > teacherSearchReplyBytes {
			batches = append(batches, batch)
			batch = teacherSearchContinuation
			if len(batches) == teacherSearchMaxReplies || len(batch)+len(rowPrefix)+len(row) > teacherSearchReplyBytes {
				return nil
			}
		}
		batch += rowPrefix + row
	}
	return append(batches, batch)
}
