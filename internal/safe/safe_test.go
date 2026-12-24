package safe

import (
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"plain accents", "Opinión pública", "Opinión pública"},
		{"color sequence", "a\x1b[31mred\x1b[0m", "ared"},
		{"title sequence ended by BEL", "a\x1b]0;evil\x07b", "ab"},
		{"title sequence ended by ST", "a\x1b]0;evil\x1b\\b", "ab"},
		{"unterminated sequence", "a\x1b[31", "a"},
		{"lone escape", "a\x1b", "a"},
		{"line breaks", "a\r\nb\tc", "a  b c"},
		{"C1, DEL and BiDi", "a\u009b\x7f\u202e\u2066b", "ab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Text(tt.in); got != tt.want {
				t.Fatalf("Text(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestEscapeJSONAndHasControlChars(t *testing.T) {
	if got := string(EscapeJSON([]byte("\"ñ\u202e\u0085\x7f\u2028\""))); got != `"ñ\u202e\u0085\u007f\u2028"` {
		t.Errorf("EscapeJSON = %s", got)
	}
	for in, want := range map[string]bool{"España": false, "a\x00": true, "a\n": true, "a\u200f": true, "a\u0085": true} {
		if HasControlChars(in) != want {
			t.Errorf("HasControlChars(%q) = %v", in, !want)
		}
	}
}

func TestRedact(t *testing.T) {
	tests := []struct{ name, in, secret, want string }{
		{"url", "GET https://www.cis.es/o/x failed", "cis.es", "[redacted-url]"},
		{"url with credentials", "http://user:hunter2@localhost/", "hunter2", "[redacted-url]"},
		{"bearer split by BiDi", "Bea\u202erer tok\u200ben123", "en123", "Bearer=[redacted]"},
		{"bearer split by escaped rune", `Bearer\u202e abc123`, "abc123", "Bearer=[redacted]"},
		{"authorization header", "Authorization: Basic abcdef", "abcdef", "Authorization=[redacted]"},
		{"cookie", "Set-Cookie: JSESSIONID=s3cr3t; Path=/", "s3cr3t", "[redacted]"},
		{"session id", "JSESSIONID=s3cr3t", "s3cr3t", "JSESSIONID=[redacted]"},
		{"password", `password="hunter2"`, "hunter2", "password=[redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Redact(tt.in)
			if strings.Contains(got, tt.secret) || !strings.Contains(got, tt.want) {
				t.Fatalf("Redact(%q) = %q", tt.in, got)
			}
		})
	}
}

func TestTruncateCountsRunes(t *testing.T) {
	if got := Truncate("ñandú", 2); got != "ña..." {
		t.Errorf("Truncate = %q", got)
	}
	if got := Truncate("ñandú", 5); got != "ñandú" {
		t.Errorf("Truncate = %q", got)
	}
}
