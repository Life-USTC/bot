package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Life-USTC/Bot/internal/commands"
	"github.com/Life-USTC/Bot/internal/message"
)

func TestVoiceDecodeBoundaries(t *testing.T) {
	for _, tc := range []struct{ header, want string }{
		{"ID3\x04", "mp3"}, {"\xff\xfb", "mp3"}, {"\xff\xf1", "aac"}, {"#!AMR\n", "amr"}, {"#!AMR-WB\n", "amr"}, {"fLaC", "flac"}, {"....ftypM4A ", "mov"}, {"\x02#!SILK_V3", "silk"}, {"#!SILK_V3", "silk"}, {"#EXTM3U\nfile:///etc/hosts", ""}, {"RIFF", ""}, {"OggS", ""}, {"%PDF", ""},
	} {
		if got := compressedVoice(append([]byte(tc.header), make([]byte, 32)...)); got != tc.want {
			t.Errorf("%q: got %q", tc.header, got)
		}
	}
	if voiceFormat(voiceWAV(make([]byte, maxVoicePCM))) != "wav" {
		t.Fatal("120s PCM rejected")
	}
	for _, tc := range []struct {
		data []byte
		hint string
	}{
		{[]byte("not audio"), "重新录"},
		{[]byte("\x02#!SILK_V3\xff\x03x"), "重新录"},
		{append([]byte("#!SILK_V3"), bytes.Repeat([]byte{1, 0, 42}, 6001)...), "分段"},
		{make([]byte, maxASRBytes+1), "太大"},
		{voiceWAV(make([]byte, maxVoicePCM+2)), "分段"},
	} {
		record, err := new(AttachmentParser).transcribe(t.Context(), message.InputMedia{Kind: message.InputMediaAudio, Name: "fake.wav"}, tc.data)
		if err != nil || record.Status != AttachmentStatusUnsupported || !strings.Contains(record.Reason, tc.hint) || strings.ContainsAny(record.Reason, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			t.Errorf("unexpected hint: %s (%v)", record.Reason, err)
		}
	}
}

func TestVoiceDecoderRejectsPartialOutput(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   error
	}{
		{"printf ab; exit 1", errInvalidVoice},
		{"printf a", errInvalidVoice},
		{"cat", errLongVoice},
	} {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", tc.script)
		if wav, err := readVoicePCM(cmd, make([]byte, maxVoicePCM+2)); !errors.Is(err, tc.want) || wav != nil {
			t.Errorf("decoder: %d bytes, %v", len(wav), err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := decodeVoice(ctx, []byte("ID3\x04abcdefghijk")); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestCompressedRecordingToASR(t *testing.T) {
	ffmpeg, err := audioTool("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != deepSeekASRPath {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(f)
		if err != nil || h.Filename != "voice.wav" || voiceFormat(data) != "wav" {
			t.Error("expected converted audio")
		}
		_, _ = io.WriteString(w, `{"text":"明天有课吗","duration_ms":1000}`)
	}))
	defer server.Close()
	p, err := NewAttachmentParser(AttachmentParserConfig{APIKey: "test", BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"mp3", "m4a", "aac", "flac"} {
		path := filepath.Join(dir, "clip."+ext)
		cmd := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=500:duration=1", path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		clip, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		record, err := p.transcribe(t.Context(), message.InputMedia{Kind: message.InputMediaAudio, Name: "mislabeled.silk"}, clip)
		if err != nil || !strings.Contains(record.Text, "明天有课吗") {
			t.Fatalf("%s: %v %s", ext, err, record.Reason)
		}
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "voice-*")); len(files) > 0 {
		t.Fatal("temporary recording left behind")
	}
}

func TestFailedVoiceOnlyAnswersWithoutTools(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected call: %s", r.URL.Path)
		w.WriteHeader(400)
	}))
	defer server.Close()
	svc, err := New(t.Context(), Config{Enabled: true, APIKey: "test", BaseURL: server.URL, Model: "test"}, commands.Handler{}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	media := message.InputMedia{Kind: message.InputMediaAudio}
	for _, text := range []string{"", "[语音]", "[附件]", "请帮我转写这段录音。", "把这条语音转成文字", "语音转文字"} {
		response, ok := svc.HandleResponse(t.Context(), Input{Text: text, Media: []message.InputMedia{media}})
		if !ok || response.TextOrigin != commands.ResponseTextOriginHostAction || response.Text != "没能读取这条语音，请重新发一次。" {
			t.Fatalf("%q: %#v", text, response)
		}
	}
	failed := AttachmentRecord{Media: media, Status: AttachmentStatusFailed, Reason: "retry"}
	for _, in := range []Input{{Text: "转写这段录音，然后告诉我明天的课表"}, {ImageURLs: []string{"image"}}, {ReplyContext: &message.QuotedMessage{}}} {
		if voiceRetryHint(in, []AttachmentRecord{failed}) != "" {
			t.Fatal("dropped other input")
		}
	}
	if voiceRetryHint(Input{}, []AttachmentRecord{failed, failed}) != "" {
		t.Fatal("dropped second attachment")
	}
}

func TestStandaloneVoiceRetainsAttachmentSafeguards(t *testing.T) {
	m := message.InputMedia{Kind: message.InputMediaAudio}
	r := AttachmentRecord{Media: m, Status: AttachmentStatusExtracted, Text: "那返程呢"}
	in := Input{Text: "[语音]", Media: []message.InputMedia{m}}
	in.Identity.ConversationType = "private"
	if text, ok := standaloneVoice(in, []AttachmentRecord{r}); !ok || !strings.Contains(text, r.Text) || !attachmentTurn(withAttachmentTurn(t.Context(), in)) {
		t.Fatal("missing speech or write safeguard")
	}
	for _, change := range []func(*Input){
		func(i *Input) { i.Text = "请转写这段录音" },
		func(i *Input) { i.Identity.ConversationType = "group" },
		func(i *Input) { i.Forwarded = []message.ForwardedMessage{{}} },
		func(i *Input) { i.Media = append(i.Media, m) },
		func(i *Input) { i.ImageURLs = []string{"image"} },
	} {
		mixed := in
		change(&mixed)
		if _, ok := standaloneVoice(mixed, []AttachmentRecord{r}); ok {
			t.Fatal("mixed or shared recording treated as direct speech")
		}
	}
}
