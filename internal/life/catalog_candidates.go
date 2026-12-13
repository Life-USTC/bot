package life

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Life-USTC/client-core/server/openapi"
)

// Candidate searches consume every page: uniqueness cannot be decided from
// just the first page of a catalog response.
func (c *Client) SectionCandidates(ctx context.Context, query string, semesterID int64) ([]map[string]any, error) {
	return catalogCandidates[openapi.PaginatedSectionResponseSchema](func(page int64) (*http.Response, error) {
		return c.Typed(ctx, "").ListSections(ctx, &openapi.ListSectionsParams{
			Search: &query, SemesterId: &semesterID, Page: &page, PageSize: int64Ptr(100),
		})
	})
}

func (c *Client) CourseCandidates(ctx context.Context, query string) ([]map[string]any, error) {
	return catalogCandidates[openapi.PaginatedCourseResponseSchema](func(page int64) (*http.Response, error) {
		return c.Typed(ctx, "").ListCourses(ctx, &openapi.ListCoursesParams{
			Search: &query, Page: &page, PageSize: int64Ptr(100),
		})
	})
}

type catalogPagination struct {
	Page, PageSize, TotalPages, Total int64
}

func (p catalogPagination) complete(page, count int64) bool {
	// Both page and pageSize are bounded at 100 by the catalog API.
	if p.Page != page || p.PageSize < 1 || p.PageSize > 100 || p.Total < 0 || p.Total > 100*p.PageSize {
		return false
	}
	pages := max(1, (p.Total+p.PageSize-1)/p.PageSize)
	return p.TotalPages == pages && page <= pages && count == min(p.PageSize, p.Total-(page-1)*p.PageSize)
}

func catalogCandidates[T any](fetch func(int64) (*http.Response, error)) ([]map[string]any, error) {
	var result []map[string]any
	var first catalogPagination
	for page := int64(1); ; page++ {
		var body struct {
			Data       []map[string]any
			Pagination catalogPagination
		}
		response, err := fetch(page)
		if err := typedJSON[T](response, err, "catalog candidates", &body); err != nil {
			return nil, err
		}
		p := body.Pagination
		if page == 1 {
			first = p
		}
		if !p.complete(page, int64(len(body.Data))) || p.PageSize != first.PageSize || p.Total != first.Total {
			return nil, fmt.Errorf("catalog returned invalid pagination for page %d", page)
		}
		result = append(result, body.Data...)
		if page == first.TotalPages {
			return result, nil
		}
	}
}
