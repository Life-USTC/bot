package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

const maxVoicePCM = 120 * 16000 * 2

var errLongVoice = errors.New("voice exceeds two minutes")
var errInvalidVoice = errors.New("invalid recording")

// Never let FFmpeg probe an arbitrary attachment as a playlist or URL.
func compressedVoice(b []byte) string {
	if len(b) < 12 {
		return ""
	}
	switch {
	case bytes.HasPrefix(b, []byte("#!SILK_V3")), bytes.HasPrefix(b, []byte("\x02#!SILK_V3")):
		return "silk"
	case bytes.HasPrefix(b, []byte("#!AMR\n")), bytes.HasPrefix(b, []byte("#!AMR-WB\n")):
		return "amr"
	case string(b[:4]) == "fLaC":
		return "flac"
	case string(b[4:8]) == "ftyp":
		switch string(b[8:12]) {
		case "M4A ", "M4B ", "isom", "mp41", "mp42", "3gp4", "3gp5", "3gp6":
			return "mov"
		}
	case b[0] == 0xff && b[1]&0xf6 == 0xf0:
		return "aac"
	case string(b[:3]) == "ID3", b[0] == 0xff && b[1]&0xe0 == 0xe0 && b[1]&6 != 0:
		return "mp3"
	case string(b[:4]) == "OggS" && len(b) >= 27:
		start := 27 + int(b[26])
		if start+7 <= len(b) && string(b[start:start+7]) == "\x01vorbis" {
			return "ogg"
		}
	}
	return ""
}

func audioTool(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil && runtime.GOOS == "darwin" {
		// launchd's default PATH excludes Homebrew.
		for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
			if p, e := exec.LookPath(filepath.Join(dir, name)); e == nil {
				return p, nil
			}
		}
	}
	return path, err
}

func decodeVoice(ctx context.Context, data []byte) ([]byte, error) {
	format := compressedVoice(data)
	if format == "" || len(data) > maxASRBytes {
		return nil, errInvalidVoice
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if format == "silk" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return decodeSilk(ctx, data, filepath.Join(filepath.Dir(exe), "silk-wasm", "lib", "index.cjs"))
	}
	ffmpeg, err := audioTool("ffmpeg")
	if err != nil {
		return nil, err
	}
	args := []string{"-nostdin", "-v", "error", "-xerror", "-threads", "1", "-f", format}
	input := "pipe:0"
	if format == "mov" {
		// Phone recordings often store the sample index at EOF. Give the
		// demuxer a private seekable file, with external track references off.
		f, err := os.CreateTemp("", "voice-*.m4a")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(f.Name()) }()
		_, err = f.Write(data)
		closeErr := f.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		args = append(args, "-protocol_whitelist", "file", "-enable_drefs", "0", "-use_absolute_path", "0")
		input = f.Name()
		data = nil
	} else {
		args = append(args, "-protocol_whitelist", "pipe")
	}
	args = append(args, "-i", input, "-map", "0:a:0", "-vn", "-sn", "-dn", "-ac", "1", "-ar", "16000", "-t", "121", "-f", "s16le", "pipe:1")
	return readVoicePCM(exec.CommandContext(ctx, ffmpeg, args...), data)
}

func decodeSilk(ctx context.Context, data []byte, module string) ([]byte, error) {
	// Bound the number of packets before passing a QQ recording to WASM.
	frames, ok := bytes.CutPrefix(bytes.TrimPrefix(data, []byte{2}), []byte("#!SILK_V3"))
	if !ok || len(frames) == 0 {
		return nil, errInvalidVoice
	}
	for count := 0; len(frames) > 0; count++ {
		if len(frames) < 2 {
			return nil, errInvalidVoice
		}
		size := int(binary.LittleEndian.Uint16(frames))
		if size == 65535 && len(frames) == 2 {
			break
		}
		if size == 0 || size > 1250 || size > len(frames)-2 {
			return nil, errInvalidVoice
		}
		if count >= 120*50 {
			return nil, errLongVoice
		}
		frames = frames[2+size:]
	}
	node, err := audioTool("node")
	if err != nil {
		return nil, err
	}
	const script = `const input = require('node:fs').readFileSync(0);
require(process.argv[1]).decode(input, 16000).then(r => process.stdout.write(r.data));`
	return readVoicePCM(exec.CommandContext(ctx, node, "-e", script, module), data)
}

func readVoicePCM(cmd *exec.Cmd, data []byte) ([]byte, error) {
	cmd.Env = []string{"LANG=C"}
	if data != nil {
		cmd.Stdin = bytes.NewReader(data)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	pcm, readErr := io.ReadAll(io.LimitReader(out, maxVoicePCM+1))
	if readErr != nil || len(pcm) > maxVoicePCM {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if len(pcm) > maxVoicePCM {
		return nil, errLongVoice
	}
	if readErr != nil || waitErr != nil || len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, errInvalidVoice
	}
	return voiceWAV(pcm), nil
}

// Mono 16 kHz signed 16-bit PCM, with exact lengths for the ASR parser.
func voiceWAV(pcm []byte) []byte {
	b := make([]byte, 44+len(pcm))
	copy(b, "RIFF")
	copy(b[8:], "WAVEfmt ")
	copy(b[36:], "data")
	le := binary.LittleEndian
	le.PutUint32(b[4:], uint32(len(b)-8))
	le.PutUint32(b[16:], 16)
	le.PutUint16(b[20:], 1)
	le.PutUint16(b[22:], 1)
	le.PutUint32(b[24:], 16000)
	le.PutUint32(b[28:], 32000)
	le.PutUint16(b[32:], 2)
	le.PutUint16(b[34:], 16)
	le.PutUint32(b[40:], uint32(len(pcm)))
	copy(b[44:], pcm)
	return b
}
