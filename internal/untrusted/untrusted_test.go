package untrusted

import (
	"strings"
	"testing"
)

func TestQuote(t *testing.T) {
	sixtyFour := strings.Repeat("a", 64)
	for name, test := range map[string]struct{ text, want string }{
		"empty":                        {"", `""`},
		"short":                        {"rot13", `"rot13"`},
		"64 bytes":                     {sixtyFour, `"` + sixtyFour + `"`},
		"65 bytes":                     {sixtyFour + "b", `"` + sixtyFour + `"...`},
		"a megabyte":                   {strings.Repeat("a", 1<<20), `"` + sixtyFour + `"...`},
		"a quote and a backslash":      {`a"b\c`, `"a\"b\\c"`},
		"a newline":                    {"a\nb", `"a\nb"`},
		"an escape character":          {"\x1b[31m", `"\x1b[31m"`},
		"a control character of UTF-8": {"\u009b31m", `"\u009b31m"`},
		"bytes outside UTF-8":          {"\xff\xfe", `"\xff\xfe"`},
		"a character cut in two":       {strings.Repeat("a", 63) + "é", `"` + strings.Repeat("a", 63) + `\xc3"...`},
	} {
		if got := Quote(test.text); got != test.want {
			t.Errorf("%s: Quote gave %s, want %s", name, got, test.want)
		}
	}
}
