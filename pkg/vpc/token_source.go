package vpc

import (
	"context"
	"fmt"

	"github.com/IBM/go-sdk-core/v5/core"
)

// NewIAMTokenSource returns a token-source function that fetches an IAM bearer
// token using the supplied API key.  The IamAuthenticator is constructed once
// so the SDK can cache and refresh the token transparently.
func NewIAMTokenSource(apiKey string) func(ctx context.Context) (string, error) {
	auth := &core.IamAuthenticator{ApiKey: apiKey}
	return func(_ context.Context) (string, error) {
		token, err := auth.GetToken()
		if err != nil {
			return "", fmt.Errorf("IAM token fetch: %w", err)
		}
		return token, nil
	}
}
