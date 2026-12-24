// Package safe holds the text-safety helpers shared by the client, the CLI, and the MCP server:
// control and BiDi rune detection, terminal sanitizing, JSON escaping, and diagnostic redaction.
package safe

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsFormatting reports whether r is DEL, a C1 control, a BiDi mark, override or isolate, or a
// Unicode line or paragraph separator. JSON allows these runes unescaped, terminals should not.
func IsFormatting(r rune) bool {
	return (r >= 0x7f && r <= 0x9f) ||
		r == 0x061c ||
		r == 0x200e || r == 0x200f ||
		(r >= 0x202a && r <= 0x202e) ||
		(r >= 0x2066 && r <= 0x2069) ||
		r == 0x2028 || r == 0x2029
}

// HasControlChars reports whether s contains an ASCII control or a formatting rune.
func HasControlChars(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || IsFormatting(r) })
}

// EscapeJSON rewrites formatting runes in encoded JSON as \u escapes. They can only occur
// inside strings, so the document keeps its meaning.
func EscapeJSON(raw []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(raw))
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRune(raw[i:])
		if IsFormatting(r) {
			fmt.Fprintf(&out, "\\u%04x", r)
		} else {
			out.Write(raw[i : i+size])
		}
		i += size
	}
	return out.Bytes()
}

// Text makes s safe for one line of terminal output: it drops ANSI escape sequences, controls,
// and formatting runes, and turns tabs and line breaks into spaces.
func Text(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == 0x1b:
			i = skipEscape(runes, i)
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		case r < 0x20 || IsFormatting(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// skipEscape returns the index of the last rune of the ANSI sequence starting at runes[i].
func skipEscape(runes []rune, i int) int {
	if i+1 >= len(runes) {
		return i
	}
	switch runes[i+1] {
	case '[':
		for i += 2; i < len(runes) && (runes[i] < 0x40 || runes[i] > 0x7e); i++ {
		}
		return i
	case ']':
		for i += 2; i < len(runes); i++ {
			if runes[i] == 0x07 {
				return i
			}
			if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\' {
				return i + 1
			}
		}
		return i
	default:
		return i + 1
	}
}

// Truncate limits s to max runes and marks the cut with "...".
func Truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "..."
}

// Label returns a sanitized and bounded form of untrusted text for use inside messages.
func Label(s string) string {
	return Truncate(Text(s), 64)
}

// normalizeDiagnostic removes every rune that could split a secret pattern (controls, BiDi and
// zero-width formatting), and turns whitespace controls into spaces so words are not joined.
func normalizeDiagnostic(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// The patterns have no leading word boundary: text glued to a keyword must not disable them.
// ws also accepts the literal \t, \n, \r, \v, and \f that %q writes in library errors.
const (
	ws       = `(?:\s|\\[tnrvf])`
	assign   = `["']?` + ws + `*[:=]` + ws + `*["']?`
	valueEnd = `[^\s,;"']+`
)

var (
	// Escaped control and invisible runes, as written by %q.
	reEscapedInvisible = regexp.MustCompile(`(?i)\\x(?:[01][0-9a-f]|7f)|\\u(?:00[01][0-9a-f]|00[89][0-9a-f]|00ad|061c|180e|200[b-f]|202[a-e]|206[0-9a-f]|feff)`)

	reCookie     = regexp.MustCompile(`(?i)(set-cookie|cookie)` + assign + `[^\r\n]+`)
	reAuth       = regexp.MustCompile(`(?i)authorization` + assign + `[^\r\n,;]+`)
	reBareBearer = regexp.MustCompile(`(?i)bearer` + ws + `+` + valueEnd)
	reURL        = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	reCredential = regexp.MustCompile(`(?i)(jsessionid|bearer|token|apikey|api_key|password|secret)` + assign + valueEnd)
)

// Redact first removes injected formatting so it cannot split patterns, then redacts URLs,
// cookies, and credential-like tokens from diagnostic messages.
func Redact(s string) string {
	clean := reEscapedInvisible.ReplaceAllString(normalizeDiagnostic(s), "")
	clean = reCookie.ReplaceAllString(clean, "$1=[redacted]")
	clean = reAuth.ReplaceAllString(clean, "Authorization=[redacted]")
	clean = reBareBearer.ReplaceAllString(clean, "Bearer=[redacted]")
	clean = reURL.ReplaceAllString(clean, "[redacted-url]")
	clean = reCredential.ReplaceAllString(clean, "$1=[redacted]")
	return strings.TrimSpace(clean)
}
