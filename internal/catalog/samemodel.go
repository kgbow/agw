package catalog

import (
	"regexp"
	"strings"
	"time"
)

var (
	gapRe      = regexp.MustCompile(`[\s_-]+`)
	bracketPfx = regexp.MustCompile(`^\[[^\]]+\]\s*`)
)

// SameModel normalizes a model ID across vendor naming differences:
//   - lowercase
//   - strips provider prefix before the last "/" (e.g. "anthropic/claude-sonnet-4.5")
//   - collapses whitespace, "_", and "-" runs into a single "-"
//   - turns version dots or Fireworks "p" between digits into "-" ("4.5" -> "4-5", "v3p2" -> "v3-2")
//   - strips trailing YYYYMMDD or YYMMDD snapshot dates ("-20250929", "@20250929", "-260828")
func SameModel(id string) string {
	k := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(k, "/"); i >= 0 {
		k = k[i+1:]
	}
	k = bracketPfx.ReplaceAllString(k, "")
	k = gapRe.ReplaceAllString(k, "-")
	k = strings.Trim(k, "-")

	if len(k) >= 3 {
		b := []byte(k)
		for i := 1; i+1 < len(b); i++ {
			if (b[i] == '.' || b[i] == 'p') && isDigit(b[i-1]) && isDigit(b[i+1]) {
				b[i] = '-'
			}
		}
		k = string(b)
	}

	if i := strings.LastIndexAny(k, "-@"); i > 0 && isSnapshotDate(k[i+1:]) {
		k = k[:i]
	}
	return k
}

// Undated removes a trailing "-YYYY-MM-DD" snapshot date (e.g. "gpt-4o-2024-08-06" -> "gpt-4o").
func Undated(k string) (string, bool) {
	const n = len("-2006-01-02")
	if len(k) <= n || k[len(k)-n] != '-' || !strings.HasPrefix(k[len(k)-n+1:], "20") {
		return "", false
	}
	if _, err := time.Parse("2006-01-02", k[len(k)-n+1:]); err != nil {
		return "", false
	}
	return k[:len(k)-n], true
}

// StripColonVariant drops trailing ":tag" suffixes used by some relays (e.g. ":free", ":thinking").
func StripColonVariant(k string) (string, bool) {
	if i := strings.IndexByte(k, ':'); i > 0 {
		return k[:i], true
	}
	return "", false
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isSnapshotDate(s string) bool {
	if len(s) != 6 && len(s) != 8 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	if len(s) == 8 {
		return strings.HasPrefix(s, "20")
	}
	yy := int(s[0]-'0')*10 + int(s[1]-'0')
	mm := int(s[2]-'0')*10 + int(s[3]-'0')
	dd := int(s[4]-'0')*10 + int(s[5]-'0')
	return yy >= 23 && yy <= 39 && mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31
}
