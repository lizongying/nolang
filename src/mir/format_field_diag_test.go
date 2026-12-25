package mir

import "testing"

// An expression or call inside a format field cannot be resolved by the
// interpolation lowering (fields are resolved by name/path, not re-parsed), so
// it gets the dedicated intpexpr trace ID; a supported path shape that fails to
// resolve gets intpvar instead. Neither falls back to the generic s8gh6opt code.
func TestFormatFieldDiagID(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"a + 1", interpExprTraceID},
		{"a - 1", interpExprTraceID},
		{"-a", interpExprTraceID},
		{"a&255", interpExprTraceID},
		{"hash[i] & 255", interpExprTraceID},
		{"add(1, 2)", interpExprTraceID},
		{"add()", interpExprTraceID},
		{"s.slice(0)", interpExprTraceID},
		{"it.msg.slice(0, 1)", interpExprTraceID},
		{"x", interpVarTraceID},
		{"a.b.c", interpVarTraceID},
		{"len-bytes", interpVarTraceID},
		{"content.len()", interpVarTraceID},
		{"hash[i]", interpVarTraceID},
		{"", interpFailTraceID},
	}
	for _, tc := range cases {
		got := formatFieldDiagID(tc.name)
		if got != tc.want {
			t.Errorf("formatFieldDiagID(%q) = %q, want %q", tc.name, got, tc.want)
		}
		if len(got) != 8 {
			t.Errorf("formatFieldDiagID(%q) = %q, want an 8-char base36 ID", tc.name, got)
		}
	}
}
