package fmt

import (
	"strings"
	"testing"
)

func TestFormatExplicitSelf(t *testing.T) {
	const src = `point {
    x i64
}
point.bump = () (self) {
    .x = 1
}
point.bump2 = (d i64) (self, out i64) {
    .x = d
    out = .x
}
point.getx = () (out i64) {
    out = .x
}
`
	out := FormatFile(src)
	for _, want := range []string{
		"point.bump = () (self) {",
		"point.bump2 = (d i64) (self, out i64) {",
		"point.getx = () (out i64) {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("formatted output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "(self, self") || strings.Contains(out, "(self) (") {
		t.Errorf("receiver duplicated or rendered as a second result list:\n%s", out)
	}
	if again := FormatFile(out); again != out {
		t.Errorf("explicit self is not a fmt fixed point:\nfirst:\n%s\nsecond:\n%s", out, again)
	}
}
