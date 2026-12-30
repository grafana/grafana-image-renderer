package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestParseRenderMessage(t *testing.T) {
	t.Parallel()

	t.Run("failure with an error is reported", func(t *testing.T) {
		t.Parallel()
		got := parseRenderMessage(`{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"status":404,"message":"Dashboard not found"}}}`)
		require.NotNil(t, got)
		require.Equal(t, "Dashboard not found", got.Message)
	})

	t.Run("failure without a status is reported", func(t *testing.T) {
		t.Parallel()
		got := parseRenderMessage(`{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"message":"boom"}}}`)
		require.NotNil(t, got)
		require.Equal(t, "boom", got.Message)
	})

	t.Run("a status of another type does not hide the failure", func(t *testing.T) {
		t.Parallel()
		got := parseRenderMessage(`{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"status":"404","message":"gone"}}}`)
		require.NotNil(t, got)
		require.Equal(t, "gone", got.Message)
	})

	t.Run("the message is trimmed", func(t *testing.T) {
		t.Parallel()
		got := parseRenderMessage(`{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"message":"  gone \n"}}}`)
		require.NotNil(t, got)
		require.Equal(t, "gone", got.Message)
	})

	t.Run("long messages are truncated", func(t *testing.T) {
		t.Parallel()
		got := parseRenderMessage(`{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"message":"` + strings.Repeat("a", 5000) + `"}}}`)
		require.NotNil(t, got)
		require.Len(t, got.Message, maxRenderFailureMessageLen)
	})

	t.Run("truncation never leaves half a character", func(t *testing.T) {
		t.Parallel()
		// 1024 is not a multiple of 3, so the cut lands inside a three-byte character.
		got := parseRenderMessage(`{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"message":"` + strings.Repeat("€", 500) + `"}}}`)
		require.NotNil(t, got)
		require.True(t, utf8.ValidString(got.Message))
		require.Less(t, len(got.Message), maxRenderFailureMessageLen)
		require.Greater(t, len(got.Message), maxRenderFailureMessageLen-utf8.UTFMax)
	})

	// Everything below must keep meaning "ready", as it did before the payload was read.
	for name, payload := range map[string]string{
		"success":                       `{"type":"REPORT_RENDER_COMPLETE","data":{"success":true}}`,
		"success with an error":         `{"type":"REPORT_RENDER_COMPLETE","data":{"success":true,"error":{"message":"x"}}}`,
		"failure without an error":      `{"type":"REPORT_RENDER_COMPLETE","data":{"success":false}}`,
		"failure with an empty message": `{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"status":404,"message":"  "}}}`,
		"missing success field":         `{"type":"REPORT_RENDER_COMPLETE","data":{"error":{"message":"x"}}}`,
		"unknown type":                  `{"type":"SOMETHING_ELSE","data":{"success":false,"error":{"message":"x"}}}`,
		"not json":                      `done`,
		"empty":                         ``,
		"wrong shape":                   `{"type":"REPORT_RENDER_COMPLETE","data":"nope"}`,
	} {
		t.Run("treated as ready: "+name, func(t *testing.T) {
			t.Parallel()
			require.Nil(t, parseRenderMessage(payload))
		})
	}
}

func TestRenderFailedErrorIsMatchable(t *testing.T) {
	t.Parallel()

	// The browser action chain wraps errors with %w, so the HTTP layer depends on errors.As seeing through it.
	wrapped := fmt.Errorf("failed to run browser: %w", &RenderFailedError{Message: "no access"})
	var target *RenderFailedError
	require.True(t, errors.As(wrapped, &target))
	require.Contains(t, target.Error(), "no access")
}

func TestRenderSignal(t *testing.T) {
	t.Parallel()

	const failure = `{"type":"REPORT_RENDER_COMPLETE","data":{"success":false,"error":{"message":"Dashboard not found"}}}`
	const ready = `{"type":"REPORT_RENDER_COMPLETE","data":{"success":true}}`

	t.Run("a failure message is delivered as a RenderFailedError", func(t *testing.T) {
		t.Parallel()
		s := newRenderSignal()
		s.handle(failure)

		var got *RenderFailedError
		require.ErrorAs(t, <-s.outcome(), &got)
		require.Equal(t, "Dashboard not found", got.Message)
	})

	t.Run("a ready message is delivered as nil", func(t *testing.T) {
		t.Parallel()
		s := newRenderSignal()
		s.handle(ready)

		require.NoError(t, <-s.outcome())
	})

	t.Run("the first message wins", func(t *testing.T) {
		t.Parallel()
		s := newRenderSignal()
		s.handle(ready)
		s.handle(failure)

		require.NoError(t, <-s.outcome())
		select {
		case extra := <-s.outcome():
			t.Fatalf("expected a single outcome, got another: %v", extra)
		default:
		}
	})

	t.Run("handling never blocks when nobody is waiting", func(t *testing.T) {
		t.Parallel()
		s := newRenderSignal()
		for range 5 {
			s.handle(failure)
		}
		require.Error(t, <-s.outcome())
	})
}
