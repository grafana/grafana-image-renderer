package service

import (
	"encoding/json"
	"strings"
	"sync"
)

// maxRenderFailureMessageLen bounds how much of the page-supplied message is echoed back to the caller.
const maxRenderFailureMessageLen = 1024

// RenderFailedError is returned when the page tells the renderer, over the message channel, that it
// gave up loading and that capturing it would not produce anything useful (for example, the
// dashboard does not exist or the user may not view it).
type RenderFailedError struct {
	// Message is the human-readable reason supplied by the page.
	Message string
}

func (e *RenderFailedError) Error() string {
	return "page reported a failure: " + e.Message
}

type renderCompleteMessage struct {
	Type string `json:"type"`
	Data struct {
		Success *bool `json:"success"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"data"`
}

// parseRenderMessage interprets a payload sent to __grafanaImageRendererMessageChannel.
//
// It returns a *RenderFailedError only for a REPORT_RENDER_COMPLETE message that sets success to
// false and carries an error with a message. Everything else, including payloads that are not JSON,
// unknown message types, a missing success field, and success=false without an error, is treated
// as "ready", which is what the channel meant before messages had a payload that was read. That
// keeps older and newer Grafana versions, and other callers that report success=false for a
// partial capture, working unchanged.
//
// Only the message is read. Other fields, such as an HTTP status, are ignored, so a sender that
// types them differently cannot turn a failure into "ready".
func parseRenderMessage(payload string) *RenderFailedError {
	var msg renderCompleteMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		return nil
	}
	if msg.Type != "REPORT_RENDER_COMPLETE" || msg.Data.Success == nil || *msg.Data.Success || msg.Data.Error == nil {
		return nil
	}
	reason := strings.TrimSpace(msg.Data.Error.Message)
	if reason == "" {
		return nil
	}
	if len(reason) > maxRenderFailureMessageLen {
		reason = strings.ToValidUTF8(reason[:maxRenderFailureMessageLen], "")
	}
	return &RenderFailedError{Message: reason}
}

// renderSignal records the outcome of the first message the page sends on the channel. Later
// messages are ignored. The result is buffered, so a message sent before anyone waits for it is kept.
type renderSignal struct {
	once sync.Once
	done chan error
}

func newRenderSignal() *renderSignal {
	return &renderSignal{done: make(chan error, 1)}
}

// handle processes one payload from the page. It never blocks.
func (s *renderSignal) handle(payload string) {
	s.once.Do(func() {
		if failure := parseRenderMessage(payload); failure != nil {
			s.done <- failure
			return
		}
		s.done <- nil
	})
}

// outcome yields nil when the page is ready to capture, or a *RenderFailedError when it gave up.
func (s *renderSignal) outcome() <-chan error {
	return s.done
}
