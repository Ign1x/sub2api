//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiAgySyncAndEffort(t *testing.T) {
	const model = "gemini-4-neon-high"
	const base = "gemini-4-neon"
	const generation = `{
	  "candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"n":1}},"thoughtSignature":"xyz"}]},"finishReason":"STOP"}],
	  "usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"thoughtsTokenCount":4},
	  "modelVersion":"gemini-4-neon"
	}`
	account := geminiSignalTestAccount()
	account.Credentials["model_mapping"] = map[string]any{base: base}
	account.Extra = map[string]any{"gemini_force_sync": true}
	require.True(t, account.IsModelSupported(model))
	require.False(t, account.IsModelSupported("gemini-4-carbon-high"))
	require.Equal(t, base, account.GetMappedModel(model))
	svc := newGeminiSignalService("application/json", generation)
	c, rec := newGeminiNativeTestContext(t)
	result, err := svc.ForwardNative(context.Background(), c, account, model, "streamGenerateContent", true, geminiSignalTestRequest())
	require.NoError(t, err)
	req := svc.httpUpstream.(*geminiCompatHTTPUpstreamStub).lastReq
	require.Equal(t, "/v1beta/models/gemini-4-neon:generateContent", req.URL.Path)
	require.Empty(t, req.URL.Query().Get("alt"))
	wire, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "HIGH", gjson.GetBytes(wire, "generationConfig.thinkingConfig.thinkingLevel").String())
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.True(t, strings.HasPrefix(rec.Body.String(), "data: ") && strings.HasSuffix(rec.Body.String(), "\n\n"))
	require.JSONEq(t, generation, strings.TrimSpace(strings.TrimPrefix(rec.Body.String(), "data: ")))
	require.Equal(t, model, result.Model)
	require.Equal(t, base, result.UpstreamModel)
	require.True(t, result.Stream)
	require.Nil(t, result.FirstTokenMs)
	require.Equal(t, "high", *result.ReasoningEffort)
	require.Equal(t, 12, result.Usage.InputTokens)
	require.Equal(t, 7, result.Usage.OutputTokens)
}

func TestGeminiAgyExplicitVariantsAndBodyPolicy(t *testing.T) {
	a := geminiSignalTestAccount()
	a.Credentials["model_mapping"] = map[string]any{"gemini-4-neon": "gemini-4-neon", "gemini-4-neon-high": "provider-native-high"}
	require.Equal(t, "provider-native-high", a.GetMappedModel("gemini-4-neon-high"))
	require.Equal(t, "gemini-4-neon", a.GetMappedModel("gemini-4-neon-xhigh"))
	for _, unrelated := range []string{"custom-high", "gemini-2.5-pro-high", "gemini-4-neon-cc-format", "gemini-3-pro-image-high"} {
		require.False(t, a.IsModelSupported(unrelated))
	}
	for _, platform := range []string{PlatformOpenAI, PlatformAntigravity} {
		other := &Account{Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"gemini-4-neon": "gemini-4-neon"}}}
		require.Equal(t, "gemini-4-neon-high", other.GetMappedModel("gemini-4-neon-high"))
	}
	for _, body := range []string{
		`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW"}}}`,
		`{"generation_config":{"thinking_config":{"thinking_budget":0}}}`,
	} {
		require.Equal(t, body, string(withGeminiModelEffort([]byte(body), "HIGH")))
	}
}

func TestGeminiAgyForceSyncFailuresAndDefault(t *testing.T) {
	for _, body := range []string{"", "{}", `{"candidates":[]}`, `{"error":{"code":429,"message":"busy"}}`} {
		svc := newGeminiSignalService("application/json", body)
		a := geminiSignalTestAccount()
		a.Extra = map[string]any{"gemini_force_sync": true}
		c, rec := newGeminiNativeTestContext(t)
		_, err := svc.ForwardNative(context.Background(), c, a, "gemini-4-neon", "streamGenerateContent", true, geminiSignalTestRequest())
		require.Error(t, err)
		require.GreaterOrEqual(t, rec.Code, 400)
		require.NotContains(t, rec.Body.String(), "data: ")
	}
	svc := newGeminiSignalService("text/event-stream", geminiSignalTestStopSSE)
	c, rec := newGeminiNativeTestContext(t)
	_, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(), "gemini-4-neon-high", "streamGenerateContent", true, geminiSignalTestRequest())
	require.NoError(t, err)
	req := svc.httpUpstream.(*geminiCompatHTTPUpstreamStub).lastReq
	require.Contains(t, req.URL.String(), "gemini-4-neon:streamGenerateContent?alt=sse")
	require.Equal(t, geminiSignalTestStopSSE, rec.Body.String())
}

func TestGeminiAgyAccountTestHonorsForceSync(t *testing.T) {
	const reply = `{"candidates":[{"content":{"parts":[{"text":"ADMIN_OK"}]},"finishReason":"STOP"}]}`
	gateway := newGeminiSignalService("application/json", reply)
	admin := &AccountTestService{cfg: gateway.cfg, httpUpstream: gateway.httpUpstream}
	a := geminiSignalTestAccount()
	a.Extra = map[string]any{"gemini_force_sync": true}
	c, rec := newGeminiNativeTestContext(t)
	err := admin.testGeminiAccountConnection(c, a, "gemini-4-neon-high", "Reply with ADMIN_OK.")
	require.NoError(t, err)
	req := gateway.httpUpstream.(*geminiCompatHTTPUpstreamStub).lastReq
	require.Equal(t, "/v1beta/models/gemini-4-neon:generateContent", req.URL.Path)
	require.Empty(t, req.URL.Query().Get("alt"))
	wire, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "HIGH", gjson.GetBytes(wire, "generationConfig.thinkingConfig.thinkingLevel").String())
	require.Contains(t, rec.Body.String(), `"text":"ADMIN_OK"`)
	require.Contains(t, rec.Body.String(), `"success":true`)
}
