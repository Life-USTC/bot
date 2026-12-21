package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Life-USTC/Bot/internal/auth"
	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
	"github.com/Life-USTC/client-core/bus"
)

var naturalBusAmbiguousMarkers = []string{
	"为什么", "怎么", "如何", "解释", "比较", "推荐", "设置", "偏好", "提醒", "添加", "修改", "删除", "问题", "bug",
	"查不到", "没查到", "不对", "错误",
}

var naturalBusQueryPrefixes = []string{
	"麻烦帮我查一下", "麻烦帮我看一下", "可以帮我查一下", "可以帮我看一下",
	"能不能帮我查", "能不能查一下", "能帮我查一下", "能查一下",
	"请帮我查一下", "请帮我看一下", "帮我查一下", "帮我看一下",
	"麻烦查一下", "麻烦看一下", "请查一下", "请看一下",
	"请帮我查", "请帮我看", "帮我查", "帮我看", "查询", "查一下", "看一下", "查", "看",
}

var naturalBusQuestionSuffixes = []string{
	"还有没有", "还有吗", "还有么", "是几点", "几点", "什么时候", "是哪班", "哪班", "班次", "最早", "最晚", "下一班",
}

func parseNaturalBusIntent(raw string) ParseResult {
	text := stripCQCodes(raw)
	if text == "" || strings.HasPrefix(text, "/") || !containsBusKeyword(text) || containsAny(strings.ToLower(text), naturalBusAmbiguousMarkers) {
		return ParseResult{Status: ParseStatusUnknown}
	}
	args := busArgsFromText(text)
	if len(args) == 0 || !strictNaturalBusQuery(text) {
		return ParseResult{Status: ParseStatusUnknown}
	}
	if strings.Contains(text, "下一班") && len(busCampusesFromArgs(args)) == 2 {
		args = append([]string{"next"}, args...)
	}
	result := acceptedCommandResult(raw, "bus", args)
	result.Invocation.NaturalRoute = "bus"
	return result
}

func strictNaturalBusQuery(text string) bool {
	compact := strings.ToLower(strings.Join(strings.Fields(text), ""))
	compact = strings.Trim(compact, "，,。！？!?；;")
	query := false
	for _, prefix := range naturalBusQueryPrefixes {
		if strings.HasPrefix(compact, prefix) {
			compact = strings.TrimPrefix(compact, prefix)
			query = true
			break
		}
	}
	for _, suffix := range naturalBusQuestionSuffixes {
		for _, ending := range []string{suffix, suffix + "呢", suffix + "呀", suffix + "？", suffix + "?"} {
			if strings.HasSuffix(compact, ending) {
				compact = strings.TrimSuffix(compact, ending)
				query = true
				break
			}
		}
		if query && !containsAny(compact, naturalBusQuestionSuffixes) {
			break
		}
	}
	if !query {
		return false
	}

	compact = busScheduleSelectorRE.ReplaceAllString(compact, "")
	for _, alias := range campusAliases() {
		compact = strings.ReplaceAll(compact, strings.ToLower(strings.Join(strings.Fields(alias), "")), "")
	}
	for _, token := range []string{
		"校车", "班车", "bus", "xc", "开往", "出发", "从", "到", "至", "去", "往", "的", "有", "请", "我", "给", "一下", "和", "、", "，", ",", "。", "！", "!", "？", "?", "吗", "呢", "呀", "吧",
	} {
		compact = strings.ReplaceAll(compact, token, "")
	}
	return compact == ""
}

// ParsePublicFollowUp applies a narrow, deterministic reply to an earlier
// public invocation. Date changes preserve the route. Departure and return
// requests must be grounded in a complete public two-stop query.
func ParsePublicFollowUp(base Invocation, text string) (Invocation, bool) {
	base, ok := withDescriptor(base)
	if !ok || base.Policy().DataScope != DataScopePublic || base.ID() != CapabilityBus {
		return Invocation{}, false
	}
	compact := followUpText(text)
	switch compact {
	case "反向", "反过来", "返程", "回程", "下一班", "下一班车":
		args := append([]string(nil), base.Args...)
		var stops []int
		for i, arg := range args {
			if knownCampusName(arg) {
				stops = append(stops, i)
			}
		}
		if len(stops) != 2 {
			return Invocation{}, false
		}
		if strings.HasPrefix(compact, "下一班") {
			if !nextBusRequested(args) {
				args = append([]string{"下一班"}, args...)
			}
		} else {
			i, j := stops[0], stops[1]
			args[i], args[j] = args[j], args[i]
		}
		return publicTripReply(args)
	}
	selectors := busScheduleSelectorRE
	if nextBusRequested(base.Args) {
		selectors = nextBusScheduleSelectorRE
	}
	matches := selectors.FindAllString(compact, -1)
	if len(matches) == 0 {
		return Invocation{}, false
	}
	remainder := selectors.ReplaceAllString(compact, "")
	remainder = strings.NewReplacer("和", "", "、", "", "，", "", ",", "").Replace(remainder)
	if remainder != "" {
		return Invocation{}, false
	}
	args := make([]string, 0, len(base.Args)+len(matches))
	for _, arg := range base.Args {
		if !selectors.MatchString(strings.ToLower(strings.TrimSpace(arg))) {
			args = append(args, arg)
		}
	}
	args = append(args, matches...)
	return publicTripReply(args)
}

func publicTripReply(args []string) (Invocation, bool) {
	invocation, ok := NewInvocation(CapabilityBus, args)
	if !ok || invocation.Policy().DataScope != DataScopePublic || invocation.Policy().Effect != EffectRead {
		return Invocation{}, false
	}
	invocation.NaturalRoute = "bus_follow_up"
	return invocation, true
}

func containsBusKeyword(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "校车") || strings.Contains(lower, "班车") {
		return true
	}
	return textutil.IndexASCIIToken(lower, "xc") >= 0 || textutil.IndexASCIIToken(lower, "bus") >= 0
}

var cqCodeRE = regexp.MustCompile(`(?i)\[CQ:[^\]]+\]`)

var (
	busDateSelectorRE     = regexp.MustCompile(`^(?:[0-9]{4}[-/.][0-9]{1,2}[-/.][0-9]{1,2}|(?:[0-9]{4}年)?[0-9]{1,2}月[0-9]{1,2}[日号])$`)
	busScheduleSelectorRE = regexp.MustCompile(`(?i)(?:[0-9]{4}[-/.][0-9]{1,2}[-/.][0-9]{1,2}|(?:[0-9]{4}年)?[0-9]{1,2}月[0-9]{1,2}[日号]|周一(?:到|至|[-－—–~～])周五|星期一(?:到|至|[-－—–~～])星期五|礼拜一(?:到|至|[-－—–~～])礼拜五|周[一二三四五六日天]|星期[一二三四五六日天]|礼拜[一二三四五六日天]|工作日|周中|平日|周末|weekday|weekend|saturday|sunday|今天|明天|后天|today|tomorrow)`)
)

func stripCQCodes(text string) string {
	return strings.TrimSpace(cqCodeRE.ReplaceAllString(text, " "))
}

func busArgsFromText(text string) []string {
	type match struct {
		index int
		value string
	}
	matches := make([]match, 0, 3)
	seen := map[string]bool{}
	lookupText := strings.ToLower(text)
	// Long aliases come first, so 高新南门 does not also add 高新 or 南.
	taken := make([]bool, len(lookupText))
	for _, alias := range campusAliases() {
		for _, index := range campusAliasIndices(lookupText, alias) {
			if taken[index] {
				continue
			}
			for i := index; i < index+len(alias); i++ {
				taken[i] = true
			}
			campus := campusName(alias)
			seenKey := campus + "\x00" + strconv.Itoa(index)
			if campus != "" && !seen[seenKey] {
				matches = append(matches, match{index: index, value: campus})
				seen[seenKey] = true
			}
		}
	}
	for _, indices := range busScheduleSelectorRE.FindAllStringIndex(lookupText, -1) {
		value := text[indices[0]:indices[1]]
		seenKey := value + "\x00" + strconv.Itoa(indices[0])
		if !seen[seenKey] {
			matches = append(matches, match{index: indices[0], value: value})
			seen[seenKey] = true
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		return matches[i].index < matches[j].index
	})
	args := make([]string, 0, 3)
	for _, match := range matches {
		args = append(args, match.value)
	}
	campuses := busCampusesFromArgs(args)
	if len(campuses) == 1 {
		for _, match := range matches {
			if knownCampusName(match.value) && hasDestinationMarkerBefore(lookupText, match.index) {
				args = append([]string{"到"}, args...)
				break
			}
		}
	}
	if len(campuses) == 2 && strings.Contains(text, "下一班") {
		args = args[:0]
		for _, match := range matches {
			if knownCampusName(match.value) {
				if direction := nextBusDirectionBefore(lookupText[:match.index]); direction != "" {
					args = append(args, direction)
				}
			}
			args = append(args, match.value)
		}
	}
	return args
}

func nextBusDirectionBefore(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	switch {
	case strings.HasSuffix(prefix, "从"):
		return "from"
	case strings.HasSuffix(prefix, "到"), strings.HasSuffix(prefix, "往"), strings.HasSuffix(prefix, "去"), strings.HasSuffix(prefix, "至"):
		return "to"
	}
	words := strings.Fields(prefix)
	if len(words) > 0 {
		switch last := words[len(words)-1]; last {
		case "from", "to":
			return last
		}
	}
	return ""
}

func campusAliasIndices(text, alias string) []int {
	indices := []int{}
	offset := 0
	for {
		index := campusAliasIndex(text[offset:], alias)
		if index < 0 {
			return indices
		}
		absolute := offset + index
		indices = append(indices, absolute)
		offset = absolute + len(alias)
		if offset >= len(text) {
			return indices
		}
	}
}

func hasDestinationMarkerBefore(text string, index int) bool {
	if index <= 0 || index > len(text) {
		return false
	}
	before := strings.TrimSpace(text[:index])
	if strings.HasSuffix(before, "从") || textutil.IndexASCIIToken(before, "from") >= 0 {
		return false
	}
	if strings.HasSuffix(before, "到") {
		return true
	}
	fields := strings.Fields(before)
	return len(fields) > 0 && fields[len(fields)-1] == "to"
}

func campusAliasIndex(text, alias string) int {
	alias = strings.ToLower(alias)
	for i := 0; i < len(alias); i++ {
		if alias[i] > 127 {
			if utf8.RuneCountInString(alias) == 1 {
				return singleChineseCampusAliasIndex(text, alias)
			}
			return strings.Index(text, alias)
		}
	}
	return textutil.IndexASCIIToken(text, alias)
}

func singleChineseCampusAliasIndex(text, alias string) int {
	index := strings.Index(text, alias)
	for index >= 0 {
		if singleChineseCampusAliasAt(text, index, len(alias)) {
			return index
		}
		next := strings.Index(text[index+len(alias):], alias)
		if next < 0 {
			return -1
		}
		index += len(alias) + next
	}
	return -1
}

func singleChineseCampusAliasAt(text string, index, length int) bool {
	before := text[:index]
	after := text[index+length:]
	if strings.HasSuffix(before, "从") || strings.HasSuffix(before, "到") || strings.HasSuffix(before, "去") || strings.HasSuffix(before, "往") {
		return true
	}
	if strings.HasPrefix(after, "到") || strings.HasPrefix(after, "去") || strings.HasPrefix(after, "往") {
		return true
	}
	return chineseCampusAliasBoundaryBefore(before) && chineseCampusAliasBoundaryAfter(after)
}

func chineseCampusAliasBoundaryBefore(text string) bool {
	if text == "" {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text)
	return isChineseCampusAliasBoundaryRune(r)
}

func chineseCampusAliasBoundaryAfter(text string) bool {
	if text == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text)
	return isChineseCampusAliasBoundaryRune(r)
}

func isChineseCampusAliasBoundaryRune(r rune) bool {
	return !unicode.Is(unicode.Han, r) && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func (h Handler) busResponse(ctx context.Context, ident store.Identity, args []string) Response {
	return h.busResponseAt(ctx, ident, args, time.Now())
}

// busExecutor keeps successful schedule results image-only while retaining the
// complete structured result for the model-facing capability outcome.
func busExecutor(h Handler, ctx context.Context, ident store.Identity, inv Invocation) CapabilityOutcome {
	if h.execution == nil {
		h.execution = &capabilityExecutionState{}
	}
	return outcomeFromResponse(h, h.busResponse(ctx, ident, inv.Args))
}

// busNetworkForModel drops the full timetable from the network payload handed
// to the model. The model answers from items, which is the already-filtered
// view of the very same trips, so shipping both sent the same data twice. On a
// real query trips was 91,086 of the network's 98,268 characters, and the whole
// result is persisted verbatim into conversation history, where a single bus
// query then consumed most of the compaction budget by itself. Routes, campuses
// and version metadata stay: they are small and give the model the vocabulary
// it needs to follow up.
func busNetworkForModel(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	slim := make(map[string]any, len(data))
	for key, value := range data {
		if key == "trips" {
			continue
		}
		slim[key] = value
	}
	return slim
}

func (h Handler) busResponseAt(ctx context.Context, ident store.Identity, args []string, now time.Time) Response {
	if busPreferenceArgs(args) {
		return Response{Text: h.busPreferences(ctx, ident, args), Kind: "bus"}
	}
	routeArgs, options := busQueryArgs(args, now)
	if options.Next && options.ExplicitRoute && options.QueryError == "" {
		route, _ := parseNextBusRoute(routeArgs) // Already validated by busQueryArgs.
		if from, to, ok := h.indexedNextBusStops(ctx, route); ok {
			reply := h.nextBusDepartureResponse(ctx, route, from, to, nextBusQueryTime(options, now))
			// Keep the timetable context for a failed departure lookup. A
			// complete reply already carries its own route and departure data.
			if reply.Data == nil && ctx.Err() == nil {
				if data, err := h.Life.Bus(ctx); err == nil {
					h.markBusNetwork(busNetworkForModel(data))
				}
			}
			return reply
		}
		if err := ctx.Err(); err != nil {
			return Response{Text: h.commandError("校车查不到：", err), Kind: "bus"}
		}
	}
	selections := options.Schedules
	if len(selections) == 0 {
		selections = []busScheduleSelection{{}}
	}
	var data map[string]any
	var err error
	if options.Next || options.QueryError != "" {
		data, err = h.Life.Bus(ctx)
	} else {
		data, err = h.Life.BusOn(ctx, selectionDate(selections[0], now))
	}
	if err != nil {
		return Response{Text: h.commandError("校车查不到：", err), Kind: "bus"}
	}
	network := busNetworkForModel(data)
	h.markBusNetwork(network)
	if options.QueryError != "" {
		return Response{Text: h.invalidInput(options.QueryError), Kind: "bus"}
	}
	// Public timetable queries do not need an account lookup. Only a private
	// request for a saved route should access the user's preferences.
	if options.UsePreferredRoute && !options.ExplicitRoute {
		var message string
		routeArgs, message = h.preferredBusRoute(ctx, ident, data)
		if message != "" {
			return Response{Text: message, Kind: "bus"}
		}
		options.ExplicitRoute = true
	}
	if options.Next {
		return h.nextBusResponse(ctx, data, routeArgs, nextBusQueryTime(options, now))
	}
	if options.ExplicitRoute {
		routeArgs = busCampusesFromArgs(routeArgs)
	} else {
		routeArgs = nil
	}
	// A card always includes the complete timetable in both directions.
	options.ShowDeparted = true
	options.After = false
	options.BidirectionalRoute = options.ExplicitRoute

	query := parseBusRouteArgs(routeArgs)
	schedule := responses.BusSchedule{From: query.From, To: query.To}
	if len(selections) == 1 {
		selection := selections[0]
		switch {
		case !selection.Date.IsZero():
			schedule.ServiceDate = selection.Date.Format(time.DateOnly)
		case selection.ServiceDay == "":
			schedule.ServiceDate = now.In(lifedata.ChinaLocation()).Format(time.DateOnly)
		}
	}
	sections := make([]busImageSection, 0, len(selections))
	for index, selection := range selections {
		// Older servers return one recurring table. A calendar response is
		// specific to one date, including each half of a weekend.
		current := data
		if index > 0 && data["service"] != nil {
			current, err = h.Life.BusOn(ctx, selectionDate(selection, now))
			if err != nil {
				return Response{Text: h.commandError("校车查不到：", err), Kind: "bus"}
			}
			if current["service"] == nil {
				return Response{Text: h.failed("时刻表正在更新，请稍后再查。"), Kind: "bus"}
			}
		}
		selectionOptions := options
		if selection.Date.IsZero() && selection.ServiceDay == "" {
			selectionOptions.Schedules = nil
		} else {
			selectionOptions.Schedules = []busScheduleSelection{selection}
		}
		items := busItemsForOptions(current, routeArgs, now, selectionOptions)
		markNextBusItem(items, schedule, now)
		sections = append(sections, busCalendarSection(current, items, selection, query))
	}
	resultData := map[string]any{
		"operation":     "bus",
		"network":       network,
		"route":         routeArgs,
		"schedule":      options.Schedules,
		"show_departed": options.ShowDeparted,
	}
	// Conversation history stores the full result. Include each trip once,
	// keeping date boundaries when the user compares several schedules.
	if len(sections) == 1 {
		setBusItemsData(resultData, sections[0].Items)
		if sections[0].EmptyMessage != "" {
			resultData["status"] = sections[0].EmptyMessage
		}
	} else {
		resultData["sections"] = busImageSectionsData(sections, selections)
	}
	h.markData(resultData)
	return Response{Kind: "bus", Data: resultData, Image: busImageForSections(sections, schedule)}
}

func (h Handler) markBusNetwork(network map[string]any) {
	h.markData(map[string]any{"operation": "bus", "network": network})
}

func busItemsForOptions(data map[string]any, routeArgs []string, now time.Time, options busQueryOptions) []busItem {
	if options.ExplicitRoute {
		return nextBusItemsWithOptions(data, routeArgs, now, options)
	}
	return nextBusItemsByRouteLimitWithOptions(data, routeArgs, now, options, 0)
}

type busImageSection struct {
	Label        string
	Items        []busItem
	EmptyMessage string
	Service      map[string]any
}

func busScheduleLabel(selection busScheduleSelection) string {
	if label := selection.label(); label != "" {
		return label
	}
	switch selection.ServiceDay {
	case "weekday":
		return "工作日"
	case "saturday":
		return "周六"
	case "sunday":
		return "周日"
	default:
		return ""
	}
}

// A service notice often applies to dozens of departures. Keep it once per
// date in model input and conversation history, without changing the card.
func setBusItemsData(result map[string]any, items []busItem) {
	ids := make(map[string]string)
	notices := make(map[string]map[string]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		stops := make([]map[string]string, 0, len(item.Stops))
		for _, stop := range item.Stops {
			entry := map[string]string{"name": stop.Name, "time": stop.Time}
			if stop.Estimate != nil {
				entry["estimated_time"] = busTime("", stop.Estimate.Minutes)
			}
			stops = append(stops, entry)
		}
		row := map[string]any{
			"route_id":          item.RouteID,
			"route":             item.Route,
			"departure_campus":  item.DepartureCampus,
			"arrival_campus":    item.ArrivalCampus,
			"departure_minutes": item.DepartureMinutes,
			"departure_time":    item.DepartureTime,
			"arrival_time":      item.Arrival,
			"stops":             stops,
			"highlight":         item.Highlight,
		}
		if item.Info != nil {
			encoded, err := json.Marshal(item.Info)
			if err != nil {
				row["service_info"] = item.Info
			} else {
				key := string(encoded)
				id := ids[key]
				if id == "" {
					id = strconv.Itoa(len(ids) + 1)
					ids[key] = id
					notices[id] = item.Info
				}
				row["service_info_id"] = id
			}
		}
		if item.BoardingTime != "" {
			row["boarding_time"] = item.BoardingTime
			if item.BoardingEstimated {
				row["boarding_estimated"] = true
			}
		}
		out = append(out, row)
	}
	result["items"] = out
	if len(notices) > 0 {
		result["service_info_by_id"] = notices
	}
}

func busImageSectionsData(sections []busImageSection, selections []busScheduleSelection) []map[string]any {
	out := make([]map[string]any, 0, len(sections))
	for i, section := range sections {
		var selection any
		if i < len(selections) {
			selection = selections[i]
		}
		row := map[string]any{"label": section.Label, "schedule": selection}
		setBusItemsData(row, section.Items)
		if section.Service != nil {
			row["service"] = section.Service
		}
		if section.EmptyMessage != "" {
			row["status"] = section.EmptyMessage
		}
		out = append(out, row)
	}
	return out
}

func busImageForSections(sections []busImageSection, schedule responses.BusSchedule) *responses.Image {
	if len(sections) == 0 {
		return nil
	}

	title := "校车"
	if len(sections) == 1 && sections[0].Label != "" {
		title += " · " + sections[0].Label
	}
	if schedule.From != "" && schedule.To != "" {
		title += " · " + schedule.From + " → " + schedule.To
	}
	var tables []string
	query := busRouteQuery{From: schedule.From, To: schedule.To}
	for _, section := range sections {
		if len(sections) == 1 {
			section.Label = "" // Already shown in the card title.
		}
		day := busImageTables(section, query)
		if len(tables) > 0 && len(day) > 1 {
			// A preceding date can end with a single route or a status.
			// Two dates with one table each can still share a row.
			schedule.SectionStarts = append(schedule.SectionStarts, len(tables))
		}
		tables = append(tables, day...)
	}
	richText := "# " + title + "\n\n" + strings.Join(tables, "\n\n")
	image := responses.NewRichTextImage("bus", richText, richText)
	image.Bus = &schedule
	return image
}

// Dates and endpoints together can split a campus name across lines.
// In comparisons the column headers already show the ordered stops.
func (s busImageSection) directionLabel(direction, from, to string) string {
	if s.Label != "" {
		return s.Label + " · " + direction
	}
	return direction + " · " + from + " → " + to
}

type busRouteTable struct {
	items   []busItem
	stops   []string
	reverse bool
}

// Match whole routes within one service date. Reserve exact reversals first,
// so a direct service cannot take the return of a route via another campus.
func pairBusRouteTables(tables []busRouteTable, directional bool) []busRouteTable {
	ordered := make([]busRouteTable, 0, len(tables))
	used := make([]bool, len(tables))
	pair := func(matches func(a, b []string) bool) {
		for i, left := range tables {
			if used[i] || left.reverse {
				continue
			}
			for j, right := range tables {
				if i == j || used[j] || directional && !right.reverse || !matches(left.stops, right.stops) {
					continue
				}
				ordered = append(ordered, left, right)
				used[i], used[j] = true, true
				break
			}
		}
	}
	pair(func(a, b []string) bool {
		if len(a) < 2 || len(a) != len(b) {
			return false
		}
		for i, stop := range a {
			if stop != b[len(b)-1-i] {
				return false
			}
		}
		return true
	})
	pair(func(a, b []string) bool {
		return len(a) >= 2 && len(b) >= 2 && a[0] == b[len(b)-1] && a[len(a)-1] == b[0]
	})
	if directional {
		// Different routes may still serve the requested segment both ways.
		pair(func(_, _ []string) bool { return true })
	}
	for i, table := range tables {
		if !used[i] {
			ordered = append(ordered, table)
		}
	}
	return ordered
}

func busImageTables(section busImageSection, query busRouteQuery) []string {
	if len(section.Items) == 0 {
		var lines []string
		if section.Label != "" {
			lines = append(lines, "## "+section.Label, "")
		}
		message := section.EmptyMessage
		if message == "" {
			message = "没有查到校车。"
		}
		lines = append(lines, "| 状态 |", "| --- |", markdownRichTableRow([]string{message}))
		return []string{strings.Join(lines, "\n")}
	}

	directional := query.From != "" && query.To != ""
	var routes []busRouteTable
	var hasForward, hasReverse bool
	for _, group := range busImageItemGroups(section.Items) {
		stops := busTableStops(group)
		if len(stops) == 0 {
			continue
		}
		reverse := directional && !routeMatches(stops, query.From, query.To)
		hasReverse = hasReverse || reverse
		hasForward = hasForward || !reverse
		routes = append(routes, busRouteTable{items: group, stops: stops, reverse: reverse})
	}
	tables := make([]string, 0, len(routes))
	for _, route := range pairBusRouteTables(routes, directional) {
		group, stops := route.items, route.stops
		lines := make([]string, 0, len(group)+4)
		label := section.Label
		if hasReverse {
			switch {
			case !hasForward:
				label = section.directionLabel("仅有反向班次", query.To, query.From)
			case route.reverse:
				label = section.directionLabel("返程", query.To, query.From)
			default:
				label = section.directionLabel("去程", query.From, query.To)
			}
		}
		label = busGroupLabel(label, group)
		if label != "" {
			lines = append(lines, "## "+label, "")
		}
		headers := append([]string(nil), stops...)
		if directional {
			for i, stop := range headers {
				if stop == query.From || stop == query.To {
					headers[i] = "**" + stop + "**"
				}
			}
		}
		lines = append(lines,
			markdownRichTableRow(headers),
			markdownRichTableRow(repeatString("---", len(stops))),
		)
		for _, item := range group {
			times := busStopTimes(item)
			cells := make([]string, 0, len(stops)+1)
			for _, stop := range stops {
				cells = append(cells, times[stop])
			}
			if item.Highlight {
				cells = append(cells, "✨")
			}
			lines = append(lines, markdownRichTableRow(cells))
		}
		tables = append(tables, strings.Join(lines, "\n"))
	}
	return tables
}

func busImageItemGroups(items []busItem) [][]busItem {
	sorted := sortedBusItemsByRouteGroup(items)
	groups := make([][]busItem, 0)
	for _, item := range sorted {
		if len(groups) == 0 || busRouteKey(item) != busRouteKey(groups[len(groups)-1][0]) {
			groups = append(groups, []busItem{item})
			continue
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], item)
	}
	return groups
}

func repeatString(value string, count int) []string {
	if count <= 0 {
		return nil
	}
	out := make([]string, count)
	for i := range out {
		out[i] = value
	}
	return out
}

func (h Handler) busPreferenceReadError(err error) string {
	if h.execution != nil && h.execution.effect != EffectRead && !requiresAuthorization(err) {
		return h.failed("未能读取完整的校车偏好，本次没有保存。请稍后发「校车 偏好」核对。")
	}
	return h.commandError("校车偏好查不到：", err)
}

func (h Handler) busPreferences(ctx context.Context, ident store.Identity, args []string) string {
	if store.IsSharedConversation(ident) {
		return h.forbidden("群聊只能查校车；偏好请私聊设置。")
	}
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return h.loginFailure(authErr)
	}
	if h.Store == nil {
		return h.failed("存储未配置。")
	}
	busSettings, err := h.Store.BusSettings(ctx, ident)
	if err != nil {
		return h.failed("未能读取南区显示设置。请稍后发「校车 偏好」核对。")
	}
	data, err := h.Life.Bus(ctx)
	if err != nil {
		return h.busPreferenceReadError(err)
	}
	preferences, token, err := auth.WithRefreshToken(ctx, h.Auth, ident, token, func(token string) (life.BusPreferences, error) {
		return h.Life.BusPreferences(ctx, token)
	})
	if err != nil {
		return h.busPreferenceReadError(err)
	}
	previousShowSouth := busSettings.ShowSouthCampus
	if showSouth, ok := parseBusShowSouth(args); ok {
		busSettings.ShowSouthCampus = showSouth
		args = removeBusShowSouthArgs(args)
		args = removeBusPreferenceCommandArgs(args)
	}
	update, shouldSave, message := parseBusPreferenceUpdate(data, args, preferences)
	if message != "" {
		return h.invalidInput(message)
	}
	shouldSaveBusSettings := busSettings.ShowSouthCampus != previousShowSouth
	if !shouldSave && !shouldSaveBusSettings {
		h.markData(map[string]any{
			"operation":   "preferences",
			"network":     busNetworkForModel(data),
			"preferences": preferences,
			"settings":    busSettings,
		})
		return formatBusPreferences(data, preferences, busSettings, "校车偏好：")
	}
	if shouldSave {
		preferences, err = h.Life.SetBusPreferences(ctx, token, update)
		if errors.Is(err, life.ErrUnconfirmedBusWrite) || mutationResultUnknown(err) {
			return h.unconfirmedChange("校车 偏好")
		}
		// The command host resumes auth-required requests after login. A write
		// derived from one account's preferences must not resume on another.
		var rejected life.HTTPError
		if errors.As(err, &rejected) && (rejected.StatusCode == http.StatusUnauthorized || rejected.StatusCode == http.StatusConflict) {
			return h.failed("本次校车偏好没有保存。请先发「校车 偏好」核对当前账号，按提示重新登录。")
		}
		if err != nil {
			return h.commandError("校车偏好保存失败：", err)
		}
	}
	if shouldSaveBusSettings {
		if err := h.Store.SaveBusSettings(ctx, busSettings); err != nil {
			return h.commandError("校车偏好保存失败：", err)
		}
	}
	h.markData(map[string]any{
		"operation":   "preferences",
		"network":     busNetworkForModel(data),
		"preferences": preferences,
		"settings":    busSettings,
	})
	return formatBusPreferences(data, preferences, busSettings, "已更新校车偏好：")
}

func (h Handler) preferredBusRoute(ctx context.Context, ident store.Identity, data map[string]any) ([]string, string) {
	if store.IsSharedConversation(ident) {
		return nil, h.forbidden("请私聊查询已保存的校车路线。")
	}
	token, authErr := h.accessToken(ctx, ident)
	if authErr != nil {
		return nil, h.loginFailure(authErr)
	}
	preferences, err := auth.WithRefresh(ctx, h.Auth, ident, token, func(token string) (life.BusPreferences, error) {
		return h.Life.BusPreferences(ctx, token)
	})
	if err != nil {
		return nil, h.commandError("校车偏好查不到：", err)
	}
	if preferences.PreferredOriginCampusID != nil && preferences.PreferredDestinationCampusID != nil {
		from, foundFrom := campusNameByID(data, *preferences.PreferredOriginCampusID)
		to, foundTo := campusNameByID(data, *preferences.PreferredDestinationCampusID)
		if foundFrom && foundTo && from != to {
			return []string{from, to}, ""
		}
	}
	return nil, h.notFound("没有可用的校车偏好路线。可先发送「校车 设置 东区 西区」。")
}

func joinedBusPreferenceRead(key string) bool {
	switch key {
	case "校车偏好", "校车默认", "车偏好", "车默认", "xc偏好", "xc默认", "buspref", "busprefs", "buspreference", "buspreferences":
		return true
	default:
		return false
	}
}

func busPreferenceArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	first := normToken(args[0])
	switch first {
	case "preference", "preferences", "pref", "prefs", "偏好", "默认", "设置", "set", "已发车", "已出发", "show-departed", "departed", "南区校车", "show-south", "south-campus":
		return true
	default:
		return joinedBusPreferenceRead(first) || first == "南区" && len(args) > 1 && busBoolArg(args[1])
	}
}

func isPreferredBusRoute(arg string) bool {
	switch normToken(arg) {
	case "preferred", "preference-route", "pref-route", "我的路线", "偏好路线", "默认路线":
		return true
	}
	return false
}

func busQueryArgs(args []string, now time.Time) ([]string, busQueryOptions) {
	queryArgs := make([]string, 0, len(args))
	options := busQueryOptions{Next: nextBusRequested(args)}
	selections := make([]busScheduleSelection, 0, 2)
	for _, arg := range args {
		parsed, recognized, err := parseBusScheduleSelectors(arg, now)
		if !recognized {
			queryArgs = append(queryArgs, arg)
			continue
		}
		if err != "" {
			options.QueryError = err
			continue
		}
		selections = append(selections, parsed...)
	}
	selections = deduplicateBusScheduleSelections(selections)
	if len(selections) > 1 {
		if !isSaturdaySundaySelections(selections) {
			options.QueryError = "一次只能查询一个日期；周六和周日可以一起查询。"
		} else if aligned, ok := alignRelativeSaturdaySundaySelections(selections, now); ok {
			selections = aligned
		} else {
			options.QueryError = "一起查询的周六和周日必须属于同一个周末。"
		}
	}
	if len(selections) > 0 {
		options.Schedules = selections
		options.ShowDeparted = true
	}

	out := make([]string, 0, len(queryArgs))
	for i := 0; i < len(queryArgs); i++ {
		if isPreferredBusRoute(queryArgs[i]) {
			options.UsePreferredRoute = true
			continue
		}
		switch normToken(queryArgs[i]) {
		case "query", "查询", "next", "下一班":
			continue
		case "all", "al", "全部", "所有":
			options.ShowAll = true
			continue
		case "after", "之后", "以后":
			baseTime := now
			if len(options.Schedules) > 0 && !options.Schedules[0].Date.IsZero() {
				baseTime = options.Schedules[0].Date
			}
			if i+1 < len(queryArgs) {
				if after, ok := parseBusAfterTime(queryArgs[i+1], baseTime); ok {
					options.Now = after
					options.After = true
					i++
					continue
				}
				if i+2 < len(queryArgs) {
					if after, ok := parseBusAfterTime(queryArgs[i+1]+" "+queryArgs[i+2], baseTime); ok {
						options.Now = after
						options.After = true
						i += 2
						continue
					}
				}
			}
		case "show-departed", "departed", "已发车", "已出发":
			if i+1 < len(queryArgs) {
				if value, ok := parseBusBool(queryArgs[i+1]); ok {
					options.ShowDeparted = value
					i++
					continue
				}
			}
			options.ShowDeparted = true
			continue
		}
		out = append(out, queryArgs[i])
	}
	if options.After && len(options.Schedules) > 1 {
		options.QueryError = "一次只能为一个日期指定“之后”时间。"
	}
	if options.Next && options.QueryError == "" {
		options.QueryError = nextBusArgsError(out, options)
	}
	options.ExplicitRoute = len(busCampusesFromArgs(out)) >= 2
	return out, options
}

func nextBusRequested(args []string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		token := normToken(arg)
		return token == "next" || token == "下一班"
	})
}

type busScheduleSelection struct {
	ServiceDay      string
	Date            time.Time
	RelativeWeekday bool
}

func (s busScheduleSelection) label() string {
	if s.Date.IsZero() {
		return ""
	}
	weekdays := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	return s.Date.Format("2006-01-02") + "（" + weekdays[s.Date.Weekday()] + "）"
}

func parseBusScheduleSelectors(value string, now time.Time) ([]busScheduleSelection, bool, string) {
	switch normToken(value) {
	case "周末", "weekend":
		saturday := nextBusWeekdayDate(now, time.Saturday)
		return []busScheduleSelection{
			newBusScheduleSelection(saturday),
			newBusScheduleSelection(saturday.AddDate(0, 0, 1)),
		}, true, ""
	}
	selection, recognized, err := parseBusScheduleSelector(value, now)
	if !recognized || err != "" {
		return nil, recognized, err
	}
	return []busScheduleSelection{selection}, true, ""
}

func parseBusScheduleSelector(value string, now time.Time) (busScheduleSelection, bool, string) {
	value = normToken(value)
	loc := lifedata.ChinaLocation()
	now = now.In(loc)
	if weekday, ok := nextBusWorkday(value); ok {
		return newBusScheduleSelection(nextBusWeekdayDate(now, weekday)), true, ""
	}
	switch value {
	case "今天", "today":
		date := dateAtMidnight(now)
		return newBusScheduleSelection(date), true, ""
	case "明天", "tomorrow":
		date := dateAtMidnight(now).AddDate(0, 0, 1)
		return newBusScheduleSelection(date), true, ""
	case "后天":
		date := dateAtMidnight(now).AddDate(0, 0, 2)
		return newBusScheduleSelection(date), true, ""
	case "周六", "星期六", "礼拜六", "saturday":
		selection := newBusScheduleSelection(nextBusWeekdayDate(now, time.Saturday))
		selection.RelativeWeekday = true
		return selection, true, ""
	case "周日", "周天", "星期日", "星期天", "礼拜日", "礼拜天", "sunday":
		selection := newBusScheduleSelection(nextBusWeekdayDate(now, time.Sunday))
		selection.RelativeWeekday = true
		return selection, true, ""
	case "周一-周五", "周一－周五", "周一—周五", "周一–周五", "周一~周五", "周一～周五", "周一到周五", "周一至周五",
		"星期一-星期五", "星期一－星期五", "星期一—星期五", "星期一–星期五", "星期一~星期五", "星期一～星期五", "星期一到星期五", "星期一至星期五",
		"礼拜一-礼拜五", "礼拜一－礼拜五", "礼拜一—礼拜五", "礼拜一–礼拜五", "礼拜一~礼拜五", "礼拜一～礼拜五", "礼拜一到礼拜五", "礼拜一至礼拜五",
		"工作日", "周中", "平日", "weekday":
		return busScheduleSelection{ServiceDay: "weekday"}, true, ""
	}

	if busDateSelectorRE.MatchString(value) {
		date, ok := parseScheduleDateToken(value, now)
		if !ok {
			return busScheduleSelection{}, true, "校车查询日期不存在。"
		}
		return newBusScheduleSelection(date), true, ""
	}
	return busScheduleSelection{}, false, ""
}

func newBusScheduleSelection(date time.Time) busScheduleSelection {
	date = dateAtMidnight(date)
	return busScheduleSelection{
		ServiceDay: busServiceDay(date),
		Date:       date,
	}
}

func nextBusWeekdayDate(now time.Time, weekday time.Weekday) time.Time {
	today := dateAtMidnight(now)
	days := (int(weekday) - int(today.Weekday()) + 7) % 7
	return today.AddDate(0, 0, days)
}

func deduplicateBusScheduleSelections(selections []busScheduleSelection) []busScheduleSelection {
	out := make([]busScheduleSelection, 0, len(selections))
	seen := make(map[string]bool, len(selections))
	for _, selection := range selections {
		key := selection.ServiceDay + "\x00" + selection.Date.Format("2006-01-02")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, selection)
	}
	return out
}

func isSaturdaySundaySelections(selections []busScheduleSelection) bool {
	if len(selections) != 2 {
		return false
	}
	return (selections[0].ServiceDay == "saturday" && selections[1].ServiceDay == "sunday") ||
		(selections[0].ServiceDay == "sunday" && selections[1].ServiceDay == "saturday")
}

func alignRelativeSaturdaySundaySelections(selections []busScheduleSelection, now time.Time) ([]busScheduleSelection, bool) {
	var saturday, sunday busScheduleSelection
	for _, selection := range selections {
		if selection.ServiceDay == "saturday" {
			saturday = selection
		} else {
			sunday = selection
		}
	}
	if !saturday.Date.IsZero() && !sunday.Date.IsZero() && sameCalendarDate(saturday.Date.AddDate(0, 0, 1), sunday.Date) {
		return selections, true
	}
	if saturday.RelativeWeekday && sunday.RelativeWeekday {
		saturday = newBusScheduleSelection(nextBusWeekdayDate(now, time.Saturday))
		sunday = newBusScheduleSelection(saturday.Date.AddDate(0, 0, 1))
		saturday.RelativeWeekday = true
		sunday.RelativeWeekday = true
	} else {
		return nil, false
	}
	if selections[0].ServiceDay == "sunday" {
		return []busScheduleSelection{sunday, saturday}, true
	}
	return []busScheduleSelection{saturday, sunday}, true
}

func busServiceDay(date time.Time) string {
	switch date.In(lifedata.ChinaLocation()).Weekday() {
	case time.Saturday:
		return "saturday"
	case time.Sunday:
		return "sunday"
	default:
		return "weekday"
	}
}

func dateAtMidnight(value time.Time) time.Time {
	value = value.In(lifedata.ChinaLocation())
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, value.Location())
}

func sameCalendarDate(left, right time.Time) bool {
	left = left.In(lifedata.ChinaLocation())
	right = right.In(lifedata.ChinaLocation())
	return left.Year() == right.Year() && left.YearDay() == right.YearDay()
}

func parseBusAfterTime(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	loc := lifedata.ChinaLocation()
	now = now.In(loc)
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.In(loc), true
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "15:04"} {
		parsed, err := time.ParseInLocation(layout, value, loc)
		if err != nil {
			continue
		}
		if layout == "15:04" {
			return time.Date(now.Year(), now.Month(), now.Day(), parsed.Hour(), parsed.Minute(), 0, 0, loc), true
		}
		return parsed, true
	}
	return time.Time{}, false
}

func parseBusPreferenceUpdate(data map[string]any, args []string, current life.BusPreferences) (life.BusPreferences, bool, string) {
	args = copyArgs(args)
	if len(args) == 0 {
		return current, false, ""
	}
	switch normToken(args[0]) {
	case "preference", "preferences", "pref", "prefs", "偏好", "默认":
		args = args[1:]
	case "set", "设置":
		args = args[1:]
		if len(args) == 0 {
			return current, false, "想设置哪条路线？例如：校车 设置 东区 西区"
		}
	}
	if len(args) == 0 {
		return current, false, ""
	}
	next := current
	if showDeparted, ok := parseBusShowDeparted(args); ok {
		next.ShowDepartedTrips = showDeparted
		args = removeBusShowDepartedArgs(args)
	}
	campuses := busCampusesFromArgs(args)
	switch len(campuses) {
	case 0:
		return next, true, ""
	case 1:
		return current, false, "路线需要出发和到达校区。例如：校车 设置 东区 西区"
	default:
		fromID, ok := campusIDByName(data, campuses[0])
		if !ok {
			return current, false, "没找到出发校区：" + campuses[0]
		}
		toID, ok := campusIDByName(data, campuses[1])
		if !ok {
			return current, false, "没找到到达校区：" + campuses[1]
		}
		next.PreferredOriginCampusID = &fromID
		next.PreferredDestinationCampusID = &toID
		return next, true, ""
	}
}

func formatBusPreferences(data map[string]any, preferences life.BusPreferences, busSettings store.BusSettings, title string) string {
	route := "未设置"
	if preferences.PreferredOriginCampusID != nil && preferences.PreferredDestinationCampusID != nil {
		from, fromOK := campusNameByID(data, *preferences.PreferredOriginCampusID)
		to, toOK := campusNameByID(data, *preferences.PreferredDestinationCampusID)
		if fromOK && toOK {
			route = from + " → " + to
		} else {
			route = fmt.Sprintf("%d → %d", *preferences.PreferredOriginCampusID, *preferences.PreferredDestinationCampusID)
		}
	}
	showDeparted := "不显示"
	if preferences.ShowDepartedTrips {
		showDeparted = "显示"
	}
	showSouth := "不显示"
	if busSettings.ShowSouthCampus {
		showSouth = "显示"
	}
	return strings.Join([]string{
		title,
		"路线：" + route,
		"已发车：" + showDeparted,
		"南区：" + showSouth,
	}, "\n")
}

func parseBusShowDeparted(args []string) (bool, bool) {
	for i, arg := range args {
		switch normToken(arg) {
		case "show-departed", "departed", "已发车", "已出发":
			if i+1 < len(args) {
				if value, ok := parseBusBool(args[i+1]); ok {
					return value, true
				}
			}
			return true, true
		}
		if value, ok := parseBusBool(arg); ok && i > 0 {
			prev := normToken(args[i-1])
			if prev == "show-departed" || prev == "departed" || prev == "已发车" || prev == "已出发" {
				return value, true
			}
		}
	}
	return false, false
}

func parseBusShowSouth(args []string) (bool, bool) {
	for i, arg := range args {
		switch normToken(arg) {
		case "南区", "南区校车", "show-south", "south-campus":
			if i+1 < len(args) {
				if value, ok := parseBusBool(args[i+1]); ok {
					return value, true
				}
			}
		}
	}
	return false, false
}

func parseBusBool(value string) (bool, bool) {
	switch normToken(value) {
	case "on", "true", "1", "yes", "y", "open", "enable", "enabled", "show", "开", "开启", "显示":
		return true, true
	case "off", "false", "0", "no", "n", "close", "disable", "disabled", "hide", "关", "关闭", "不显示", "隐藏":
		return false, true
	default:
		return false, false
	}
}

func busBoolArg(value string) bool {
	_, ok := parseBusBool(value)
	return ok
}

func removeBusShowDepartedArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch normToken(args[i]) {
		case "show-departed", "departed", "已发车", "已出发":
			if i+1 < len(args) {
				if _, ok := parseBusBool(args[i+1]); ok {
					i++
				}
			}
			continue
		default:
			out = append(out, args[i])
		}
	}
	return out
}

func removeBusShowSouthArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch normToken(args[i]) {
		case "南区", "南区校车", "show-south", "south-campus":
			if i+1 < len(args) {
				if _, ok := parseBusBool(args[i+1]); ok {
					i++
					continue
				}
			}
		}
		out = append(out, args[i])
	}
	return out
}

func removeBusPreferenceCommandArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		switch normToken(arg) {
		case "preference", "preferences", "pref", "prefs", "偏好", "默认", "set", "设置":
			continue
		default:
			out = append(out, arg)
		}
	}
	return out
}

func busCampusesFromArgs(args []string) []string {
	campuses := make([]string, 0, 2)
	for _, arg := range args {
		campus := campusName(arg)
		if campus == "" || campus == arg && !knownCampusName(campus) {
			continue
		}
		campuses = append(campuses, campus)
		if len(campuses) >= 2 {
			break
		}
	}
	return campuses
}

func knownCampusName(value string) bool {
	switch campusName(value) {
	case "东区", "西区", "中区", "北区", "南区", "高新区", "高新南门", "国金院", "先研院", "太湖路园区":
		return true
	default:
		return false
	}
}

func campusIDByName(data map[string]any, name string) (int, bool) {
	name = campusName(name)
	for _, campus := range lifedata.MapSlice(data["campuses"]) {
		id, ok := lifedata.IntValue(campus["id"])
		if ok && busCampusMatches(campus, name) {
			return id, true
		}
	}
	return 0, false
}

func busCampusMatches(campus map[string]any, name string) bool {
	for _, key := range []string{"nameCn", "namePrimary", "nameSecondary", "nameEn", "name"} {
		if campusName(lifedata.FirstString(campus, key)) == name {
			return true
		}
	}
	return false
}

func campusNameByID(data map[string]any, id int) (string, bool) {
	for _, campus := range lifedata.MapSlice(data["campuses"]) {
		campusID, ok := lifedata.IntValue(campus["id"])
		if !ok || campusID != id {
			continue
		}
		name := campusName(lifedata.FirstString(campus, "nameCn", "namePrimary", "nameSecondary", "nameEn", "name"))
		return name, name != ""
	}
	return "", false
}

type busItem struct {
	Info              map[string]any
	RouteID           string
	DepartureCampus   string
	ArrivalCampus     string
	Stops             []busStop
	DepartureMinutes  int
	DepartureTime     string
	Arrival           string
	Route             string
	Highlight         bool
	BoardingTime      string
	BoardingEstimated bool
}

type busStop struct {
	Name     string
	Time     string
	Estimate *bus.StopTime
}

func (s busStop) displayTime() string {
	if s.Estimate != nil {
		return responses.BusClockLabel(*s.Estimate)
	}
	return s.Time
}

type busQueryOptions struct {
	ShowDeparted       bool
	Next               bool
	Now                time.Time
	After              bool
	UsePreferredRoute  bool
	ExplicitRoute      bool
	BidirectionalRoute bool
	ShowAll            bool
	Schedules          []busScheduleSelection
	QueryError         string
}

func nextBusItems(data map[string]any, args []string, now time.Time) []busItem {
	return nextBusItemsWithOptions(data, args, now, busQueryOptions{})
}

func nextBusItemsWithOptions(data map[string]any, args []string, now time.Time, options busQueryOptions) []busItem {
	now = effectiveBusNow(now, options)
	from, to := busFilter(args)
	dayType := ""
	if len(options.Schedules) > 0 {
		dayType = options.Schedules[0].ServiceDay
	}
	if dayType == "" {
		dayType = busServiceDay(now)
	}
	nowMinutes := now.Hour()*60 + now.Minute()
	routes := busRouteMap(data["routes"])
	trips := lifedata.MapSlice(data["trips"])
	items := make([]busItem, 0, len(trips))
	for _, trip := range trips {
		if lifedata.FirstString(trip, "dayType") != dayType {
			continue
		}
		departure, ok := lifedata.IntValue(trip["departureMinutes"])
		if !ok {
			continue
		}
		if (!options.ShowDeparted || options.After) && departure < nowMinutes {
			continue
		}
		route := routes[lifedata.FirstString(trip, "routeId")]
		routeStops := route.StopNames
		if len(routeStops) == 0 {
			routeStops = tripStopNames(trip)
		}
		matchesRoute := routeMatches(routeStops, from, to)
		if options.BidirectionalRoute && from != "" && to != "" {
			matchesRoute = matchesRoute || routeMatches(routeStops, to, from)
		}
		if !matchesRoute {
			continue
		}
		routeID := lifedata.FirstString(trip, "routeId")
		stops := busStops(trip, routeStops, busTime(lifedata.FirstString(trip, "departureTime"), departure), lifedata.FirstString(trip, "arrivalTime"))
		info, _ := trip["serviceInfo"].(map[string]any)
		items = append(items, busItem{
			Info:             info,
			RouteID:          routeID,
			DepartureCampus:  firstStop(stops),
			ArrivalCampus:    lastStop(stops),
			Stops:            stops,
			DepartureMinutes: departure,
			DepartureTime:    busTime(lifedata.FirstString(trip, "departureTime"), departure),
			Arrival:          lifedata.FirstString(trip, "arrivalTime"),
			Route:            busRouteLabel(route, routeStops),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].DepartureMinutes < items[j].DepartureMinutes
	})
	return items
}

func effectiveBusNow(now time.Time, options busQueryOptions) time.Time {
	if !options.Now.IsZero() {
		now = options.Now
	} else if len(options.Schedules) > 0 && !options.Schedules[0].Date.IsZero() {
		now = options.Schedules[0].Date
	}
	return now.In(lifedata.ChinaLocation())
}

func markNextBusItem(items []busItem, schedule responses.BusSchedule, now time.Time) {
	minute, live := schedule.LiveMinute(now)
	if !live {
		return
	}
	index := -1
	var best bus.StopTime
	for i, item := range items {
		times := make([]string, len(item.Stops))
		for j, stop := range item.Stops {
			times[j] = stop.displayTime()
		}
		departure, ok := schedule.BoardingTime(busItemStopNames(item), times)
		if ok && departure.Minutes >= minute && (index < 0 || departure.Minutes < best.Minutes) {
			index, best = i, departure
		}
	}
	if index >= 0 {
		items[index].Highlight = true
		items[index].BoardingTime = busTime("", best.Minutes)
		items[index].BoardingEstimated = best.Estimated
	}
}

func nextBusByRoute(data map[string]any, args []string, now time.Time) []busItem {
	return nextBusByRouteWithOptions(data, args, now, busQueryOptions{})
}

func nextBusByRouteWithOptions(data map[string]any, args []string, now time.Time, options busQueryOptions) []busItem {
	return nextBusItemsByRouteLimitWithOptions(data, args, now, options, 1)
}

func nextBusItemsByRouteLimitWithOptions(data map[string]any, args []string, now time.Time, options busQueryOptions, limit int) []busItem {
	items := nextBusItemsWithOptions(data, args, now, options)
	out := items
	if limit > 0 {
		counts := make(map[string]int)
		out = items[:0]
		for _, item := range items {
			key := busRouteKey(item)
			if counts[key] < limit {
				out = append(out, item)
				counts[key]++
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		leftDeparture := busDepartureCampus(out[i])
		rightDeparture := busDepartureCampus(out[j])
		if campusRank(leftDeparture) != campusRank(rightDeparture) {
			return campusRank(leftDeparture) < campusRank(rightDeparture)
		}
		leftKey := busRouteKey(out[i])
		rightKey := busRouteKey(out[j])
		if leftKey != rightKey {
			return leftKey < rightKey
		}
		if out[i].DepartureMinutes == out[j].DepartureMinutes {
			return out[i].Route < out[j].Route
		}
		return out[i].DepartureMinutes < out[j].DepartureMinutes
	})
	return out
}

func busTableStops(items []busItem) []string {
	stops := []string{}
	seen := map[string]bool{}
	for _, item := range items {
		for _, stop := range item.Stops {
			if stop.Name == "" || seen[stop.Name] {
				continue
			}
			stops = append(stops, stop.Name)
			seen[stop.Name] = true
		}
	}
	return stops
}

func busStopTimes(item busItem) map[string]string {
	times := make(map[string]string, len(item.Stops))
	for _, stop := range item.Stops {
		if stop.Name != "" {
			times[stop.Name] = stop.displayTime()
		}
	}
	return times
}

func sortedBusItemsByRouteGroup(items []busItem) []busItem {
	out := append([]busItem(nil), items...)
	sort.SliceStable(out, func(i, j int) bool {
		leftGroup := busRouteGroupRank(out[i])
		rightGroup := busRouteGroupRank(out[j])
		if leftGroup != rightGroup {
			return leftGroup < rightGroup
		}
		leftDeparture := busDepartureCampus(out[i])
		rightDeparture := busDepartureCampus(out[j])
		if campusRank(leftDeparture) != campusRank(rightDeparture) {
			return campusRank(leftDeparture) < campusRank(rightDeparture)
		}
		leftKey := busRouteKey(out[i])
		rightKey := busRouteKey(out[j])
		if leftKey != rightKey {
			return leftKey < rightKey
		}
		if out[i].DepartureMinutes == out[j].DepartureMinutes {
			return out[i].Route < out[j].Route
		}
		return out[i].DepartureMinutes < out[j].DepartureMinutes
	})
	return out
}

func busRouteKey(item busItem) string {
	if item.RouteID != "" {
		return item.RouteID
	}
	if item.Route != "" {
		return item.Route
	}
	return strings.Join(busItemStopNames(item), " → ")
}

func busDepartureCampus(item busItem) string {
	if item.DepartureCampus != "" {
		return item.DepartureCampus
	}
	stops := busItemStopNames(item)
	if len(stops) > 0 {
		return stops[0]
	}
	return ""
}

func busRouteGroupRank(item busItem) int {
	stops := busItemStopNames(item)
	if hasBusStop(stops, "东区") && hasBusStop(stops, "高新区") {
		return 0
	}
	if hasBusStop(stops, "东区") && hasBusStop(stops, "西区") {
		return 1
	}
	if hasBusStop(stops, "高新区") && hasBusStop(stops, "先研院") {
		return 2
	}
	if hasBusStop(stops, "南区") {
		return 3
	}
	return 4
}

func busItemStopNames(item busItem) []string {
	if len(item.Stops) > 0 {
		stops := make([]string, 0, len(item.Stops))
		for _, stop := range item.Stops {
			if stop.Name != "" {
				stops = append(stops, stop.Name)
			}
		}
		return stops
	}
	stops := []string{}
	for _, stop := range strings.Split(item.Route, "→") {
		stop = strings.TrimSpace(stop)
		if stop != "" {
			stops = append(stops, stop)
		}
	}
	if len(stops) == 0 {
		stops = append(stops, item.DepartureCampus, item.ArrivalCampus)
	}
	return stops
}

func hasBusStop(stops []string, target string) bool {
	for _, stop := range stops {
		if stop == target {
			return true
		}
	}
	return false
}

type busRoute struct {
	Name      string
	StopNames []string
}

func busRouteMap(raw any) map[string]busRoute {
	routes := lifedata.MapSlice(raw)
	out := make(map[string]busRoute, len(routes))
	for _, route := range routes {
		rawStops := lifedata.MapSlice(route["stops"])
		stops := make([]string, 0, len(rawStops))
		for _, stop := range rawStops {
			name := campusName(lifedata.FirstString(stop, "nameCn", "name", "namePrimary"))
			if name == "" {
				name = campusName(lifedata.NestedString(stop, "campus", "nameCn", "namePrimary", "name"))
			}
			if name != "" {
				stops = append(stops, name)
			}
		}
		id := lifedata.FirstString(route, "id")
		if id == "" {
			continue
		}
		out[id] = busRoute{
			Name:      lifedata.FirstString(route, "nameCn", "namePrimary", "name"),
			StopNames: stops,
		}
	}
	return out
}

func tripStopNames(trip map[string]any) []string {
	rawStops := lifedata.MapSlice(trip["stopTimes"])
	stops := make([]string, 0, len(rawStops))
	for _, stop := range rawStops {
		name := campusName(lifedata.FirstString(stop, "campusName", "stopName", "nameCn", "name"))
		if name != "" {
			stops = append(stops, name)
		}
	}
	return stops
}

func busStops(trip map[string]any, routeStops []string, departureTime, arrivalTime string) []busStop {
	rawStops := lifedata.MapSlice(trip["stopTimes"])
	minutes := make([]*int, len(rawStops))
	for i, stop := range rawStops {
		if value, ok := lifedata.IntValue(stop["minutesSinceMidnight"]); ok {
			minutes[i] = &value
		}
	}
	stops := make([]busStop, 0, len(rawStops))
	for i, stop := range rawStops {
		name := campusName(lifedata.FirstString(stop, "campusName", "stopName", "nameCn", "name"))
		if name == "" {
			continue
		}
		item := busStop{Name: name, Time: lifedata.FirstString(stop, "time")}
		// Only the public timetable identifies an untimed stop. Older blank
		// cells carry no such evidence and stay unknown.
		if stop["estimated"] == true && minutes[i] != nil {
			item.Estimate = &bus.StopTime{Minutes: *minutes[i], Estimated: true}
		}
		if item.Time == "" && stop["isPassThrough"] == false && trip["serviceInfo"] != nil {
			item.Time = "未公布"
		}
		if item.Time == "" && stop["isPassThrough"] == true {
			if clock, ok := bus.TimeAt(minutes, i); ok && clock.Estimated {
				item.Estimate = &clock
			}
		}
		stops = append(stops, item)
	}
	if len(stops) > 0 {
		return stops
	}
	for i, name := range routeStops {
		stop := busStop{Name: name}
		if i == 0 {
			stop.Time = departureTime
		}
		if i == len(routeStops)-1 {
			stop.Time = arrivalTime
		}
		stops = append(stops, stop)
	}
	return stops
}

func busFilter(args []string) (string, string) {
	if len(args) == 1 {
		return campusName(args[0]), ""
	}
	if len(args) < 2 {
		return "", ""
	}
	switch normToken(args[0]) {
	case "to", "到":
		return "", campusName(args[1])
	}
	return campusName(args[0]), campusName(args[1])
}

func routeMatches(stops []string, from, to string) bool {
	if from == "" || to == "" {
		if from == "" {
			if to == "" {
				return true
			}
			for i, stop := range stops {
				if stop == to {
					return i > 0
				}
			}
			return false
		}
		for _, stop := range stops {
			if stop == from {
				return true
			}
		}
		return false
	}
	fromIndex := -1
	for i, stop := range stops {
		if stop == from && fromIndex == -1 {
			fromIndex = i
		}
		if stop == to && fromIndex >= 0 && i > fromIndex {
			return true
		}
	}
	return false
}

func busRouteLabel(route busRoute, stops []string) string {
	if len(stops) > 0 {
		return strings.Join(stops, " → ")
	}
	if route.Name != "" {
		return strings.ReplaceAll(route.Name, " -> ", " → ")
	}
	return "校车"
}

func firstStop(stops []busStop) string {
	if len(stops) == 0 {
		return ""
	}
	return stops[0].Name
}

func lastStop(stops []busStop) string {
	if len(stops) == 0 {
		return ""
	}
	return stops[len(stops)-1].Name
}

func campusRank(campus string) int {
	switch campus {
	case "东区":
		return 0
	case "西区":
		return 1
	case "中区":
		return 2
	case "北区":
		return 3
	case "南区":
		return 4
	case "高新区":
		return 5
	case "太湖路园区":
		return 6
	case "":
		return 99
	default:
		return 50
	}
}

func campusAliases() []string {
	return []string{
		"east campus", "west campus", "central campus", "north campus", "south campus",
		"taihu road campus", "taihu campus", "taihu",
		"太湖路园区", "太湖路校区", "太湖路", "太湖园区", "太湖校区", "太湖",
		"高新校区南门", "高新区南门", "高新南门", "gaoxin south gate",
		"国金院", "国际金融研究院", "finance institute",
		"高新区", "高新园区", "高新校区", "高新", "gaoxin", "gx",
		"先研院",
		"东区", "西区", "中区", "北区", "南区",
		"east", "west", "center", "central", "north", "south",
		"东", "西", "中", "北", "南",
	}
}

func campusName(value string) string {
	switch textutil.LowerTrim(value) {
	case "东", "东区", "east", "east campus":
		return "东区"
	case "西", "西区", "west", "west campus":
		return "西区"
	case "中", "中区", "center", "central", "central campus":
		return "中区"
	case "北", "北区", "north", "north campus":
		return "北区"
	case "南", "南区", "south", "south campus":
		return "南区"
	case "高新校区南门", "高新区南门", "高新南门", "gaoxin south gate":
		return "高新南门"
	case "国金院", "国际金融研究院", "finance institute":
		return "国金院"
	case "高新", "高新区", "高新园区", "高新校区", "gaoxin", "gx":
		return "高新区"
	case "太湖", "太湖路", "太湖园区", "太湖校区", "太湖路园区", "太湖路校区", "taihu", "taihu campus", "taihu road campus":
		return "太湖路园区"
	case "先研院":
		return "先研院"
	}
	return strings.TrimSpace(value)
}

func busTime(value string, minutes int) string {
	if value != "" {
		return value
	}
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}
