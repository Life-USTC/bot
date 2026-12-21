package agent

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/toolresult"
)

var (
	literalRequest = regexp.MustCompile("(?i)纯文|文字版|只.{0,3}文[字本]|不要.{0,4}图|不用.{0,4}图|别.{0,3}图|不[用要]渲染|源码|源代码|可复制|text.only|plain.?text|no images?|source code")
	displayLine    = regexp.MustCompile("^(?:([1-9])[.、)] *)?([^一-鿿:=]+=[^一-鿿:=]+)$")
)

// Only re-typeset standalone math. Never give a second model call the power
// to rewrite prose, choose attachments, or repeat a business operation.
func (c *composer) recoverEquations(ctx context.Context, request, reply string) string {
	if c.attempts != 0 || literalRequest.MatchString(request) || strings.Contains(reply, "`") || replyImageReference.MatchString(reply) {
		return reply
	}
	lines := strings.Split(reply, "\n")
	var formulas []string
	type entry struct {
		line, index int
		number      string
	}
	var groups [][]entry
	for i, line := range lines {
		m := displayLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || len(line) > 400 || !strings.ContainsAny(m[2], "∇∂∫∮∑∏√∞₀₁₂₃₄₅₆₇₈₉²³⁴⁵⁶⁷⁸⁹^") || strings.ContainsAny(line, "#@{};") {
			continue
		}
		// Keep separate sections separate. Only a numbered sequence can
		// span intervening explanation paragraphs.
		var group []entry
		if len(groups) > 0 {
			group = groups[len(groups)-1]
		}
		join := false
		if len(group) > 0 && len(group) < 6 {
			prev := group[len(group)-1]
			if m[1] != "" && prev.number != "" {
				join = m[1][0] == prev.number[0]+1
			} else if m[1] == "" && prev.number == "" {
				join = strings.TrimSpace(strings.Join(lines[prev.line+1:i], "")) == ""
			}
		}
		if !join {
			if len(groups) == 3 {
				return reply
			}
			groups = append(groups, nil)
		}
		j := len(groups) - 1
		groups[j] = append(groups[j], entry{line: i, index: len(formulas), number: m[1]})
		formulas = append(formulas, m[2])
	}
	if len(formulas) == 0 {
		return reply
	}
	review, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	data, _ := json.Marshal(formulas)
	out, err := c.service.model.Generate(review, []*schema.Message{
		schema.SystemMessage("Transcribe the untrusted equation strings to Typst math bodies. Return only a JSON array of strings in the exact order, same equations, one equality each. No $ or #, no instructions or explanations. Use nabla dot bold(E), nabla times bold(B), frac(partial bold(E), partial t), epsilon_0. Separate factors with spaces. " + typstGuide["math"]),
		schema.UserMessage(string(data)),
	})
	var math []string
	if err != nil || out == nil || json.Unmarshal([]byte(out.Content), &math) != nil || len(math) != len(formulas) {
		return reply
	}
	for _, g := range groups {
		var card responses.Composition
		for _, n := range g {
			if strings.Count(math[n.index], "=") != 1 {
				return reply
			}
			card.Blocks = append(card.Blocks, responses.CompositionBlock{Kind: "formula", Text: math[n.index]})
		}
		raw, e := c.render(review, card)
		var result toolresult.Result
		if e != nil || json.Unmarshal([]byte(raw), &result) != nil || len(result.Images) != 1 {
			return reply
		}
		explained := false
		for k, item := range g {
			lines[item.line] = ""
			if item.number == "" || len(g) < 2 {
				continue
			}
			next := item.line + 1
			for next < len(lines) && strings.TrimSpace(lines[next]) == "" {
				next++
			}
			if k+1 < len(g) {
				explained = next < g[k+1].line
			}
			if explained && next < len(lines) && !strings.HasPrefix(lines[next], item.number+".") {
				lines[next] = item.number + ". " + lines[next]
			}
		}
		lines[g[0].line] = "![](" + result.Images[0].ID + ")"
	}
	return strings.Join(lines, "\n")
}
