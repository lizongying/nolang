package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// TestSetSourceFileDeepMarksEveryNode 釘住溯源完備性：SetSourceFileDeep 之後，
// WalkProgramNodes 走得到的**每一個**節點都必須帶來源檔。
//
// 為什麼要這麼嚴：merged 程式（`no vet` 主程式 + 導入模組 + std）下，
// checker.finalizeLintResults 會丟棄 File 為空的診斷（跨檔行號無法歸因）。
// 只要有一個節點型別漏標，掛在它上面的規則就會「單檔單測報得出、`no vet`
// 一條不報」——type-const-assign 已經吃過這個坑（`i8.MIN = bump()`）。
// 老寫法用型別 switch 列舉語句與幾個表達式掛載點，漏掉的是
// AssignExpression / IndexExpression / InfixExpression / CallExpression 這些
// 純表達式節點；本測試用「全節點必須有檔」把整類缺陷封死，新增節點型別
// 若沒被反射走查覆蓋，這裡立刻紅。
func TestSetSourceFileDeepMarksEveryNode(t *testing.T) {
	src := `
f = (a i64) (r i64) {
    b = a * 2 + 1
    if b > 3 {
        c = b - 1
    } else {
        c = 0
    }
    r = c
}

entry = () {
    total = 0
    for i = 0; i < 3; i = i + 1 {
        total = total + f(i)
    }
    s = 'ab'
    t = s - 'c'
    arr = [1, 2, 3]
    arr[0] = total
    g = (x i64) (y i64) {
        y = x - total
    }
    print(t, arr[0], g(1))
}
`
	prog := New(lexer.New(src)).ParseProgram()
	if prog == nil || len(prog.Statements) == 0 {
		t.Fatal("解析失敗：prog 沒有語句")
	}
	if prog.Sem == nil {
		t.Fatal("ParseProgram 未建立 Sem")
	}

	const file = "/mod/src/m.no"
	for _, stmt := range prog.Statements {
		prog.Sem.SetSourceFileDeep(stmt, file)
	}

	var (
		total  int
		infix  int
		index  int
		assign int
		missed []Node
	)
	WalkProgramNodes(prog, func(n Node) {
		total++
		switch n.(type) {
		case *InfixExpression:
			infix++
		case *IndexExpression:
			index++
		case *AssignExpression:
			assign++
		}
		if prog.Sem.SourceFileOf(n) != file {
			missed = append(missed, n)
		}
	})

	// fixture 不大，但節點數足夠區分「只標了頂層語句」（≈2）與「標了整棵子樹」。
	if total < 20 {
		t.Fatalf("走查到的節點數 %d 太少，fixture 可能被裁掉了", total)
	}
	// 這三類正是舊的型別 switch 漏掉的純表達式節點（IndexExpression 只在
	// 2026-12 被單獨補過）。斷言它們確實存在，本測試才對整類缺陷敏感：
	// 若某天退回「按型別列舉」，這裡的 missed 就不再是 0。
	if infix == 0 || index == 0 || assign == 0 {
		t.Fatalf("fixture 未覆蓋表達式節點（infix=%d index=%d assign=%d）；檢查來源碼是否被裁", infix, index, assign)
	}
	if len(missed) > 0 {
		for _, n := range missed[:min(len(missed), 5)] {
			t.Errorf("節點 %T（L%d）沒有來源檔；缺 %d 個節點", n, n.Pos().Line, len(missed))
		}
		t.Fatalf("SetSourceFileDeep 未覆蓋全部 %d 個節點，漏 %d 個", total, len(missed))
	}
}

// TestSetSourceFileSubtreeNilSafe 確認 nil 邊界不會 panic（合併 pass 會對
// 可能為 nil 的語句/區塊呼叫）。
func TestSetSourceFileSubtreeNilSafe(t *testing.T) {
	var facts *NodeFacts
	facts.SetSourceFileSubtree(nil, "/x.no") // nil 表 + nil 節點
	facts = NewNodeFacts()
	facts.SetSourceFileSubtree(nil, "/x.no")

	var sem *SemanticContext
	sem.SetSourceFileDeep(nil, "/x.no")
}
