package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/textutil"
)

const youngEventPageSize = 10

type youngEventQuery struct {
	action        string
	page          int
	search        string
	youngID       string
	organizerID   string
	module        string
	activityLevel string
	dateFrom      string
	dateTo        string
	timeBasis     string
	dateUnknown   *bool
}

func (query youngEventQuery) catalogQuery() life.YoungEventQuery {
	return life.YoungEventQuery{
		Page: query.page, PageSize: youngEventPageSize, Search: query.search,
		OrganizerID: query.organizerID, DateFrom: query.dateFrom, DateTo: query.dateTo,
		Module: query.module, ActivityLevel: query.activityLevel,
		TimeBasis: query.timeBasis, DateUnknown: query.dateUnknown,
	}
}

func youngEventArgsAcceptable(args []string) bool {
	if !hasArgs(args) || firstArgIsHelp(args) {
		return len(args) <= 1
	}
	_, err := parseYoungEventQuery(args)
	return err == nil
}

func parseYoungEventQuery(args []string) (youngEventQuery, error) {
	query := youngEventQuery{action: "list", page: 1}
	if len(args) == 0 {
		return query, nil
	}

	action := normToken(args[0])
	rest := args[1:]
	switch action {
	case "列表", "list":
		query.action = "list"
		if len(rest) == 0 {
			return query, nil
		}
		if len(rest) == 1 {
			if page, ok := youngEventPageNumber(rest[0]); ok {
				query.page = page
				return query, query.validatePage()
			}
		}
		remaining, page, err := extractListPage(rest)
		if err != nil {
			return youngEventQuery{}, err
		}
		query.page = page
		if err := parseYoungEventFilters(&query, remaining); err != nil {
			return youngEventQuery{}, err
		}
		return query, query.validatePage()
	case "搜索", "search":
		query.action = "search"
		remaining, page, err := extractListPage(rest)
		if err != nil {
			return youngEventQuery{}, err
		}
		if err := setYoungFilter(&query.search, strings.TrimSpace(joinedArgs(remaining)), "搜索关键词"); err != nil {
			return youngEventQuery{}, err
		}
		if query.search == "" {
			return youngEventQuery{}, errors.New("想搜索什么活动？例如：第二课堂 搜索 志愿")
		}
		query.page = page
		return query, query.validatePage()
	case "查看", "详情", "view":
		query.action = "detail"
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
			return youngEventQuery{}, errors.New("需要提供第二课堂活动 youngId，例如：第二课堂 查看 event-1")
		}
		query.youngID = strings.TrimSpace(rest[0])
		return query, nil
	default:
		return youngEventQuery{}, errors.New("第二课堂命令用法：第二课堂、第二课堂 列表 [页码]、第二课堂 搜索 <关键词>、第二课堂 查看 <youngId>")
	}
}

func (query youngEventQuery) validatePage() error {
	if query.page < 1 || query.page > 1000 {
		return errors.New("第二课堂页码请填写 1 到 1000 之间的整数")
	}
	return nil
}

func youngEventPageNumber(value string) (int, bool) {
	parsed, err := strconv.Atoi(textutil.PlainDigits(strings.TrimSpace(value)))
	return parsed, err == nil && parsed > 0
}

func (h Handler) youngEvents(ctx context.Context, args []string) string {
	query, err := parseYoungEventQuery(args)
	if err != nil {
		return h.invalidInput(err.Error())
	}

	if query.action == "detail" {
		event, err := h.Life.GetYoungEvent(ctx, query.youngID)
		if err != nil {
			if youngEventIsNotFound(err) {
				return h.notFound("没找到第二课堂活动：" + query.youngID)
			}
			return h.commandError("第二课堂活动查不到：", err)
		}
		if strings.TrimSpace(event.Name) == "" && strings.TrimSpace(event.YoungID) == "" {
			return h.notFound("没找到第二课堂活动：" + query.youngID)
		}
		h.markData(map[string]any{
			"operation": "detail",
			"event":     event,
		})
		return strings.Join(youngEventLines(event, h.Life.YoungEventURL(event.YoungID), ""), "\n")
	}

	page, err := h.Life.ListYoungEventsWithQuery(ctx, "", query.catalogQuery())
	if err != nil {
		return h.commandError("第二课堂查不到：", err)
	}
	h.markData(map[string]any{
		"operation": "list",
		"page":      query.page,
		"search":    query.search,
		"result":    page,
	})
	if len(page.Data) == 0 && page.Meta.UnknownDateCount == 0 {
		message := "没有第二课堂活动。"
		if query.search != "" {
			message = "没找到相关第二课堂活动：" + query.search
		}
		if source := formatYoungSource(page.Meta.Source); source != "" {
			message += "\n" + source
		}
		return h.notFound(message)
	}
	return formatYoungEventPage(page, query, h.Life.YoungEventURL)
}

func youngEventIsNotFound(err error) bool {
	var httpErr life.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound
}

func formatYoungEventPage(page life.YoungEventPage, query youngEventQuery, eventURL func(string) string) string {
	lines := []string{"第二课堂："}
	if source := formatYoungSource(page.Meta.Source); source != "" {
		lines = append(lines, source)
	}
	for i, event := range page.Data {
		link := ""
		if eventURL != nil {
			link = eventURL(event.YoungID)
		}
		lines = append(lines, youngEventLines(event, link, strconv.Itoa(i+1))...)
	}

	pageNumber := page.Pagination.Page
	if pageNumber < 1 {
		pageNumber = query.page
	}
	totalPages := page.Pagination.TotalPages
	if totalPages < 1 && page.Pagination.Total > 0 {
		totalPages = (page.Pagination.Total + youngEventPageSize - 1) / youngEventPageSize
	}
	if totalPages > 1 {
		command := youngEventListCommand(query.catalogQuery())
		navigation := []string{textutil.MonospaceDigits(fmt.Sprintf("第 %d/%d 页", pageNumber, totalPages))}
		if pageNumber > 1 {
			navigation = append(navigation, "上一页：发送「"+command+" 第"+strconv.Itoa(pageNumber-1)+"页」")
		}
		if pageNumber < totalPages {
			navigation = append(navigation, "下一页：发送「"+command+" 第"+strconv.Itoa(pageNumber+1)+"页」")
		}
		lines = append(lines, strings.Join(navigation, " · "))
	}
	if page.Meta.UnknownDateCount > 0 {
		command := youngEventListCommand(query.catalogQuery().ForUnknownDates())
		lines = append(lines, fmt.Sprintf("日期未知总数：%d · 发送「%s」查看。", page.Meta.UnknownDateCount, command))
	}
	return strings.Join(lines, "\n")
}

func parseYoungEventFilters(query *youngEventQuery, args []string) error {
	for i := 0; i < len(args); {
		raw := strings.TrimSpace(args[i])
		if raw == "" {
			i++
			continue
		}
		field, value, hasValue := strings.Cut(raw, "=")
		if !hasValue {
			field = raw
			if normToken(field) == "日期未知" || normToken(field) == "dateunknown" {
				unknown := true
				query.dateUnknown = &unknown
				i++
				continue
			}
			switch normToken(field) {
			case "搜索", "search":
				if err := setYoungFilter(&query.search, strings.TrimSpace(joinedArgs(args[i+1:])), "搜索关键词"); err != nil {
					return err
				}
				if query.search == "" {
					return errors.New("想搜索什么活动？例如：第二课堂 列表 日期未知 搜索 志愿")
				}
				i = len(args)
				continue
			case "活动", "活动时间", "activity":
				query.timeBasis = "activity"
				i++
				continue
			case "报名", "报名时间", "registration":
				query.timeBasis = "registration"
				i++
				continue
			}
			if i+1 >= len(args) {
				return errors.New("第二课堂筛选用法：模块 智、级别 校级、主办方 <organizerId>、日期从 <YYYY-MM-DD>、日期到 <YYYY-MM-DD>、活动时间|报名时间、日期未知")
			}
			value = strings.TrimSpace(args[i+1])
			i += 2
		} else {
			field, value = strings.TrimSpace(field), strings.TrimSpace(value)
			i++
		}
		if value == "" {
			return errors.New("第二课堂筛选值不能为空")
		}
		switch normToken(field) {
		case "模块", "module":
			if err := setYoungFilter(&query.module, value, "模块"); err != nil {
				return err
			}
		case "级别", "活动级别", "activitylevel":
			if err := setYoungFilter(&query.activityLevel, value, "级别"); err != nil {
				return err
			}
		case "主办方", "organizer", "organizerid", "组织":
			if err := setYoungFilter(&query.organizerID, value, "主办方"); err != nil {
				return err
			}
		case "日期从", "从", "datefrom":
			if !youngEventDateFilter(value) {
				return errors.New("日期从必须是 YYYY-MM-DD")
			}
			query.dateFrom = value
		case "日期到", "到", "dateto":
			if !youngEventDateFilter(value) {
				return errors.New("日期到必须是 YYYY-MM-DD")
			}
			query.dateTo = value
		case "timebasis", "时间基准", "时间依据":
			basis := normToken(value)
			switch basis {
			case "活动", "活动时间", "activity":
				query.timeBasis = "activity"
			case "报名", "报名时间", "registration":
				query.timeBasis = "registration"
			default:
				return errors.New("时间依据请使用活动时间或报名时间")
			}
		case "dateunknown", "日期未知":
			unknown, ok := parseYoungSubscriptionBool(value)
			if !ok {
				return errors.New("日期未知请使用 true 或 false")
			}
			query.dateUnknown = &unknown
		default:
			return errors.New("未知第二课堂筛选项：" + field)
		}
	}
	if query.dateFrom != "" && query.dateTo != "" && query.dateTo < query.dateFrom {
		return errors.New("日期到不能早于日期从")
	}
	if query.dateUnknown != nil && *query.dateUnknown && (query.dateFrom != "" || query.dateTo != "") {
		return errors.New("日期未知不能同时使用日期范围")
	}
	return nil
}

func setYoungFilter(target *string, value, label string) error {
	if *target != "" {
		return fmt.Errorf("%s只能指定一次", label)
	}
	length := 0
	for _, r := range value {
		length += utf16.RuneLen(r)
		if length > 100 {
			return fmt.Errorf("%s不能超过 100 个字符", label)
		}
	}
	*target = value
	return nil
}

func youngEventDateFilter(value string) bool {
	_, err := time.Parse("2006-01-02", strings.TrimSpace(value))
	return err == nil
}

func youngEventListCommand(query life.YoungEventQuery) string {
	command := "第二课堂 列表"
	filters := make([]string, 0, 7)
	if query.DateUnknown != nil {
		if *query.DateUnknown {
			filters = append(filters, "日期未知")
		} else {
			filters = append(filters, "dateUnknown=false")
		}
	}
	if query.Module != "" {
		filters = append(filters, "模块 "+query.Module)
	}
	if query.ActivityLevel != "" {
		filters = append(filters, "级别 "+query.ActivityLevel)
	}
	if query.OrganizerID != "" {
		filters = append(filters, "organizerId="+query.OrganizerID)
	}
	if query.DateFrom != "" {
		filters = append(filters, "dateFrom="+query.DateFrom)
	}
	if query.DateTo != "" {
		filters = append(filters, "dateTo="+query.DateTo)
	}
	if query.TimeBasis != "" {
		filters = append(filters, "timeBasis="+query.TimeBasis)
	}
	if len(filters) > 0 {
		command += " " + strings.Join(filters, " ")
	}
	if query.Search != "" {
		if len(filters) == 0 {
			return "第二课堂 搜索 " + query.Search
		}
		command += " 搜索 " + query.Search
	}
	return command
}
func youngEventLines(event life.YoungEvent, link, prefix string) []string {
	name := strings.TrimSpace(event.Name)
	if name == "" {
		name = "未命名活动"
	}
	if prefix != "" {
		name = prefix + ". " + name
	} else {
		name = "第二课堂活动：" + name
	}
	lines := []string{name}
	if youngID := strings.TrimSpace(event.YoungID); youngID != "" {
		lines = append(lines, "youngId："+youngID)
	}
	if location := strings.TrimSpace(stringValue(event.Location)); location != "" {
		lines = append(lines, "地点："+location)
	}
	if eventTime := youngEventTimeRange(event.StartAt, event.EndAt); eventTime != "" {
		lines = append(lines, "活动时间："+eventTime)
	} else if event.DateUnknown || (event.StartAt == nil && event.EndAt == nil) {
		lines = append(lines, "活动时间：待核实")
	}
	if signupTime := youngEventTimeRange(event.ApplyStartAt, event.ApplyEndAt); signupTime != "" {
		lines = append(lines, "报名时间："+signupTime)
	}
	if event.RequiresSignup != nil {
		if *event.RequiresSignup {
			lines = append(lines, "报名要求：需要报名")
		} else {
			lines = append(lines, "报名要求：无需报名")
		}
	}
	if event.IsOnline != nil && *event.IsOnline {
		lines = append(lines, "提供线上会议")
	}
	if prefix == "" {
		if event.RequiresSignupInfo != nil && *event.RequiresSignupInfo {
			lines = append(lines, "报名时需填写补充信息")
		}
		if event.Hours != nil {
			lines = append(lines, fmt.Sprintf("学时：%g", *event.Hours))
		}
		if event.AppliedCount != nil {
			lines = append(lines, fmt.Sprintf("已报名：%d", *event.AppliedCount))
		}
		if event.Capacity != nil {
			lines = append(lines, fmt.Sprintf("名额：%d", *event.Capacity))
		}
		for _, field := range []struct{ label, value string }{
			{"活动级别", event.ActivityLevel}, {"模块", event.Module}, {"参与形式", event.Form},
			{"面向年级", event.Grades}, {"主办单位", event.Sponsor}, {"主办方", event.Organizer},
			{"校外主办方", event.ExternalSponsor}, {"联系人", event.ContactName}, {"联系电话", event.ContactTel},
		} {
			if value := strings.TrimSpace(field.value); value != "" {
				lines = append(lines, field.label+"："+value)
			}
		}
		if event.IsOnline == nil || *event.IsOnline {
			if event.OnlineMeetingInfo != "" {
				lines = append(lines, "线上会议信息："+event.OnlineMeetingInfo)
			}
		}
		if len(event.AllowedAttachmentTypes) > 0 {
			lines = append(lines, "附件格式："+strings.ToUpper(strings.Join(event.AllowedAttachmentTypes, ", ")))
		}
		if event.SignupScopeCode != "" || len(event.SignupDepartmentIds) > 0 {
			lines = append(lines, "报名资格与面向范围请以第二课堂平台为准。")
		}
	}
	if link = strings.TrimSpace(link); link != "" {
		lines = append(lines, "链接："+link)
	}
	if event.SourceMissing {
		lines = append(lines, "数据源：暂缺，活动状态待核实")
	}
	return lines
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func youngEventTimeRange(start, end *time.Time) string {
	startText := youngEventTime(start)
	endText := youngEventTime(end)
	switch {
	case startText != "" && endText != "":
		return startText + " ~ " + endText
	case startText != "":
		return startText
	default:
		return endText
	}
}

func youngEventTime(value *time.Time) string {
	if value == nil || value.IsZero() {
		return ""
	}
	return value.In(lifedata.ChinaLocation()).Format("2006-01-02 15:04")
}
