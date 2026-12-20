package life

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/retry"
	"github.com/Life-USTC/Bot/internal/textutil"
	"github.com/Life-USTC/client-core/server"
	"github.com/Life-USTC/client-core/server/openapi"
	"golang.org/x/text/unicode/norm"
)

type Client struct {
	server     string
	httpClient *http.Client
}

const userAgent = "life-ustc-bot/1.0"

type HTTPError = server.HTTPError

func NewClient(server string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{
		server:     textutil.TrimTrailingSlash(server),
		httpClient: httpClient,
	}
}

func (c *Client) Typed(ctx context.Context, token string) *openapi.Client {
	token = strings.TrimSpace(token)
	return server.NewRESTClient(c.server, c.httpClient, func(_ context.Context, req *http.Request) error {
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("User-Agent", userAgent)
		return nil
	})
}

func (c *Client) Health(ctx context.Context) error {
	var out map[string]any
	resp, err := c.Typed(ctx, "").GetMetadata(ctx)
	return typedJSON[openapi.MetadataResponseSchema](resp, err, "metadata", &out)
}

func (c *Client) CurrentSemester(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, "").GetCurrentSemester(ctx)
	err = typedJSON[openapi.SemesterSchema](resp, err, "current semester", &out)
	return out, err
}

func (c *Client) CatalogLinks(ctx context.Context) ([]map[string]any, error) {
	var out struct {
		Links []map[string]any `json:"links"`
	}
	resp, err := c.Typed(ctx, "").CatalogLinkList(ctx)
	if err := typedJSON[openapi.CatalogLinkListResponseSchema](resp, err, "catalog links", &out); err != nil {
		return nil, err
	}
	return out.Links, nil
}

func (c *Client) LinkPins(ctx context.Context, token string) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, token).WorkspaceLinkPinList(ctx)
	err = typedJSON[openapi.WorkspaceLinkPinResponseSchema](resp, err, "link pins", &out)
	return out, err
}

func (c *Client) SetLinkPin(
	ctx context.Context,
	token, slug, action string,
) (map[string]any, error) {
	value := openapi.WorkspaceLinkPinRequestSchemaAction(action)
	var out map[string]any
	resp, err := c.Typed(ctx, token).WorkspaceLinkPinSetWithFormdataBody(
		ctx,
		openapi.WorkspaceLinkPinSetFormdataRequestBody{
			Action: &value,
			Slug:   strings.TrimSpace(slug),
		},
		func(_ context.Context, request *http.Request) error {
			request.Header.Set("Accept", "application/json")
			return nil
		},
	)
	err = typedJSON[openapi.WorkspaceLinkPinResponseSchema](resp, err, "set link pin", &out)
	return out, err
}

func (c *Client) SearchCourses(ctx context.Context, search string, limit int) ([]map[string]any, error) {
	return c.SearchCoursesWithFilters(ctx, SearchCoursesOptions{Keyword: search, Limit: limit})
}

func (c *Client) SearchSections(ctx context.Context, search string, limit int) ([]map[string]any, error) {
	return c.SearchSectionsWithFilters(ctx, SearchSectionsOptions{Keyword: search, Limit: limit})
}

func (c *Client) SearchTeachers(ctx context.Context, search string, limit int) ([]map[string]any, error) {
	return c.SearchTeachersWithFilters(ctx, SearchTeachersOptions{Keyword: search, Limit: limit})
}

type SearchCoursesOptions struct {
	Keyword          string
	EducationLevelID int64
	CategoryID       int64
	ClassTypeID      int64
	Limit            int
}

type SearchSectionsOptions struct {
	Keyword      string
	CourseID     int64
	CourseJwID   int64
	SemesterID   int64
	SemesterJwID int64
	CampusID     int64
	DepartmentID int64
	TeacherID    int64
	TeacherCode  string
	Limit        int
}

type SearchTeachersOptions struct {
	Keyword      string
	DepartmentID int64
	Limit        int
}

func (c *Client) SearchCoursesWithFilters(ctx context.Context, opts SearchCoursesOptions) ([]map[string]any, error) {
	params := openapi.ListCoursesParams{}
	params.Search, params.Name, params.PageSize = catalogSearch(opts.Keyword, opts.Limit)
	if opts.EducationLevelID > 0 {
		params.EducationLevelId = &opts.EducationLevelID
	}
	if opts.CategoryID > 0 {
		params.CategoryId = &opts.CategoryID
	}
	if opts.ClassTypeID > 0 {
		params.ClassTypeId = &opts.ClassTypeID
	}
	resp, err := c.Typed(ctx, "").ListCourses(ctx, &params)
	return typedDataList[openapi.PaginatedCourseResponseSchema](resp, err, "courses")
}

func (c *Client) SearchSectionsWithFilters(ctx context.Context, opts SearchSectionsOptions) ([]map[string]any, error) {
	params := openapi.ListSectionsParams{}
	params.Search, params.CourseName, params.PageSize = catalogSearch(opts.Keyword, opts.Limit)
	if opts.CourseID > 0 {
		params.CourseId = &opts.CourseID
	}
	if opts.CourseJwID > 0 {
		params.CourseJwId = &opts.CourseJwID
	}
	if opts.SemesterID > 0 {
		params.SemesterId = &opts.SemesterID
	}
	if opts.SemesterJwID > 0 {
		params.SemesterJwId = &opts.SemesterJwID
	}
	if opts.CampusID > 0 {
		params.CampusId = &opts.CampusID
	}
	if opts.DepartmentID > 0 {
		params.DepartmentId = &opts.DepartmentID
	}
	if opts.TeacherID > 0 {
		params.TeacherId = &opts.TeacherID
	}
	if opts.TeacherCode != "" {
		params.TeacherCode = &opts.TeacherCode
	}
	resp, err := c.Typed(ctx, "").ListSections(ctx, &params)
	return typedDataList[openapi.PaginatedSectionResponseSchema](resp, err, "sections")
}

func (c *Client) SearchTeachersWithFilters(ctx context.Context, opts SearchTeachersOptions) ([]map[string]any, error) {
	params := openapi.ListTeachersParams{}
	params.Search, params.Name, params.PageSize = catalogSearch(opts.Keyword, opts.Limit)
	if opts.DepartmentID > 0 {
		params.DepartmentId = &opts.DepartmentID
	}
	resp, err := c.Typed(ctx, "").ListTeachers(ctx, &params)
	return typedDataList[openapi.PaginatedTeacherResponseSchema](resp, err, "teachers")
}

func (c *Client) ListSemesters(ctx context.Context, page, limit int) ([]map[string]any, error) {
	params := openapi.ListSemestersParams{}
	if page > 0 {
		params.Page = int64Ptr(int64(page))
	}
	if limit <= 0 {
		limit = 20
	}
	params.PageSize = int64Ptr(int64(limit))
	resp, err := c.Typed(ctx, "").ListSemesters(ctx, &params)
	return typedDataList[openapi.PaginatedSemesterResponseSchema](resp, err, "semesters")
}

func (c *Client) GetCourseByJwID(ctx context.Context, jwId int64) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, "").GetCourse(ctx, jwId, nil)
	err = typedJSON[openapi.CourseDetailSchema](resp, err, "course", &out)
	return out, err
}

func (c *Client) GetSectionByJwID(ctx context.Context, jwId int64) (map[string]any, error) {
	return c.getSection(ctx, jwId, nil)
}

// GetSectionSummary fetches a section's identity, course and semester without
// the exam list or a full term of meetings when those are read separately.
func (c *Client) GetSectionSummary(ctx context.Context, jwId int64) (map[string]any, error) {
	return c.getSection(ctx, jwId, &openapi.GetSectionParams{
		IncludeExams:              new(openapi.GetSectionParamsIncludeExamsFalse),
		IncludeSchedules:          new(openapi.GetSectionParamsIncludeSchedulesFalse),
		IncludeTeacherDepartments: new(openapi.GetSectionParamsIncludeTeacherDepartmentsFalse),
	})
}

func (c *Client) getSection(ctx context.Context, jwId int64, params *openapi.GetSectionParams) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, "").GetSection(ctx, jwId, params)
	err = typedJSON[openapi.SectionDetailSchema](resp, err, "section", &out)
	return out, err
}

func (c *Client) GetTeacherByID(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, "").GetTeacher(ctx, id, nil)
	err = typedJSON[openapi.TeacherDetailSchema](resp, err, "teacher", &out)
	return out, err
}

func (c *Client) ListBusRoutes(ctx context.Context, originCampusID, destinationCampusID int64) (map[string]any, error) {
	params := openapi.CatalogBusRouteSearchParams{}
	if originCampusID > 0 {
		params.OriginCampusId = &originCampusID
	}
	if destinationCampusID > 0 {
		params.DestinationCampusId = &destinationCampusID
	}
	var out map[string]any
	resp, err := c.Typed(ctx, "").CatalogBusRouteSearch(ctx, &params)
	err = typedJSON[openapi.BusRouteSearchResponseSchema](resp, err, "bus routes", &out)
	return out, err
}

func (c *Client) ListSubscribedSections(ctx context.Context, token string) ([]map[string]any, error) {
	sub, err := c.CurrentSubscription(ctx, token)
	if err != nil {
		return nil, err
	}
	return lifedata.SubscriptionSections(sub), nil
}

func (c *Client) ListSchedulesBySection(ctx context.Context, token string, sectionJwId int64, dateFrom, dateTo string) ([]map[string]any, error) {
	limit := int64(100)
	params := openapi.GetSectionSchedulesParams{
		DateFrom: &dateFrom,
		DateTo:   &dateTo,
		Limit:    &limit,
	}
	var out []map[string]any
	resp, err := c.Typed(ctx, token).GetSectionSchedules(ctx, sectionJwId, &params)
	// The limit query selects the legacy array branch of the response union.
	if err := typedJSON[openapi.SectionSchedulesReadResponseSchema0](resp, err, "section schedules", &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) ListHomeworksBySection(ctx context.Context, token string, sectionJwId int64) ([]map[string]any, error) {
	const pageSize = int64(50)
	var first workspaceListCounts
	var items []map[string]any
	for page := int64(1); ; page++ {
		var out workspaceList
		resp, err := c.Typed(ctx, token).CommunitySectionHomeworkList(ctx, &openapi.CommunitySectionHomeworkListParams{SectionJwId: &sectionJwId, Page: &page, PageSize: int64Ptr(pageSize)})
		if _, err := typedJSONWithStage[openapi.HomeworksListResponseSchema](resp, err, "section homeworks", &out, out.readPagination); err != nil {
			return nil, err
		}
		if err := out.validate(page, &first); err != nil {
			return nil, err
		}
		items = append(items, out.Data...)
		if page == out.Pagination.TotalPages {
			return items, nil
		}
	}
}

type workspaceList struct {
	Data       []map[string]any         `json:"data"`
	Pagination *workspaceListPagination `json:"-"`
}

type workspaceListPagination struct {
	Page       int64           `json:"page"`
	TotalPages int64           `json:"totalPages"`
	PageSize   json.RawMessage `json:"pageSize"`
	Total      json.RawMessage `json:"total"`
}

func (out *workspaceList) readPagination(body []byte) error {
	// The generated projection supplies zeros for missing legacy fields.
	// Retain the wire pagination alongside the typed list entries.
	var wire struct {
		Pagination *workspaceListPagination `json:"pagination"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return err
	}
	out.Pagination = wire.Pagination
	return nil
}

type workspaceListCounts struct {
	size, total int64
}

func (out workspaceList) validate(page int64, first *workspaceListCounts) error {
	p := out.Pagination
	if out.Data == nil || p == nil || p.Page != page || p.TotalPages < page {
		return errors.New("workspace response missing valid data/pagination")
	}
	if page < p.TotalPages && len(out.Data) == 0 {
		return fmt.Errorf("workspace page %d is unexpectedly empty", page)
	}
	var counts workspaceListCounts
	// Older servers omit both counts. Null or partially reported counts must
	// still fail instead of treating an incomplete modern page as a legacy one.
	if p.PageSize != nil || p.Total != nil {
		var size, total *int64
		if json.Unmarshal(p.PageSize, &size) != nil || size == nil || *size < 1 ||
			json.Unmarshal(p.Total, &total) != nil || total == nil || *total < 0 {
			return fmt.Errorf("workspace page %d has invalid counts", page)
		}
		counts = workspaceListCounts{size: *size, total: *total}
		pages := 1 + max(0, counts.total-1)/counts.size
		if p.TotalPages != pages || int64(len(out.Data)) != min(counts.size, counts.total-(page-1)*counts.size) {
			return fmt.Errorf("workspace page %d does not match its reported count", page)
		}
	}
	if page == 1 {
		*first = counts
	} else if counts != *first {
		return fmt.Errorf("workspace pagination changed on page %d", page)
	}
	return nil
}

// SubscribedExams includes undated exams and fails without partial results if any page fails.
func (c *Client) SubscribedExams(ctx context.Context, token string) ([]map[string]any, error) {
	includeUnknown := openapi.WorkspaceExamListParamsIncludeDateUnknownTrue
	params := openapi.WorkspaceExamListParams{IncludeDateUnknown: &includeUnknown}
	const pageSize = int64(50)
	params.PageSize = int64Ptr(pageSize)
	var first workspaceListCounts
	var items []map[string]any
	for page := int64(1); ; page++ {
		var out workspaceList
		params.Page = &page
		resp, err := c.Typed(ctx, token).WorkspaceExamList(ctx, &params)
		if _, err := typedJSONWithStage[openapi.SubscribedExamsResponseSchema](resp, err, "subscribed exams", &out, out.readPagination); err != nil {
			return nil, err
		}
		if err := out.validate(page, &first); err != nil {
			return nil, err
		}
		items = append(items, out.Data...)
		if page == out.Pagination.TotalPages {
			return items, nil
		}
	}
}

func (c *Client) Bus(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, "").CatalogBusTimetableGet(
		ctx,
		&openapi.CatalogBusTimetableGetParams{},
	)
	err = typedJSON[openapi.BusQueryResponseSchema](resp, err, "bus", &out)
	return out, err
}

// BusOn resolves a Shanghai calendar date. An empty date requests a recurring preview.
func (c *Client) BusOn(ctx context.Context, date string) (map[string]any, error) {
	var out map[string]any
	day, err := openapi.BusServiceDate(date)
	if err != nil {
		return nil, err
	}
	resp, err := c.Typed(ctx, "").CatalogBusCalendarGet(ctx, &openapi.CatalogBusCalendarGetParams{ServiceDate: day})
	err = typedJSON[openapi.BusCalendarResponseSchema](resp, err, "bus calendar", &out)
	var status HTTPError
	if errors.As(err, &status) && status.StatusCode == http.StatusNotFound {
		return c.Bus(ctx)
	}
	if err != nil {
		return nil, err
	}
	if service, ok := out["service"].(map[string]any); ok && date != "" && service["date"] != date {
		return nil, fmt.Errorf("bus calendar returned a different service date")
	}
	return out, nil
}

func (c *Client) NextBusDeparture(ctx context.Context, originID, destinationID int, at time.Time) (openapi.BusCalendarNextResponseSchema, error) {
	var out openapi.BusCalendarNextResponseSchema
	client := c.Typed(ctx, "")
	instant := at.Format(time.RFC3339)
	resp, err := client.CatalogBusCalendarNext(ctx, &openapi.CatalogBusCalendarNextParams{
		OriginCampusId: int64(originID), DestinationCampusId: int64(destinationID), AtTime: &instant, Limit: new(int64(1)),
	})
	err = typedJSON[openapi.BusCalendarNextResponseSchema](resp, err, "next bus departure", &out)
	var status HTTPError
	if errors.As(err, &status) && status.StatusCode == http.StatusNotFound {
		resp, err = client.CatalogBusDepartureNext(ctx, &openapi.CatalogBusDepartureNextParams{
			OriginCampusId: int64(originID), DestinationCampusId: int64(destinationID), AtTime: &instant, Limit: new(int64(1)),
		})
		err = typedJSON[openapi.BusNextDeparturesResponseSchema](resp, err, "next bus departure", &out)
	}
	return out, err
}

func (c *Client) Weather(ctx context.Context, locationKey string) (map[string]any, error) {
	key := openapi.CatalogWeatherGetParamsLocationKey(locationKey)
	var out map[string]any
	resp, err := c.Typed(ctx, "").CatalogWeatherGet(
		ctx,
		&openapi.CatalogWeatherGetParams{LocationKey: &key},
	)
	err = typedJSON[openapi.WeatherSnapshotResponseSchema](resp, err, "weather", &out)
	return out, err
}

// RoomMap is the public room map contract. Empty string fields represent the
// JSON null values returned when the catalog has no value for that field.
type RoomMap struct {
	Code           string `json:"code"`
	Building       string `json:"building"`
	Floor          string `json:"floor"`
	Status         string `json:"status"`
	ImageURL       string `json:"imageUrl"`
	SourceImageURL string `json:"sourceImageUrl"`
}

// NormalizeRoomCode applies the same Unicode and ASCII normalization used by
// the public catalog endpoint before a room code is sent to Life.
func NormalizeRoomCode(code string) string {
	return strings.ToUpper(norm.NFKC.String(strings.TrimSpace(code)))
}

// RoomMap fetches the public map metadata for one normalized room code.
func (c *Client) RoomMap(ctx context.Context, code string) (RoomMap, error) {
	code = NormalizeRoomCode(code)
	if code == "" {
		return RoomMap{}, errors.New("room code is required")
	}
	var out RoomMap
	resp, err := c.Typed(ctx, "").CatalogRoomsMap(ctx, code)
	err = typedJSON[openapi.RoomMapResponseSchema](resp, err, "room map", &out)
	if err != nil {
		return RoomMap{}, err
	}
	return out, nil
}

type BusPreferences struct {
	PreferredOriginCampusID      *int `json:"preferredOriginCampusId"`
	PreferredDestinationCampusID *int `json:"preferredDestinationCampusId"`
	ShowDepartedTrips            bool `json:"showDepartedTrips"`
}

var ErrUnconfirmedBusWrite = errors.New("could not confirm bus preferences")

func (p BusPreferences) validateCampuses() error {
	if p.PreferredOriginCampusID != nil && *p.PreferredOriginCampusID <= 0 ||
		p.PreferredDestinationCampusID != nil && *p.PreferredDestinationCampusID <= 0 {
		return errors.New("campus IDs must be positive")
	}
	return nil
}

func (c *Client) BusPreferences(ctx context.Context, token string) (BusPreferences, error) {
	var out struct {
		Preference BusPreferences `json:"preference"`
	}
	resp, err := c.Typed(ctx, token).WorkspaceBusPreferencesGet(ctx)
	if _, err := typedJSONWithStage[openapi.BusPreferenceResponseSchema](resp, err, "bus preferences", &out, server.RequireBusPreferenceFields); err != nil {
		return BusPreferences{}, err
	}
	if err := out.Preference.validateCampuses(); err != nil {
		return BusPreferences{}, err
	}
	return out.Preference, nil
}

func (c *Client) SetBusPreferences(ctx context.Context, token string, preferences BusPreferences) (BusPreferences, error) {
	if err := preferences.validateCampuses(); err != nil {
		return BusPreferences{}, err
	}
	var out struct {
		Preference BusPreferences `json:"preference"`
	}
	body := openapi.WorkspaceBusPreferencesSetJSONRequestBody{
		PreferredDestinationCampusId: preferences.PreferredDestinationCampusID,
		PreferredOriginCampusId:      preferences.PreferredOriginCampusID,
		ShowDepartedTrips:            preferences.ShowDepartedTrips,
	}
	resp, err := c.Typed(ctx, token).WorkspaceBusPreferencesSet(ctx, body)
	stage, err := typedJSONWithStage[openapi.BusPreferenceResponseSchema](resp, err, "set bus preferences", &out, server.RequireBusPreferenceFields)
	if err := writeResponseError(resp, stage, err, ErrUnconfirmedBusWrite); err != nil {
		return BusPreferences{}, err
	}
	if !reflect.DeepEqual(out.Preference, preferences) {
		return BusPreferences{}, ErrUnconfirmedBusWrite
	}
	return out.Preference, nil
}

func (c *Client) Me(ctx context.Context, token string) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, token).AccountProfileGet(ctx)
	err = typedJSON[openapi.MeResponseSchema](resp, err, "me", &out)
	return out, err
}

func IsUnauthorized(err error) bool {
	var httpErr HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusUnauthorized
	}
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, " returned 401:") || strings.HasSuffix(text, " returned 401")
}

type TodoListOptions struct {
	Completed string
	Priority  string
	DueBefore string
	DueAfter  string
}

// TodoListLimit is the maximum for a single non-paginated Todo request.
const TodoListLimit = 200

type TodoCreateOptions struct {
	Title    string
	Content  string
	Priority string
	DueAt    string
}

type TodoUpdateOptions struct {
	Title     string
	Content   string
	Priority  string
	DueAt     string
	Completed *bool
}

type TodoListResult struct {
	Todos []map[string]any
	// Limited means that an unfiltered command read may have more results.
	Limited bool
	counts  todoCounts
	// Keep failure metadata separate so callers still receive the original error.
	FailedAt ReadStage
}

var ErrMissingTodoList = errors.New("expected a todos array")

func (c *Client) Todos(ctx context.Context, token string, completed string) ([]map[string]any, error) {
	result, err := c.TodosWithOptions(ctx, token, TodoListOptions{Completed: completed})
	return result.Todos, err
}

func (c *Client) TodosWithOptions(ctx context.Context, token string, opts TodoListOptions) (TodoListResult, error) {
	params := todoListParams(opts)
	params.Limit = int64Ptr(TodoListLimit)
	out, stage, err := retryTodoRead(ctx, func(out *todoSummary) (ReadStage, error) {
		resp, err := c.Typed(ctx, token).ListTodos(ctx, &params)
		return typedJSONWithStage[openapi.TodosListResponseSchema0](resp, err, "todos", out)
	})
	if err == nil && out.Todos == nil {
		return TodoListResult{FailedAt: ReadValidation}, ErrMissingTodoList
	}
	return TodoListResult{Todos: out.Todos, counts: out.Counts, FailedAt: stage}, err
}

func todoListParams(opts TodoListOptions) openapi.ListTodosParams {
	params := openapi.ListTodosParams{}
	if completed := strings.TrimSpace(opts.Completed); completed != "" {
		value := openapi.ListTodosParamsCompleted(completed)
		params.Completed = &value
	}
	if priority := strings.TrimSpace(opts.Priority); priority != "" {
		value := openapi.ListTodosParamsPriority(priority)
		params.Priority = &value
	}
	if dueBefore := strings.TrimSpace(opts.DueBefore); dueBefore != "" {
		params.DueBefore = &dueBefore
	}
	if dueAfter := strings.TrimSpace(opts.DueAfter); dueAfter != "" {
		params.DueAfter = &dueAfter
	}
	return params
}

func retryRead[T any](ctx context.Context, read func() (T, error)) (T, error) {
	return retryReadAfter(ctx, func() (T, time.Time, error) {
		value, err := read()
		return value, time.Time{}, err
	})
}

func retryReadAfter[T any](ctx context.Context, read func() (T, time.Time, error)) (T, error) {
	const attempts = 3
	backoff := retry.Backoff{Initial: 100 * time.Millisecond, Max: 200 * time.Millisecond}
	var zero T
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		value, retryAfter, err := read()
		if err == nil {
			return value, nil
		}
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		if !retryableReadError(err) || attempt == attempts-1 {
			return zero, err
		}
		delay := backoff.Duration(attempt)
		if !retryAfter.IsZero() {
			delay = max(delay, time.Until(retryAfter))
			deadline, bounded := ctx.Deadline()
			if (bounded && delay >= time.Until(deadline)) || (!bounded && delay > backoff.Max) {
				return zero, err
			}
		}
		if !retry.Wait(ctx, delay) {
			return zero, ctx.Err()
		}
	}
	return zero, errors.New("read retry exhausted")
}

func retryableReadError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var httpErr HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusRequestTimeout ||
			httpErr.StatusCode == http.StatusTooManyRequests ||
			httpErr.StatusCode >= http.StatusInternalServerError
	}
	// http.Client.Timeout can wrap DeadlineExceeded even though the caller's
	// context is still active. Only retryRead's caller-context check ends it.
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return true
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (c *Client) CreateTodo(ctx context.Context, token, title string) (map[string]any, error) {
	return c.CreateTodoWithOptions(ctx, token, TodoCreateOptions{Title: title})
}

func (c *Client) CreateTodoWithOptions(ctx context.Context, token string, opts TodoCreateOptions) (map[string]any, error) {
	opts.Title = strings.TrimSpace(opts.Title)
	if opts.Title == "" {
		return nil, errors.New("todo title is required")
	}
	body := openapi.CreateTodoJSONRequestBody{Title: opts.Title}
	if content := strings.TrimSpace(opts.Content); content != "" {
		body.Content = &content
	}
	if priority := strings.TrimSpace(opts.Priority); priority != "" {
		value := openapi.TodoCreateRequestSchemaPriority(priority)
		body.Priority = &value
	}
	if dueAt := strings.TrimSpace(opts.DueAt); dueAt != "" {
		value := openapi.TodoCreateRequestSchema_DueAt{}
		_ = value.FromTodoCreateRequestSchemaDueAt0(dueAt)
		body.DueAt = &value
	}
	var out map[string]any
	resp, err := c.Typed(ctx, token).CreateTodo(ctx, body)
	stage, err := typedJSONWithStage[openapi.IdResponseSchema](resp, err, "create todo", &out)
	if err := writeResponseError(resp, stage, err, ErrUnconfirmedTodoWrite); err != nil {
		return nil, err
	}
	id, _ := out["id"].(string)
	if id == "" || strings.TrimSpace(id) != id {
		return nil, ErrUnconfirmedTodoWrite
	}
	return out, nil
}

func (c *Client) CompleteTodo(ctx context.Context, token, id string) error {
	return c.SetTodoCompleted(ctx, token, id, true)
}

func (c *Client) SetTodoCompleted(ctx context.Context, token, id string, completed bool) error {
	_, err := c.patchTodo(ctx, token, id, openapi.UpdateTodoJSONRequestBody{Completed: &completed})
	return err
}

func (c *Client) UpdateTodo(ctx context.Context, token, id string, opts TodoUpdateOptions) (map[string]any, error) {
	body := openapi.UpdateTodoJSONRequestBody{}
	changed := false
	if title := strings.TrimSpace(opts.Title); title != "" {
		body.Title = &title
		changed = true
	}
	if content := strings.TrimSpace(opts.Content); content != "" {
		body.Content = &content
		changed = true
	}
	if priority := strings.TrimSpace(opts.Priority); priority != "" {
		value := openapi.TodoUpdateRequestSchemaPriority(priority)
		body.Priority = &value
		changed = true
	}
	if dueAt := strings.TrimSpace(opts.DueAt); dueAt != "" {
		value := openapi.TodoUpdateRequestSchema_DueAt{}
		_ = value.FromTodoUpdateRequestSchemaDueAt0(dueAt)
		body.DueAt = &value
		changed = true
	}
	if opts.Completed != nil {
		body.Completed = opts.Completed
		changed = true
	}
	if !changed {
		return nil, errors.New("todo update requires at least one change")
	}
	return c.patchTodo(ctx, token, id, body)
}

func (c *Client) DeleteTodo(ctx context.Context, token, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("todo id is required")
	}
	var result openapi.SuccessResponseSchema
	resp, err := c.Typed(ctx, token).DeleteTodo(ctx, id)
	stage, err := typedJSONWithStage[openapi.SuccessResponseSchema](resp, err, "delete todo", &result)
	if err := writeResponseError(resp, stage, err, ErrUnconfirmedTodoWrite); err != nil {
		return err
	}
	if !result.Success {
		return ErrUnconfirmedTodoWrite
	}
	return nil
}

// SubscribedHomeworks reads the complete paginated workspace collection.
// The workspace endpoint returns data/pagination, not the section homework envelope.
func (c *Client) SubscribedHomeworks(ctx context.Context, token string) ([]map[string]any, error) {
	const pageSize = int64(50)
	var homeworks []map[string]any
	for page := int64(1); ; page++ {
		var out struct {
			Data       []map[string]any `json:"data"`
			Pagination *struct {
				Page       int64 `json:"page"`
				TotalPages int64 `json:"totalPages"`
			} `json:"pagination"`
		}
		resp, err := c.Typed(ctx, token).GetSubscribedHomeworks(ctx, &openapi.GetSubscribedHomeworksParams{Page: &page, PageSize: int64Ptr(pageSize)})
		if err := typedJSON[openapi.SubscribedHomeworksResponseSchema](resp, err, "subscribed homeworks", &out); err != nil {
			return nil, err
		}
		if out.Data == nil || out.Pagination == nil || out.Pagination.Page != page || out.Pagination.TotalPages < page {
			return nil, errors.New("subscribed homeworks response missing valid data/pagination")
		}
		if out.Pagination.TotalPages > 100 {
			return nil, errors.New("subscribed homeworks exceeds the API's 100-page limit")
		}
		homeworks = append(homeworks, out.Data...)
		if page == out.Pagination.TotalPages {
			return homeworks, nil
		}
		if len(out.Data) == 0 {
			return nil, fmt.Errorf("subscribed homeworks page %d is unexpectedly empty", page)
		}
	}
}

func (c *Client) SetHomeworkCompletion(ctx context.Context, token, id string, completed bool) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("homework id is required")
	}
	return typedResponse[openapi.HomeworkCompletionResponseSchema](c.Typed(ctx, token).SetHomeworkCompletion(ctx, id, openapi.SetHomeworkCompletionJSONRequestBody{Completed: completed}))
}

func (c *Client) BulkSubscribeSections(ctx context.Context, token string, codes []string, semesterID int64) (map[string]any, error) {
	return c.updateSubscriptionBatch(ctx, token, openapi.CalendarSubscriptionBatchRequestSchemaActionAdd, codes, semesterID, 0)
}

func (c *Client) BulkUnsubscribeSections(ctx context.Context, token string, codes []string, semesterID int64) (map[string]any, error) {
	return c.updateSubscriptionBatch(ctx, token, openapi.CalendarSubscriptionBatchRequestSchemaActionRemove, codes, semesterID, 0)
}

func (c *Client) updateSubscriptionBatch(ctx context.Context, token string, action openapi.CalendarSubscriptionBatchRequestSchemaAction, codes []string, semesterID, sectionID int64) (map[string]any, error) {
	codes = textutil.NonEmpty(codes...)
	body, err := subscriptionBatchRequest(action, codes, semesterID, sectionID)
	if err != nil {
		return nil, err
	}
	verify := func(raw []byte) error {
		return verifySubscriptionBatch(raw, action, codes, semesterID, sectionID)
	}
	var out map[string]any
	resp, err := c.Typed(ctx, token).BatchUpdateCalendarSubscription(ctx, body)
	stage, err := typedJSONWithStage[openapi.CalendarSubscriptionBatchResponseSchema](resp, err, "subscription batch", &out, verify)
	if err := writeResponseError(resp, stage, err, ErrUnconfirmedSubscriptionBatch); err != nil {
		return nil, err
	}
	return out, nil
}

func subscriptionBatchRequest(action openapi.CalendarSubscriptionBatchRequestSchemaAction, codes []string, semesterID, sectionID int64) (openapi.BatchUpdateCalendarSubscriptionJSONRequestBody, error) {
	if len(codes) == 0 {
		return openapi.BatchUpdateCalendarSubscriptionJSONRequestBody{}, errors.New("section or course code is required")
	}
	body := openapi.BatchUpdateCalendarSubscriptionJSONRequestBody{Action: action}
	if sectionID > 0 {
		// Sending both selectors would widen the request. The server uses
		// their union and can match retired sections on removal.
		body.SectionIds = &[]int{int(sectionID)}
	} else {
		body.Codes = &codes
	}
	if semesterID > 0 {
		value := openapi.CalendarSubscriptionBatchRequestSchema_SemesterId{}
		if err := value.FromCalendarSubscriptionBatchRequestSchemaSemesterId0(strconv.FormatInt(semesterID, 10)); err != nil {
			return openapi.BatchUpdateCalendarSubscriptionJSONRequestBody{}, fmt.Errorf("encode subscription semester id: %w", err)
		}
		body.SemesterId = &value
	}
	return body, nil
}

func (c *Client) CurrentSubscription(ctx context.Context, token string) (map[string]any, error) {
	var out map[string]any
	resp, err := c.Typed(ctx, token).GetCurrentCalendarSubscription(ctx)
	err = typedJSON[openapi.CurrentCalendarSubscriptionResponseSchema](resp, err, "current subscription", &out)
	return out, err
}

func (c *Client) MatchSectionCodes(ctx context.Context, token string, codes []string, semesterID string) (map[string]any, error) {
	codes = textutil.NonEmpty(codes...)
	if len(codes) == 0 {
		return nil, errors.New("section code is required")
	}
	body := openapi.MatchSectionCodesJSONRequestBody{Codes: codes}
	semesterID = strings.TrimSpace(semesterID)
	if semesterID != "" {
		semester := openapi.MatchSectionCodesRequestSchema_SemesterId{}
		_ = semester.FromMatchSectionCodesRequestSchemaSemesterId0(semesterID)
		body.SemesterId = &semester
	}
	var out map[string]any
	resp, err := c.Typed(ctx, token).MatchSectionCodes(ctx, body)
	err = typedJSON[openapi.MatchSectionCodesResponseSchema](resp, err, "match section codes", &out)
	return out, err
}

func (c *Client) Schedules(ctx context.Context, token string, values url.Values) ([]map[string]any, error) {
	var out dataList
	resp, err := c.Typed(ctx, token).ListSchedules(ctx, listSchedulesParams(values))
	if err := typedJSON[openapi.PaginatedScheduleResponseSchema](resp, err, "schedules", &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

func (c *Client) SubscribedSchedules(ctx context.Context, token string, values url.Values) ([]map[string]any, error) {
	var out struct {
		Schedules []map[string]any `json:"schedules"`
	}
	resp, err := c.Typed(ctx, token).WorkspaceScheduleList(
		ctx,
		subscribedSchedulesParams(values),
	)
	if _, err := typedJSONWithStage[openapi.SubscribedSchedulesResponseSchema](resp, err, "subscribed schedules", &out, requireSubscribedScheduleList); err != nil {
		return nil, err
	}
	return out.Schedules, nil
}

func requireSubscribedScheduleList(body []byte) error {
	var fields struct {
		Schedules json.RawMessage `json:"schedules"`
	}
	if err := json.Unmarshal(body, &fields); err != nil {
		return err
	}
	// An explicit null is the legacy representation of an empty timetable.
	if fields.Schedules == nil {
		return errors.New("missing subscribed schedule list")
	}
	return nil
}

func ScheduleQuery(sectionID, dateFrom, dateTo string) url.Values {
	values := url.Values{}
	values.Set("sectionId", strings.TrimSpace(sectionID))
	values.Set("dateFrom", strings.TrimSpace(dateFrom))
	values.Set("dateTo", strings.TrimSpace(dateTo))
	values.Set("limit", "100")
	return values
}

func SubscribedScheduleQuery(dateFrom, dateTo string) url.Values {
	values := url.Values{}
	values.Set("dateFrom", strings.TrimSpace(dateFrom))
	values.Set("dateTo", strings.TrimSpace(dateTo))
	values.Set("limit", "300")
	return values
}

type dataList struct {
	Data []map[string]any `json:"data"`
}

func typedResponse[T any](resp *http.Response, err error) error {
	return typedJSON[T](resp, err, "response", nil)
}

type ReadStage uint8

const (
	ReadUnspecified ReadStage = iota
	ReadRequest
	ReadBody
	ReadDecode
	ReadProjection
	ReadValidation
)

// Leave HTTP rejections and request errors to the existing authorization and
// transport handlers. An unreadable success response needs a manual check.
func writeResponseError(resp *http.Response, stage ReadStage, err, unconfirmed error) error {
	if stage == ReadRequest || (resp != nil && resp.StatusCode >= 400) {
		return err
	}
	if err != nil || resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return unconfirmed
	}
	return nil
}

func typedJSON[T any](resp *http.Response, err error, label string, out any) error {
	_, err = typedJSONWithStage[T](resp, err, label, out)
	return err
}

func typedJSONWithStage[T any](resp *http.Response, err error, label string, out any, checks ...func([]byte) error) (ReadStage, error) {
	if err != nil {
		return ReadRequest, err
	}
	body, err := server.ReadResponseBody(resp, nil)
	if err != nil {
		return ReadBody, err
	}
	model, err := server.DecodeModel[T](body)
	if err != nil {
		return ReadDecode, fmt.Errorf("decode %s: %w", label, err)
	}
	// Verify required fields whose absence the generated zero values erase.
	for _, check := range checks {
		if err := check(body); err != nil {
			return ReadValidation, err
		}
	}
	if out != nil {
		encoded, err := json.Marshal(model)
		if err != nil {
			return ReadProjection, err
		}
		if err := json.Unmarshal(encoded, out); err != nil {
			return ReadProjection, fmt.Errorf("project %s: %w", label, err)
		}
	}
	return ReadUnspecified, nil
}

func typedDataList[T any](resp *http.Response, err error, label string) ([]map[string]any, error) {
	var out dataList
	if err := typedJSON[T](resp, err, label, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

// Keyword search needs two UTF-16 code units. A single character such as
// a Chinese surname is valid in the more specific name filter.
func catalogSearch(keyword string, limit int) (search, name *string, pageSize *int64) {
	if limit <= 0 {
		limit = 5
	}
	pageSize = int64Ptr(int64(limit))
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil, pageSize
	}
	if first, width := utf8.DecodeRuneInString(keyword); width == len(keyword) && utf16.RuneLen(first) == 1 {
		return nil, &keyword, pageSize
	}
	return &keyword, nil, pageSize
}

func int64Ptr(v int64) *int64 {
	return &v
}

func listSchedulesParams(values url.Values) *openapi.ListSchedulesParams {
	params := &openapi.ListSchedulesParams{}
	if value := strings.TrimSpace(values.Get("sectionId")); value != "" {
		params.SectionId = int64PtrFromString(value)
	}
	if value := strings.TrimSpace(values.Get("dateFrom")); value != "" {
		params.DateFrom = &value
	}
	if value := strings.TrimSpace(values.Get("dateTo")); value != "" {
		params.DateTo = &value
	}
	if value := strings.TrimSpace(values.Get("limit")); value != "" {
		params.PageSize = int64PtrFromString(value)
	}
	return params
}

func subscribedSchedulesParams(values url.Values) *openapi.WorkspaceScheduleListParams {
	params := &openapi.WorkspaceScheduleListParams{}
	if value := strings.TrimSpace(values.Get("dateFrom")); value != "" {
		params.DateFrom = &value
	}
	if value := strings.TrimSpace(values.Get("dateTo")); value != "" {
		params.DateTo = &value
	}
	if value := strings.TrimSpace(values.Get("startMinuteFrom")); value != "" {
		params.StartMinuteFrom = int64PtrFromString(value)
	}
	if value := strings.TrimSpace(values.Get("startMinuteTo")); value != "" {
		params.StartMinuteTo = int64PtrFromString(value)
	}
	if value := strings.TrimSpace(values.Get("limit")); value != "" {
		params.Limit = int64PtrFromString(value)
	}
	return params
}

func int64PtrFromString(value string) *int64 {
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil
	}
	return &parsed
}

func stringPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
