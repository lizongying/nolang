package mir

import (
	"strings"
	"testing"
)

// TestFcntlSetfdCallIsVariadic pins the call-site spelling of the CLOEXEC fcntl
// emitted by net.socketpair (fcntlSetfdCallLine).
//
// Why this matters: `fcntl` is variadic (int fcntl(int, int, ...)) and c.decl()
// rewrites the declaration into `declare i32 @fcntl(i32, i32, ...)`. If a call
// site still spells the plain `call i32 @fcntl(...)` form, LLVM builds a
// NON-variadic call: llc passes the third argument in x2 while libc's va_arg
// reads it from the stack (Apple ARM64 passes variadic arguments on the stack).
// F_SETFD then stores whatever was on the stack into the descriptor's flags.
//
// Observed values were 0 on the first socketpair (harmless) and 3 on the second
// (bit0 = FD_CLOEXEC plus an undefined bit1). macOS does not copy an fd whose
// flags contain that invalid bit across fork(), so the child is born WITHOUT the
// two socketpair fds; its close/dup2 return EBADF, it exits 109 (100+EBADF), and
// the parent only sees EPIPE. That looked exactly like a broken actor fd handoff
// and was layout-sensitive, which is why it survived so long
// (docs/design/nolang-actor.md §13.2.9/§13.6).
func TestFcntlSetfdCallIsVariadic(t *testing.T) {
	line := fcntlSetfdCallLine("a2")
	if !strings.Contains(line, "@fcntl(i32 a2, i32 2, i32 1)") {
		t.Fatalf("F_SETFD call has unexpected shape: %q", line)
	}
	if !strings.Contains(line, "call i32 (i32, i32, ...) @fcntl(") {
		t.Fatalf("F_SETFD call is not spelled as variadic; "+
			"FD_CLOEXEC would arrive as stack garbage: %q", line)
	}
}
