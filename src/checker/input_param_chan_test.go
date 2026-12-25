package checker

import "testing"

// 通道参数的输入/输出分组（2026-12-25）：
//   - 可写：输入参数位只读；send / recv / close 都会改变通道状态，必须放进
//     输出参数组（第二个括号）；
//   - 输出参数、局部通道、作为实参传给别的函数都不报。
func TestInputParamChannelDetected(t *testing.T) {
	cases := []struct {
		name, src, wantKind string
	}{
		{
			"send",
			`f = (ch chan[i64]) {
    ch <- 1
}`, "chan-send",
		},
		{
			"recv",
			`f = (ch chan[i64]) {
    <- ch: {
        ok -> _
    }
}`, "chan-recv",
		},
		{
			"recv-iter",
			`f = (ch chan[i64]) {
    v <- ch: {
        ok -> _
    }
}`, "chan-recv",
		},
		{
			"close",
			`f = (ch chan[i64]) {
    ch.close()
}`, "chan-close",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, skip := range []bool{true, false} {
				vs := ValidateInputParamMutation(parseInputMut(t, c.src, skip))
				found := false
				for _, v := range vs {
					if v.Kind == c.wantKind {
						found = true
					}
				}
				if !found {
					t.Fatalf("skipLowering=%v: no %s violation in %v", skip, c.wantKind, vs)
				}
			}
		})
	}
}

func TestInputParamChannelAllowed(t *testing.T) {
	cases := []struct{ name, src string }{
		{
			"output-channel",
			`f = () (ch chan[i64]) {
    ch = with-cap(1)
    ch <- 1
    ch.close()
}`,
		},
		{
			"local-channel",
			`f = () {
    c chan[i64] = with-cap(1)
    c <- 1
    <- c: {
        ok -> _
    }
    c.close()
}`,
		},
		{
			"pass-through",
			`g = (ch chan[i64]) {
    ch.len()
}
f = (ch chan[i64]) {
    g(ch)
}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, skip := range []bool{true, false} {
				if vs := ValidateInputParamMutation(parseInputMut(t, c.src, skip)); len(vs) != 0 {
					t.Fatalf("skipLowering=%v: unexpected violations: %v", skip, vs)
				}
			}
		})
	}
}
