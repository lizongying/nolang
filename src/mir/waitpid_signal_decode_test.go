package mir

import (
	"regexp"
	"testing"
)

// 🔴 2026-12-11：被信号杀死的子进程曾经「回 0」。

// `process-waitpid` 只解 WEXITSTATUS —— `(status >> 8) & 0xFF`。libc 写入的
// 状态字对「死于信号」的编码是低 7 位为信号号、退出码那 8 位**为 0**，于是
// `kill(pid, SIGKILL)` 之后 `wait` 返回 0，与「干净退出」一字不差。受影响的不止
// 用户代码：`p.terminate()` + `p.wait()`、`p.force-kill()` + `wait()`、
// `task-group.wait-all` 的「最坏退出码」全都把被杀掉的子进程当成成功——
// `test-std/src/process.no` 当时还把 0 写成了断言，等于把这个语义钉死了。

// 修法在 `decodeWaitStatus`：先判 WIFSIGNALED（低 7 位非 0 且非 0x7f，后者是
// WIFSTOPPED，没死），是则取 128+signo（shell 的 `$?` 惯例），否则仍取
// WEXITSTATUS。这样 `code == 0` 重新只表示「干净退出」，`code > 128` 表示
// 「死于信号」——代价是子进程自己 exit 137 时二者不可区分，与 shell 同样取舍。

// 本档钉住的是**发出的 IR 形状**，不是 stdout：这个缺陷的观测量是「解码有没有
// 那条信号臂」，而端到端探针（kill 一个 `sleep 30` 再看返回 143）在别的平台
// 上还要依赖信号投递时序。行为层的钉子另有两条：`test-std/src/process.no` 的
// `t-low-kill`（137）、`t-kill-terminate` / `t-force-kill`（143 / 137）。

// wpid = (pid i64) (code i64) { code = process-waitpid(pid, 0) }
const waitpidProbeSrc = `wpid = (pid i64) (code i64) {
    code = process-waitpid(pid, 0)
}

print(wpid(1))
`

// TestWaitpidDecodesSignalDeath 要求解码器里同时存在四段：低 7 位掩码、
// WIFSTOPPED 排除、128+signo、以及把它们选出来的 i32 select。
//
// 只删掉信号臂（回到 `lshr 8` + `and 255` 的老形状）时，后三段一并消失，
// 本测试立刻红 —— 这正是要防的回归。
func TestWaitpidDecodesSignalDeath(t *testing.T) {
	// 关掉 comptime 折叠：这里要读的是 waitpid 周围的解码指令，折叠会把整个
	// 调用抹掉，断言就变成了对空 IR 的空洞通过。
	t.Setenv("NOLANG_COMPTIME", "0")

	mod := lowerForTest(t, waitpidProbeSrc)
	ir, err := mod.EmitLLVM()
	if err != nil {
		t.Fatalf("EmitLLVM: %v", err)
	}

	// 先确认探针真的降出了 waitpid 调用——否则后面几条断言同样是空洞的。
	if !regexp.MustCompile(`call i32 @waitpid\(i32`).MatchString(ir) {
		t.Fatalf("the probe did not lower to a @waitpid call; the assertions below "+
			"would pass vacuously.\nIR:\n%s", ir)
	}

	shapes := []struct {
		what string
		re   string
	}{
		{"低 7 位掩码（WTERMSIG）", `and i32 %[^,]+, 127`},
		{"WIFSTOPPED（0x7f）排除", `icmp ne i32 %[^,]+, 127`},
		{"128+signo", `add i32 %[^,]+, 128`},
		{"信号/退出码二选一", `select i1 %[^,]+, i32 %[^,]+, i32 %[^,]+`},
	}
	for _, s := range shapes {
		if !regexp.MustCompile(s.re).MatchString(ir) {
			t.Fatalf("emitted IR lacks %s (/%s/): a child killed by a signal would "+
				"decode to 0 again — indistinguishable from a clean exit.\nIR:\n%s",
				s.what, s.re, ir)
		}
	}

	// WEXITSTATUS 那一档必须还在：新逻辑只加信号臂，不改正常退出。
	if !regexp.MustCompile(`lshr i32 %[^,]+, 8`).MatchString(ir) {
		t.Fatalf("the WEXITSTATUS arm (lshr ..., 8) disappeared; the signal arm must "+
			"be added, not substituted.\nIR:\n%s", ir)
	}
}
