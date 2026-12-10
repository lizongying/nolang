package checker

// index_write_bitwise_narrow_test.go — `a[i] ?= <位元运算表达式>` 写入窄元素
// （byte）时不许报 1mf3x79l。
//
// 根因在 parser/lowering.go 的 `exprOptionInnerType`：它把**所有** InfixExpression
// 都当 `?i64`（「算术溢出回传 ?T」），但 `& | ^ << >>` 根本不受溢位检查约束，
// `== != < > <= >= && ||` 更是回 bool。误判成 option 之后，`?=` 下标写入多绕
// 一层 `__place_val_L_C` 解包暂存，写回变成 `it = __place_val`（纯 i64）——
// 原本的位元运算形状消失，`isSafeBitwiseNarrowing` 再也看不到它，于是
// `src/std/net/quic.no` 的 `packet[pos] ?= (pn >> 24) & 255` 报
// 「cannot assign i64 value to byte variable 'it'」（15 处）。
//
// 本文件钉住两个方向：位元表达式必须放行；裸 i64 变量必须照旧拒绝。

import (
	"testing"
)

const indexWriteNarrowTraceID = "1mf3x79l"

// countIdxNarrowTrace 统计 trace id 出现次数（避开其它测试文件的同名辅助）。
func countIdxNarrowTrace(results []ValidateResult, id string) int {
	n := 0
	for _, r := range results {
		if r.TraceID == id {
			n++
		}
	}
	return n
}

// TestIndexWriteBitwiseNarrowingToByte `?=` 写 byte 元素，RHS 是位元构造表达式：
// 高位截断正是位元运算的语义，必须放行（同 `b byte = x & 255` 的口径）。
func TestIndexWriteBitwiseNarrowingToByte(t *testing.T) {
	src := `f = (x i64) (out ?i64) {
    buf []byte = with-len(8)
    buf[0] ?= (x >> 24) & 255
    buf[1] ?= x & 255
    buf[2] ?= x | 1
    out = 0
}
f(1)`
	res := ValidateTypes(parseProg(t, src))
	if n := countIdxNarrowTrace(res, indexWriteNarrowTraceID); n != 0 {
		t.Fatalf("bitwise narrowing into []byte must stay silent, got %d %s: %+v",
			n, indexWriteNarrowTraceID, res)
	}
}

// TestIndexWritePlainI64ToByteStillReported 对照：同一位置换成裸 i64 变量
// （没有任何位元构造）必须继续拒绝 —— 证明上一条不是「整条规则失效」。
func TestIndexWritePlainI64ToByteStillReported(t *testing.T) {
	src := `f = (x i64) (out ?i64) {
    buf []byte = with-len(8)
    buf[0] ?= x
    out = 0
}
f(1)`
	res := ValidateTypes(parseProg(t, src))
	if n := countIdxNarrowTrace(res, indexWriteNarrowTraceID); n == 0 {
		t.Fatalf("plain i64 into []byte must still be reported (%s), got none: %+v",
			indexWriteNarrowTraceID, res)
	}
}

// TestIndexWriteArithmeticToByteStillReported `x + 1` 是算术（结果为 ?i64，
// 非位元构造），写 byte 元素仍需显式解包 + 窄化，故必须继续报。
func TestIndexWriteArithmeticToByteStillReported(t *testing.T) {
	src := `f = (x i64) (out ?i64) {
    buf []byte = with-len(8)
    #{overflow=wrap}
    buf[0] ?= x + 1
    out = 0
}
f(1)`
	res := ValidateTypes(parseProg(t, src))
	if n := countIdxNarrowTrace(res, indexWriteNarrowTraceID); n == 0 {
		t.Fatalf("arithmetic into []byte must still be reported (%s), got none: %+v",
			indexWriteNarrowTraceID, res)
	}
}
