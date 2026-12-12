package build

// implicit_generics.go — 單字母型別名的二義性消歧。
//
// 本語言把函式簽名裡的**單個小寫字母**當隱式型別參數（parser 的
// detectImplicitGeneric，見 decl.go）：`f = (a []t) (out i64)` 就是「對任意 t 的
// 泛型函式」。同一個規則也讓 `sliceTemplateVarName` 把「裸的單字母欄位型別」當成
// 切片模板的型別變數。
//
// 問題是 parser 看不到「同一份程式裡宣告了同名型別」：`p { x i64 }` 宣告之後，
// `mk = (n i64) (out p)` 的 `p` 仍然是具體結構體，卻被記成型別參數。實測三種後果
// （2026-12-12 全部復現過）：
//
//	① 結果位：泛型模板的型別參數沒有實參可推斷 ⇒ 永不具現化 ⇒
//	   runMonomorphizationLoop 的過濾步把整個定義刪掉 ⇒ `unknown callee mk`。
//	   參數位反而沒事（`take = (p s)` 能具現化成 `take.s`），所以症狀只在結果位。
//	② 欄位位：`wrap3 { one p }` 被當成切片欄位模板，沒有工廠呼叫 ⇒
//	   removeSliceTemplates 整條刪掉 ⇒ 之後所有 `wrap3` 引用變成
//	   `unknown type 'wrap3'`。
//	③ codegen 閘：`%p` 只有兩個字元，被 supportedLLVM 的舊判據拒掉 ⇒
//	   `unsupported value type %p`（判據的修正見 mir/codegen.go，兩處必須同時改）。
//
// 消歧規則取「**已宣告的型別名優先**」：名字在同一份程式裡被宣告成 struct / enum /
// 標籤列舉 / 型別別名 / 介面時，它就是具體型別，不是型別參數。只清 parser 推斷出來
// （IsImplicitGeneric）的那些 —— 使用者手寫的 `#{generic=[k,v]}` 與方法名
// `[]t.*` 那類 name-based 泛型不受影響（使用者明說要泛型，就尊重）。
//
// 代價要說清楚：宣告優先意味著 `struct t` 會讓簽名裡寫 `t` 的泛型函式失去泛型性。
// 這是單字母二義性的必然結果；取「宣告優先」而非「泛型優先」，因為使用者看得見自己
// 的宣告，而型別參數只是推斷產物。

import (
	"github.com/lizongying/nolang/parser"
)

// declaredTypeNamesOf 收集 merged 程式裡宣告過的型別名（struct / 標籤列舉 / 列舉 /
// 型別別名 / 介面）。module 型別的宣告在合併階段已加上模組前綴（`sql.db`），因此
// 單字母鍵只會來自入口程式自己的宣告 —— 那正是需要消歧的那一類。
func declaredTypeNamesOf(program *parser.Program) map[string]bool {
	if program == nil {
		return nil
	}
	names := make(map[string]bool, 16)
	for _, stmt := range program.Statements {
		switch d := stmt.(type) {
		case *parser.StructDefinition:
			if d.Name != "" {
				names[d.Name] = true
			}
		case *parser.EnumDefinition:
			if d.Name != "" {
				names[d.Name] = true
			}
		case *parser.TaggedEnumDefinition:
			if d.Name != "" {
				names[d.Name] = true
			}
		case *parser.TypeAlias:
			if d.Name != "" {
				names[d.Name] = true
			}
		case *parser.InterfaceDefinition:
			if d.Name != "" {
				names[d.Name] = true
			}
		}
	}
	return names
}

// dropShadowedImplicitGenerics 清除「與已宣告型別同名」的**隱式**泛型參數，
// 讓這種函式回到具體函式（而不是永不被具現化的模板）。幂等：可在單態化迴圈的每一
// 輪重複呼叫。
func dropShadowedImplicitGenerics(program *parser.Program) {
	if program == nil {
		return
	}
	declared := declaredTypeNamesOf(program)
	if len(declared) == 0 {
		return
	}
	for _, stmt := range program.Statements {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok || len(fd.GenericParams) == 0 {
			continue
		}
		kept := fd.GenericParams[:0]
		for _, gp := range fd.GenericParams {
			if gp != nil && gp.IsImplicitGeneric && declared[gp.Value] {
				continue
			}
			kept = append(kept, gp)
		}
		if len(kept) == 0 {
			fd.GenericParams = nil
		} else {
			fd.GenericParams = kept
		}
	}
}
