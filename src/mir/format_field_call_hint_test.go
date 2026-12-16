package mir

import (
	"strings"
	"testing"
)

// A call expression inside a format field can never be resolved by the
// interpolation lowering (fields are resolved by name/path, not re-parsed), so
// the diagnostic must say plainly that function/method calls are unsupported
// instead of the opaque "unresolved format field add(1, 2)".
func TestFormatFieldCallHint(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"add(1, 2)", "is a function call, which is not supported in string interpolation"},
		{"add()", "is a function call, which is not supported in string interpolation"},
		{"s.slice(0)", "is a method call with arguments, which is not supported in string interpolation"},
		{"x", ""},
		{"a.b.c", ""},
		{"content.len()", ""},
		{"hash[i]", ""},
	}
	for _, tc := range cases {
		got := formatFieldCallHint(tc.name)
		if tc.want == "" {
			if got != "" {
				t.Errorf("formatFieldCallHint(%q) = %q, want empty", tc.name, got)
			}
			continue
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("formatFieldCallHint(%q) = %q, want substring %q", tc.name, got, tc.want)
		}
		if !strings.Contains(got, tc.name) {
			t.Errorf("formatFieldCallHint(%q) = %q, must mention the field name", tc.name, got)
		}
		if !strings.Contains(got, "assign the result to a variable first") {
			t.Errorf("formatFieldCallHint(%q) = %q, must suggest the workaround", tc.name, got)
		}
	}
}
