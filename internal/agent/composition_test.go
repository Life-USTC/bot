package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/responses"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/toolresult"
)

func TestCompositionDraftLifecycle(t *testing.T) {
	ctx := t.Context()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 1))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	server := newAgentTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/render" {
			if bytes.Contains(b, []byte("bad")) {
				http.Error(w, "unknown variable: bad", http.StatusUnprocessableEntity)
				return
			}
			_, _ = w.Write(buf.Bytes())
			return
		}
		if !bytes.Contains(b, []byte("data:image/png;base64,"+data)) || bytes.Contains(b, []byte(`"tools":[{`)) {
			t.Error("expected isolated review with exact PNG")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"visible"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	db, err := store.Open(t.TempDir() + "/bot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	svc, err := New(ctx, Config{Enabled: true, APIKey: "test", BaseURL: server.URL, Model: "test", Renderer: responses.RemoteRenderer{Endpoint: server.URL + "/render", Client: server.Client()}}, commands.Handler{Store: db}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	ident := store.Identity{Platform: "napcat", UserID: "42", ConversationType: "private", ConversationID: "42"}
	c := composer{service: svc, ident: ident}
	render := func(text string) toolresult.Result {
		out, e := c.render(ctx, responses.Composition{Blocks: []responses.CompositionBlock{{Kind: "formula", Text: text}}})
		var res toolresult.Result
		if e != nil || json.Unmarshal([]byte(out), &res) != nil || strings.Contains(out, data) {
			t.Fatalf("render %q %v", out, e)
		}
		return res
	}
	if res := render("bad"); res.Error == nil || !strings.Contains(res.Error.Message, "unknown variable") {
		t.Fatal(res)
	}
	first := render("x").Images[0].ID
	id := render("y").Images[0].ID
	if first == id || render("z").Status != "succeeded" {
		t.Fatal("expected distinct and unrestricted drafts")
	}
	for i, want := range []string{"invalid_input", "succeeded", "succeeded", "succeeded"} {
		target := id
		if i == 0 {
			target = "img_unknown"
		}
		out, e := c.inspect(ctx, inspectInput{ImageID: target, Expected: "y"})
		var res toolresult.Result
		if e != nil || json.Unmarshal([]byte(out), &res) != nil || res.Status != want {
			t.Fatalf("inspect %q %v", out, e)
		}
	}
	ref := "![](" + id + ")"
	selected, err := c.selectImages(ctx, "说明\n"+ref+"\n"+ref+"\n结论")
	if err != nil || strings.Contains(selected, id) {
		t.Fatal(selected, err)
	}
	for _, draft := range []string{first, id} {
		if _, found, e := db.CommandImage(ctx, ident, draft); e != nil || found {
			t.Fatal("draft persisted", e)
		}
	}
	parts := svc.responseWithImageReferences(ctx, ident, selected).Parts
	if len(parts) != 4 || parts[0].Text != "说明" || parts[1].Image == nil || !bytes.Equal(parts[1].Image.PNG, buf.Bytes()) || parts[2].Image == nil || !bytes.Equal(parts[2].Image.PNG, buf.Bytes()) || parts[3].Text != "结论" {
		t.Fatal(parts)
	}
	ident.UserID = "99"
	for _, p := range svc.responseWithImageReferences(ctx, ident, selected).Parts {
		if p.Image != nil {
			t.Fatal("cross-user image")
		}
	}
}
