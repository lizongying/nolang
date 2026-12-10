package hir_test

import (
	"strings"
	"testing"

	"github.com/lizongying/nolang/hir"
)

// 协程组尾**只等，不取消**（2026-12-09 移除 cancel-on-leave 之后的行为）。
//
// 这条约束在运行期很难断言（任务要跑得够久、还要能观察 cancelled 标志，
// 而标志写进 async 克隆的副本里读不到），所以门禁落在它真正发生的层：
// HIR 的语句顺序。
//
// 为什么要钉住「没有 cancel」：曾经的 cancel-on-leave 会在组尾 await **之前**
// 插一条 `cancel(h)`，把还没轮到执行的任务直接丢掉 —— 表现为「组里明明有
// co，结果通道却空着」，而编译、vet 全程零诊断。组尾语义应当是「等全部
// 子任务真正结束」，因此这里同时钉两件事：
//
//   - 组尾只有 `awy`，前面不得出现 `cancel`；
//   - 目前只开放匿名形态 `co f(...)` / `co { ... }`，任何形态的组尾都只有
//     await（具名 co 与 coroutine 配置的内部实现保留，语法暂时禁用）。
func TestGroupTailAwaitsWithoutCancel(t *testing.T) {
	groupShape := func(t *testing.T, src string) []string {
		t.Helper()
		pkg := hirOf(t, src)
		var body int32 = hir.NoID
		for _, id := range pkg.Top {
			n := pkg.Node(id)
			if n != nil && n.Kind == hir.KFuncDef && pkg.Str(n.S) == "g" {
				for _, c := range pkg.Children(id) {
					if cn := pkg.Node(c); cn != nil && cn.Kind == hir.KSlot && pkg.Str(cn.S) == "body" {
						body = cn.First
					}
				}
			}
		}
		if body == hir.NoID {
			t.Fatal("no body for g")
		}
		group := hir.NoID
		for _, c := range pkg.Children(body) {
			if cn := pkg.Node(c); cn != nil && cn.Kind == hir.KBlock && cn.Flags&hir.FlagAwaitGroup != 0 {
				group = c
				break
			}
		}
		if group == hir.NoID {
			t.Fatal("no awy group in g")
		}
		var out []string
		for _, s := range pkg.Children(group) {
			st := pkg.Node(s)
			if st == nil {
				continue
			}
			if st.Kind == hir.KLet && st.First != hir.NoID && pkg.Node(st.First).Kind == hir.KRun {
				out = append(out, "run")
				continue
			}
			// 獨立註解行在 HIR 裡也留一個节点；它不是協程語句，形狀比對時略過。
			if st.Kind.String() == "annotation" {
				continue
			}
			if st.Kind == hir.KExprStmt {
				inner := pkg.Node(st.First)
				if inner == nil {
					out = append(out, "?")
					continue
				}
				if inner.Kind == hir.KAwait {
					out = append(out, "awy")
					continue
				}
				if inner.Kind == hir.KCall {
					out = append(out, "call:"+calleeOf(pkg, inner))
					continue
				}
			}
			out = append(out, st.Kind.String())
		}
		return out
	}

	// ① 匿名形态 `co f(...)`：组尾只有 run + await。
	//
	// （配置绑定 `coroutine(...)` 已整体删除；timeout 改由 `#{timeout=...}`
	// 行注解携带，只在 spawn 点写 deadline，不改变组尾形状。）
	plain := `spin = () {
}

g = () {
    awy {
        co spin()
    }
}
`
	got := groupShape(t, plain)
	want := "run|awy"
	if strings.Join(got, "|") != want {
		t.Fatalf("plain group = %v, want %s", got, want)
	}

	// ② 匿名块形态 `co { ... }` 同样是 run + await，没有 cancel。
	block := `g = () {
    awy {
        co {
        }
    }
}
`
	got = groupShape(t, block)
	want = "run|awy"
	if strings.Join(got, "|") != want {
		t.Fatalf("block group = %v, want %s", got, want)
	}

	// ③ `#{timeout = <ms>}` 行注解挂在 co 上：spawn 点写一次 deadline，
	// 组尾仍然只有 await（注解不改变组尾形状）。
	timed := `spin = () {
}

g = () {
    awy {
        #{timeout=5000}
        co spin()
    }
}
`
	got = groupShape(t, timed)
	want = "run|call:__set-timeout|awy"
	if strings.Join(got, "|") != want {
		t.Fatalf("timeout-annotation group = %v, want %s", got, want)
	}
}

// calleeOf 取 KCall 的被调者名（`fn` slot 里的 KIdent）。
func calleeOf(pkg *hir.Package, call *hir.Node) string {
	for _, c := range pkg.Children(call.Id) {
		slot := pkg.Node(c)
		if slot == nil || slot.Kind != hir.KSlot || pkg.Str(slot.S) != "fn" {
			continue
		}
		fn := pkg.Node(slot.First)
		if fn == nil || fn.Kind != hir.KIdent {
			continue
		}
		return pkg.Str(fn.S)
	}
	return ""
}
