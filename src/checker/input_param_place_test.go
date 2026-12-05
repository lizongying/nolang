package checker

import (
	"testing"
)

// 本檔是 ValidateInputParamPlaceMutation 的回歸測試：place-match 就地寫回
// 輸入參數（`a[i]: { ok -> it = v }`）。input_param_mut.go 的 walkStmt 不看
// match 主體，這批形態原本完全不報。

func TestInputParamPlaceMutationDetected(t *testing.T) {
	cases := []struct {
		name, src, wantKind string
	}{
		{
			"index place-write",
			`f = (a []byte) (r ?i64) {
    a[0]: {
        ok -> it = 1
        -> _
    }
    r = 0
}`,
			"index-write",
		},
		{
			"index read-modify-write",
			`f = (v []i64) (r ?i64) {
    v[1]: {
        ok -> it = it + 1
        -> _
    }
    r = 0
}`,
			"index-write",
		},
		{
			"whole-value place-write",
			`f = (s str) (r ?i64) {
    s: {
        ok -> it = 'x'
        -> _
    }
    r = 0
}`,
			"assign",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prog := parseInputMut(t, c.src, false)
			v := ValidateInputParamPlaceMutation(prog)
			if len(v) == 0 {
				t.Fatalf("expected a violation, got none")
			}
			if v[0].Kind != c.wantKind {
				t.Fatalf("kind = %q, want %q (detail %+v)", v[0].Kind, c.wantKind, v[0])
			}
		})
	}
}

func TestInputParamPlaceMutationExempt(t *testing.T) {
	cases := []struct {
		name, src string
	}{
		{
			"read-only place match",
			`f = (a []byte) (r ?i64) {
    n = a[0]: {
        ok -> it
        -> 0
    }
    r = n
}`,
		},
		{
			"local container",
			`f = (n i64) (r ?i64) {
    a []byte = [1, 2, 3]
    a[0]: {
        ok -> it = 9
        -> _
    }
    r = 0
}`,
		},
		{
			"output parameter",
			`f = () (a []byte) {
    a[0]: {
        ok -> it = 1
        -> _
    }
}`,
		},
		{
			"typed in-place shadow",
			`f = (a []byte) (r ?i64) {
    a []byte = [1, 2, 3]
    a[0]: {
        ok -> it = 1
        -> _
    }
    r = 0
}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prog := parseInputMut(t, c.src, false)
			if v := ValidateInputParamPlaceMutation(prog); len(v) != 0 {
				t.Fatalf("unexpected violation: %+v", v)
			}
		})
	}
}
