package checker

import "testing"

// asychblk was promoted from HINT to ERROR after the repository-wide migration
// to suspending ch.recv() / ch.send(). trypol01 remains a WARNING.
func TestRunLintAsyncChanSeverity(t *testing.T) {
	src := `t = () {
    ch chan[i64] = with-cap(2)
    awy {
        co {
            ch <- 1
        }
    }
    !! {
        v ?i64 = ch.try-recv()
        _ = v
    }
}
`
	got := runLintAsyncChan(parseHierarchyProg(t, src), LintOptions{})
	want := map[string]LintSeverity{
		asyncChanBlockTraceID: LintError,
		tryRecvPollTraceID:    LintWarning,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d diagnostics, want %d: %+v", len(got), len(want), got)
	}
	for _, r := range got {
		sev, ok := want[r.TraceID]
		if !ok {
			t.Fatalf("unexpected trace ID %s", r.TraceID)
		}
		if r.Severity != sev {
			t.Errorf("%s severity = %s, want %s", r.TraceID, r.Severity, sev)
		}
	}
}
