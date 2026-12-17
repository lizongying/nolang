package build

import (
	"fmt"
	"strings"

	"github.com/lizongying/nolang/parser"
)

// checkUppercaseBindingsNeedTopLevel 落實語言規範：**大寫（全局風格）名字只能是全局變量，
// 而全局變量必須在頂層定義**。
//
// 全局的語義是「同模組所有函式共享」。若一個函式體內出現大寫風格名字作爲綁定目標
// （let / 多目標指派 / `?=` 解包），但該模組頂層並沒有宣告同名全局，那這個名字：
//   - 其他函式根本看不到（失去全局的意義）；且
//   - 會與 std 中同名全局碰撞（如 noleetcode r26：函式內 `E, _ = div-i(...)` 污染
//     std/math.E），MIR 的 globalVisible 按裸名 + owner 解析時把它寫回別人的全局槽。
//
// 因此直接診斷為硬錯誤：要嘛把宣告提到模組頂層（真全局），要嘛改用小寫局部名。
//
// 與 checkLowercaseGlobals 對稱，跑在 merged program 上（build / vet 兩條路徑都過
// validateMergedProgram），故 `#` 導入模組內的違規也能診斷到。按 ModuleOwnerOf 分模组
// 收集頂層全局：模組 A 的全局不算模組 B 函式內裸名的頂層宣告（跨模組須用 `mod.E`）。
//
// 豁免：小寫局部、`_` 通配、`__` 合成名、`IsSynthetic` 綁定、混合大小寫（`Buf`，
// 那屬命名 lint 的範疇，不在此重複報告）；函式/方法/型別/參數名不受此限。
func checkUppercaseBindingsNeedTopLevel(merged *parser.Program) []string {
	if merged == nil {
		return nil
	}

	isUpper := func(b byte) bool { return b >= 'A' && b <= 'Z' }
	isLower := func(b byte) bool { return b >= 'a' && b <= 'z' }
	// globalStyle = 全大寫（SCREAMING，整名不含小寫），首字母大寫或 `_` + 大寫。
	// 與 SCREAMING 命名規範一致；混合大小寫（`Buf`）刻意不收——它由 naming lint
	// 負責，避免同一名字兩條診斷。`_` 單獨是通配，也不收。
	globalStyle := func(name string) bool {
		if name == "" || name == "_" {
			return false
		}
		base := name
		if name[0] == '_' {
			base = name[1:]
		}
		if base == "" || !isUpper(base[0]) {
			return false
		}
		for i := 0; i < len(base); i++ {
			if isLower(base[i]) {
				return false
			}
		}
		return true
	}

	// 1. 收集每個模組的頂層**資料綁定**名字（函式/方法值是 FunctionLiteral，不算全局數據，
	//    但它的名字本身也進集合——函式內同名大寫局部仍須頂層宣告，交集判斷不受影響）。
	topByOwner := make(map[string]map[string]bool)
	for _, stmt := range merged.Statements {
		owner := merged.Sem.ModuleOwnerOf(stmt)
		switch s := stmt.(type) {
		case *parser.LetStatement:
			if s.Name != nil && !s.IsSynthetic {
				if topByOwner[owner] == nil {
					topByOwner[owner] = make(map[string]bool)
				}
				topByOwner[owner][s.Name.Value] = true
			}
		case *parser.MultiAssignStatement:
			for _, target := range s.Targets {
				if ident, ok := target.(*parser.Identifier); ok {
					if topByOwner[owner] == nil {
						topByOwner[owner] = make(map[string]bool)
					}
					topByOwner[owner][ident.Value] = true
				}
			}
		}
	}

	var errs []string
	seen := make(map[string]bool)
	report := func(owner, name string, line int) {
		key := owner + "\x00" + name + "\x00" + fmt.Sprint(line)
		if seen[key] {
			return
		}
		seen[key] = true
		where := "top level"
		if owner != "" {
			where = "module '" + owner + "'"
		}
		errs = append(errs, fmt.Sprintf(
			"line %d: uppercase binding '%s' is written inside a function but has no top-level declaration: "+
				"an uppercase name can only be a global variable, and a global variable must be defined at "+
				"top level (%s) so other functions can use it. "+
				"Declare '%s = ...' at top level, or rename it to a lowercase local.",
			line, name, where, name))
	}

	// 2. 走查每個函式體（含 # 導入模組），找出缺少頂層宣告的大寫綁定目標。
	checkBody := func(owner string, params, results []*parser.Parameter, body *parser.BlockStatement) {
		if body == nil {
			return
		}
		// 頂層宣告集合：本模組 + 主程式（owner=""）。
		//
		// 為何要併入主程式：merged 對「大寫常量」做先贏去重——若主程式與某匯入
		// 模組同名（如 vet src/std/log.no 時，log.no 同時是入口又被别的模組 # 導入），
		// 該模組的頂層宣告會被丟掉，但它的函式體仍以 owner="log" 留在 merged。
		// 只按 owner 查會對合法的 `LEVEL = l`（LEVEL 在入口頂層）誤報。入口/主程式的
		// 全局對所有函式可見，故併入 owner="" 的集合 is-a 正確口徑。
		globals := make(map[string]bool)
		for name := range topByOwner[owner] {
			globals[name] = true
		}
		for name := range topByOwner[""] {
			globals[name] = true
		}

		// 參數 / 命名回傳值在簽名中已明確宣告為局部，即使名字大寫也不報
		// （naming 規範 allows 參數；此檢查只管「偷偷暗示全局」的綁定目標）。
		declared := make(map[string]bool)
		for _, ps := range [][]*parser.Parameter{params, results} {
			for _, p := range ps {
				if p != nil && p.Name != "" {
					declared[p.Name] = true
				}
			}
		}

		prog := &parser.Program{Statements: body.Statements}
		parser.WalkProgramNodes(prog, func(n parser.Node) {
			switch s := n.(type) {
			case *parser.LetStatement:
				if s.Name == nil || s.IsSynthetic || !globalStyle(s.Name.Value) {
					return
				}
				if globals[s.Name.Value] || declared[s.Name.Value] {
					return
				}
				report(owner, s.Name.Value, s.Pos().Line)
			case *parser.MultiAssignStatement:
				for _, target := range s.Targets {
					ident, ok := target.(*parser.Identifier)
					if !ok || !globalStyle(ident.Value) {
						continue
					}
					if globals[ident.Value] || declared[ident.Value] {
						continue
					}
					report(owner, ident.Value, ident.Token.Line)
				}
			case *parser.UnwrapAssignStatement:
				if s.Name == nil || !globalStyle(s.Name.Value) {
					return
				}
				if globals[s.Name.Value] || declared[s.Name.Value] {
					return
				}
				report(owner, s.Name.Value, s.Pos().Line)
			}
		})
	}

	for _, stmt := range merged.Statements {
		owner := merged.Sem.ModuleOwnerOf(stmt)
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			checkBody(owner, s.Parameters, s.Results, s.Body)
		case *parser.LetStatement:
			if s.Value != nil {
				if fn, ok := s.Value.(*parser.FunctionLiteral); ok {
					checkBody(owner, fn.Parameters, fn.Results, fn.Body)
				}
			}
		}
	}

	return errs
}

// checkLowercaseGlobals 落實語言規範：頂層（module-level）**數據綁定**的四檔命名規則。
//
// 全局由**全大寫**名字唯一標識（`BUF` / `MAX-SIZE` / `HEX-CHARS`，不是 `Buf`）；
// `_` 前綴是「私有」（僅模組內可見），不是公開全局。四檔如下：
//
//	name      | 類別     | 同模組函式引用 | 跨模組引用
//	----------|----------|---------------|-----------
//	BUF       | 全局     | 合法          | 合法
//	buf       | 局部     | 報錯          | 報錯（module_check.go）
//	_BUF      | 私有全局 | 合法          | 報錯（module_check.go）
//	_buf      | 私有局部 | 報錯（無條件）| 報錯
//
// 🔴 判據是**整名不含小寫**，不是「首字母大寫」：`Buf` / `_Buf` 都不算全局。
// 舊判據只看 name[0]，`Buf = 1` 能编译、还能被同模組函式讀寫 —— 2026-12-09 收緊。
//
// 私有全局 `_BUF` 的語義是「模組內可見的全局」：同模組內任何函式都能讀寫它
// （MIR 的 globalVisible 按 owner 作用域解析，_大寫 已被 isGlobalStyleName 註冊
// 為 module global），但從另一個模組以 `mod._BUF` 訪問則由 checkUnresolvedModuleCalls
// 診斷為硬錯誤。本函式只負責「同模組」層面，跨模組層面在 module_check.go。
//
// 函式、方法、介面、結構體等可呼叫/型別名稱不受此限（其值為 FunctionLiteral，
// 或含 `.`），合成 main 內不被函式引用的局部綁定也完全合法。
//
// 判據（「被同模組函式引用」的本質）：收集所有模組的頂層小寫數據綁定，遍歷每個
// 模組的函式體，找出未被局部遮蔽、且命中本模組頂層綁定的識別符引用。let 的 RHS
// 同名引用（`count = count + 1`）也算 —— 這是典型的封裝讀寫形態。
//
// 覆蓋面：從 merged program（含所有 # 導入模組）收集，故 suite mode 下
// 被導入模組內的違規也能診斷到，不受「只有入口檔過 checker」限制。
func checkLowercaseGlobals(merged *parser.Program) []string {
	if merged == nil {
		return nil
	}

	shortModuleOf := func(owner string) string {
		if idx := strings.LastIndex(owner, "/"); idx >= 0 {
			return owner[idx+1:]
		}
		return owner
	}
	isUpper := func(b byte) bool { return b >= 'A' && b <= 'Z' }
	isLower := func(b byte) bool { return b >= 'a' && b <= 'z' }
	// hasLower 判定名字里是否含任何小写字母。
	//
	// 规则是**全大写**（SCREAMING），不是「首字母大写」：旧判据只看 name[0]，
	// 于是 `Buf = 1` 能编译、还能被同模组函数读写 —— 实测放行。收紧后全仓
	// 有效源集（排除 `IsIgnoredSourcePath` 的忽略档）已 100% 全大写，不伤存量。
	// 唯一形似违规的 `test-std/src/_hmac.no`（`K1-slice`）以 `_` 开头，被
	// `package.IsIgnoredSourcePath` 整档跳过（不参与 build / vet / test），
	// 且档头注明是「未改動任何一行程式碼」的原样存档，故不进入本函式视野。
	hasLower := func(s string) bool {
		for i := 0; i < len(s); i++ {
			if isLower(s[i]) {
				return true
			}
		}
		return false
	}

	type binding struct {
		name string
		stmt *parser.LetStatement
	}
	// 只收集「小寫局部」：在同模組函式中被引用時報錯。
	// _大寫私有全局在同模組可見，不進這裡（跨模組層面交給 module_check.go）。
	// _小寫（私有局部）在收集階段就無條件報錯，也不進這裡。
	byOwner := make(map[string]map[string]binding)

	var errs []string
	seen := make(map[string]bool)
	addErr := func(owner, name, msg string) {
		key := owner + "\x00" + name
		if seen[key] {
			return
		}
		seen[key] = true
		errs = append(errs, msg)
	}

	whereOf := func(owner string) string {
		short := shortModuleOf(owner)
		if short == "" {
			return "at top level"
		}
		return "in module '" + short + "'"
	}

	// 1. 收集頂層數據綁定，四檔分類。
	for _, stmt := range merged.Statements {
		ls, ok := stmt.(*parser.LetStatement)
		if !ok || ls.Name == nil || ls.IsSynthetic {
			continue
		}
		name := ls.Name.Value
		if name == "" || strings.Contains(name, ".") {
			continue
		}
		// 函式 / 方法（值為函式字面量）不是數據綁定 —— 函式名可小寫 / _小寫。
		if _, isFn := ls.Value.(*parser.FunctionLiteral); isFn {
			continue
		}

		owner := merged.Sem.ModuleOwnerOf(stmt)
		where := whereOf(owner)
		pos := ls.Pos()

		switch {
		case isUpper(name[0]):
			// 全局：合法 —— 但必须**全大写**，`Buf` 这种混合大小写不是全局命名。
			if hasLower(name) {
				addErr(owner, name, fmt.Sprintf(
					"line %d: top-level binding '%s' %s mixes lowercase into a global name: "+
						"globals and constants must be ALL uppercase (SCREAMING), not merely start with one. "+
						"Rename it to '%s' (and update all references).",
					pos.Line, name, where, strings.ToUpper(name)))
			}
			continue
		case name[0] == '_':
			// `_` 單獨是通配/丟棄綁定（wildcard），合法，放行。
			if name == "_" {
				continue
			}
			if len(name) > 1 && isUpper(name[1]) {
				// _大寫：私有全局，同模組內可被任何函式引用（合法）。
				// 跨模組訪問 `mod._BUF` 由 checkUnresolvedModuleCalls 診斷。
				// 与公开全局同一条全大写要求：`_Buf` 不是私有全局。
				if hasLower(name[1:]) {
					addErr(owner, name, fmt.Sprintf(
						"line %d: top-level binding '%s' %s mixes lowercase into a private global name: "+
							"'_' plus uppercase must be ALL uppercase (SCREAMING). "+
							"Rename it to '_%s' (and update all references).",
						pos.Line, name, where, strings.ToUpper(name[1:])))
				}
				continue
			}
			// _小寫：私有局部，Nolang 不開放 —— 無條件報錯。
			suggest := strings.ToUpper(name[1:])
			addErr(owner, name, fmt.Sprintf(
				"line %d: top-level binding '%s' %s uses '_' followed by a lowercase name: "+
					"private locals are not allowed in Nolang (the '_' prefix is meaningless on a local). "+
					"Rename it to '_%s' (private global, ALL uppercase) or '%s' (plain local).",
				pos.Line, name, where, suggest, name[1:]))
		case isLower(name[0]):
			// 小寫局部：收集，被函式引用時報錯。
			if byOwner[owner] == nil {
				byOwner[owner] = make(map[string]binding)
			}
			byOwner[owner][name] = binding{name: name, stmt: ls}
		default:
			// 其他（數字開頭等）不屬命名規則範疇，放行。
			continue
		}
	}
	if len(byOwner) == 0 {
		return errs
	}

	// 2. 對每個模組，遍歷其函式體，找出對本模組頂層綁定的引用。
	checkFunc := func(owner string, params, results []*parser.Parameter, body *parser.BlockStatement) {
		if body == nil {
			return
		}
		bindings := byOwner[owner]
		if len(bindings) == 0 {
			return
		}
		prog := &parser.Program{Statements: body.Statements}

		// 局部名集合：參數 + 命名回傳值 + 函式體內所有 let 宣告 + 巢狀函式參數。
		locals := make(map[string]bool)
		addParams := func(ps []*parser.Parameter) {
			for _, p := range ps {
				if p != nil && p.Name != "" {
					locals[p.Name] = true
				}
			}
		}
		addParams(params)
		addParams(results)
		parser.WalkProgramNodes(prog, func(n parser.Node) {
			switch x := n.(type) {
			case *parser.LetStatement:
				if x.Name != nil {
					locals[x.Name.Value] = true
				}
			case *parser.FunctionLiteral:
				addParams(x.Parameters)
				addParams(x.Results)
			case *parser.FunctionDefinition:
				addParams(x.Parameters)
				addParams(x.Results)
			}
		})

		// 收集引用：函式體中未被局部遮蔽、且命中本模組頂層綁定的識別符。
		refs := make(map[string]bool)
		parser.WalkProgramNodes(prog, func(n parser.Node) {
			id, ok := n.(*parser.Identifier)
			if !ok || locals[id.Value] {
				return
			}
			if _, isBound := bindings[id.Value]; isBound {
				refs[id.Value] = true
			}
		})
		// let 的 RHS 若引用同名綁定（`count = count + 1`），即使名字在 locals
		// 也要算作頂層引用 —— 這是典型的「用小寫名讀寫全局」形態。
		parser.WalkProgramNodes(prog, func(n parser.Node) {
			ls, ok := n.(*parser.LetStatement)
			if !ok || ls.Name == nil || ls.Value == nil {
				return
			}
			if _, isBound := bindings[ls.Name.Value]; !isBound {
				return
			}
			name := ls.Name.Value
			rhs := &parser.Program{Statements: []parser.Statement{
				&parser.LetStatement{Value: ls.Value},
			}}
			parser.WalkProgramNodes(rhs, func(x parser.Node) {
				if id, ok := x.(*parser.Identifier); ok && id.Value == name {
					refs[name] = true
				}
			})
		})

		for name := range refs {
			b := bindings[name]
			pos := b.stmt.Pos()
			where := whereOf(owner)
			suggest := strings.ToUpper(name)
			addErr(owner, name, fmt.Sprintf(
				"line %d: top-level binding '%s' %s is used from a function but has a lowercase name: "+
					"module-level globals and constants must be ALL uppercase (SCREAMING), "+
					"even when accessed from a function in the same module. "+
					"Rename it to '%s' (and update all references).",
				pos.Line, name, where, suggest))
		}
	}

	// 走查所有函式定義 / 函式字面量頂層綁定（每個模組的函式體）。
	for _, stmt := range merged.Statements {
		owner := merged.Sem.ModuleOwnerOf(stmt)
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			checkFunc(owner, s.Parameters, s.Results, s.Body)
		case *parser.LetStatement:
			if s.Value != nil {
				if fn, ok := s.Value.(*parser.FunctionLiteral); ok {
					checkFunc(owner, fn.Parameters, fn.Results, fn.Body)
				}
			}
		}
	}

	return errs
}
