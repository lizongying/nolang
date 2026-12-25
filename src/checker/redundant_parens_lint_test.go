package checker

import "testing"

// countRedundantParens 回傳 ValidateRedundantParens 對 src 產出的 rdnparen
// HINT 數。
func countRedundantParens(t *testing.T, src string) int {
	t.Helper()
	prog := parseProg(t, src)
	n := 0
	for _, r := range ValidateRedundantParens(prog, "src/app.no") {
		if r.TraceID == redundantParensTraceID {
			n++
		}
	}
	return n
}

// TestRedundantParensHint：冗餘括號給 HINT，且與 no fmt 的移除範圍一致。
func TestRedundantParensHint(t *testing.T) {
	src := `f = (s0 str, t1 str, a i64, b i64, c i64) {
    t1 = ((s0) - ("."))
    x = (a + b) * c
    y = a + (b * c)
    r = (a - b) - c
    s = a - (b - c)
    w = -(a + b)
    u = (5).to-str()
    q = a + (b)
}
`
	// 冗餘：((s0) - (".")) 的外層、s0 的括號、"." 的括號、y 的 b*c、r 的 a-b、q 的 b。
	// 必需：x 的 a+b、s 的 b-c、w 的 a+b、u 的 5（`.` 接收者數值字面量）。
	if got := countRedundantParens(t, src); got != 6 {
		t.Fatalf("expected 6 rdnparen hints, got %d", got)
	}
}

// TestRedundantParensNoHintNecessary：優先序 / 詞法上必要的括號不得提示。
func TestRedundantParensNoHintNecessary(t *testing.T) {
	src := `f = (a i64, b i64, c i64) {
    x = (a + b) * c
    y = a - (b - c)
    w = -(a + b)
    u = (5).to-str()
    v = ! (a == b)
}
`
	if got := countRedundantParens(t, src); got != 0 {
		t.Fatalf("necessary parentheses must not be hinted, got %d", got)
	}
}

// TestRedundantParensSkipsMatchSubject：value-match 主語外層括號由 msubjprn
// 負責，rdnparen 不重複提示。
func TestRedundantParensSkipsMatchSubject(t *testing.T) {
	src := `f = (a i64, b i64) (out i64) {
    out = (a + b): {
        ok -> it

        -> 0
    }
}
`
	if got := countRedundantParens(t, src); got != 0 {
		t.Fatalf("match subject parens must be left to msubjprn, got %d rdnparen hints", got)
	}
}
