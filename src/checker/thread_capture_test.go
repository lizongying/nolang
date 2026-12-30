package checker

import (
	"strings"
	"testing"
)

// thread_capture_test.go — `th` 外部变量安全规则（thcapw01 / thcapg01）。

func TestValidateThreadCaptureRejections(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		why  string
	}{
		{
			name: "write-outer-local",
			src: `t = () {
    x i64 = 0
    awy {
        th {
            x = 1
        }
    }
}
`,
			code: "thcapw01",
			why:  "private copy",
		},
		{
			name: "write-param",
			src: `t = (x i64) {
    awy {
        th {
            x = 1
        }
    }
}
`,
			code: "thcapw01",
			why:  "private copy",
		},
		{
			name: "mutating-builtin-on-capture",
			src: `t = () {
    xs []i64 = with-cap(2)
    awy {
        th {
            xs.push(1)
        }
    }
}
`,
			code: "thcapw01",
			why:  "read-only",
		},
		{
			name: "mutating-method-on-capture",
			src: `box {
    n i64
}
box.inc = () (self) {
    .n = 1
}
t = () {
    b box = box { n: 0 }
    awy {
        th {
            b.inc()
        }
    }
}
`,
			code: "thcapw01",
			why:  "thread boundary",
		},
		{
			name: "write-writable-global-in-block",
			src: `G i64 = 0
t = () {
    awy {
        th {
            G = 1
        }
    }
}
`,
			code: "thcapg01",
			why:  "module storage",
		},
		{
			name: "read-writable-global-in-block",
			src: `G i64 = 0
bump = () {
    G = 1
}
t = () {
    awy {
        th {
            n = G
        }
    }
}
`,
			code: "thcapg01",
			why:  "mutable global",
		},
		{
			name: "read-writable-global-in-target",
			src: `G i64 = 0
bump = () {
    G = 1
}
worker = () {
    n = G
}
t = () {
    awy {
        th worker()
    }
}
`,
			code: "thcapg01",
			why:  "OS threads share module storage",
		},
		{
			// 包装函数不能绕过：th f() -> f 调 g -> g 写可写全局。
			name: "writable-global-in-transitive-target",
			src: `G i64 = 0
bump = () {
    G = 1
}
g = () {
    bump()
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
			code: "thcapg01",
			why:  "OS threads share module storage",
		},
		{
			// th { ... } 块内调用包装函数，同样经过传递闭包。
			name: "writable-global-in-transitive-block-call",
			src: `G i64 = 0
bump = () {
    G = 1
}
f = () {
    bump()
}
t = () {
    awy {
        th {
            f()
        }
    }
}
`,
			code: "thcapg01",
			why:  "OS threads share module storage",
		},
		{
			// 递归 / 互递归环不能卡死闭包遍历，且仍能发现环上的可写全局。
			name: "writable-global-in-recursive-chain",
			src: `G i64 = 0
step = (n i64) {
    n > 0 -> step(n - 1)
    G = n
}
t = () {
    awy {
        th step(3)
    }
}
`,
			code: "thcapg01",
			why:  "OS threads share module storage",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog := parseHierarchyProg(t, tc.src)
			results := ValidateThreadCapture(prog, nil)
			var hits []ValidateResult
			for _, r := range results {
				if r.TraceID == tc.code {
					hits = append(hits, r)
				}
			}
			if len(hits) != 1 {
				t.Fatalf("ValidateThreadCapture = %+v, want exactly one %s", results, tc.code)
			}
			if !strings.Contains(hits[0].Message, tc.why) {
				t.Errorf("message %q does not explain %q", hits[0].Message, tc.why)
			}
		})
	}
}

func TestValidateThreadCaptureAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			// 捕获的外层局部只读：spawn 边界副本，读安全。
			name: "readonly-local",
			src: `t = (x i64) {
    awy {
        th {
            y = x + 1
        }
    }
}
`,
		},
		{
			// 线程安全类型可以捕获并原地修改。
			name: "safe-types",
			src: `t = (m sync.mutex, w atomic.word, ch chan[i64]) {
    awy {
        th {
            m.lock()
            atomic.store(w, 1)
            ch <- 1
        }
    }
}
`,
		},
		{
			// 只读的模块级常量：没有写点。
			name: "readonly-global",
			src: `LIMIT = 8
t = () {
    awy {
        th {
            n = LIMIT
        }
    }
}
`,
		},
		{
			// 可写但线程安全类型的模块级变量。
			name: "writable-safe-global",
			src: `COUNTER atomic.word = atomic.new(0)
reset = () {
    COUNTER = atomic.new(0)
}
t = () {
    awy {
        th {
            atomic.store(COUNTER, 1)
        }
    }
}
`,
		},
		{
			// 调用形态目标函数只读常量全局。
			name: "target-readonly-global",
			src: `LIMIT = 8
worker = () {
    n = LIMIT
}
t = () {
    awy {
        th worker()
    }
}
`,
		},
		{
			// 调用形态目标函数读可写的线程安全全局。
			name: "target-writable-safe-global",
			src: `COUNTER atomic.word = atomic.new(0)
reset = () {
    COUNTER = atomic.new(0)
}
worker = () {
    atomic.store(COUNTER, 1)
}
t = () {
    awy {
        th worker()
    }
}
`,
		},
		{
			// 跨函数调用链只读常量全局：放行。
			name: "transitive-readonly-global",
			src: `LIMIT = 8
g = () {
    n = LIMIT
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
		},
		{
			// 跨函数调用链只碰线程安全全局：放行。
			name: "transitive-safe-global",
			src: `COUNTER atomic.word = atomic.new(0)
reset = () {
    COUNTER = atomic.new(0)
}
g = () {
    atomic.store(COUNTER, 1)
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
		},
		{
			// 递归调用链无非安全全局：闭包不死循环、不误报。
			name: "recursive-clean-chain",
			src: `step = (n i64) {
    n > 0 -> step(n - 1)
}
t = () {
    awy {
        th step(3)
    }
}
`,
		},
		{
			// `co` 块不受本规则约束：捕获与写入仍是普通协程语义。
			name: "co-unaffected",
			src: `t = () {
    x i64 = 0
    awy {
        co {
            x = 1
        }
    }
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			results := ValidateThreadCapture(parseHierarchyProg(t, tc.src), nil)
			if len(results) != 0 {
				t.Fatalf("ValidateThreadCapture = %+v, want none", results)
			}
		})
	}
}
