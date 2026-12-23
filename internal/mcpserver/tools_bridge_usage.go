package mcpserver

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
)

func bridgeUsageTools(s *mcp.Server, a *agentapi.API) {
	add(s, "bridge_usage", "Read-only summary of Host usage estimates saved on Frosty delivery step receipts for the last 24 hours: run starts, hourly starts, coverage counts and token and estimated cost totals by model family. Estimates only, not charges or quota; retained Frosty records only, not complete Host history.", func(ctx context.Context, _ struct{}) (string, error) {
		u, err := a.BridgeUsage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", errors.New("usage is unavailable")
		}
		data, err := json.Marshal(u)
		if err != nil {
			return "", errors.New("usage is unavailable")
		}
		return string(data), nil
	})
}
