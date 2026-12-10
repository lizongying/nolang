package checker

// unknown_type_refs.go — 声明位上写了**不存在的型别名**时给出硬错误。
//
// 缺口（2026-12-10 实锤）：`x zz = 1`、`p { d zz }` 这类声明，`zz` 在整份程式
// 里没有任何 struct / 枚举 / 接口 / 别名定义，也不是内建名 —— checker 一路静默，
// `no vet` 报 0 条，`no run` 照常打印 1。原因是型别名被 `ty.Pool.Parse` 解成
// `ty.Invalid`，而各验证器对「型别查不到」一律向**宽松**方向失败（那是泛型模板
// 特化前必须的宽容），于是这个失败方向连「名字根本不存在」也一起放过了。
//
// 🔴 为什么必须在**合并后**的程式上跑，而不是单档（build/transpiler_validate.go
// 的 validateMergedProgram）：本语言允许跨模块**裸名**引用型别 ——
// `# std/database/sql` 之后写 `d db` 是合法的，合并阶段 prefixTypeName /
// rewriteTypeRefs 会把它改写成 `sql.db`（唯一的反例是跨模块同名歧义，那时保持裸名）。
// 单档检查看不到被导入模组的任何型别定义，于是 `db` / `rows` / `stmt` 这类
// 跨模块型别全成了「未知」—— 实测 tests/database-sql.no 一次 21 条假错误。
// 合并后所有定义（都带模块前缀）与所有引用同处一棵树，判据才是完备的。
//
// 为什么按「顶层语句」切段：泛型参数的可见域是**函数/结构体**一级
// （`#{generic=[v]}`、`<n,m>`、以及 parser 对单字母隐式泛型的登记），而
// `parser.WalkProgramNodes` 是节点级遍历、拿不到所在作用域。按顶层语句各建一个
// 只有它的子 Program 再走，既拿到全节点覆盖（新增节点种类自动跟上，不用手抄
// switch），又保住泛型作用域。
//
// 有意不报的几类（都写在下面的 skip/needsTypeLookup 里，附实测来源）：
//   - `IsInferred`：parser 推断出来的型别不是用户写的名字；
//   - 合成 let 的 Type：match 臂绑定把「臂模式名」（`ok` / `err` / `nil`）
//     塞进 Type 字段，那不是型别名；
//   - 方法定义合成接收者的 Type：模组级函式 `md.render = () (self)` 的
//     `Results[0]` 是模组名；
//   - 单字母小写：本语言把它当隐式型别参数（见 needsTypeLookup）；
//   - 不是「标识符路径」形状的名字：`fn` 之外的复合拼写（`[]byte`）是
//     降糖产物把整条型别字符串塞进 NamedType.Value，不是引用；
//   - **带 `.` 的名字**（`alias.cb` / `sql.db`）：跨模块前缀归模组解析管。这里不是
//     偷懒 —— 实测 `# tmp/imp/alias.run`（**函数级导入**）时，被导入模组的
//     `TypeAlias` 声明不进 merged，而引用仍被改写带上前缀（`cb` → `alias.cb`），
//     于是「引用有、定义没有」是既存形态而非用户写错；同理跨模块同名歧义时刻意
//     保留裸名。裸名一侧仍有末段集合兜底（`db` 能过），见 declaredTypeNames。

import (
	"strconv"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// UnknownTypeTraceID 是「声明位上型别名不存在」的诊断码。
const UnknownTypeTraceID = "untypref"

// reservedTypeNames 是不属于任何声明、但语言本身认得的型别名。
//
// `fn` 是「任意函式值」的写法（`call = (f fn)`，tests/txt-4.no），parser 不为它
// 建节点，只在签名比较时按函式型别处理。其余内建标量 / 布局型别走
// parser.IsBuiltinTypeName / IsBuiltinLayoutStructName。
var reservedTypeNames = map[string]bool{
	"fn": true,
}

// ValidateUnknownTypeRefs 走遍全程式的显式型别标注，逐个核对名字是否有定义。
// 入参应是**模组合并后**的程式（见文件头的 🔴）。
func ValidateUnknownTypeRefs(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	known := declaredTypeNames(program)
	skip := notATypeReference(program)
	var results []ValidateResult
	// walkProgramNodes 按 occurrence 访问（共享节点会出现多次），同一处
	// 名字只需报一次。
	seen := make(map[string]bool)

	for _, stmt := range program.Statements {
		if isNilASTNode(stmt) {
			continue
		}
		file := ""
		if program.Sem != nil {
			file = program.Sem.SourceFileOf(stmt)
		}
		generic := genericNamesInScope(program, stmt)
		// 子 Program 只为复用遍历器：Sem 一起带上，节点上的来源档标记才不丢。
		sub := &parser.Program{Statements: []parser.Statement{stmt}, Sem: program.Sem}
		parser.WalkProgramNodes(sub, func(n parser.Node) {
			nt, ok := n.(*parser.NamedType)
			if !ok || isNilASTNode(nt) || nt.IsInferred || skip[nt] {
				return
			}
			name := nt.Value
			if !needsTypeLookup(name) || generic[name] {
				return
			}
			if known[name] || reservedTypeNames[name] ||
				parser.IsBuiltinTypeName(name) || parser.IsBuiltinLayoutStructName(name) {
				return
			}
			key := name + "\x00" + strconv.Itoa(nt.Token.Line) + ":" + strconv.Itoa(nt.Token.Column)
			if seen[key] {
				return
			}
			seen[key] = true
			results = append(results, ValidateResult{
				TraceID: UnknownTypeTraceID,
				File:    file,
				Line:    nt.Token.Line,
				Column:  nt.Token.Column,
				Message: i18n.T("untypref",
					"unknown type '%s': no struct, enum, interface, alias or builtin with that name", name),
			})
		})
	}
	return results
}

// notATypeReference 收集**看着像型别标注、其实是别的东西**的 NamedType，按指针
// 身份登记，供主扫跳过。三类：
//
//  1. 合成 let 的 Type。match 的臂绑定是
//     `LetStatement{name: it, type: <臂模式>, synthetic: true, armBinding: true}`，
//     那个「型别」是臂的**模式名**（`ok` / `err` / `nil`），不是型别名。
//     `nil` 因此在每个 `x[i]: { ... -> ... }` 处冒出来 —— 实测 src/std/dom.no
//     一处空指针解引用就带 8 条。
//  2. 方法定义合成接收者的型别。`markdown.parse = () (self) { … }` 这类**模组级
//     函式**（`markdown` 不是 struct）也走 finalizeMethodSelf，注入的
//     `Results[0].Type` 就是模组名本身；它只用来定 selfType，不是型别引用。
//  3. 隐式 `it` 绑定之外的一切合成节点由第 1 条兜住 —— 判据统一用
//     `IsSynthetic`，不逐种枚举来源。
func notATypeReference(program *parser.Program) map[*parser.NamedType]bool {
	skip := make(map[*parser.NamedType]bool)
	parser.WalkProgramNodes(program, func(n parser.Node) {
		switch s := n.(type) {
		case *parser.LetStatement:
			if s.IsSynthetic {
				if nt, ok := s.Type.(*parser.NamedType); ok && nt != nil {
					skip[nt] = true
				}
			}
		case *parser.FunctionDefinition:
			if s.IsMethodDef && len(s.Results) > 0 && s.Results[0] != nil &&
				s.Results[0].Name == "self" {
				if nt, ok := s.Results[0].Type.(*parser.NamedType); ok && nt != nil {
					skip[nt] = true
				}
			}
		}
	})
	return skip
}

// needsTypeLookup 判断这个名字是否该查表。
//
//   - 空名与 `_`：不是型别名；
//   - **单个小写字母**：本语言把它当隐式型别参数。这不是宽松，是语言规则本身 ——
//     parser 的 addImplicitGeneric 对单字母 a-z 自动登记泛型参数，泛型结构体模板
//     （`hashmap-str-tmpl` 的 `vals []v`）的 `v` / `k` 也靠它成立，编译器侧
//     specializeGenericStruct 直接把 `v` / `k` 当替换键。所以 `v` 查不到表是正常的。
//   - 不是「标识符路径」形状（含 `[` `]` `?` `*` `&` `|` `(` 之类）：这类
//     NamedType 是降糖把整条型别字符串塞进 Value 的产物（实测 `pr` 块提升出来的
//     函式参数会带 `[]byte`），它已经不是「名字」，谈不上查表；
//   - **带 `.` 的前缀名**：函数级导入（`# mod.fn`）下被导入模组的 TypeAlias 声明
//     不进 merged，而引用仍带前缀 ⇒ 「引用有、定义没有」是既存形态，不是用户写错。
func needsTypeLookup(name string) bool {
	if name == "" || name == "_" {
		return false
	}
	if len(name) == 1 && name[0] >= 'a' && name[0] <= 'z' {
		return false
	}
	if strings.Contains(name, ".") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

// declaredTypeNames 收集**整份合并程式**里声明过的型别名，并合入 std 侧登记表。
//
// 每个名字登记两份：带模块前缀的全名（`sql.db`）与末段裸名（`db`）。前者覆盖
// 「引用已被 rewriteTypeRefs 前缀化」的常态，后者覆盖两种合法情形：跨模块同名
// 歧义时 rewrite 刻意保持裸名；以及同一模组内部的裸名引用。
//
// 代价要说清楚：裸名进集合后，**前缀拼错**（`x sq1.db`）不会被这条诊断抓到 ——
// 那是模组解析 / 未定义模组的职责，此处只回答「这个名字在整份程式里有没有型别
// 定义」。真正要拦的 `x zz = 1`（`zz` 在哪都没有定义）不受影响。
func declaredTypeNames(program *parser.Program) map[string]bool {
	known := make(map[string]bool, 128)
	add := func(name string) {
		if name == "" {
			return
		}
		known[name] = true
		if i := strings.LastIndex(name, "."); i >= 0 && i+1 < len(name) {
			known[name[i+1:]] = true
		}
	}
	for _, stmt := range program.Statements {
		switch s := stmt.(type) {
		case *parser.StructDefinition:
			add(s.Name)
		case *parser.TypeAlias:
			add(s.Name)
		case *parser.TaggedEnumDefinition:
			add(s.Name)
		case *parser.EnumDefinition:
			add(s.Name)
		case *parser.InterfaceDefinition:
			add(s.Name)
		}
	}
	for name := range CollectStdConcreteAliases() {
		add(name)
	}
	for name := range CollectStdUnionAliases() {
		add(name)
	}
	for name := range CollectStdStructModules() {
		add(name)
	}
	return known
}

// genericNamesInScope 返回该顶层语句内可见的型别参数名。
//
// 三个来源缺一不可：显式 `<n,m>`、结构体/函数上的 `#{generic=[k,v]}`（走
// Sem 侧的纯函数查询）、以及 parser 为单字母 a-z 登记的隐式泛型（已物化进
// `FunctionDefinition.GenericParams`，见 decl.go 的 detectImplicitGeneric）。
func genericNamesInScope(program *parser.Program, stmt parser.Statement) map[string]bool {
	var names []string
	if program.Sem != nil {
		names = append(names, program.Sem.GenericParamsOf(stmt)...)
	}
	if fd, ok := stmt.(*parser.FunctionDefinition); ok {
		for _, gp := range fd.GenericParams {
			if gp != nil && gp.Value != "" {
				names = append(names, gp.Value)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}
