package parser

import (
	"strings"
	"testing"
)

// `ac` 在 2026-12-10 收窄成两个形状（docs/design/nolang-ipc-task.md §2）：
//
//	ac worker(ep)      ; 新进程跑这一次调用
//	ac { ... }         ; 新进程跑这个块
//
// 四种旧形态（`ac h = ctr{}`、`ac h { it.meta = ... }`、`ac w pool { ... }`、
// `coroutine({...})`）必须**报错**，不是静默降级。这里钉的就是「报错」，
// 而不是「解析出来的东西长什么样」—— 后者是一个已经不该存在的形状。
func TestActorLegacyFormsRejected(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		want string
	}{
		{
			name: "named-with-state-literal",
			src:  "t = () {\n    awy {\n        ac h = ctr{n: 0}\n    }\n}\n",
			code: "[acform01]",
			want: "takes a call or a block",
		},
		{
			name: "named-with-config-block",
			src:  "t = () {\n    awy {\n        ac h {\n            it.meta = ctr{n: 0}\n        }\n    }\n}\n",
			code: "[acform01]",
			want: "takes a call or a block",
		},
		{
			name: "named-with-template",
			src:  "t = () {\n    awy {\n        ac w pool {\n        }\n    }\n}\n",
			code: "[acform01]",
			want: "takes a call or a block",
		},
		{
			// 无名旧形态 `ac ctr{n: 0}`：IDENT 后面是 `{`，但块内是字段名不是
			// 语句 —— 形状上仍在 parseActorSpawnStatement 的第一道闸里被拒。
			name: "anonymous-state-literal",
			src:  "t = () {\n    awy {\n        ac ctr{n: 0}\n    }\n}\n",
			code: "[acform01]",
			want: "takes a call or a block",
		},
		{
			// `pool = actor(...)` 是 `ac w pool` 的默认值来源。模板随形状一起
			// 退场：留着它只会让人以为 `ac w pool` 还能用。
			name: "actor-template-declaration",
			src:  "pool = actor(\n    register = 'pool',\n)\n",
			code: "[entgone1]",
			want: "actor templates are gone",
		},
		{
			// `ac` 只能在 `awy { ... }` 组内。组外出现是作用域错误，不是形状
			// 错误 —— 两条诊断必须分开，否则「放到组里就好了」这个提示会被
			// 「你写错了形状」盖掉。
			name: "outside-group",
			src:  "w = (ep i64) {\n}\nt = () {\n    ac w(1)\n}\n",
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

// 对照组：两个新形状必须**零诊断**通过。
//
// `co` 一起放在这里：它与 `ac` 共用 awaitGroupDepth，改一个很容易把另一个
// 的分流条件带坏，所以「都还能写」这件事值得单独钉一次。
func TestActorFormsAccepted(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"ac-call", "w = (ep i64) {\n}\nt = () {\n    awy {\n        ac w(1)\n    }\n}\n"},
		{"ac-block", "t = () {\n    awy {\n        ac {\n        }\n    }\n}\n"},
		{"co-call", "w = (v i64) {\n}\nt = () {\n    awy {\n        co w(1)\n    }\n}\n"},
		{"co-block", "t = () {\n    awy {\n        co {\n        }\n    }\n}\n"},
		{"both-in-one-group", "w = (v i64) {\n}\nt = () {\n    awy {\n        ac w(1)\n        co w(2)\n    }\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseErrors(t, tc.src); got != "" {
				t.Fatalf("must keep parsing, got: %q", got)
			}
		})
	}
}
