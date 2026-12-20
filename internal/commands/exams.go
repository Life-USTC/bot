package commands

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
	clientcalendar "github.com/Life-USTC/client-core/calendar"
)

func (h Handler) exams(ctx context.Context, ident store.Identity, args []string) string {
	listArgs, requestedPage, pageErr := extractListPage(args)
	if pageErr != nil {
		return h.invalidInput(pageErr.Error())
	}
	if len(listArgs) > 0 {
		return h.invalidInput("翻页可发「考试第2页」。")
	}
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	rows, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) ([]map[string]any, error) {
		return h.Life.SubscribedExams(ctx, token)
	})
	if err != nil {
		return h.commandError("考试查不到：", err)
	}
	exams := make([]subscriptionExam, 0, len(rows))
	for _, row := range rows {
		section, _ := row["section"].(map[string]any)
		exams = append(exams, subscriptionExam{exam: row, section: section})
	}
	sortSubscriptionExams(exams)
	h.markData(map[string]any{"operation": "exams", "exams": compactSubscriptionExams(exams), "page": requestedPage, "pageSize": fullListPageSize, "total": len(exams)})
	if len(exams) == 0 {
		return "没有查到已收藏班级的考试安排。"
	}
	return h.examPage(exams, requestedPage, func(page int) string {
		return fmt.Sprintf("考试第%d页", page)
	})
}

func (h Handler) examPage(exams []subscriptionExam, requestedPage int, command func(int) string) string {
	reply, ok := h.formatListPage("考试：", len(exams), requestedPage, command, func(i int) string {
		return formatNumberedLine(i+1, formatExam(exams[i]))
	})
	if !ok {
		return h.invalidInput(listPageOutOfRange("考试", len(exams), command))
	}
	return reply
}

type subscriptionExam struct {
	exam    map[string]any
	section map[string]any
}

func sortSubscriptionExams(exams []subscriptionExam) {
	sort.SliceStable(exams, func(i, j int) bool {
		left, leftOK := lifedata.ParseAPITime(lifedata.FirstString(exams[i].exam, "examDate", "date"))
		right, rightOK := lifedata.ParseAPITime(lifedata.FirstString(exams[j].exam, "examDate", "date"))
		switch {
		case leftOK && rightOK && !left.Equal(right):
			return left.Before(right)
		case leftOK != rightOK:
			return leftOK
		}
		return examTimeKey(exams[i].exam) < examTimeKey(exams[j].exam)
	})
}

func formatExam(item subscriptionExam) string {
	date := formatExamDate(item.exam)
	timeRange := formatExamTimeRange(item.exam)
	course := lifedata.CourseLabel(lifedata.NestedString(item.section, "course", "namePrimary", "nameCn", "name", "code"), item.section)
	sectionCode := lifedata.FirstString(item.section, "code")
	semester := lifedata.NestedString(item.section, "semester", "namePrimary", "nameCn", "name")
	offering := textutil.JoinNonEmpty(" ", sectionCode, semester)
	mode := lifedata.FirstString(item.exam, "examMode")
	rooms := formatExamRooms(item.exam)
	cells := []string{date, timeRange, course, offering, mode, rooms}
	return textutil.MonospaceASCII(textutil.MonospaceDigits(strings.TrimRight(strings.Join(cells, "\t"), "\t")))
}

func formatExamDate(exam map[string]any) string {
	value := lifedata.FirstString(exam, "examDate", "date")
	if value == "" {
		return "日期待定"
	}
	parsed, ok := lifedata.ParseAPITime(value)
	if !ok {
		return value
	}
	return clientcalendar.ShanghaiDate(parsed)
}

func formatExamTimeRange(exam map[string]any) string {
	return publishedTimeRange(examTimeKey(exam), lifedata.PublishedClock(lifedata.FirstString(exam, "endTime")))
}

func publishedTimeRange(start, end string) string {
	switch {
	case start == "" && end == "":
		return "时间待定"
	case start == "":
		return "…–" + end
	case end == "":
		return start + "–…"
	case end < start:
		return start + "–" + end + " (+1)"
	default:
		return start + "–" + end
	}
}

func examTimeKey(exam map[string]any) string {
	return lifedata.PublishedClock(lifedata.FirstString(exam, "startTime"))
}

func formatExamRooms(exam map[string]any) string {
	rooms := lifedata.MapSlice(exam["examRooms"])
	labels := make([]string, 0, len(rooms))
	for _, room := range rooms {
		label := lifedata.FirstString(room, "room", "namePrimary", "nameCn", "name")
		if label != "" {
			labels = append(labels, label)
		}
	}
	if prefix, ok := sharedRoomPrefix(labels); ok {
		suffixes := make([]string, len(labels))
		for i, label := range labels {
			suffixes[i] = label[len(prefix):]
		}
		return prefix + strings.Join(suffixes, "、")
	}
	return strings.Join(labels, "、")
}

// sharedRoomPrefix returns the common building prefix of multi-room labels
// like "东区 五教 5102" / "东区 五教 5103" so the join can drop the repeated
// prefix ("东区 五教 5102、5103") instead of overflowing the card column.
func sharedRoomPrefix(labels []string) (string, bool) {
	if len(labels) < 2 {
		return "", false
	}
	prefix := ""
	for i, label := range labels {
		idx := strings.LastIndex(label, " ")
		if idx < 0 || strings.TrimSpace(label[idx+1:]) == "" {
			return "", false
		}
		if i == 0 {
			prefix = label[:idx+1]
		} else if label[:idx+1] != prefix {
			return "", false
		}
	}
	return prefix, prefix != ""
}
