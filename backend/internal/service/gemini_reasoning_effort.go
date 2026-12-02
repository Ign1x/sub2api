package service

import (
	"strings"

	"github.com/tidwall/gjson"
)

// extractGeminiReasoningEffortFromBody reads only an explicit level from the
// forwarded Gemini request. A budget or an omitted level does not define a
// billing level, even when the upstream model enables thinking by default.
func extractGeminiReasoningEffortFromBody(body []byte) *string {
	config := gjson.GetBytes(body, "generationConfig")
	if !config.Exists() {
		config = gjson.GetBytes(body, "generation_config")
	}
	thinking := config.Get("thinkingConfig")
	if !thinking.Exists() {
		thinking = config.Get("thinking_config")
	}
	level := thinking.Get("thinkingLevel")
	if !level.Exists() {
		level = thinking.Get("thinking_level")
	}
	effort := strings.ToLower(strings.TrimSpace(level.String()))
	switch effort {
	case "minimal", "low", "medium", "high", "xhigh":
		return &effort
	default:
		return nil
	}
}

// Antigravity clients encode the native Gemini thinking level in the model ID.
// Only text models with an actual thinkingLevel parameter get implicit aliases.
func geminiEffortModel(model string) (base, level string, ok bool) {
	idx := strings.LastIndexByte(model, '-')
	if idx < 0 {
		return "", "", false
	}
	base, level = model[:idx], model[idx+1:]
	switch level {
	case "minimal", "low", "medium", "high", "xhigh":
		if geminiThinkingParamForModel(base) == geminiThinkingParamLevel && !geminiModelNameCarriesThinkingTier(base) {
			return base, strings.ToUpper(level), true
		}
	}
	return "", "", false
}
