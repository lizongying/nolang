package checker

// redundant_type_walk.go — 「冗餘型別標註」規則的唯一走訪器。
//
// 規則本身只關心 LetStatement：右值推斷出的型別與顯式標註相同，就報
// tcpoxtfd（`no fmt` 據此省略標註）。但要找到所有 Let，必須遍歷整棵 AST ——
// 語句不只出現在 BlockStatement，還會藏在迴圈、guard 條件臂、值 match 臂、
// 函式字面值、`pr { ... }`、以及任意表達式深處。
//
// 舊版用手寫 switch 遞迴（FunctionDefinition / BlockStatement /
// BlockMatchStatement / ForStatement 各一個 case），新增節點型別就會靜默漏訪：
// `i <- [0..n): { arg str = '' }`（src/std/args.no）、`cond -> { ... }` 臂、
// 值 match 臂、函式字面值本體都曾因此完全收不到提示。
//
// 這裡不再逐型別枚舉語句容器：
//   - 每個 AST 節點用 reflect 走**所有**可能承載 Node 的匯出欄位（typeMayContainNode
//     快取判定），所以新增節點型別（含內嵌語句的表達式）自動被發現；
//   - 只有「需要作用域 / 宣告順序」的容器才特別處理：FunctionDefinition /
//     FunctionLiteral（參數與結果入新作用域）、BlockStatement / ForStatement /
//     IfExpression / SurfaceMatch / BlockMatchStatement（各自的作用域），以及
//     LetStatement（先走右值，再判定並登記型別）；
//   - 每個訪到的區塊以當下 varTypes 的副本作為子作用域，區塊內宣告不會外洩到
//     後續語句（避免把別的分支／迴圈裡推斷出的型別借來做錯誤證明）；
//   - SurfaceMatch 以 matchArmBindings 把 `it` / 析構綁定 / 型別臂綁定登記進該臂
//     作用域，與 checker 其餘規則同口徑。
//
// file 歸屬：合併模式只有頂層語句被 SetSourceFile 標記，巢狀語句的 SourceFile
// 為空；因此每進一條語句先用 sourceFile() 取自身歸屬、空則繼承外層，否則
// tcpoxtfd 的行號是相對於來源檔的，RunAllLints 的行號範圍回退歸因會把 std 的
// 提示對到被 vet 的主檔頭上。
//
// `programWalker`（program_walk.go）是給不需要作用域的規則用的；本規則需要
// 逐語句累積型別表，故在此用一顆帶作用域的反射走訪器，但同樣不再枚舉語句容器。

import (
	"reflect"
	"sync"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// redundantTypeWalker 走訪一個 program 的所有 LetStatement 並累積結果。
type redundantTypeWalker struct {
	sem     *parser.SemanticContext
	results []ValidateResult
	// visited 防止共享節點被重複走訪（例如 ForStatement.IsCondWrapper 的
	// Condition 與 Body 可能指向同一塊 BlockStatement）。
	visited map[uintptr]bool
}

func validateRedundantTypeWalk(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	w := &redundantTypeWalker{
		sem:     program.Sem,
		visited: make(map[uintptr]bool),
	}
	root := make(map[string]string)
	for _, stmt := range program.Statements {
		w.walkStmt(stmt, w.sourceFile(stmt, ""), root)
	}
	return w.results
}

func (w *redundantTypeWalker) sourceFile(s parser.Statement, inherited string) string {
	if w.sem != nil && s != nil {
		if f := w.sem.SourceFileOf(s); f != "" {
			return f
		}
	}
	return inherited
}

// cloneTypes 複製一份型別表，作為子作用域（內部覆蓋不影響外層）。
func cloneTypes(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// walkStmt 是語句入口：更新來源檔後轉給通用 walkNode。
func (w *redundantTypeWalker) walkStmt(s parser.Statement, file string, env map[string]string) {
	if s == nil {
		return
	}
	file = w.sourceFile(s, file)
	w.walkNode(s, file, env)
}

func (w *redundantTypeWalker) walkStmts(stmts []parser.Statement, file string, env map[string]string) {
	for _, s := range stmts {
		w.walkStmt(s, file, env)
	}
}

// walkBlockInPlace 以既有 env 逐條走訪區塊陳述（呼叫端負責先 clone）。
func (w *redundantTypeWalker) walkBlockInPlace(b *parser.BlockStatement, file string, env map[string]string) {
	if b == nil {
		return
	}
	w.walkStmts(b.Statements, file, env)
}

// walkBlock 建立子作用域後走訪區塊。
func (w *redundantTypeWalker) walkBlock(b *parser.BlockStatement, file string, env map[string]string) {
	if b == nil {
		return
	}
	w.walkBlockInPlace(b, file, cloneTypes(env))
}

// walkNode 分派節點：需要作用域語意的容器特別處理，其餘由 walkFields 反射下鑽。
func (w *redundantTypeWalker) walkNode(n parser.Node, file string, env map[string]string) {
	if n == nil {
		return
	}
	rv := reflect.ValueOf(n)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		w.walkFields(n, file, env)
		return
	}
	ptr := rv.Pointer()
	if w.visited[ptr] {
		return
	}
	w.visited[ptr] = true

	switch x := n.(type) {
	case parser.Statement:
		file = w.sourceFile(x, file)
		switch st := x.(type) {
		case *parser.LetStatement:
			w.visitLet(st, file, env)
		case *parser.FunctionDefinition:
			w.visitFunction(st.FuncSignature, st.Body, file, env)
		case *parser.BlockStatement:
			w.walkBlock(st, file, env)
		case *parser.BlockMatchStatement:
			w.visitBlockMatch(st, file, env)
		case *parser.ForStatement:
			w.visitFor(st, file, env)
		default:
			w.walkFields(x, file, env)
		}
	case parser.Expression:
		switch e := x.(type) {
		case *parser.FunctionLiteral:
			w.visitFunction(e.FuncSignature, e.Body, file, env)
		case *parser.IfExpression:
			w.visitIf(e, file, env)
		case *parser.SurfaceMatch:
			w.visitMatch(e, file, env)
		default:
			w.walkFields(x, file, env)
		}
	default:
		w.walkFields(x, file, env)
	}
}

// visitFunction 建立函式作用域（參數 / 結果），再走訪本體。
func (w *redundantTypeWalker) visitFunction(sig parser.FuncSignature, body *parser.BlockStatement, file string, env map[string]string) {
	fnEnv := cloneTypes(env)
	for _, p := range sig.Parameters {
		if p != nil && p.Type != nil {
			fnEnv[p.Name] = p.Type.String()
		}
	}
	for _, r := range sig.Results {
		if r != nil && r.Name != "" && r.Type != nil {
			fnEnv[r.Name] = r.Type.String()
		}
	}
	w.walkBlockInPlace(body, file, fnEnv)
}

func (w *redundantTypeWalker) visitIf(ie *parser.IfExpression, file string, env map[string]string) {
	if ie == nil {
		return
	}
	w.walkAny(reflect.ValueOf(ie.Condition), file, env)
	w.walkBlock(ie.Consequence, file, env)
	w.walkBlock(ie.Alternative, file, env)
}

func (w *redundantTypeWalker) visitBlockMatch(bm *parser.BlockMatchStatement, file string, env map[string]string) {
	if bm == nil {
		return
	}
	// 主體先執行；其內宣告對隨後的臂可見（與 blockMatchChildStatements 的
	// 攤平語意一致），但臂內宣告不回流到外層。
	bmEnv := cloneTypes(env)
	w.walkBlockInPlace(bm.Body, file, bmEnv)
	if bm.Match != nil {
		w.visitMatch(bm.Match, file, bmEnv)
	}
}

func (w *redundantTypeWalker) visitFor(st *parser.ForStatement, file string, env map[string]string) {
	if st == nil {
		return
	}
	// 整圈同一個子作用域：Init 綁定對 Condition / Body / Update 可見，
	// 迴圈內的宣告在離開迴圈後不影響後續語句。
	loopEnv := cloneTypes(env)
	if st.Init != nil {
		w.walkStmt(st.Init, file, loopEnv)
	}
	w.walkAny(reflect.ValueOf(st.Condition), file, loopEnv)
	if st.IterRange != nil {
		w.walkAny(reflect.ValueOf(st.IterRange), file, loopEnv)
	}
	w.walkAny(reflect.ValueOf(st.CountExpr), file, loopEnv)
	w.walkBlockInPlace(st.Body, file, loopEnv)
	if st.Update != nil {
		w.walkStmt(st.Update, file, loopEnv)
	}
}

func (w *redundantTypeWalker) visitMatch(sm *parser.SurfaceMatch, file string, env map[string]string) {
	if sm == nil {
		return
	}
	w.walkAny(reflect.ValueOf(sm.Matched), file, env)

	matchedType := ""
	if id, ok := sm.Matched.(*parser.Identifier); ok {
		matchedType = env[id.Value]
	}
	for i := range sm.Arms {
		arm := &sm.Arms[i]
		armEnv := cloneTypes(env)
		for _, b := range matchArmBindings(sm, arm, matchedType) {
			if b.Name != "" {
				armEnv[b.Name] = b.Type
			}
		}
		w.walkAny(reflect.ValueOf(arm.Condition), file, armEnv)
		for _, p := range arm.MultiValuePatterns {
			w.walkAny(reflect.ValueOf(p), file, armEnv)
		}
		w.walkBlockInPlace(arm.Body, file, armEnv)
	}
}

// visitLet 保留既有冗餘判定與型別登記行為；先走右值（函式字面值 / 內嵌臂），
// 再判定與登記名稱，讓初始器看不到自己（同名外層）。
func (w *redundantTypeWalker) visitLet(s *parser.LetStatement, file string, varTypes map[string]string) {
	if s == nil {
		return
	}
	w.walkAny(reflect.ValueOf(s.Value), file, varTypes)

	if s.Type != nil && !isInferredType(s.Type) && s.Value != nil && s.Name != nil {
		annotatedType := s.Type.String()
		if !isFixedArrayAnnotation(s.Type) && !isMapLiteralValue(s.Value) &&
			!isFieldAccessValue(s.Value) && !annotationPinsUnionResult(s.Value, varTypes, annotatedType) {
			inferredType := inferExprType(s.Value, varTypes, validationFuncTypes, "")
			if inferredType == "" {
				inferredType = redundancyValueTypeForLet(s.Value, varTypes)
			}
			optionProducing := !ty.IsOptionRaw(annotatedType) &&
				(isDirectOverflowValue(s.Value, varTypes, "") || producesOptionIndex(s.Value))
			if !optionProducing && inferredType != "" && inferredType == annotatedType {
				w.results = append(w.results, ValidateResult{
					TraceID: "tcpoxtfd",
					File:    file,
					Line:    s.Type.Pos().Line,
					Column:  s.Type.Pos().Column,
					Message: i18n.T("tcpoxtfd", "type annotation '%s' can be omitted (inferred from value)", annotatedType),
				})
			}
		}
		varTypes[s.Name.Value] = annotatedType
		return
	}
	if (s.Type == nil || isInferredType(s.Type)) && s.Name != nil && s.Value != nil {
		if s.Type != nil && isInferredType(s.Type) {
			if t := s.Type.String(); t != "" {
				varTypes[s.Name.Value] = t
			}
			return
		}
		registerInferredNonIntLet(s, varTypes, validationFuncTypes)
		if lit, ok := s.Value.(*parser.IntegerLiteral); ok {
			raw := lit.Token.Literal
			isHex := len(raw) > 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'X')
			if !isHex && varTypes[s.Name.Value] == "" {
				varTypes[s.Name.Value] = "i64"
			}
		}
	}
}

// walkFields 反射走訪節點的所有匯出欄位（只遞迴可能承載 Node 的欄位）。
func (w *redundantTypeWalker) walkFields(n parser.Node, file string, env map[string]string) {
	v := reflect.ValueOf(n)
	if v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	w.walkStruct(v, file, env)
}

func (w *redundantTypeWalker) walkStruct(v reflect.Value, file string, env map[string]string) {
	t := v.Type()
	for i := 0; i < v.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() || !typeMayContainNode(f.Type) {
			continue
		}
		w.walkAny(v.Field(i), file, env)
	}
}

func (w *redundantTypeWalker) walkAny(v reflect.Value, file string, env map[string]string) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		w.walkAny(v.Elem(), file, env)
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		if v.CanInterface() {
			if n, ok := v.Interface().(parser.Node); ok {
				w.walkNode(n, file, env)
				return
			}
		}
		w.walkAny(v.Elem(), file, env)
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			w.walkAny(v.Index(i), file, env)
		}
	case reflect.Struct:
		w.walkStruct(v, file, env)
	}
}

var (
	redundantNodeType       = reflect.TypeOf((*parser.Node)(nil)).Elem()
	redundantNodeFieldCache sync.Map // map[reflect.Type]bool
)

// typeMayContainNode 回報型別 t 自身或其欄位/元素是否可能承載 AST Node。
// 快取結果，避免遍歷時對每個欄位重跑反射判定。
func typeMayContainNode(t reflect.Type) bool {
	if t == nil {
		return false
	}
	if v, ok := redundantNodeFieldCache.Load(t); ok {
		return v.(bool)
	}
	res := typeMayContainNodeCalc(t, map[reflect.Type]bool{})
	redundantNodeFieldCache.Store(t, res)
	return res
}

func typeMayContainNodeCalc(t reflect.Type, visiting map[reflect.Type]bool) bool {
	if t == nil {
		return false
	}
	if t.Implements(redundantNodeType) {
		return true
	}
	switch t.Kind() {
	case reflect.Ptr, reflect.Slice, reflect.Array:
		return typeMayContainNodeCalc(t.Elem(), visiting)
	case reflect.Interface:
		// 非 Node 介面（如 any）不進：註解值等欄位不承載可執行的語句。
		return false
	case reflect.Struct:
		if visiting[t] {
			return false
		}
		visiting[t] = true
		defer delete(visiting, t)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if typeMayContainNodeCalc(f.Type, visiting) {
				return true
			}
		}
	}
	return false
}
