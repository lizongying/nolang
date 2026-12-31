package checker

import "testing"

// ch.recv-timeout(ms) is a suspending timer-park API after the async channel
// migration, so linting it as a blocking channel operation in a co/th body
// (including select arms) would be a false positive.
func TestValidateAsyncChanCallsAllowsSuspendingRecvTimeout(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "co body recv-timeout",
			src: `t = () {
    ch chan[i64] = with-cap(2)
    awy {
        co {
            v ?i64 = ch.recv-timeout(10)
            _ = v
        }
    }
}
`,
		},
		{
			name: "select arm recv-timeout",
			src: `t = () {
    ch chan[i64] = with-cap(2)
    ch2 chan[i64] = with-cap(2)
    awy {
        co {
            i <- ch | ch2: {
                ch -> {
                    v ?i64 = it.recv-timeout(10)
                    _ = v
                }
                ch2 -> _
                ->
            }
        }
    }
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateAsyncChanCalls(parseHierarchyProg(t, tc.src))
			if len(got) != 0 {
				t.Fatalf("expected no diagnostics, got %+v", got)
			}
		})
	}
}
