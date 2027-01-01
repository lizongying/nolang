package fmt

import "testing"

func TestFormatNativeModuleHeader(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "header with blank line",
			input:    "#{native}\n\nx = 1\nprint(x)\n",
			expected: "#{native}\n\nx = 1\nprint(x)\n",
		},
		{
			name:     "header with module doc",
			input:    "; [mod](#mod)\n\n#{native}\n\nx = 1\n",
			expected: "; [mod](#mod)\n\n#{native}\n\nx = 1\n",
		},
		{
			name:     "plain header comment above native is preserved",
			input:    "; header comment\n\n#{native}\n\nx = 1\n",
			expected: "; header comment\n\n#{native}\n\nx = 1\n",
		},
		{
			name:     "native separated from FFI by blank line",
			input:    "#{native}\n\n#{c}\n_f = (s *byte) (r i32)\n",
			expected: "#{native}\n\n#{c}\n_f = (s *byte) (r i32)\n",
		},
		{
			name:     "address-of expression",
			input:    "#{native}\n\nx = 42\np = &x\nprint(p)\n",
			expected: "#{native}\n\nx = 42\np = &x\nprint(p)\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errs := FormatFileWithErrors(tc.input)
			if len(errs) > 0 {
				t.Fatalf("format errors: %v", errs)
			}
			if out != tc.expected {
				t.Fatalf("first pass mismatch:\n got %q\nwant %q", out, tc.expected)
			}
			again, errs := FormatFileWithErrors(out)
			if len(errs) > 0 {
				t.Fatalf("format errors on second pass: %v", errs)
			}
			if again != out {
				t.Fatalf("not idempotent:\nfirst  %q\nsecond %q", out, again)
			}
		})
	}
}

func TestFormatNativeModuleHeaderRejected(t *testing.T) {
	for _, input := range []string{
		"#{native}\nx = 1\n",
		"#{native}\n#{c}\n_f = (s *byte) (r i32)\n",
		"#{native, c}\n_f = (s *byte) (r i32)\n",
	} {
		_, errs := FormatFileWithErrors(input)
		if len(errs) == 0 {
			t.Errorf("expected parse error for %q, got none", input)
		}
	}
}
