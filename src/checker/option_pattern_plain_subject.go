package checker

import (
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// optionPatternPlainSubjectTraceID 是「plain 主语配 ok/nil/err 臂」的型别不符诊断 ID。
//
// 语义裁定（2026-12-20，breaking change）：裸 option 变体关键字（ok/nil/err）
// 只对 `?T` 有意义。主语静态型别已知且不是 option（也不是 enum）时，`x: { ok -> … }`
// 的 ok 臂恒 false —— 过去被静默当成「永不匹配、走兜底臂」（nossh B1 踩坑），
// 现在直接报硬错误，避免「写了 ok 分支却永远不执行」的静默 bug。
//
// 为什么放在 checker 而不是 parser：型别不符属于 checker 职责；且放在
// ValidateTypes 的 hard error 路径（`no build`/`no run`/`no vet` 共用）而非
// ParseProgram，可避免 fmt / mir / parser 单测（只走 parser 或局部 checker
// 函数、不跑 ValidateTypes）被无谓波及。这与 optxarm1（parser 层、穷举后
// 不可达兜底臂）分工不同：那条规定的是「已经是 option 且列满」，本条是
// 「主语根本不是 option」。
const optionPatternPlainSubjectTraceID = "optmism1"

// ValidateOptionPatternOnPlainSubject 报告所有「主语型别已知且非 option/enum，
// 却写了 option 专属臂（ok/nil/err）」的 match。
//
// 只处理能确证型别的 Identifier 主语：查不到型别时保守跳过，避免误报
// （内联算术 / 未知呼叫返回值等情形型别未知，交由其他规则处理）。enum 主语
// 的变体恰好叫 ok/nil/err 时也必须放行 —— 那是合法的变体匹配，不是 option 臂。
func ValidateOptionPatternOnPlainSubject(program *parser.Program) []ValidateResult {
	if program == nil || program.Sem == nil {
		return nil
	}
	roots, rootFunc, rootFile, _ := collectSugarMatchRoots(program)

	// `v ?= expr` 重绑定的变量：sem 类型表可能仍记着它声明时的 plain 型别
	// （如 `j ?= i + 2` 后 j 仍是 i64 的旧记录），但 ?= 解包后它实际承载 option
	// 载荷，再写 `j: { ok -> ... }` 是合法的。按函数名收集目标名并放行，
	// 避免把这类真 option 误报成 plain 主语。
	unwrapTargets := map[string]map[string]bool{}
	w := &programWalker{
		program: program,
		onStmt: func(fn, file, mode string, s parser.Statement) {
			uas, ok := s.(*parser.UnwrapAssignStatement)
			if !ok || uas.Name == nil {
				return
			}
			if unwrapTargets[fn] == nil {
				unwrapTargets[fn] = map[string]bool{}
			}
			unwrapTargets[fn][uas.Name.Value] = true
		},
	}
	w.run()

	var results []ValidateResult
	for _, sm := range roots {
		// 块 match 的 Matched 为 nil（合成 ?i64 主语），不适用。
		if sm == nil || sm.Matched == nil {
			continue
		}
		// 没有 option 专属臂就跳过（普通值 match / 枚举变体 match）。
		vs := sugarMatchVariants(sm)
		if len(vs) == 0 {
			continue
		}
		id, ok := sm.Matched.(*parser.Identifier)
		if !ok {
			continue
		}
		fn := rootFunc[sm]
		if unwrapTargets[fn][id.Value] {
			continue
		}
		subjType, found := program.Sem.FuncVarType(fn, id.Value)
		if !found || subjType == "" {
			subjType, found = program.Sem.VarType(id.Value)
			if !found {
				continue
			}
		}
		// option / enum 主语放行。
		if ty.IsOptionRaw(subjType) || ty.IsViewRaw(subjType) {
			continue
		}
		if _, isEnum := program.Sem.EnumVariants[subjType]; isEnum {
			continue
		}
		pos := sm.Pos()
		results = append(results, ValidateResult{
			TraceID:   optionPatternPlainSubjectTraceID,
			Line:      pos.Line,
			Column:    pos.Column,
			EndColumn: sm.EndPos().Column,
			File:      rootFile[sm],
			Message: i18n.T("optmism1",
				"option patterns (ok/nil/err) require an option subject, but '%s' has type '%s' - a plain value can never be ok/nil/err. Declare the subject as ?T (e.g. ?i64) when the operation may fail, or match on plain values instead",
				id.Value, subjType),
		})
	}
	return results
}
