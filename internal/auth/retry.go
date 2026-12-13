package auth

import (
	"context"
	"errors"

	"github.com/Life-USTC/Bot/internal/life"
	"github.com/Life-USTC/Bot/internal/store"
)

var ErrRefreshUnavailable = errors.New("login refresh temporarily unavailable")

func WithRefresh[T any](ctx context.Context, manager *Manager, ident store.Identity, token string, fetch func(string) (T, error)) (T, error) {
	data, _, err := WithRefreshToken(ctx, manager, ident, token, fetch)
	return data, err
}

// WithRefreshToken returns the token used for the final request so callers
// performing several reads can continue with a renewed token.
func WithRefreshToken[T any](ctx context.Context, manager *Manager, ident store.Identity, token string, fetch func(string) (T, error)) (T, string, error) {
	data, err := fetch(token)
	if manager == nil || !life.IsUnauthorized(err) {
		return data, token, err
	}
	if ctx.Err() != nil {
		return data, token, ctx.Err()
	}
	refreshed, refreshErr := manager.Refresh(ctx, ident)
	if ctx.Err() != nil {
		return data, token, ctx.Err()
	}
	if refreshErr != nil {
		if NeedsLogin(refreshErr) {
			return data, token, err
		}
		// The 401 rejected only this access token. Returning it here would
		// start a new login and discard the user's saved refresh token.
		return data, token, ErrRefreshUnavailable
	}
	data, err = fetch(refreshed)
	return data, refreshed, err
}

func WithRefreshVoid(ctx context.Context, manager *Manager, ident store.Identity, token string, fetch func(string) error) error {
	_, err := WithRefresh(ctx, manager, ident, token, func(token string) (struct{}, error) {
		return struct{}{}, fetch(token)
	})
	return err
}
