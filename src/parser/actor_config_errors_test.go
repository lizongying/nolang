package parser

import (
	"strings"
	"testing"
)

// `ac` 的配置面有一整套诊断，但**没有一条**值得放 `.no` 语料：语料档要求
// 编译通过，而这里每一条都必须让编译失败。降糖错误发生在
// ParseProgram → expandActorGroup 里，so 这一层（parser 内部测试包）是
// 唯一能同时看见 AST 与诊断的地方。
//
// 另一件事只有这里能钉：`ac {}`（无名空块、又无模板）是**合法的语法**、
// 非法的**语义**。它必须被解析成 ActorSpawnStatement 之后再报「缺 meta」，
// 而不是在 parseActorSpawnStatement 里被当成别的语句（这曾是真实缺陷：
// 配置块被误判成状态字面量）。
func TestActorConfigDiagnostics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		want string // 子串
	}{
		{
			// 用户的原话：允许 `ac {}` 这个「默认配置」语法。语法上允许，
			// 但没有任何来源能给出 Actor 类型 ⇒ 必须报错，且**不能**把
			// 内部合成名 acspawn0 印给用户。
			name: "anonymous-empty-block-no-template",
			src:  "t = () {\n    awy {\n        ac {\n        }\n    }\n}\n",
			code: "[accfg01b]",
			want: "'ac' needs 'it.meta",
		},
		{
			// 模板名之后没有块：`ac w pool` —— 模板给了默认值，但实例化还是要
			// 有块（哪怕空块），否则没法写覆盖项，也没法标出语句在哪结束。
			name: "template-without-block",
			src: "#{actor}\nctr {\n    n i64\n}\n" +
				"pool = actor(\n    meta = ctr{n: 0},\n)\n" +
				"t = () {\n    awy {\n        ac w pool\n    }\n}\n",
			code: "[accfg01k]",
			want: "missing its config block",
		},
		{
			name: "name-then-garbage",
			src:  "t = () {\n    awy {\n        ac h 5\n    }\n}\n",
			code: "[accfg01l]",
			want: "missing its config block or state literal",
		},
		{
			// 空块与旧无名形态 `ac ctr{ }` 同形，parser 一律当配置块解释
			//（见 looksLikeActorConfig 的空块分支）——所以这里也必须是
			// accfg01b，而不是「静默 spawn 一个空状态 actor」。
			name: "named-empty-block-no-template",
			src:  "t = () {\n    awy {\n        ac h {\n        }\n    }\n}\n",
			code: "[accfg01b]",
			want: "'ac h' needs 'it.meta",
		},
		{
			// 模板存在但不给 meta —— 名字填空不代表类型能凭空推出来。
			name: "template-without-meta",
			src: "#{actor}\n" +
				"ctr {\n    n i64\n}\n" +
				"pool = actor(\n    call-timeout-ms = 100,\n)\n" +
				"t = () {\n    awy {\n        ac w pool {\n        }\n    }\n}\n",
			code: "[accfg01b]",
			want: "'ac w'",
		},
		{
			name: "unknown-template",
			src:  "t = () {\n    awy {\n        ac w nosuch {\n            it.meta = ctr{n: 0}\n        }\n    }\n}\n",
			code: "[entmiss1]",
			want: "unknown entity template 'nosuch'",
		},
		{
			// `coroutine` 不再是实体模板（2026-12-09）：`feed = coroutine(...)`
			// 是一条普通绑定，所以 `ac w feed` 落到「未知模板」，而不是
			// 「种类不匹配」。这条用例守住的就是这个降级。
			name: "coroutine-config-is-not-a-template",
			src: "FEED = coroutine({ timeout: 0 })\n" +
				"t = () {\n    awy {\n        ac w FEED {\n        }\n    }\n}\n",
			code: "[entmiss1]",
			want: "unknown entity template 'FEED'",
		},
		{
			// call 形式：`it.meta(ctr{n: 0})` —— 把 meta 当方法调，明确拒绝。
			name: "meta-as-call-form",
			src: "#{actor}\nctr {\n    n i64\n}\n" +
				"t = () {\n    awy {\n        ac h {\n            it.meta(ctr{n: 0})\n        }\n    }\n}\n",
			code: "[accfg01c]",
			want: "not a call",
		},
		{
			// assign 形式但值不是字面量：诊断落在 accfg01d（"必须是状态字面量"）。
			name: "meta-value-not-literal",
			src: "#{actor}\nctr {\n    n i64\n}\n" +
				"t = () {\n    awy {\n        ac h {\n            it.meta = ctr()\n        }\n    }\n}\n",
			code: "[accfg01d]",
			want: "must be a state literal",
		},
		{
			name: "meta-twice",
			src: "#{actor}\nctr {\n    n i64\n}\n" +
				"t = () {\n    awy {\n        ac h {\n            it.meta = ctr{n: 0}\n            it.meta = ctr{n: 1}\n        }\n    }\n}\n",
			code: "[accfg01i]",
			want: "more than once",
		},
		{
			name: "config-call-two-args",
			src: "#{actor}\nctr {\n    n i64\n}\n" +
				"t = () {\n    awy {\n        ac h {\n            it.meta = ctr{n: 0}\n            it.register('a', 'b')\n        }\n    }\n}\n",
			code: "[accfg01j]",
			want: "exactly one argument",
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

// 对照组：默认配置简写必须**零诊断**通过。这些正是「用户既有代码」的形状，
// 语法升级不允许把它们变成错误。
func TestEntityDefaultFormsStayAccepted(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"co-empty-block", "t = () {\n    awy {\n        co {\n        }\n    }\n}\n"},
		{"co-call", "w = (v i64) {\n}\nt = () {\n    awy {\n        co w(1)\n    }\n}\n"},
		{
			"ac-legacy-named",
			"#{actor}\nctr {\n    n i64\n}\n" +
				"t = () {\n    awy {\n        ac h = ctr{n: 0}\n    }\n}\n",
		},
		{
			"ac-legacy-anon",
			"#{actor}\nctr {\n    n i64\n}\n" +
				"t = () {\n    awy {\n        ac ctr{n: 0}\n    }\n}\n",
		},
		{
			"ac-empty-block-with-template",
			"#{actor}\nctr {\n    n i64\n}\n" +
				"pool = actor(\n    meta = ctr{n: 0},\n)\n" +
				"t = () {\n    awy {\n        ac w pool {\n        }\n    }\n}\n",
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
