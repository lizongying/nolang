package checker

import "testing"

// `self` 只是**形参名**，不是「隐式接收者」的同义词。
//
// 实参计数过去按名字判：`ParamTypes[0].Name == "self"` 就减一，理由写在
// 注释里 —— 方法调用的签名带一个不在 `expr.Arguments` 里的隐式 self。但
// 定义在普通函数位置的 `f = (self i64)` 完全合法，而且 `pr { ... }` /
// `co { ... }` 提升出来的 `__acN` / `__coN` 正是这个形状（把捕获到的接收者
// 放在第一位）。按名减一会把零个形参的函数算成一参、把一参的算成零参 ——
// 前者的表现是 `uea62he5`（"expects at most 0 input argument(s), got 1"），
// 后者是静默放宽。
//
// 判据换成 IsMethod（AST 的 IsMethodDef / HIR 的 FlagMethod）：只有真方法才
// 有那个不在实参里的接收者。
func TestFuncArgsSelfParamIsNotImplicitReceiver(t *testing.T) {
	src := `f = (self i64) () {
}

main = () {
    f(1)
}
`
	if got := ValidateFuncArgCount(parseShape(t, src, true)); len(got) != 0 {
		t.Fatalf("a plain function whose first parameter is named 'self' must accept its argument; got %v", got)
	}
}

// 反面：真正的少参仍然要报。否则上面那条只是把闸门拆了，而不是把它修对。
func TestFuncArgsSelfParamStillChecksCount(t *testing.T) {
	src := `f = (self i64) () {
}

main = () {
    f()
}
`
	if got := ValidateFuncArgCount(parseShape(t, src, true)); len(got) == 0 {
		t.Fatal("calling a one-parameter function with no arguments must still be reported")
	}
}
