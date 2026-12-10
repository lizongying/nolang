package checker

import "testing"

// coroutine 配置 struct / 构造器已整体删除（timeout 改由 `#{timeout = <ms>}`
// 行注解表达）。旧写法 `FEED = coroutine({ timeout: 5000 })` 现在应作为普通
// 未定义标识符被拒，而不是静默变成一次构造调用，也不再需要专用诊断。
func TestCoroutineConfigIsUndefined(t *testing.T) {
	prog := mustParse(t, "FEED = coroutine({ timeout: 5000 })\n")
	results := ValidateUndefinedVars(prog, "")
	if got := undefinedFor(results, "coroutine"); got == "" {
		t.Fatalf("expected 'coroutine' is not defined, got %v", results)
	}
}
