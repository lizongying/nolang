package parser

// FindLetByTypePos 回傳型別標註 Pos() 等於 (line, col) 的 LetStatement。
// 只認顯式標註（ls.Type != nil）；program 為 nil 或找不到時回傳 nil。
//
// 走訪用通用反射遍歷（WalkProgramNodes）：不再手寫 statement switch。舊版
// switch 每漏一種容器（BlockMatchStatement 的臂體、`co { ... }` / `pr { ... }`
// 的區塊、任意表達式深處的函式字面值……），checker 報了 tcpoxtfd 但 fmt / LSP
// 在這裡找不到節點，於是提示有、改寫沒有。反射遍歷對新增節點型別自動可見。
func FindLetByTypePos(program *Program, line, col int) *LetStatement {
	if program == nil {
		return nil
	}
	var found *LetStatement
	WalkProgramNodes(program, func(n Node) {
		if found != nil {
			return
		}
		ls, ok := n.(*LetStatement)
		if !ok || ls.Type == nil {
			return
		}
		if p := ls.Type.Pos(); p.Line == line && p.Column == col {
			found = ls
		}
	})
	return found
}
