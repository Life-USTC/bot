package life

import (
	"context"
	"fmt"

	"github.com/Life-USTC/client-core/server/openapi"
)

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

// SectionCandidates checks every page before deciding whether an exact
// class code uniquely identifies a favorite in this semester.
func (c *Client) SectionCandidates(ctx context.Context, query string, semesterID int64) ([]map[string]any, error) {
	var result []map[string]any
	var first catalogPagination
	for page := int64(1); ; page++ {
		var body struct {
			Data       []map[string]any
			Pagination catalogPagination
		}
		response, err := c.Typed(ctx, "").ListSections(ctx, &openapi.ListSectionsParams{
			Search: &query, SemesterId: &semesterID, Page: &page, PageSize: int64Ptr(100),
		})
		if err := typedJSON[openapi.PaginatedSectionResponseSchema](response, err, "catalog candidates", &body); err != nil {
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
