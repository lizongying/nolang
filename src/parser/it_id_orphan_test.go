package parser

import (
	"strings"
	"testing"
)

// `it.id()` 是**组内序号**（docs/design/nolang-ipc-task.md §7.2）：组内第几个
// 任务在展开时就确定了，所以折叠成整数字面量。折叠只走「组的直接子语句里的
// 块体」，块体之外的 `it.id()` 折不到，会一路活到 codegen：
//
//	print-task:4:16: [ERROR] nolang-codegen: unknown callee it.id in func print-task
//
// 那条错误既不说 `it` 是什么，也不说它为什么不能在这儿。这里钉的是「降糖
// 期就说清楚」。两种孤儿都要报：普通函数体里（最常见 —— 想把打日志抽成
// helper），以及组里但不在任何块里（`awy { v = it.id() }`）。
func TestOrphanItIDReported(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "inside-plain-function",
			src:  "print-task = () {\n    print(it.id())\n}\nt = () {\n    awy {\n        co {\n            print-task()\n        }\n    }\n}\n",
		},
		{
			name: "bare-in-group",
			src:  "t = () {\n    awy {\n        v = it.id()\n    }\n}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseErrors(t, tc.src)
			if !strings.Contains(got, "[acitid01]") {
				t.Fatalf("want [acitid01], got: %q", got)
			}
			// 文案要给出出路：id 是位置，位置在调用者那边，只能当参数传进来。
			if !strings.Contains(got, "pass the id in as a parameter") {
				t.Fatalf("diagnostic must name the way out, got: %q", got)
			}
		})
	}
}

// 三处 `it` 不是任务上下文，检查必须放手（宁可漏报）：
//
//   - `it` 是普通局部变量（`it` 不是保留字，`it = 5` 实测可编译）；
//   - `it` 是 match 臂匹配到的值（`ok -> { ... }`），`it.id()` 是正常方法调用；
//   - `it.id()` 在 `co { ... }` / `pr { ... }` 块里 —— 那是它的正用法，会被折叠。
func TestOrphanItIDLeavesOtherItAlone(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "local-variable",
			src:  "box {\n    v i64\n}\nbox.id = () (r i64) {\n    r = 1\n}\nt = () {\n    it = box{\n        v: 1\n    }\n    print(it.id())\n}\n",
		},
		{
			name: "match-arm-value",
			src:  "t = () {\n    ch chan[i64] = with-cap(1)\n    <- ch: {\n        ok -> {\n            print(it.id())\n        }\n\n        -> {\n        }\n    }\n}\n",
		},
		{
			name: "inside-co-block",
			src:  "t = () {\n    awy {\n        co {\n            print(it.id())\n        }\n    }\n}\n",
		},
		{
			name: "inside-pr-block",
			src:  "t = () {\n    awy {\n        pr {\n            print(it.id())\n        }\n    }\n}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseErrors(t, tc.src); got != "" {
				t.Fatalf("must keep parsing, got: %q", got)
			}
		})
	}
}
