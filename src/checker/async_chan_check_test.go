package checker

import (
	"os"
	"testing"
)

func TestValidateAsyncChanCalls(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		wantID []string
	}{
		{
			name: "co block blocking send and receive",
			src: `t = () {
    ch chan[i64] = with-cap(2)
    awy {
        co {
            ch <- 1
            <- ch: {
                ok -> {
                }
            }
        }
    }
}
`,
			wantID: []string{asyncChanBlockTraceID, asyncChanBlockTraceID},
		},
		{
			name: "th wrapper transitive closure",
			src: `ch chan[i64] = with-cap(2)
g = () {
    ch <- 1
}
f = () {
    g()
}
t = () {
    awy {
        th f()
    }
}
`,
			wantID: []string{asyncChanBlockTraceID},
		},
		{
			name: "try-recv busy wait loop",
			src: `t = () {
    ch chan[i64] = with-cap(2)
    !! {
        v ?i64 = ch.try-recv()
        v: {
            ok -> {
            }

            nil -> {
            }

            err -> {
            }
        }
    }
}
`,
			wantID: []string{tryRecvPollTraceID},
		},
		{
			name: "async loop with suspend point is allowed",
			src: `t = () {
    ch chan[i64] = with-cap(2)
    awy {
        co {
            !! {
                v ?i64 = ch.try-recv()
                async-yield()
            }
        }
    }
}
`,
			wantID: nil,
		},
		{
			name: "top level blocking channel is allowed",
			src: `t = () {
    ch chan[i64] = with-cap(2)
    ch <- 1
    <- ch: {
        ok -> {
        }
    }
}
`,
			wantID: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateAsyncChanCalls(parseHierarchyProg(t, tc.src))
			if len(got) != len(tc.wantID) {
				t.Fatalf("got %d diagnostics, want %d: %+v", len(got), len(tc.wantID), got)
			}
			for i, id := range tc.wantID {
				if got[i].TraceID != id {
					t.Errorf("diag[%d] = %s, want %s (%s)", i, got[i].TraceID, id, got[i].Message)
				}
			}
		})
	}
}

func TestValidateAsyncChanCallsFixtures(t *testing.T) {
	for _, tc := range []struct {
		file   string
		wantID []string
	}{
		{"../../tmp/async-chan-tests/05-blocking-error.no", []string{asyncChanBlockTraceID, asyncChanBlockTraceID}},
		{"../../tmp/async-chan-tests/06-wrapper-bypass.no", []string{asyncChanBlockTraceID, tryRecvPollTraceID}},
	} {
		b, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		got := ValidateAsyncChanCalls(parseHierarchyProg(t, string(b)))
		if len(got) != len(tc.wantID) {
			t.Fatalf("%s: got %d diagnostics, want %d: %+v", tc.file, len(got), len(tc.wantID), got)
		}
		for i, id := range tc.wantID {
			if got[i].TraceID != id {
				t.Errorf("%s diag[%d] = %s (line %d), want %s", tc.file, i, got[i].TraceID, got[i].Line, id)
			}
		}
	}
}
