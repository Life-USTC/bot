package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Life-USTC/Bot/internal/message"
)

const (
	deepSeekFilesPath = "/files"
	deepSeekOCRPath   = "/v1/tools/ocr"
	deepSeekASRPath   = "/v1/tools/asr"
	deepSeekFileTTL   = time.Hour
)

var errIncompleteOCR = errors.New("incomplete OCR result")

func (p *AttachmentParser) parseDocument(ctx context.Context, media message.InputMedia, data []byte) (AttachmentRecord, error) {
	record := AttachmentRecord{Media: media}
	filename := attachmentFilename(media)
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".xls", ".xlsx", ".epub", ".mobi":
		return p.nativeFile(ctx, media, data, "user_data")
	case ".ppt", ".pptx":
		// Slides often carry diagrams that a text-only extraction would drop.
		return p.nativeFile(ctx, media, data, "rich_layout_recognition")
	case ".doc", ".docx", ".pdf":
		// Send even all-ASCII PDFs to the document parser.
	default:
		if bytes.HasPrefix(data, []byte("RIFF")) || bytes.HasPrefix(data, []byte("OggS")) {
			return p.transcribe(ctx, media, data)
		}
		if utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 && !bytes.HasPrefix(data, []byte("%PDF-")) {
			record.Text = strings.TrimPrefix(string(data), "\uFEFF")
			if strings.TrimSpace(record.Text) == "" {
				return record, errors.New("empty text attachment")
			}
			record.Status = AttachmentStatusExtracted
			return record, nil
		}
		if kind := http.DetectContentType(data); !strings.HasPrefix(kind, "image/") && kind != "application/pdf" && !bytes.HasPrefix(data, []byte("PK\x03\x04")) && !bytes.HasPrefix(data, []byte("\xd0\xcf\x11\xe0")) {
			record.Status = AttachmentStatusUnsupported
			record.Reason = "不支持此文件格式，请发送 PDF、Office 文档或 UTF-8 文本"
			return record, nil
		}
	}
	var result struct {
		PageCount int `json:"page_count"`
		Pages     []struct {
			Index        *int   `json:"index"`
			Text         string `json:"text"`
			FinishReason string `json:"finish_reason"`
		} `json:"pages"`
	}
	if err := p.submitMedia(ctx, deepSeekOCRPath, filename, "text_recognition", data, &result); err != nil {
		return record, err
	}
	if result.PageCount < 1 || result.PageCount > 1000 || len(result.Pages) != result.PageCount {
		return record, errIncompleteOCR
	}
	recordMediaCost(ctx, int64(result.PageCount)*1_500_000)
	var text strings.Builder
	for i, page := range result.Pages {
		if page.Index == nil || *page.Index != i || page.FinishReason != "stop" {
			return record, errIncompleteOCR
		}
		if i > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(page.Text)
	}
	if strings.TrimSpace(text.String()) == "" {
		return record, errIncompleteOCR
	}
	record.Text = text.String()
	record.Status = AttachmentStatusExtracted
	return record, nil
}

// The Files API returns only a reference, never the original or parsed bytes.
// Set expiry during upload so even an interrupted request cannot leave a
// permanent file. The reference is reusable for follow-ups and durable retries.
func (p *AttachmentParser) nativeFile(ctx context.Context, media message.InputMedia, data []byte, purpose string) (AttachmentRecord, error) {
	record := AttachmentRecord{Media: media}
	var result struct {
		ID        string `json:"id"`
		CreatedAt int64  `json:"created_at"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := p.submitMedia(ctx, deepSeekFilesPath, attachmentFilename(media), purpose, data, &result); err != nil {
		return record, err
	}
	if !strings.HasPrefix(result.ID, "file-") || len(result.ID) > 256 || strings.ContainsAny(result.ID, "/\\?# \t\r\n") || result.ExpiresAt <= time.Now().Unix()+30 || result.ExpiresAt-result.CreatedAt != int64(deepSeekFileTTL/time.Second) {
		return record, errors.New("invalid temporary file reference")
	}
	record.Status = AttachmentStatusFile
	record.fileID, record.expiresAt = result.ID, result.ExpiresAt
	return record, nil
}

func (p *AttachmentParser) submitMedia(ctx context.Context, endpoint, filename, purpose string, data []byte, result any) error {
	if p == nil || !p.configured {
		return errors.New("文件解析服务未配置")
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	// DeepSeek expects purpose before the file part. ASR accepts only file.
	if purpose != "" {
		if err := form.WriteField("purpose", purpose); err != nil {
			return err
		}
	}
	if endpoint == deepSeekFilesPath {
		if err := form.WriteField("expires_after[anchor]", "created_at"); err != nil {
			return err
		}
		if err := form.WriteField("expires_after[seconds]", fmt.Sprint(int64(deepSeekFileTTL/time.Second))); err != nil {
			return err
		}
	}
	part, err := form.CreateFormFile("file", filename)
	if err != nil {
		return err
	}
	if _, err = part.Write(data); err != nil {
		return err
	}
	if err = form.Close(); err != nil {
		return err
	}
	target := *p.baseURL
	target.Path = endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), &body)
	if err != nil {
		return errors.New("附件请求创建失败")
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return errors.New("附件服务请求失败")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("附件服务返回 HTTP %d", resp.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentResponseBytes+1))
	if err != nil || len(payload) > maxAttachmentResponseBytes || json.Unmarshal(payload, result) != nil {
		return errors.New("附件服务响应无效")
	}
	return nil
}
