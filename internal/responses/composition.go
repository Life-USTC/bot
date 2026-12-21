package responses

import (
	"context"
	"errors"
	"strings"
)

// Composition is a document of typed components, never a Typst file.
type Composition struct {
	Blocks []CompositionBlock `json:"blocks"`
}
type CompositionBlock struct {
	Kind   string     `json:"kind" jsonschema:"description=formula or heading or table or metric or note or flow or timeline or bars"`
	Text   string     `json:"text,omitempty" jsonschema:"description=Typst math body for formula or literal text for heading metric note"`
	Header []string   `json:"header,omitempty" jsonschema:"description=Table column names"`
	Rows   [][]string `json:"rows,omitempty" jsonschema:"description=Table rows or diagram pairs of strings"`
}

func (c Composition) PlainText() string {
	var lines []string
	for _, b := range c.Blocks {
		if b.Text != "" {
			lines = append(lines, b.Text)
		}
		if len(b.Header) > 0 {
			lines = append(lines, strings.Join(b.Header, " · "))
		}
		for _, row := range b.Rows {
			lines = append(lines, strings.Join(row, " · "))
		}
	}
	return strings.Join(lines, "\n")
}

type CompositionRenderer interface {
	RenderComposition(context.Context, Composition) ([]byte, int, int, error)
}

func (r RemoteRenderer) RenderComposition(ctx context.Context, c Composition) ([]byte, int, int, error) {
	if strings.TrimSpace(r.Endpoint) == "" {
		return nil, 0, 0, errors.New("no render endpoint")
	}
	return r.renderPayload(ctx, r.Endpoint, "composition", c)
}

// Return only validator/compiler feedback to the model, never transport
// diagnostics containing a deployment address.
func CompositionDiagnostic(err error) (string, bool) {
	if !errors.Is(err, errRenderPayload) {
		return "", false
	}
	_, detail, ok := strings.Cut(err.Error(), "Unprocessable Entity: ")
	if !ok {
		return "Invalid card. Check block structure and size.", true
	}
	return strings.TrimSpace(detail), true
}
