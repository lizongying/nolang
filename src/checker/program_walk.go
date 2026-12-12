package checker

import "github.com/lizongying/nolang/parser"

// programWalker 按「函式作用域 + 來源档 + 宿主陈述溢出模式」口径遍历整棵程式。
//
// 🔴 為什麼必須由兩條規則共用同一份遍歷：本檔案之外有兩個需求同時要「在任意語句
// 容器與表達式深處看到語句」——收集 option match 的根，與收集區域變數的唯一初始器。
// 語句可能藏在 BlockStatement、BlockMatchStatement（臂體 + 主體）、ForStatement 的
// Init/Update/Body、IfExpression 的兩臂、SurfaceMatch 的臂體裡。各寫一份的後果是
// 清單漂移：`x <- [0..n): { ... }` 迴圈裡綁定的 `t` 在 match 側看得見、在初始器側
// 看不見，於是「`#{overflow=wrap}` 已聲明不會失敗」的判據靜默失效，規則在迴圈體
// （以及 guard 塊、match 臂體）裡退化成「無法證明」的誤報 —— norust 的 min-while /
// min-adapters 一整批就是這樣被點名的。
//
// 語境欄位（fn / file / mode）跟著走訪位置自動切換，呼叫方不必自己串參數：
//   - fn：進入 FunctionDefinition 換成函式名（匿名則繼承外層）；
//   - file：每次進入語句時取 program.Sem.SourceFileOf，空則繼承（合併 pass 只標
//     有來源的節點）；
//   - mode：宿主陳述的 `#{overflow=...}` 模式（stmtOverflowMode）。
type programWalker struct {
	program *parser.Program
	// onStmt 在進入每條語句時呼叫（語境已就位）。
	onStmt func(fn, file, mode string, s parser.Statement)
	// onMatch 在遇到 SurfaceMatch（含塊 match 的合成主體副本）時呼叫。
	onMatch func(fn, file, mode string, sm *parser.SurfaceMatch)

	fn   string
	file string
	mode string
}

// run 從程式頂層開始走訪。
func (w *programWalker) run() {
	if w == nil || w.program == nil {
		return
	}
	w.stmts(w.program.Statements)
}

// stmts 走訪一組陳述。語境在入口處保存、出口處還原 —— 區塊 / 臂體的走訪不得把
// 外層的 fn/file/mode 弄髒，否則同一條陳述在不同分支下會拿到不同模式。
func (w *programWalker) stmts(list []parser.Statement) {
	saveFn, saveFile, saveMode := w.fn, w.file, w.mode
	defer func() { w.fn, w.file, w.mode = saveFn, saveFile, saveMode }()

	for _, s := range list {
		if s == nil {
			continue
		}
		if sem := w.program.Sem; sem != nil {
			if f := sem.SourceFileOf(s); f != "" {
				w.file = f
			}
		}
		w.mode = stmtOverflowMode(w.program, s)
		if w.onStmt != nil {
			w.onStmt(w.fn, w.file, w.mode, s)
		}
		w.stmtChildren(s)
	}
}

// stmtChildren 只負責「往下一層」：把陳述所擁有的語句容器與表達式交給後續走訪。
func (w *programWalker) stmtChildren(s parser.Statement) {
	switch st := s.(type) {
	case *parser.FunctionDefinition:
		name := st.Name
		if name == "" {
			name = w.fn
		}
		save := w.fn
		w.fn = name
		if st.Body != nil {
			w.stmts(st.Body.Statements)
		}
		w.fn = save
	case *parser.BlockStatement:
		w.stmts(st.Statements)
	case *parser.BlockMatchStatement:
		// `{ body }: { arms }` 的糖 match 是裸的（Matched == nil，讓 `no fmt` 印得出
		// `}: {`）。需要主體語境的規則拿合成主體的淺拷貝；原始 Match 不動，fmt / H0
		// 看到的仍是裸 match。
		if sm := blockMatchSubjectMatch(st); sm != nil {
			if w.onMatch != nil {
				w.onMatch(w.fn, w.file, w.mode, sm)
			}
			w.matchChildren(sm)
		}
		if st.Body != nil {
			w.stmts(st.Body.Statements)
		}
	case *parser.LetStatement:
		w.expr(st.Value)
	case *parser.MultiAssignStatement:
		for _, t := range st.Targets {
			w.expr(t)
		}
		w.expr(st.Value)
	case *parser.UnwrapAssignStatement:
		w.expr(st.Value)
	case *parser.ReturnStatement:
		w.expr(st.ReturnValue)
	case *parser.ExpressionStatement:
		w.expr(st.Expression)
	case *parser.ForStatement:
		w.expr(st.Condition)
		if st.Init != nil {
			w.stmts([]parser.Statement{st.Init})
		}
		if st.Update != nil {
			w.stmts([]parser.Statement{st.Update})
		}
		if st.Body != nil {
			w.stmts(st.Body.Statements)
		}
	}
}

// expr 走訪表達式，並在遇到內嵌語句（if 兩臂、match 臂體）時切回 stmts。
func (w *programWalker) expr(e parser.Expression) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *parser.SurfaceMatch:
		if w.onMatch != nil {
			w.onMatch(w.fn, w.file, w.mode, x)
		}
		w.matchChildren(x)
	case *parser.IfExpression:
		w.expr(x.Condition)
		if x.Consequence != nil {
			w.stmts(x.Consequence.Statements)
		}
		if x.Alternative != nil {
			w.stmts(x.Alternative.Statements)
		}
	case *parser.InfixExpression:
		w.expr(x.Left)
		w.expr(x.Right)
	case *parser.PrefixExpression:
		w.expr(x.Right)
	case *parser.CallExpression:
		w.expr(x.Function)
		for _, a := range x.Arguments {
			w.expr(a)
		}
	case *parser.AssignExpression:
		w.expr(x.Left)
		w.expr(x.Value)
	case *parser.IndexExpression:
		w.expr(x.Left)
		w.expr(x.Index)
	case *parser.SliceExpression:
		w.expr(x.Left)
		if x.Range != nil {
			w.expr(x.Range.Start)
			w.expr(x.Range.End)
		}
	case *parser.ArrayLiteral:
		for _, el := range x.Elements {
			w.expr(el)
		}
	case *parser.SliceLiteral:
		for _, el := range x.Elements {
			w.expr(el)
		}
	case *parser.GroupedExpression:
		w.expr(x.Expression)
	case *parser.CastExpression:
		w.expr(x.Expr)
	case *parser.ConditionalExpression:
		w.expr(x.Condition)
		w.expr(x.Consequence)
		w.expr(x.Alternative)
	case *parser.DotExpression:
		w.expr(x.Receiver)
	case *parser.StructLiteral:
		for _, f := range x.Fields {
			w.expr(f.Value)
		}
	case *parser.MapLiteral:
		for _, pair := range x.Pairs {
			w.expr(pair.Key)
			w.expr(pair.Value)
		}
	}
}

// matchChildren 走訪一條 match 的主體與臂（臂體是語句容器）。
func (w *programWalker) matchChildren(sm *parser.SurfaceMatch) {
	saveFn, saveFile, saveMode := w.fn, w.file, w.mode
	defer func() { w.fn, w.file, w.mode = saveFn, saveFile, saveMode }()

	walkSurfaceMatchChildren(sm, nil,
		func(sub parser.Expression) { w.expr(sub) },
		func(sub parser.Statement) { w.stmts([]parser.Statement{sub}) })
}
