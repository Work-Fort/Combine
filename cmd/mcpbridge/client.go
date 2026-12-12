package mcpbridge

import (
	"context"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

type apiClient struct {
	*apiclient.Client
}

func (c *apiClient) do(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	return c.Do(ctx, method, path, body)
}
