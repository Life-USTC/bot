package agent

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"

	"github.com/Life-USTC/Bot/internal/message"
)

const maxASRBytes = 8 << 20

func (p *AttachmentParser) parseAudio(ctx context.Context, media message.InputMedia) (AttachmentRecord, error) {
	record := AttachmentRecord{Media: media}
	if text := strings.TrimSpace(media.Transcript); text != "" {
		record.Status = AttachmentStatusExtracted
		record.Text = "平台提供的语音转写（可能有识别错误，未分析原始音频）：\n" + text
		return record, nil
	}
	if p == nil || !p.configured || media.URL == "" {
		record.Status = AttachmentStatusUnsupported
		record.Reason = "没能读取这条语音，请重新发一次。"
		return record, nil
	}
	if media.Size > maxASRBytes {
		return unsupportedAudio(media, "音频太大了，请分段发送。"), nil
	}
	data, err := p.voiceBytes(ctx, media.URL)
	if errors.Is(err, errAttachmentTooLarge) {
		return unsupportedAudio(media, "音频太大了，请分段发送。"), nil
	}
	if err != nil {
		return record, err
	}
	return p.transcribe(ctx, media, data)
}

// OneBot may put the recording itself in record.url or record.file.
// Keep this scheme out of the generic document and image downloaders.
func (p *AttachmentParser) voiceBytes(ctx context.Context, source string) ([]byte, error) {
	encoded, inline := strings.CutPrefix(source, "base64://")
	if !inline {
		return p.downloadAtMost(ctx, source, maxASRBytes)
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxASRBytes) {
		return nil, errAttachmentTooLarge
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return nil, errInvalidVoice
	}
	// The final quartet may decode to one more byte than the limit.
	if len(data) > maxASRBytes {
		return nil, errAttachmentTooLarge
	}
	return data, nil
}

func unsupportedAudio(media message.InputMedia, reason string) AttachmentRecord {
	return AttachmentRecord{Media: media, Status: AttachmentStatusUnsupported, Reason: reason}
}

func (p *AttachmentParser) transcribe(ctx context.Context, media message.InputMedia, data []byte) (AttachmentRecord, error) {
	if len(data) > maxASRBytes {
		return unsupportedAudio(media, "音频太大了，请分段发送。"), nil
	}
	ext := voiceFormat(data)
	if ext == "" {
		converted, err := decodeVoice(ctx, data)
		if ctx.Err() != nil {
			return AttachmentRecord{Media: media}, ctx.Err()
		}
		if errors.Is(err, errLongVoice) {
			ext = "long"
		} else if err != nil {
			return unsupportedAudio(media, "这条语音没能识别，请重新录一条，或直接打字。"), nil
		} else {
			data = converted
			ext = "wav"
		}
	}
	if ext == "long" {
		return unsupportedAudio(media, "这段语音超过 2 分钟，请分段发送。"), nil
	}
	var result struct {
		Text       string `json:"text"`
		DurationMS int64  `json:"duration_ms"`
	}
	record := AttachmentRecord{Media: media}
	if err := p.submitMedia(ctx, deepSeekASRPath, "voice."+ext, "", data, &result); err != nil {
		return record, err
	}
	if strings.TrimSpace(result.Text) == "" || result.DurationMS <= 0 || result.DurationMS > 120000 {
		return record, errors.New("invalid audio transcript")
	}
	recordMediaCost(ctx, ((result.DurationMS+999)/1000)*390_000_000/3600)
	record.Status = AttachmentStatusExtracted
	record.Text = "语音自动转写（可能有识别错误）：\n" + result.Text
	return record, nil
}

// QQ media names and MIME types can disagree with the bytes (e.g. a Silk
// recording called .wav). Check the container before sending any raw audio.
func voiceFormat(data []byte) string {
	if len(data) > maxASRBytes || len(data) < 12 {
		return ""
	}
	if string(data[:4]) == "OggS" {
		return opusFormat(data)
	}
	if string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return ""
	}
	le := binary.LittleEndian
	var perSecond, blockSize, samples int64
	for rest := data[12:]; len(rest) >= 8; {
		n := int64(le.Uint32(rest[4:8]))
		if n > int64(len(rest)-8) {
			return ""
		}
		switch string(rest[:4]) {
		case "fmt ":
			if n < 16 || perSecond != 0 || le.Uint16(rest[8:10]) != 1 || le.Uint16(rest[22:24]) != 16 {
				return ""
			}
			channels := le.Uint16(rest[10:12])
			if channels != 1 && channels != 2 {
				return ""
			}
			rate := le.Uint32(rest[12:16])
			switch rate {
			case 8000, 16000, 22050, 24000, 32000, 44100, 48000:
				blockSize = int64(channels) * 2
				perSecond = int64(rate) * blockSize
				if int64(le.Uint16(rest[20:22])) != blockSize || int64(le.Uint32(rest[16:20])) != perSecond {
					return ""
				}
			default:
				return ""
			}
		case "data":
			if blockSize == 0 || n%blockSize != 0 {
				return ""
			}
			samples += n
		}
		next := 8 + n + n%2
		if next > int64(len(rest)) {
			return ""
		}
		rest = rest[next:]
	}
	if samples > 120*perSecond {
		return "long"
	}
	if samples > 0 {
		return "wav"
	}
	return ""
}

// RFC 7845 §4 defines duration using the final granule position, less the
// initial pre-skip, at 48 kHz regardless of the original sampling rate.
// Accept a single complete stream, without decoding the speech locally.
func opusFormat(data []byte) string {
	le := binary.LittleEndian
	var serial uint32
	var skip uint64
	for page := uint32(0); len(data) >= 27; page++ {
		head := 27 + int(data[26])
		if string(data[:4]) != "OggS" || data[4] != 0 || head > len(data) || le.Uint32(data[18:]) != page {
			return ""
		}
		end := head
		for _, n := range data[27:head] {
			end += int(n)
		}
		if end > len(data) {
			return ""
		}
		if page == 0 {
			h := data[head:end]
			if data[5] != 2 || len(h) < 19 || string(h[:8]) != "OpusHead" || h[8] != 1 || (h[9] != 1 && h[9] != 2) {
				return ""
			}
			skip = uint64(le.Uint16(h[10:]))
			serial = le.Uint32(data[14:])
		} else if data[5]&2 != 0 || le.Uint32(data[14:]) != serial {
			return ""
		}
		if data[5]&4 != 0 {
			last := le.Uint64(data[6:])
			if end != len(data) || last <= skip {
				return ""
			}
			if last-skip > 120*48000 {
				return "long"
			}
			return "ogg"
		}
		data = data[end:]
	}
	return ""
}
