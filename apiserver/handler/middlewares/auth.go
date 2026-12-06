package middlewares

import (
	"context"
)

// userContextKey is the context key an auth middleware uses to hand the authenticated user id to the handlers.
// The apiserver ships no auth middleware itself; downstream modules install one and set the key through
// ContextWithUserID.
type userContextKey struct{}

const DefaultUserID = 1

func ContextWithUserID(ctx context.Context, userID int64) context.Context {
	return context.WithValue(ctx, userContextKey{}, userID)
}

// UserIDFromContext returns the user id stored by an auth middleware, or false when the request was not
// identified. Handlers decide what an unidentified request means; the chat flow falls back to the default user
// so that the standalone server keeps working without auth.
func UserIDFromContext(ctx context.Context) (int64, bool) {
	value, ok := ctx.Value(userContextKey{}).(int64)
	if !ok {
		return DefaultUserID, false
	}

	return value, ok
}
