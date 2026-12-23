package parser

import (
	"strings"
	"testing"
)

// `co` 下不能再 th、pr；`th` 下不能 pr（2026-12-23）。
//
// 这些不是「忘写 awy 组」的作用域错误：spawn 体内部明确禁止再派生更重的
// 执行边界，因为组尾等待会阻塞所在执行体。因此诊断必须说出具体原因，
// 不能退化成泛化的 thgrp1aa / acgrp01a / acnest01。
func TestSpawnHierarchyNestedBlockRejected(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		why  string
	}{
		{
			name: "co-block-th-call",
			src:  "w = () {\n}\ng = () {\n    awy {\n        co {\n            th w()\n        }\n    }\n}\n",
			code: "[c0thnest]",
			why:  "stall the cooperative scheduler",
		},
		{
			name: "co-block-th-body",
			src:  "g = () {\n    awy {\n        co {\n            th {\n            }\n        }\n    }\n}\n",
			code: "[c0thnest]",
			why:  "stall the cooperative scheduler",
		},
		{
			name: "co-block-pr-call",
			src:  "w = () {\n}\ng = () {\n    awy {\n        co {\n            pr w()\n        }\n    }\n}\n",
			code: "[c0prnest]",
			why:  "block the cooperative scheduler",
		},
		{
			name: "co-block-pr-body",
			src:  "g = () {\n    awy {\n        co {\n            pr {\n            }\n        }\n    }\n}\n",
			code: "[c0prnest]",
			why:  "block the cooperative scheduler",
		},
		{
			name: "th-block-pr-call",
			src:  "w = () {\n}\ng = () {\n    awy {\n        th {\n            pr w()\n        }\n    }\n}\n",
			code: "[thprnest]",
			why:  "multithreaded process",
		},
		{
			name: "th-block-pr-body",
			src:  "g = () {\n    awy {\n        th {\n            pr {\n            }\n        }\n    }\n}\n",
			code: "[thprnest]",
			why:  "multithreaded process",
		},
		{
			// 块内再开一层 `awy` 组也不算把层级洗白：仍在 co 的执行体内。
			name: "co-block-th-in-nested-awy",
			src:  "w = () {\n}\ng = () {\n    awy {\n        co {\n            awy {\n                th w()\n            }\n        }\n    }\n}\n",
			code: "[c0thnest]",
			why:  "stall the cooperative scheduler",
		},
		{
			// 条件块只是嵌套深度，不改变外层是 co 的事实；同时不应再叠一条 acnest01。
			name: "co-block-pr-in-conditional",
			src:  "w = () {\n}\ng = () {\n    awy {\n        co {\n            1 == 1 -> {\n                pr w()\n            }\n        }\n    }\n}\n",
			code: "[c0prnest]",
			why:  "block the cooperative scheduler",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseErrors(t, tc.src)
			if !strings.Contains(got, tc.code) {
				t.Fatalf("want %s, got: %q", tc.code, got)
			}
			if !strings.Contains(got, tc.why) {
				t.Fatalf("want reason containing %q, got: %q", tc.why, got)
			}
			for _, unwanted := range []string{"[thgrp1aa]", "[c0grp1aa]", "[acgrp01a]", "[acnest01]"} {
				if strings.Contains(got, unwanted) {
					t.Fatalf("must not report generic %s for a hierarchy violation: %q", unwanted, got)
				}
			}
		})
	}
}

// 未被禁止的组合与同组平级混跑必须照旧零诊断：
// 规则只禁 co→th/pr 与 th→pr，不禁止三层平级共存，也不新增 co→co / th→co 的禁令。
func TestSpawnHierarchyAllowedShapes(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		absent []string
	}{
		{
			name: "all-three-side-by-side",
			src:  "w = () {\n}\ng = () {\n    awy {\n        co w()\n        th w()\n        pr w()\n    }\n}\n",
		},
		{
			name:   "co-block-co-still-generic",
			src:    "g = () {\n    awy {\n        co {\n            co {\n            }\n        }\n    }\n}\n",
			absent: []string{"[c0thnest]", "[c0prnest]"},
		},
		{
			name:   "th-block-co-still-generic",
			src:    "g = () {\n    awy {\n        th {\n            co {\n            }\n        }\n    }\n}\n",
			absent: []string{"[thprnest]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseErrors(t, tc.src)
			for _, bad := range tc.absent {
				if strings.Contains(got, bad) {
					t.Fatalf("unexpected hierarchy diagnostic %s: %q", bad, got)
				}
			}
			if len(tc.absent) == 0 && got != "" {
				t.Fatalf("side-by-side co/th/pr must keep parsing, got: %q", got)
			}
		})
	}
}
