package checker

import (
	"testing"
)

// 嵌套語句塊（guard 條件臂、值 match 臂、塊 match 臂、函式字面值、co/pr 塊）
// 內的 let 也要納入冗餘型別標註判定。
//
// 回歸點：舊版 checkRedundantTypeInStmt 用手寫 switch 下鑽，漏掉 ForStatement，
// 後來補上又仍漏掉條件臂 / 值 match 臂 / 函式字面值 / co / pr。現在由
// redundant_type_walk.go 的通用反射走訪統一處理，此測試一次釘住所有形態。
func TestRedundantTypeAnnotationInNestedBlocks(t *testing.T) {
	src := "f = (x i64) () {\n" + // 1
		"    true -> {\n" + // 2
		"        a1 str = ''\n" + // 3
		"    }\n" + // 4
		"    x: {\n" + // 5
		"        1 -> {\n" + // 6
		"            a2 str = ''\n" + // 7
		"        }\n" + // 8
		"\n" + // 9
		"        -> {\n" + // 10
		"        }\n" + // 11
		"    }\n" + // 12
		"    {\n" + // 13
		"        base = 'x'\n" + // 14
		"    }: {\n" + // 15
		"        -> {\n" + // 16
		"            a3 str = ''\n" + // 17
		"        }\n" + // 18
		"    }\n" + // 19
		"    lit = () () {\n" + // 20
		"        a4 str = ''\n" + // 21
		"    }\n" + // 22
		"    awy {\n" + // 23
		"        co {\n" + // 24
		"            a5 str = ''\n" + // 25
		"        }\n" + // 26
		"        pr {\n" + // 27
		"            a6 str = ''\n" + // 28
		"        }\n" + // 29
		"    }\n" + // 30
		"    i <- [0..3): {\n" + // 31
		"        a7 str = ''\n" + // 32
		"    }\n" + // 33
		"}\n" // 34
	prog := mustParse(t, src)
	results := ValidateRedundantTypeAnnotation(prog)
	want := map[int]bool{3: false, 7: false, 17: false, 21: false, 25: false, 28: false, 32: false}
	for _, r := range results {
		if r.TraceID != "tcpoxtfd" {
			continue
		}
		if _, ok := want[r.Line]; ok {
			want[r.Line] = true
		}
	}
	for line, seen := range want {
		if !seen {
			t.Errorf("expected tcpoxtfd at line %d, results: %+v", line, results)
		}
	}
}

// 迴圈內的區域變數不得外洩到迴圈後續語句：外層同名的未標註/標註判定
// 不能借用迴圈內推斷出的型別（每個區塊作用域獨立）。
func TestRedundantTypeAnnotationInLoopBody(t *testing.T) {
	src := "f = () () {\n    i <- [0..3): {\n        arg str = ''\n    }\n}\n"
	prog := mustParse(t, src)
	results := ValidateRedundantTypeAnnotation(prog)
	found := false
	for _, r := range results {
		if r.TraceID == "tcpoxtfd" && r.Line == 3 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected tcpoxtfd inside loop body at line 3, got: %+v", results)
	}
}

// 迴圈內的區域變數不得外洩到迴圈後續語句：外層同名的未標註/標註判定
// 不能借用迴圈內推斷出的型別（迴圈體用獨立的 varTypes 副本）。
func TestRedundantTypeAnnotationLoopScopeIsolated(t *testing.T) {
	src := "f = () () {\n    i <- [0..3): {\n        inner str = 'x'\n    }\n    outer str = inner\n}\n"
	prog := mustParse(t, src)
	results := ValidateRedundantTypeAnnotation(prog)
	for _, r := range results {
		if r.TraceID == "tcpoxtfd" && r.Line == 5 {
			t.Fatalf("loop-local type leaked past loop body: %+v", r)
		}
	}
}
