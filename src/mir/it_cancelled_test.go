package mir

import (
	"strings"
	"testing"
)

// `it.cancelled()` 是协程组内的协作式取消查询写法：它必须落到与
// `async.cancelled()` 完全相同的 builtin 路径 —— 读 @nolang_current_task，
// 检查 cancelled 标志 + deadline，而不是被当成某个用户方法或静默丢弃。
//
// 这两条路径靠 builtin 方法名表 + MIR 的 case "cancelled" 打通：receiver
// 是组内隐式变量 `it`，builtin 查询本身不看 receiver 的值。测试钉住这个
// 契约，避免以后有人给 `it` 加真实类型后把这条隐式路径改坏。
func TestItCancelledUsesAsyncBuiltin(t *testing.T) {
	const body = `
spin = () {
    %s
}

g = () {
    awy {
        co spin()
    }
}
g()
`
	for _, tc := range []struct {
		name string
		call string
	}{
		{"it-receiver", "c = it.cancelled()"},
		{"module-qualified", "c = async.cancelled()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(body, "%s", tc.call, 1)
			ir, err := lowerSourceForTest(t, src).EmitLLVM()
			if err != nil {
				t.Fatalf("lower %s: %v", tc.call, err)
			}
			want := []string{
				"load i8*, i8** @nolang_current_task",
				"acur.cast",
			}
			for _, w := range want {
				if !strings.Contains(ir, w) {
					t.Errorf("%s must lower to the cancelled builtin (missing %q); IR:\n%s", tc.call, w, ir)
				}
			}
		})
	}
}
