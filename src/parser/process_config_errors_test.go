package parser

import (
	"strings"
	"testing"
)

// `pr` 在 2026-12-10 收窄成两个形状（docs/design/nolang-ipc-task.md §2）：
//
//	pr worker(ep)      ; 新进程跑这一次调用
//	pr { ... }         ; 新进程跑这个块
//
// 旧形态（`pr h { it.meta = ... }`、`pr ctr{n: 0}`、`coroutine({...})`）必须
// **报错**，不是静默降级。这里钉的就是「报错」，而不是「解析出来的东西长什么样」。
//
// ⚠️ 两条旧形态随 `ac`→`pr` 改名一起撤销断言：`pr h = ctr{n: 0}` 与
// `pr w pool { ... }` 与「带型别前缀的声明」`pr i64 = 0` 在词法上同形，
// 收紧门限（要求 IDENT 之后是 `(`/`.`/`{`）才能保住后者的合法声明，
// 代价是这两个**本就不该出现**的名字形态不再进 parseProcessSpawnStatement。
// 前者现在落成普通声明（`h` 是未解析型别名，checker 侧静默接受是既存缺陷，
// 与本次改名无关）；后者报 `expected assignment operator`。`pr h { ... }`
// 仍是 `{` 紧跟标识符，照旧报 `acform01`。
func TestProcessLegacyFormsRejected(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		want string
	}{
		{
			name: "named-with-config-block",
			src:  "t = () {\n    awy {\n        pr h {\n            it.meta = ctr{n: 0}\n        }\n    }\n}\n",
			code: "[acform01]",
			want: "takes a call or a block",
		},
		{
			// 无名旧形态 `pr ctr{n: 0}`：IDENT 后面是 `{`，但块内是字段名不是
			// 语句 —— 形状上仍在 parseProcessSpawnStatement 的第一道闸里被拒。
			name: "anonymous-state-literal",
			src:  "t = () {\n    awy {\n        pr ctr{n: 0}\n    }\n}\n",
			code: "[acform01]",
			want: "takes a call or a block",
		},
		{
			// `pool = actor(...)` 是 `pr w pool` 的默认值来源。模板随形状一起
			// 退场：留着它只会让人以为 `pr w pool` 还能用。
			name: "actor-template-declaration",
			src:  "pool = actor(\n    register = 'pool',\n)\n",
			code: "[entgone1]",
			want: "actor templates are gone",
		},
		{
			// `pr` 只能在 `awy { ... }` 组内。组外出现是作用域错误，不是形状
			// 错误 —— 两条诊断必须分开，否则「放到组里就好了」这个提示会被
			// 「你写错了形状」盖掉。
			name: "outside-group",
			src:  "w = (ep i64) {\n}\nt = () {\n    pr w(1)\n}\n",
			code: "[acgrp01a]",
			want: "only allowed inside an 'awy",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseErrors(t, tc.src)
			if !strings.Contains(got, tc.code) {
				t.Fatalf("want %s, got: %q", tc.code, got)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("want message containing %q, got: %q", tc.want, got)
			}
		})
	}
}

// `pr` 必须是 `awy` 组的**直接**子语句：展开（expandProcessGroup）按组走，
// pid 表与组尾 `task-group.wait-all` 都挂在组上，深层的 `pr` 没有落点。
//
// 这条曾经是**静默丢弃**：`pr` 在组内任何位置都能通过解析（awaitGroupDepth
// 只认「在不在组里」），但只有组的直接子语句会被展开，嵌在条件块/循环体里
// 的那条直接消失 —— 进程根本没起，程序照常跑完，退出码还是 0。整个仓库最
// 难查的失败方式就是这种「什么都没发生」。所以这里钉两件事：一是必须报错，
// 二是报错要给得出出路（把自己的 `awy { ... }` 组放进条件/循环里）。
//
// 与组外 `pr`（acgrp01a）分开：那一条是作用域问题（放组里就好），这一条是
// 位置问题（组里还不够，得是组的直接子语句）。
func TestProcessSpawnMustBeDirectGroupStatement(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
	}{
		{
			name: "inside-conditional",
			src:  "w = (v i64) {\n}\nt = () {\n    awy {\n        1 == 1 -> {\n            pr w(1)\n        }\n    }\n}\n",
			code: "[acnest01]",
		},
		{
			name: "inside-loop",
			src:  "w = (v i64) {\n}\nt = () {\n    awy {\n        n = 2\n        i <- [0..n): {\n            pr w(i)\n        }\n    }\n}\n",
			code: "[acnest01]",
		},
		{
			// 同一组里「直接的一条 + 嵌在条件里的一条」：直接的那条照旧展开，
			// 只有深层那条报错。诊断不能因为整组有错就把合法的也一起否掉。
			name: "mixed-direct-and-nested",
			src:  "w = (v i64) {\n}\nt = () {\n    awy {\n        pr w(0)\n        1 == 1 -> {\n            pr w(1)\n        }\n    }\n}\n",
			code: "[acnest01]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseErrors(t, tc.src)
			if !strings.Contains(got, tc.code) {
				t.Fatalf("want %s, got: %q", tc.code, got)
			}
			// 组外诊断不应同时出现在这里：这条 `pr` 明明在组内，报「不在组里」
			// 只会把人引到错误的方向。
			if strings.Contains(got, "[acgrp01a]") {
				t.Fatalf("must not report the out-of-group code for an in-group pr: %q", got)
			}
		})
	}
}

// 出路必须真的能走：条件/循环里再开一层 `awy` 就是另一组合法的直接子语句。
// 它自己带 pid 表与 wait-all，与外层组互不干扰。
func TestProcessSpawnInNestedGroupAccepted(t *testing.T) {
	src := "w = (v i64) {\n}\nt = () {\n    awy {\n        1 == 1 -> {\n            awy {\n                pr w(1)\n            }\n        }\n    }\n}\n"
	if got := parseErrors(t, src); got != "" {
		t.Fatalf("nested awy must be accepted, got: %q", got)
	}
}

// 对照组：两个新形状必须**零诊断**通过。
//
// `co` 一起放在这里：它与 `pr` 共用 awaitGroupDepth，改一个很容易把另一个
// 的分流条件带坏，所以「都还能写」这件事值得单独钉一次。
func TestProcessFormsAccepted(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"pr-call", "w = (ep i64) {\n}\nt = () {\n    awy {\n        pr w(1)\n    }\n}\n"},
		{"pr-block", "t = () {\n    awy {\n        pr {\n        }\n    }\n}\n"},
		{"co-call", "w = (v i64) {\n}\nt = () {\n    awy {\n        co w(1)\n    }\n}\n"},
		{"co-block", "t = () {\n    awy {\n        co {\n        }\n    }\n}\n"},
		{"both-in-one-group", "w = (v i64) {\n}\nt = () {\n    awy {\n        pr w(1)\n        co w(2)\n    }\n}\n"},
		// `pr` 仍可作普通变量，带型别前缀的声明也在其中 —— 门限收窄到
		// 「IDENT 之后是 `(`/`.`/`{`」正是为了不让它被当成进程启动。
		{"pr-typed-decl", "t = () {\n    pr i64 = 0\n    pr = pr + 1\n}\n"},
		{"pr-slice-decl", "t = (xs []i64) {\n    pr []i64 = xs\n    print(pr)\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseErrors(t, tc.src); got != "" {
				t.Fatalf("must keep parsing, got: %q", got)
			}
		})
	}
}
