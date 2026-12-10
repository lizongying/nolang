package checker

// generic_body_arith_test.go — 泛型模板（含 `[]t.xxx` 方法）的**函数体**也要做
// 型别检查，尤其是「plain 目标接 ?T 算术」这条硬错误（15w45dqk）。
//
// 背景：runTypesCore 曾对 `len(fd.GenericParams) > 0 || strings.HasPrefix(fd.Name, "[")`
// 的函数整段 `continue`，理由是泛型参数 t 在特化前无法定型别，怕误报。代价是
// 整个标准库的泛型方法体从不检查 —— 实测 std 有 54 处 `x = x + 1` 形式的静默
// 隐式解包（vec / set / linked-list / queue / heap / str / txt / arr / byte），
// 只在被实例化后以裸 payload 回繞。
//
// 收窄后的口径：泛型体照常走全部验证器，靠各验证器自身的「型别查不到就不报」
// 保证不误报。所以本文件要同时钉住两个方向：
//   - 型别与 t 无关的明文错误必须报；
//   - 真正依赖 t 的表达式必须沉默（否则 std 立刻红）。

import (
	"testing"
)

const genericBodyArithTraceID = "15w45dqk"

// countGenTrace 统计给定 trace id 的出现次数（避开其它测试文件的同名辅助）。
func countGenTrace(results []ValidateResult, id string) int {
	n := 0
	for _, r := range results {
		if r.TraceID == id {
			n++
		}
	}
	return n
}

// checkGen 解析源码并跑生产入口 ValidateTypes（runTypesCore）。
func checkGen(t *testing.T, src string) []ValidateResult {
	t.Helper()
	return ValidateTypes(parseProg(t, src))
}

// TestGenericTemplateBodyIsChecked 泛型**函数**的函数体必须被检查：
// `n i64` 是明文型别，`n = n + 1` 与型别参数 t 毫无关系。
func TestGenericTemplateBodyIsChecked(t *testing.T) {
	src := `g = (xs []t) (n i64) {
    n = n + 1
    n = n
    k = xs.len()
    k >= 0 -> n = n
}

f = () {
    b [2]i64 = [1, 2]
    r = g(b)
    io.outln(r.to-str())
}
f()`
	got := countGenTrace(checkGen(t, src), genericBodyArithTraceID)
	if got == 0 {
		t.Fatalf("generic template body was not checked: %s not reported", genericBodyArithTraceID)
	}
}

// TestGenericMethodBodyIsChecked 方法名以 '[' 开头（`[]t.xxx`）是另一条跳过
// 分支，必须同样受检。
func TestGenericMethodBodyIsChecked(t *testing.T) {
	src := `[]t.count-arbitrary = () (n i64) {
    n = 0
    n = n + 1
}`
	got := countGenTrace(checkGen(t, src), genericBodyArithTraceID)
	if got == 0 {
		t.Fatalf("generic method body was not checked: %s not reported", genericBodyArithTraceID)
	}
}

// TestGenericOperandStaysSilent 运算元本身是型别参数 t 时必须沉默：
// checker 不臆测 t 是不是整数，否则 std 的每个泛型方法都会假阳性。
func TestGenericOperandStaysSilent(t *testing.T) {
	src := `[]t.acc = (v t) (k i64) {
    k = v + v
    k = k
}`
	res := checkGen(t, src)
	got := countGenTrace(res, genericBodyArithTraceID)
	if got != 0 {
		t.Fatalf("generic operand must stay silent, got %d %s: %+v", got, genericBodyArithTraceID, res)
	}
}

// TestNonGenericBodyStillChecked 对照：同一段代码在非泛型函数里必须报 ——
// 保证上面的断言不是「整个 pass 静默」造成的假绿。
func TestNonGenericBodyStillChecked(t *testing.T) {
	src := `g = (xs []i64) (n i64) {
    n = n + 1
    xs.len() >= 0 -> n = n
}`
	got := countGenTrace(checkGen(t, src), genericBodyArithTraceID)
	if got == 0 {
		t.Fatalf("non-generic control case not reported: %s", genericBodyArithTraceID)
	}
}
