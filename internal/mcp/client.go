package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	coremcp "github.com/Life-USTC/client-core/server/mcp"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

// Client adapts shared MCP sessions for an agent invocation.
type Client struct {
	client *coremcp.Client
}

type Session struct {
	*coremcp.Session
}

func IsAuthorizationRequired(err error) bool {
	return coremcp.IsAuthorizationRequired(err)
}

func New(baseURL string, httpClient *http.Client) *Client {
	return &Client{client: coremcp.New(baseURL, httpClient, mcpgo.Implementation{
		Name:    "life-ustc-bot",
		Version: "1.0.0",
	})}
}

func (c *Client) OpenSession(ctx context.Context, token string) (*Session, error) {
	session, err := c.client.OpenSession(ctx, token)
	if err != nil {
		return nil, err
	}
	return &Session{Session: session}, nil
}

func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	return s.Session.Close()
}

func (s *Session) Call(ctx context.Context, name string, arguments map[string]any) (string, error) {
	result, err := s.Session.Call(ctx, name, arguments)
	if err != nil {
		return "", err
	}
	text := textFromToolResult(result)
	if result != nil && result.IsError {
		return "", newToolExecutionError(name, text)
	}
	return text, nil
}

func textFromToolResult(result *mcpgo.CallToolResult) string {
	if result == nil {
		return ""
	}
	var b strings.Builder
	for _, content := range result.Content {
		switch typed := content.(type) {
		case mcpgo.TextContent:
			b.WriteString(typed.Text)
		case *mcpgo.TextContent:
			b.WriteString(typed.Text)
		default:
			if data, err := json.Marshal(content); err == nil {
				b.Write(data)
			}
		}
	}
	if b.Len() == 0 && result.StructuredContent != nil {
		if data, err := json.Marshal(result.StructuredContent); err == nil {
			b.Write(data)
		}
	}
	return b.String()
}
