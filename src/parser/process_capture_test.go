package parser

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// `pr { ... }` 的捕获规则（docs/design/nolang-ipc-task.md §2.4）：
//
//  1. 只有值语义型别能进快照          -> acsnap01
//  2. 捕获名在块内只读                -> acfrzn01
//  3. 块内不得引用可写的模块级变量    -> acglb001
//
// 三条都只针对 `pr`：`co` 是同一进程里的协程，捕获 chan 是它的**用法**而不是
// 错误，块内写也只落在副本上（值就在手边，说得通）。把检查挂到 co 上会让整个
// async 用法当场坏死。
func TestProcessCaptureRejections(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
		want string
	}{
		{
			// chan 拷出来是两个句柄指向同一个队列：冻结一个队列的副本会让
			// 「恰好一个读者拿到」彻底失效。
			name: "chan-capture",
			src: "t = () {\n    ch chan[i64] = with-cap(1)\n    awy {\n" +
				"        pr {\n            n = ch.len()\n        }\n    }\n}\n",
			code: "[acsnap01]",
			want: "cannot be frozen into a snapshot",
		},
		{
			// 块内对父侧局部赋值：AST 上它是 LetStatement（重复赋值与首次
			// 声明同一个节点），靠位置区分 —— 这条的 tag 在 pr 之前声明。
			name: "write-capture",
			src: "t = () {\n    tag = 1\n    awy {\n" +
				"        pr {\n            tag = 2\n        }\n    }\n}\n",
			code: "[acfrzn01]",
			want: "read-only inside the block",
		},
		{
			// 写捕获的字段 / 下标：不产生新绑定，只可能是改捕获的内容。
			name: "write-capture-element",
			src: "t = () {\n    v []i64 = with-cap(1)\n    awy {\n" +
				"        pr {\n            v[0] = 9\n        }\n    }\n}\n",
			code: "[acfrzn01]",
			want: "read-only inside the block",
		},
		{
			// 可写的模块级变量：CoW 之后每个进程一份，块内怎么改父侧都看不见。
			name: "writable-module-variable",
			src: "COUNTER = 0\nbump = () {\n    COUNTER = 1\n}\n" +
				"t = () {\n    awy {\n        pr {\n            n = COUNTER\n        }\n    }\n}\n",
			code: "[acglb001]",
			want: "writable module-level variable",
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

// 对照组：这些必须零诊断。
//
// 最要紧的一条是 `block-local-shadow`：块内 `body, st = f()` 是**块内首次
// 绑定**，而父函数后半段恰好也有同名的局部。拿 FuncVarTypes 全集判「是不是
// 在写父侧」会把它误报成写捕获 —— 那正是 D 阶段第一版的真实失败（tests/
// pr-block.no 当场 2 红）。判据必须按位置，不能按名字集合。
func TestProcessCaptureAccepted(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			// 值语义：int / str / []T / option / struct / byte。
			name: "value-types",
			src: "h = struct {\n    s str\n    n i64\n}\n" +
				"t = (s str, v []i64, o ?i64, x h) {\n    awy {\n        pr {\n" +
				"            a = s.len()\n            b = v.len()\n" +
				"            c = x.n\n            d = o\n        }\n    }\n}\n",
		},
		{
			// 只声明过一次的模块级绑定是常量：读它在哪个进程里都一样。
			name: "module-constant",
			src:  "LIMIT = 8\nt = () {\n    awy {\n        pr {\n            n = LIMIT\n        }\n    }\n}\n",
		},
		{
			// 块内首次绑定一个与父侧后半段同名的局部（pr-block.no 的
			// `body, st = ipc.recv(...)` 就是这个形状）。
			name: "block-local-shadow",
			src: "t = () {\n    awy {\n        pr {\n            body, st = pair()\n        }\n" +
				"        body, st = pair()\n    }\n}\n",
		},
		{
			// `co` 捕获 chan 是正常用法，块内写也只落在协程自己的副本上。
			name: "co-unaffected",
			src: "t = () {\n    ch chan[i64] = with-cap(1)\n    awy {\n" +
				"        co {\n            ch <- 1\n        }\n    }\n}\n",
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

// `it.id()` 是组内序号（从 1 起，`pr` 与 `co` 共用同一个计数器，
// 设计稿 §7.2）。它在展开前被折叠成整数字面量 —— 这里钉的是折叠结果本身，
// 不是运行期行为（那是 tests/pr-capture.no 的事）。
func TestItIDFoldsToGroupIndex(t *testing.T) {
	src := "t = () {\n    awy {\n        co {\n            n = it.id()\n        }\n" +
		"        pr {\n            m = it.id()\n        }\n    }\n}\n"
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	var got []int64
	left := 0
	walkNodes(prog, func(n interface{}) {
		if il, ok := n.(*IntegerLiteral); ok {
			got = append(got, il.Value)
		}
		if ce, ok := n.(*CallExpression); ok && isItIDCall(ce) {
			left++
		}
	})
	if left != 0 {
		t.Fatalf("%d 'it.id()' call(s) survived lowering", left)
	}
	// 折叠结果必须是 1 / 2：组内第一个任务（co）是 1，第二个（pr）是 2。
	for _, w := range []int64{1, 2} {
		found := false
		for _, g := range got {
			if g == w {
				found = true
			}
		}
		if !found {
			t.Fatalf("it.id() %d not folded, literals = %v", w, got)
		}
	}
}
