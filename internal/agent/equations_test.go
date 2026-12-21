package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/responses"
)

type equationRenderer struct{ fail bool }

func (r equationRenderer) RenderComposition(_ context.Context, card responses.Composition) ([]byte, int, int, error) {
	if r.fail || len(card.Blocks) != 2 || card.Blocks[0].Kind != "formula" {
		return nil, 0, 0, fmt.Errorf("bad card")
	}
	return []byte("draft"), 200, 100, nil
}

func TestRecoverEquations(t *testing.T) {
	const original = "微分形式\n1. ∇·E = ρ/ε₀\n\n电场有源。\n2. ∇·B = 0\n磁场无源。\n积分形式\n1. ∮ E·dA = Q/ε₀\n2. ∮ B·dA = 0\n结束。"
	server := newAgentTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "电场有源") || strings.Contains(string(b), `"tools":[{`) {
			t.Error("unexpected context")
		}
		reply := `["nabla dot E = rho/epsilon_0","nabla dot B = 0","∮ E dot d A = Q/epsilon_0","∮ B dot d A = 0"]`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": reply}, "finish_reason": "stop"}}})
	}))
	defer server.Close()
	svc, err := New(t.Context(), Config{Enabled: true, APIKey: "test", BaseURL: server.URL, Model: "test", Renderer: equationRenderer{}}, commands.Handler{}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	c := composer{service: svc}
	got := c.recoverEquations(t.Context(), "说明物理意义", original)
	if text := cleanQQReply(replyImageReference.ReplaceAllString(got, "[图]")); len(c.drafts) != 2 || text != "微分形式\n[图]\n\n1. 电场有源。\n\n2. 磁场无源。\n积分形式\n[图]\n\n结束。" {
		t.Fatalf("%q", text)
	}
	for _, want := range []string{original, "x² = 1"} {
		svc.renderer = equationRenderer{fail: true}
		c = composer{service: svc}
		if got := c.recoverEquations(t.Context(), "公式", want); got != want {
			t.Fatal(got)
		}
	}
}
func TestSkipEquationRecovery(t *testing.T) {
	const eq = "∇·B = 0"
	for _, tc := range [][2]string{{"纯文字", eq}, {"不要图片", eq}, {"给我源码", eq}, {"", "1+1 = 2"}, {"", "面积为 2 m²，x = 1"}, {"", "![](img_existing)\n" + eq}, {"", "https://example.org/?x=²"}} {
		if got := (&composer{}).recoverEquations(t.Context(), tc[0], tc[1]); got != tc[1] {
			t.Fatal(got)
		}
	}
}
