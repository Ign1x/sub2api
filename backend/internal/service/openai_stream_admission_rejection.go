package service

import (
	"github.com/tidwall/gjson"
)

// Relays can commit SSE headers while waiting for admission, then reject the
// queued request without generating output. These codes identify that refusal.
const OpenAIStreamAdmissionRejectedReason GatewayFailureReason = "openai_stream_admission_rejected"

func isOpenAIStreamAdmissionRejection(payload []byte) bool {
	if !openAIEncryptedJSONUnambiguous(payload) ||
		gjson.GetBytes(payload, "type").String() != "response.failed" {
		return false
	}
	response := gjson.GetBytes(payload, "response")
	if response.Get("status").String() != "failed" || !response.Get("error").IsObject() {
		return false
	}
	output := response.Get("output")
	if !output.IsArray() || len(output.Array()) != 0 {
		return false
	}
	if response.Get("usage.total_tokens").Int() > 0 || gjson.GetBytes(payload, "usage.total_tokens").Int() > 0 {
		return false
	}
	if usage, ok := extractOpenAIUsageFromJSONBytes(payload); ok && openAIUsageHasTokens(&usage) {
		return false
	}
	switch response.Get("error.type").String() {
	case "", "rate_limit_error":
	default:
		return false
	}
	switch response.Get("error.code").String() {
	case "gateway_concurrency_limit", "gateway_queue_full", "api_key_queue_full", "api_key_queue_timeout":
		return true
	default:
		return false
	}
}
