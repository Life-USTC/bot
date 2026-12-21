package agent

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/Bot/internal/message"
)

func testWave() []byte {
	b := make([]byte, 204)
	copy(b, "RIFF")
	copy(b[8:], "WAVEfmt ")
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 8000)
	binary.LittleEndian.PutUint32(b[28:], 16000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	binary.LittleEndian.PutUint32(b[40:], uint32(len(b)-44))
	return b
}

func TestDeepSeekVoiceSkipsExistingTranscriptsAndRejectsUnsupportedAudio(t *testing.T) {
	var downloads, asr atomic.Int32
	wav := testWave()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/clip", "/invalid":
			downloads.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("authorization sent to audio source")
			}
			if r.URL.Path == "/invalid" {
				_, _ = io.WriteString(w, "#!SILK_V3")
				return
			}
			_, _ = w.Write(wav)
		case deepSeekASRPath:
			asr.Add(1)
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer voice-key" {
				t.Error("wrong ASR credentials")
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = r.MultipartForm.RemoveAll() }()
			if len(r.MultipartForm.Value) != 0 || len(r.MultipartForm.File) != 1 {
				t.Error("ASR accepts only a file")
			}
			file, head, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			payload, err := io.ReadAll(file)
			_ = file.Close()
			if err != nil || !bytes.Equal(payload, wav) || head.Filename != "voice.wav" {
				t.Error("changed ASR audio")
			}
			_, _ = io.WriteString(w, `{"text":"请取消提醒","duration_ms":2100}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	p, err := NewAttachmentParser(AttachmentParserConfig{APIKey: "voice-key", BaseURL: server.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	acc := &usageAccumulator{}
	input := []message.InputMedia{
		{Kind: message.InputMediaAudio, URL: server.URL + "/forbidden", Transcript: "  已有转写  "},
		{Kind: message.InputMediaAudio, URL: server.URL + "/clip"},
		{Kind: message.InputMediaAudio, URL: server.URL + "/invalid", Name: "not-really.wav"},
		{Kind: message.InputMediaAudio, URL: server.URL + "/oversize", Size: maxASRBytes + 1},
		{Kind: message.InputMediaVideo, URL: server.URL + "/video"},
	}
	// A second representation, e.g. a forwarded reference, may be the only
	// copy carrying the platform transcript.
	duplicate := message.InputMedia{Kind: message.InputMediaAudio, URL: input[0].URL, Name: "copy.wav"}
	result, err := p.Parse(withUsageAccumulator(t.Context(), acc), append([]message.InputMedia{duplicate}, input...))
	if err != nil || len(result.Records) != len(input) {
		t.Fatalf("records %v err=%v", result, err)
	}
	for i, r := range result.Records {
		if (i < 2 && r.Status != AttachmentStatusExtracted) || (i >= 2 && r.Status != AttachmentStatusUnsupported) {
			t.Fatalf("record %d: %v", i, r.Status)
		}
	}
	for _, want := range []string{"已有转写", "未分析原始音频", "请取消提醒", "不受信任", "不要假装"} {
		if !strings.Contains(result.ContextText(), want) {
			t.Errorf("missing %q", want)
		}
	}
	if downloads.Load() != 2 || asr.Load() != 1 {
		t.Fatalf("downloads %d ASR calls %d", downloads.Load(), asr.Load())
	}
	if got := acc.snapshot(); got.CostNanoCNY != 325000 || got.ModelRequests != 0 {
		t.Errorf("transcription usage %#v", got)
	}
}

func TestVoiceContainerValidation(t *testing.T) {
	wav := testWave()
	if supportedAudioFormat(wav) != "wav" {
		t.Fatal("valid WAV rejected")
	}
	for _, i := range []int{0, 7, 11, 16, 22, 27, 35, 40, 104} {
		if supportedAudioFormat(wav[:i]) != "" {
			t.Errorf("truncated WAV accepted at %d", i)
		}
	}
	for _, offset := range []int{16, 20, 22, 24, 28, 32, 34, 40} {
		invalid := bytes.Clone(wav)
		invalid[offset] = 0xff
		if supportedAudioFormat(invalid) != "" {
			t.Errorf("invalid WAV field accepted at %d", offset)
		}
	}
	longWave := append(bytes.Clone(wav[:44]), make([]byte, 120*16000+2)...)
	binary.LittleEndian.PutUint32(longWave[4:], uint32(len(longWave)-8))
	binary.LittleEndian.PutUint32(longWave[40:], uint32(len(longWave)-44))
	if supportedAudioFormat(longWave) != "" {
		t.Fatal("WAV over 120 seconds accepted")
	}
	opus := append(make([]byte, 28), []byte("OpusHead\x01\x01\x00\x00\x80\xbb\x00\x00\x00\x00\x00")...)
	copy(opus, "OggS")
	opus[5] = 2
	opus[26] = 1
	opus[27] = 19
	binary.LittleEndian.PutUint16(opus[38:], 312)
	last := make([]byte, 31)
	copy(last, "OggS")
	last[5], last[18], last[26], last[27] = 4, 1, 1, 3
	binary.LittleEndian.PutUint64(last[6:], 120*48000+312)
	if supportedAudioFormat(opus) != "" {
		t.Fatal("accepted Opus header without audio")
	}
	end := len(opus)
	opus = append(opus, last...)
	if supportedAudioFormat(opus) != "ogg" {
		t.Fatal("120 second Opus rejected")
	}
	for _, bad := range [][]byte{opus[:end+28], append(bytes.Clone(opus), last...)} {
		if supportedAudioFormat(bad) != "" {
			t.Fatal("truncated or chained Opus accepted")
		}
	}
	opus[end+6]++
	if supportedAudioFormat(opus) != "" {
		t.Fatal("Opus over 120 seconds accepted")
	}
	opus[end+6]--
	copy(opus[28:], "vorbisxx")
	if supportedAudioFormat(opus) != "" {
		t.Fatal("non-Opus Ogg accepted")
	}
}

func TestDeepSeekCostByModelAndBeijingTime(t *testing.T) {
	peak := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		cost int64
	}{{deepSeekFlash, 5020}, {deepSeekPro, 18150}} {
		u := tokenUsage{Model: tc.name, CachedTokens: 1, CacheMissTokens: 1, CompletionTokens: 1}
		if estimatedChatCost(u, peak) != 2*tc.cost || estimatedChatCost(u, peak.Add(3*time.Hour)) != tc.cost || estimatedChatCost(u, peak.Add(-24*time.Hour)) != tc.cost {
			t.Fatalf("unexpected pricing for %s", tc.name)
		}
	}
}
