//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"
)

const streamAdmissionRejection = `{"type":"response.failed","response":{"status":"failed","output":[],"error":{"code":"gateway_concurrency_limit","message":"Concurrency limit exceeded for user, please retry later"}}}`

func TestStreamAdmissionRejectionRequiresEmptyTerminal(t *testing.T) {
	require.True(t, isOpenAIStreamAdmissionRejection([]byte(streamAdmissionRejection)))
	for _, tc := range []struct {
		name, path string
		value      any
	}{
		{"bare_error", "type", "error"},
		{"completed", "response.status", "completed"},
		{"output", "response.output", []any{map[string]any{"type": "message"}}},
		{"missing_output", "response.output", nil},
		{"used_tokens", "response.usage.output_tokens", 1},
		{"total_only", "response.usage.total_tokens", 1},
		{"invalid_request", "response.error.type", "invalid_request_error"},
		{"generic_quota", "response.error.code", "insufficient_quota"},
		{"echo_in_message", "response.error.code", "server_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := sjson.Set(streamAdmissionRejection, tc.path, tc.value)
			require.NoError(t, err)
			require.False(t, isOpenAIStreamAdmissionRejection([]byte(payload)))
		})
	}
	require.False(t, isOpenAIStreamAdmissionRejection([]byte(strings.Replace(streamAdmissionRejection, `"type":"response.failed"`, `"type":"response.failed","type":"error"`, 1))))
}

func TestStreamAdmissionRejectionAfterOutputCannotReplay(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		c, rec := newOpenAIUpstreamErrorTestContext(t)
		recovery := &openAIAgentRecoveryRequest{omittedHistory: true}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), openAIAgentRecoveryContextKey{}, recovery))
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		body := "data: " + `{"type":"response.output_text.delta","delta":"already-visible"}` + "\n\ndata: " + streamAdmissionRejection + "\n\n"
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
		var err error
		if passthrough {
			_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.1", "gpt-5.1")
		} else {
			_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-5.1", "gpt-5.1")
		}
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.False(t, errors.As(err, &failover))
		require.Equal(t, 1, strings.Count(rec.Body.String(), "already-visible"))
	}
}
