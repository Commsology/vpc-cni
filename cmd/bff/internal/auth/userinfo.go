package auth

import (
	"context"

	authzv1 "k8s.io/api/authorization/v1"
)

// UserInfo holds user identity information
type UserInfo struct {
	Name   string
	Groups []string
	// UID and Extra come from the token review. Extra carries the token's
	// scopes, so an access review judges a scoped token by its scope.
	UID   string
	Extra map[string][]string
}

// ReviewExtra is Extra in the form an access review takes.
func (u *UserInfo) ReviewExtra() map[string]authzv1.ExtraValue {
	if len(u.Extra) == 0 {
		return nil
	}
	out := make(map[string]authzv1.ExtraValue, len(u.Extra))
	for k, v := range u.Extra {
		out[k] = authzv1.ExtraValue(v)
	}
	return out
}

// GetUserFromContext extracts user info from context
func GetUserFromContext(ctx context.Context) *UserInfo {
	val := ctx.Value(userInfoContextKey)
	if val == nil {
		return nil
	}
	return val.(*UserInfo)
}

// ContextKey type for user info in context
type contextKeyType string

const userInfoContextKey contextKeyType = "user-info"

// WithUserInfo adds user info to context
func WithUserInfo(ctx context.Context, user *UserInfo) context.Context {
	return context.WithValue(ctx, userInfoContextKey, user)
}

const tokenContextKey contextKeyType = "caller-token"

// WithToken keeps the caller's bearer token for the Kubernetes calls made on
// the caller's behalf. It is never logged or returned in a response.
func WithToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, tokenContextKey, token)
}

// TokenFromContext returns the caller's bearer token, or "" when the gate has
// not set one.
func TokenFromContext(ctx context.Context) string {
	t, _ := ctx.Value(tokenContextKey).(string)
	return t
}
