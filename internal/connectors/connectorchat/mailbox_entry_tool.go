package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
)

// MailboxEntryRoom exposes only the mailbox operations. Foreground acquisition
// belongs to the adapter; AcknowledgeEntries itself is a passive finalizer.
type MailboxEntryRoom interface {
	Mailbox(context.Context, MailboxRequest) (MailboxPage, error)
	Message(context.Context, string) (map[string]any, error)
	Notice(context.Context, string) (map[string]any, error)
	AcknowledgeEntries(context.Context, []string) (MailboxAcknowledgment, error)
}

// ValidateMailboxEntryTool runs before acquiring a room, so invalid arguments
// cannot select a thread or start a server. It accepts only the mailbox wire.
func ValidateMailboxEntryTool(method string, raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	switch method {
	case "inbox":
		var input MailboxRequest
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		_, err := MailboxQuery(input)
		return err
	case "message":
		var input MessageRequest
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		if identity.Validate(input.ID, "msg") != nil && identity.Validate(input.ID, "ntc") != nil {
			return errors.New("id must be a full message or private notice ID")
		}
		return nil
	case "acknowledge":
		var input AcknowledgeEntriesInput
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		_, err := EncodeMailboxAcknowledgment(input.IDs)
		return err
	default:
		return ErrUnsupportedToolMethod
	}
}

// ExecuteMailboxEntryTool uses the same selection and text for MCP, one-call
// tools and bridges. The presentation encoder measures the adapter's actual
// outer frame. Reading never acknowledges; only the explicit acknowledge case
// changes entry state, and only for the submitted IDs.
func ExecuteMailboxEntryTool(ctx context.Context, room MailboxEntryRoom, method string, raw []byte, presentation MailboxPresentation) (RenderedMailbox, error) {
	if err := ValidateMailboxEntryTool(method, raw); err != nil {
		return RenderedMailbox{}, err
	}
	if room == nil {
		return RenderedMailbox{}, errors.New("valid Teamup mailbox room is required")
	}
	if presentation.MaxBytes <= 0 || presentation.EncodedSize == nil || (method == "inbox" && presentation.ExcerptBytes <= 0) {
		return RenderedMailbox{}, errors.New("mailbox tool requires its byte budget, actual encoder and excerpt size")
	}
	switch method {
	case "inbox":
		var input MailboxRequest
		_ = decodeOneCallInput(raw, &input) // validated above
		page, err := room.Mailbox(ctx, input)
		if err != nil {
			return RenderedMailbox{}, err
		}
		return RenderMailboxPage(page, input, presentation)
	case "message":
		var input MessageRequest
		_ = decodeOneCallInput(raw, &input)
		if strings.HasPrefix(input.ID, "ntc_") {
			document, err := room.Notice(ctx, input.ID)
			if err != nil {
				return RenderedMailbox{}, err
			}
			return RenderFullNotice(document, presentation)
		}
		document, err := room.Message(ctx, input.ID)
		if err != nil {
			return RenderedMailbox{}, err
		}
		return RenderFullMessage(document, presentation)
	case "acknowledge":
		var input AcknowledgeEntriesInput
		_ = decodeOneCallInput(raw, &input)
		receipt, err := room.AcknowledgeEntries(ctx, input.IDs)
		if err != nil {
			return RenderedMailbox{}, err
		}
		return RenderMailboxReceipt(receipt, presentation)
	default:
		return RenderedMailbox{}, ErrUnsupportedToolMethod
	}
}

// RenderMailboxReceipt never splits a mutation's receipt. A response larger
// than a lowered budget is returned whole and marked; the encoded size lets
// the adapter carry it rather than hiding a committed result behind a size
// error. No receipt field is interpreted as an acknowledgment by the renderer.
func RenderMailboxReceipt(receipt any, presentation MailboxPresentation) (RenderedMailbox, error) {
	var err error
	presentation, err = presentation.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if presentation.MaxBytes <= 0 || presentation.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("mailbox receipt requires a positive byte budget and an output encoder")
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if text, ok := workerReceiptText(receipt); ok {
		encoded.WriteString(text)
	} else if err := encoder.Encode(receipt); err != nil {
		return RenderedMailbox{}, err
	}
	result := RenderedMailbox{Text: strings.TrimSuffix(encoded.String(), "\n")}
	result.EncodedBytes, err = presentation.EncodedSize(result.Text)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if result.EncodedBytes > presentation.MaxBytes {
		result.Oversized = true
		result.Text = "[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + result.Text
		result.EncodedBytes, err = presentation.EncodedSize(result.Text)
	}
	if err == nil && result.EncodedBytes < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	return result, err
}
