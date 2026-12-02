package mcp

import (
	"context"
	"encoding/json"
)

func (s *Session) Resources(ctx context.Context) (string, error) {
	result, err := s.Session.Resources(ctx)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(result)
	return string(data), err
}

func (s *Session) ReadResource(ctx context.Context, uri string) (string, error) {
	result, err := s.Session.ReadResource(ctx, uri)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(result)
	return string(data), err
}

func (s *Session) Prompts(ctx context.Context) (string, error) {
	result, err := s.Session.Prompts(ctx)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(result)
	return string(data), err
}

func (s *Session) GetPrompt(ctx context.Context, name string, arguments map[string]string) (string, error) {
	result, err := s.Session.GetPrompt(ctx, name, arguments)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(result)
	return string(data), err
}
