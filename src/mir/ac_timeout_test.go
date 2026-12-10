package mir

import (
	"strings"
	"testing"
)

// `ac` 与 `co` 共用 it.cancelled() 语义，但执行边界不同：co 的 deadline 写在
// task handle 上，ac 是 fork 出来的独立进程，父侧 handle 是 pid 而不是 task。
// ac 的 deadline 因此写进进程级全局槽；这里钉住 cancelled() 一定会读这个槽
// （包括 @nolang_current_task 为 null 的分支 —— forked ac 子进程通常就是 null）。
//
// ac 侧「谁写这个槽」由 parser/actor_spawn_test.go 的降糖断言覆盖；两端合起来
// 才是完整的 ac timeout 契约。
func TestCancelledReadsProcessDeadline(t *testing.T) {
	const src = `
spin = () {
    c = it.cancelled()
}

g = () {
    awy {
        co spin()
    }
}
g()
`
	ir, err := lowerSourceForTest(t, src).EmitLLVM()
	if err != nil {
		t.Fatalf("emit cancelled: %v", err)
	}
	for _, want := range []string{
		"@nolang_process_deadline_ms = global i64 0",
		"load i64, i64* @nolang_process_deadline_ms",
		"load i8*, i8** @nolang_current_task",
		"@nolang.now_ms()",
	} {
		if !strings.Contains(ir, want) {
			t.Errorf("cancelled must read the process deadline (missing %q); IR:\n%s", want, ir)
		}
	}
}
