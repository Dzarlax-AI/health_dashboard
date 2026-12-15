package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
)

// The private server exposes one bounded aggregate, with no caller-selectable
// tenant, dates, SQL or raw results. Never register this on a public transport.
func PatternSearch(db *storage.DB, schema string) storage.PatternSearch {
	return func(ctx context.Context, seed storage.PatternSeed) ([]storage.Pattern, error) {
		if db == nil || schema == "" {
			return nil, errors.New("missing profile")
		}
		return callPatterns(ctxdb.WithDB(ctx, db, schema), db, schema, func(c context.Context) ([]storage.Pattern, error) { return db.ReadPatterns(c, seed) })
	}
}
func callPatterns(ctx context.Context, db *storage.DB, schema string, read func(context.Context) ([]storage.Pattern, error)) ([]storage.Pattern, error) {
	const name = "compare_personal_patterns"
	srv := server.NewMCPServer("health-patterns", "1", server.WithToolCapabilities(false))
	srv.AddTool(newReadOnlyTool(name), func(c context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if db == nil || schema == "" || ctxdb.FromContext(c) != db || ctxdb.SchemaFromContext(c) != schema || c.Err() != nil {
			return mcp.NewToolResultError("profile mismatch"), nil
		}
		result, err := read(c)
		if err != nil {
			return mcp.NewToolResultError("comparison unavailable"), nil
		}
		return jsonResult(result)
	})
	cl, err := client.NewInProcessClient(srv)
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	if err = cl.Start(ctx); err != nil {
		return nil, err
	}
	var init mcp.InitializeRequest
	init.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	init.Params.ClientInfo = mcp.Implementation{Name: "health-worker", Version: "1"}
	if _, err = cl.Initialize(ctx, init); err != nil {
		return nil, err
	}
	var req mcp.CallToolRequest
	req.Params.Name = name
	res, err := cl.CallTool(ctx, req)
	if err != nil {
		return nil, err
	}
	if res == nil || res.IsError || len(res.Content) != 1 {
		return nil, errors.New("pattern read failed")
	}
	content, ok := res.Content[0].(mcp.TextContent)
	var out []storage.Pattern
	if !ok || json.Unmarshal([]byte(content.Text), &out) != nil || len(out) > 9 {
		return nil, errors.New("invalid pattern result")
	}
	return out, nil
}
