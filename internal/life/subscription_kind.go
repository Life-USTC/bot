package life

import (
	"context"
	"errors"
	"math"

	"github.com/Life-USTC/client-core/server/openapi"
)

var ErrUnconfirmedSubscriptionKind = errors.New("could not confirm subscription role")

func (c *Client) SetSubscriptionKind(ctx context.Context, token string, jwID int64, kind string) (map[string]any, error) {
	value := openapi.SubscriptionKindUpdateRequestSchemaKind(kind)
	if jwID <= 0 || jwID > math.MaxInt32 || !value.Valid() {
		return nil, errors.New("a section JW ID from 1 to 2147483647 and a valid subscription kind are required")
	}
	var out map[string]any
	resp, err := c.Typed(ctx, token).PatchApiWorkspaceSubscriptionsJwId(ctx, jwID, openapi.SubscriptionKindUpdateRequestSchema{Kind: value})
	stage, err := typedJSONWithStage[openapi.SubscriptionKindUpdateResponseSchema](resp, err, "update subscription kind", &out)
	if err := writeResponseError(resp, stage, err, ErrUnconfirmedSubscriptionKind); err != nil {
		return nil, err
	}
	if out["sectionJwId"] != float64(jwID) || out["kind"] != kind {
		return nil, ErrUnconfirmedSubscriptionKind
	}
	return out, nil
}
