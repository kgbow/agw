package gateway

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/kgbow/agw/internal/catalog"
)

var (
	claudeVerRe   = regexp.MustCompile(`(?i)claude-(?:[a-z]+-)?(\d+)[.-](\d+)`)
	claudeMajorRe = regexp.MustCompile(`(?i)claude-(?:[a-z]+-)?(\d+)(?:$|[-@:/])`)
	glmAdaptiveRe = regexp.MustCompile(`(?i)glm-5[.-][23](?:$|[-.:/\[])`)
	geminiGenRe   = regexp.MustCompile(`(?i)gemini-(\d+)`)
)

// IsClaude reports whether modelID refers to an Anthropic Claude model.
func IsClaude(modelID string) bool {
	return strings.Contains(strings.ToLower(modelID), "claude")
}

// AdaptiveClaude reports whether modelID is Claude 4.6 or newer, which uses
// adaptive thinking + output_config.effort on Anthropic's Messages API.
func AdaptiveClaude(modelID string) bool {
	if !IsClaude(modelID) {
		return false
	}
	if m := claudeVerRe.FindStringSubmatch(modelID); len(m) == 3 {
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		return major > 4 || (major == 4 && minor >= 6)
	}
	if m := claudeMajorRe.FindStringSubmatch(modelID); len(m) == 2 {
		major, _ := strconv.Atoi(m[1])
		return major >= 5
	}
	return false
}

// AsksAdaptively reports whether modelID should use adaptive thinking +
// output_config.effort on Anthropic Messages (Pi compat.forceAdaptiveThinking
// and OpenCode Messages variants).
func AsksAdaptively(modelID string) bool {
	if AdaptiveClaude(modelID) || glmAdaptiveRe.MatchString(modelID) {
		return true
	}
	if m := geminiGenRe.FindStringSubmatch(modelID); len(m) == 2 {
		gen, _ := strconv.Atoi(m[1])
		return gen >= 3
	}
	return false
}

// ThinkingBudget maps a canonical effort level to Anthropic budget_tokens for
// non-adaptive models.
func ThinkingBudget(effort string) int {
	switch catalog.EffortLevel(effort) {
	case "low", "minimal":
		return 4096
	case "medium":
		return 10000
	case "high":
		return 24000
	case "xhigh", "max":
		return 32000
	default:
		return 10000
	}
}
