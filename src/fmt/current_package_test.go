package fmt

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// `no fmt` 必須保留 `# /mod` 的有空格形式：一旦被正規化成 `# mod`，
// 語義就從「當前包模組」變成「包名為 mod 的包」，屬破壞性改寫。
// 無空格的 `#/mod` 是不允許的寫法，formatter 不負責攔截（交給 CLI 嚴格模式）。
func TestFormatCurrentPackageAdjacencyRoundTrip(t *testing.T) {
	const src = "# /src/assert.eq\n# src/assert.eq\n\n@ /src/assert.eq alias\n@ src/assert.eq\n"
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if errs := p.Errors(); len(errs) > 0 {
		t.Fatalf("parse errors: %v", errs)
	}
	out := FormatProgram(prog, src)
	if out != src {
		t.Fatalf("current-package form did not round-trip:\n--- got ---\n%s\n--- want ---\n%s", out, src)
	}
	if again := FormatFile(out); again != out {
		t.Fatalf("not idempotent:\n%s", again)
	}
}

// `# /mod` 與 `# mod` 即使 Path 相同也不能被去重成一條。用函數導入避免
// 命中「未使用純模組導入」清理規則（那是既有正當行為）。
func TestFormatKeepsCurrentPackageAndPackageImportDistinct(t *testing.T) {
	const src = "# mod.f\n# /mod.f\n"
	if got := FormatFile(src); got != src {
		t.Fatalf("two imports collapsed or rewritten:\n--- got ---\n%s\n--- want ---\n%s", got, src)
	}
}
