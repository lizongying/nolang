package checker

import "testing"

// P6 的另一半：parser 已经把组内绑定改名成 `__ag<N>_<原名>`，所以组外写
// `k = h` 会落到普通标识符检查，报 `'h' is not defined`（4bek3xc6）。
//
// 这一条是 `ac` 存在的理由在诊断层的体现：句柄**不能**活过组。若哪天有人把
// renameGroupBindings 关掉（或给它加了「组外也改」的分支），这里就会从
// 「undefined」变成「undefined → 空」，测试立刻红。
//
// 注意本档只覆盖**普通标识符**形态。`k = h.add(1)`（点号调用）走的是另一条
// 路径：checker 刻意不校验点号接收者（它可能是模块名／结构体名／类型名），
// 于是落到 MIR 报 `unknown callee h.add` —— 仍然编译失败，只是文案不是
// 「未定义标识符」。这个缺口与 P6 无关（`k = zz.add(1)` 在改动前也一样），
// 记在 docs/design/nolang-coroutine-actor.md §6。
func TestActorHandleIsUndefinedOutsideTheGroup(t *testing.T) {
	prog := mustParse(t, `t = () {
    awy {
        ac h {
            it.meta = ctr{
                n: 0
            }
        }
        inside = h
    }
    after = h
}
`)
	results := ValidateUndefinedVars(prog, "t")
	if msg := undefinedFor(results, "after"); msg != "" {
		// 变量名本身不该被报，这里只是确认 helper 没误用。
		t.Fatalf("'after' should not be reported: %q", msg)
	}
	if msg := undefinedFor(results, "h"); msg == "" {
		t.Fatalf("using the actor handle after the group must be 'h' is not defined; got: %+v", results)
	}
}

// 对照组：同名的普通函数参数/局部变量在组外完全正常 —— 重命名只作用于
// 「组里被 `ac`/`co` 绑定的那个名字」，不是按名字全局改名。
func TestGroupRenameDoesNotLeakToUnrelatedSameNameBindings(t *testing.T) {
	prog := mustParse(t, `t = () {
    awy {
        ac h {
            it.meta = ctr{
                n: 0
            }
        }
    }
    h i64 = 5
    k = h
}
`)
	results := ValidateUndefinedVars(prog, "t")
	if msg := undefinedFor(results, "h"); msg != "" {
		t.Fatalf("a plain local named 'h' declared after the group must stay visible: %q", msg)
	}
}
