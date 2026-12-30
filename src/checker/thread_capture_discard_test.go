package checker

import "testing"

// `_ = ch.send(...)` inside a `th { ... }` block is a discard, not a write to
// an outer captured variable named `_`.
func TestThreadCaptureIgnoresDiscardTarget(t *testing.T) {
	src := `t = () {
    ca chan[i64] = with-cap(1)
    cb chan[i64] = with-cap(1)
    awy {
        th {
            _ = ca.send(1)
        }
        th {
            _ = cb.send(2)
        }
    }
}
`
	got := ValidateThreadCapture(parseHierarchyProg(t, src), nil)
	if len(got) != 0 {
		t.Fatalf("expected no thcapw01 diagnostics for discard target, got %+v", got)
	}
}
