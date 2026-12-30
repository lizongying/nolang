package build

import (
	"strings"

	"github.com/lizongying/nolang/builtin"
	"github.com/lizongying/nolang/parser"
)

// modulePrefixBuiltinTypes is the set of built-in type names that must never
// receive a module prefix.
//
// 這份白名單在 Phase 1 之後多半只是**縱深防禦**：`#{buildin}` 佈局聲明
// （str / vec / txt / arr）已在 Phase 1 被攔下，不會進 moduleTypes；標量名
// 則根本不可能作為 typedef 名（parser 不允許）。保留它的目的是：即便某天
// 有人重新把內建型別塞進 moduleTypes，方法名與型別引用仍不會被誤加前綴。
var modulePrefixBuiltinTypes = map[string]bool{
	"i8": true, "i16": true, "i32": true, "i64": true, "i128": true,
	"u8": true, "u16": true, "u32": true, "u64": true, "u128": true,
	"bool": true, "byte": true, "char": true,
	"f32": true, "f64": true,
	"str": true, "ptr": true, "txt": true,
	"arr": true, "vec": true, "option": true,
	"any": true, "err": true, "nil": true,
}

// isModulePrefixBuiltinType returns true for built-in / non-user type names
// that must never be prefixed with a module short name.
func isModulePrefixBuiltinType(name string) bool {
	if modulePrefixBuiltinTypes[name] {
		return true
	}
	// Special prefixes that are definitely not user-defined struct types
	if strings.HasPrefix(name, "fn(") ||
		strings.HasPrefix(name, "hashmap-") ||
		strings.HasPrefix(name, "map[") ||
		strings.HasPrefix(name, "[") ||
		strings.HasPrefix(name, "?") ||
		strings.HasPrefix(name, "*") {
		return true
	}
	// Already prefixed (contains ".")
	if strings.Contains(name, ".") {
		return true
	}
	return false
}

// modulePrefixKeepsBareMethodName 判斷「接收者型別為 name 的方法」是否必須
// 保持裸名（不加模組前綴）。
//
// 這個判定只對**語言內建型別**成立：MIR 以基礎型別名註冊它們的接收者
// （`str` / `[]T` / `[N]T` / 標量 …），呼叫端的 callee 也是裸名，所以定義側
// 一旦被改成 `str.str.copy` 就與呼叫端錯開。
//
// 兩個反例**不能**跟著跳過，因為呼叫端用的是「模組前綴後的名字」：
//   - `hashmap-*`：本模組定義的泛型 struct 模板。Phase 2 會把
//     `hashmap-str-tmpl` 改名為 `map.hashmap-str-tmpl`，單態化再據此生成
//     `hashmap-str-i64.*`；方法名若保持裸名，模板方法一個都收集不到，
//     所有 map 呼叫變成 "unknown callee hashmap-str-i64.init"。
//   - `err`：本模組定義的普通 struct（std/err.no）。Phase 2 改名為
//     `err.err`，MIR 解析接收者得到 `err.err`，callee 就是 `err.err.msg`；
//     方法名若保持 `err.msg`，所有 `.msg()` / `.code()` 呼叫全部找不到。
//
// 換言之：只有「Phase 2 不該改名、或改了名也不影響呼叫端」的型別才能跳過。
func modulePrefixKeepsBareMethodName(name string) bool {
	if strings.HasPrefix(name, "hashmap-") || name == "err" {
		return false
	}
	return isModulePrefixBuiltinType(name)
}

// getTypeDefName returns the bare name of a type-definition statement, or "".
func getTypeDefName(stmt parser.Statement) string {
	switch s := stmt.(type) {
	case *parser.StructDefinition:
		return s.Name
	case *parser.InterfaceDefinition:
		return s.Name
	case *parser.TypeAlias:
		return s.Name
	case *parser.EnumDefinition:
		return s.Name
	case *parser.TaggedEnumDefinition:
		return s.Name
	}
	return ""
}

// renameTypeDef changes the name of a type-definition statement.
func renameTypeDef(stmt parser.Statement, newName string) {
	switch s := stmt.(type) {
	case *parser.StructDefinition:
		s.Name = newName
	case *parser.InterfaceDefinition:
		s.Name = newName
	case *parser.TypeAlias:
		s.Name = newName
	case *parser.EnumDefinition:
		s.Name = newName
	case *parser.TaggedEnumDefinition:
		s.Name = newName
	}
}

// prefixModuleStatements renames type definitions and method names in a
// module's statements so they carry the module short-name prefix
// (e.g. `result` → `sql.result`, `result.exec` → `sql.result.exec`).
//
// typeOwner 以 "module.name" 為 key 記錄所有模組的所有型別定義，
// value 為 bareName（如 "client"）。這樣即使多個模組定義同名結構體
// （如 net.client 與 ws.client），也不會互相覆蓋。
func prefixModuleStatements(stmts []parser.Statement, moduleShortName string, typeOwner map[string]string) {
	if moduleShortName == "" {
		return
	}

	// --- Phase 1: collect this module's bare type names ---
	moduleTypes := make(map[string]bool)
	for _, stmt := range stmts {
		// `#{buildin}` 佈局聲明（`str` / `vec` / `txt` / `arr`）不屬於「本模組
		// 定義的型別」：它只是編譯器內建佈局的欄位型別來源 / 佈局說明，
		// 語義實體在 MIR 手寫描述符裡（LSP 的 hover / F12 走
		// parser.BuiltinTypes()，與這份聲明無關）。
		//
		// 一旦收進 moduleTypes，後面三個階段會連鎖出錯：
		//   Phase 2 生成影子結構體 `txt.txt`
		//   Phase 3 把方法名改成 `txt.txt.to-str`（呼叫端仍是 `txt.to-str`）
		//   Phase 4 把型別引用改成 `%txt_txt`
		// 症狀就是 `unknown callee txt.to-str` 與
		// `unsupported receiver type %txt_txt`。
		//
		// 這裡只跳過「內建佈局名 + 帶註解」的組合：使用者自己寫的 `struct str`
		// 仍照常加前綴（並由 checker 的 ValidateBuiltinStructDecls 報錯）。
		if sd, ok := stmt.(*parser.StructDefinition); ok &&
			sd.Builtin && parser.IsBuiltinLayoutStructName(sd.Name) {
			continue
		}
		if name := getTypeDefName(stmt); name != "" && !strings.Contains(name, ".") {
			moduleTypes[name] = true
		}
	}

	// --- Phase 2: rename type definitions & register in typeOwner ---
	// key = "module.name"，value = bareName。
	// 同名結構體各自有獨立條目（如 "net.client" 和 "ws.client"），不會覆蓋。
	for _, stmt := range stmts {
		name := getTypeDefName(stmt)
		if name == "" || !moduleTypes[name] {
			continue
		}
		newName := moduleShortName + "." + name
		renameTypeDef(stmt, newName)
		typeOwner[newName] = name
	}

	// --- Phase 3: rename method definitions defined in THIS module ---
	// 同模組方法定義（Type.method → module.Type.method）在此直接重命名，
	// 不依賴後續 prefixMethodNames 的全局 typeOwner 查找。這樣即使多個模組
	// 定義同名結構體，各自的方法也能正確攜帶本模組前綴。
	// 跨模組方法定義（接收者類型在 A 模組，方法定義在 B 模組）仍由
	// prefixMethodNames 處理。
	for _, stmt := range stmts {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok {
			continue
		}
		dotIdx := strings.Index(fd.Name, ".")
		if dotIdx <= 0 {
			continue
		}
		typePrefix := fd.Name[:dotIdx]
		if strings.Contains(typePrefix, ".") {
			continue
		}
		// 內建型別（str / vec / txt / 各標量）的方法，前綴是**基礎型別**，
		// 不是本模組定義的 struct。
		//
		// 那份 `#{buildin} str { len u32; cap u32; data []byte }` 佈局聲明已由
		// Phase 1 擋在 moduleTypes 之外（既不改名，也不登記 typeOwner），所以
		// 正常情況下 moduleTypes[typePrefix] 本來就是 false。這裡的白名單判定
		// 是**縱深防禦**：即使日後有人重新把佈局聲明收進 moduleTypes，方法名
		// 也不能被加上前綴。
		//
		// 若不跳過，定義名被改成 `str.str.copy`、self 型別被改成 `str.str`，
		// 而呼叫端 `s.copy()` 仍是 `str.copy`（prefixTypeName 對內建名短路），
		// 兩端簽名就此錯開：MIR 收到 `load %str_str` + `call %str-long
		// @str_clone(%str-long …)` 這種型別不符的 IR，opt-verify 直接拒收
		// （'%lv' defined with type '%str_str' but expected '%str-long'）。
		// 症狀是整個編譯失敗；而字串插值 `'{k}'` 必經 fmt-apply-spec →
		// s.copy()，所以一個 i64 插值就能炸掉構建。
		//
		// 注意這裡**不能**直接用 isModulePrefixBuiltinType：它的前綴啟發式
		// 也會命中 `hashmap-*` 模板，而 `err` 也登記在內建集合裡 —— 兩者都是
		// 本模組定義的 struct，跳過就會與呼叫端錯開。判定集中在
		// modulePrefixKeepsBareMethodName（見該函數註釋的完整推導）。
		if modulePrefixKeepsBareMethodName(typePrefix) {
			continue
		}
		if moduleTypes[typePrefix] {
			fd.Name = moduleShortName + "." + fd.Name
			// 同步改寫 self 參數型別：parser 為方法合成的 self 參數型別是
			// 裸名（如 "client"）。若多個模組定義了同名結構體（如 client.no
			// 與 ws.no 都定義 client），合併後 rewriteTypeRefs 因 bare name
			// 歧義而拒絕改寫，導致 selfType 與重命名後的 struct key
			// （"client.client"）不匹配，self 方法解析全部失敗
			// （IR 中出現未定義的 @self.field.method void call）。
			// 在模組內部改寫則無歧義：接收者型別必屬本模組。
			if len(fd.Results) > 0 && fd.Results[0].Name == "self" {
				if nt, ok := fd.Results[0].Type.(*parser.NamedType); ok && nt.Value == typePrefix {
					nt.Value = moduleShortName + "." + typePrefix
				}
			}
		}
	}

	// --- Phase 4: rewrite bare type references WITHIN this module ---
	// 模組內對本模組型別的裸名引用（函數參數/結果型別如 `?client`、區域變數
	// 宣告、struct literal、欄位型別等）在此用「僅含本模組型別」的局部
	// typeOwner 改寫。不能留給合併後的全局 rewriteTypeRefs：多個模組定義
	// 同名結構體時（如 client.no 與 ws.no 都定義 client、net 與 tls 都定義
	// conn），全局改寫因 bare name 歧義而放棄，留下未改寫的裸型別引用，
	// codegen 產生未定義的 `%client` 等型別（Cannot allocate unsized type）。
	// 模組內部引用本模組型別永無歧義，可安全改寫；跨模組引用依語言規範
	// 必須顯式帶 module 前綴（ValidateCrossModuleTypeRefs 強制），不受影響。
	localOwner := make(map[string]string, len(moduleTypes))
	for name := range moduleTypes {
		localOwner[moduleShortName+"."+name] = name
	}
	rewriteTypeRefs(stmts, localOwner)

	// Note: cross-module method renaming (method defined in B but receiver
	// struct in A) is handled by prefixMethodNames() after ALL modules merged.
}

// prefixMethodNames renames method function names across the merged program
// using the fully-built typeOwner registry.  This handles the case where a
// method is defined in module B but its receiver struct is defined in module A
// (e.g. reader.fill defined in bufio.no, but reader defined in io.no).
//
// Must be called AFTER all modules have been merged and typeOwner is complete.
//
// typeOwner 的 key 為 "module.name"，value 為 bareName。對於跨模組方法定義
// （接收者型別為 bare name），遍歷 typeOwner 查找 value 匹配的條目：
//   - 恰好一個匹配 → 用 "module.name" 作為前綴
//   - 多個匹配（同名結構體跨模組）→ 有歧義，保持原樣要求用戶顯式指定
//   - 零個匹配 → 不處理
//
// localTypes 為主程序（非模組）自行定義的型別裸名集合。主程序型別優先：
// 若接收者型別在主程序已定義，該方法屬於主程序而非任何模組，不得加模組
// 前綴。否則主程序 struct 與 std 模組同名時（如使用者自定義 `tree-set`
// 與 std/collection/tree-set），方法定義會被改成 `tree-set.tree-set.m`，
// 而呼叫點解析為 `tree-set.m`，產生 "use of undefined value" 的無效 IR。
func prefixMethodNames(stmts []parser.Statement, typeOwner map[string]string, localTypes map[string]bool) {
	if len(typeOwner) == 0 {
		return
	}
	for _, stmt := range stmts {
		fd, ok := stmt.(*parser.FunctionDefinition)
		if !ok {
			continue
		}
		dotIdx := strings.Index(fd.Name, ".")
		if dotIdx <= 0 {
			continue
		}
		typePrefix := fd.Name[:dotIdx]
		// Skip if the type prefix already contains a dot (already prefixed)
		if strings.Contains(typePrefix, ".") {
			continue
		}
		// 內建型別的接收者不是模組型別：`str.copy` 的 `str` 是基礎型別，
		// 不是 std/str.no 那份 `#{buildin} str { … }` 佈局聲明（它已被
		// Phase 2 改名成 `str.str`）。這裡若按 typeOwner 反查，value 為
		// "str" 的鍵只有 "str.str"，方法名會被再改一次成 `str.str.copy`，
		// 與呼叫端不一致（見 prefixModuleStatements Phase 3 的長註釋）。
		// 同理，`hashmap-*` 模板與 `err` 都是本模組定義的 struct（不是
		// 內建型別）：必須與 Phase 3 用同一個判定，否則方法名與 struct 名
		// 對不上（詳見 modulePrefixKeepsBareMethodName 註釋）。
		if modulePrefixKeepsBareMethodName(typePrefix) {
			continue
		}
		// 主程序本地型別優先：接收者型別由主程序定義時，方法歸主程序所有，
		// 不加任何模組前綴（見函數註釋的同名衝突說明）。
		if localTypes[typePrefix] {
			continue
		}
		// Skip if the name is ALREADY module-prefixed: the first two segments
		// form a "module.type" key registered in typeOwner. Without this guard,
		// a module whose type name equals the module short name (e.g. module
		// `tar` defining struct `tar`) gets double-prefixed: Phase 3 renames
		// `tar.entry` → `tar.tar.entry`, then this pass would see typePrefix
		// "tar" (== bare name of "tar.tar") and rename it AGAIN to
		// `tar.tar.tar.tar.entry`, breaking all method lookups (self method
		// calls degrade to unresolved `@self.xxx` void calls with empty
		// return slots → invalid LLVM IR `store i64 ,`).
		if rest := fd.Name[dotIdx+1:]; rest != "" {
			if secondDot := strings.Index(rest, "."); secondDot > 0 {
				twoSeg := fd.Name[:dotIdx+1+secondDot]
				if _, alreadyPrefixed := typeOwner[twoSeg]; alreadyPrefixed {
					continue
				}
			}
		}
		// 遍歷 typeOwner 查找 value == typePrefix 的所有 "module.name" 鍵
		match := ""
		count := 0
		for k, v := range typeOwner {
			if v == typePrefix {
				match = k
				count++
			}
		}
		if count == 1 {
			// 恰好一個模組定義該型別：用 "module.name" 取代裸型別前綴，
			// 而不是附加到整個 "type.method" 名稱上。
			fd.Name = match + "." + fd.Name[dotIdx+1:]
		}
		// count == 0：無定義，不處理
		// count > 1：同名結構體跨模組，bare name 有歧義，保持原樣
	}
}

// cExternNames is the set of C library function names declared as LLVM
// `declare` in decl.go's writeDeclarations(). These names occupy the global
// LLVM symbol table; if a Nolang module-level function has the same bare name,
// LLVM IR will have both `declare ... @name` and `define ... @name`, causing
// "invalid redefinition" errors.
//
// We treat these as if they were main-program functions (owner = "") for
// collision purposes: any module function whose bare name appears in this set
// gets a module prefix (e.g. `connect` → `ws.connect`), while the C extern
// declaration keeps its bare name.
var cExternNames = map[string]bool{
	// POSIX socket / network
	"socket": true, "setsockopt": true, "bind": true, "listen": true,
	"accept": true, "connect": true, "send": true, "recv": true,
	"sendto": true, "recvfrom": true, "inet_pton": true,
	"getaddrinfo": true, "freeaddrinfo": true,
	"WSAStartup": true, "WSACleanup": true,
	// memory / string
	"malloc": true, "free": true, "realloc": true,
	// env / process
	"getenv": true, "setenv": true, "exit": true, "getpid": true,
	"gethostname": true, "system": true,
	"fork": true, "execlp": true, "pipe": true, "waitpid": true,
	"dup2": true, "kill": true, "getppid": true,
	// file / directory
	"open": true, "read": true, "write": true, "close": true,
	"fopen": true, "fgets": true, "fclose": true,
	"getcwd": true, "chdir": true,
	"mkdir": true, "chmod": true, "chown": true,
	"getuid": true, "getgid": true, "geteuid": true, "getegid": true,
	"getgroups": true, "unlink": true, "rename": true,
	"stat": true, "lstat": true,
	"symlink": true, "link": true,
	"opendir": true, "readdir": true, "closedir": true,
	"rmdir": true, "mknod": true, "truncate": true,
	"sync": true, "utimes": true, "utimensat": true,
	"realpath": true, "readlink": true,
	"mkstemp": true, "mkdtemp": true, "mkfifo": true,
	"flock": true, "setsid": true,
	"setpriority": true, "getpriority": true,
	"getlogin": true, "gethostid": true,
	"getdomainname": true, "syslog": true,
	"uname": true, "sysconf": true, "ttyname": true, "signal": true,
	"sysctlbyname": true,
	// time
	"gettimeofday": true, "usleep": true, "nanosleep": true,
	"clock_gettime": true,
	// errno
	"__error": true, "_errno": true, "__errno_location": true,
	// Windows variants
	"_getcwd": true, "_chdir": true, "_mkdir": true, "_chmod": true,
	"_unlink": true, "_stat64": true, "_open": true,
	"_read": true, "_write": true, "_close": true,
	"_dup2": true, "_execlp": true, "_pipe": true, "_cwait": true,
	"FindFirstFileA": true, "FindNextFileA": true, "FindClose": true,
	// misc
	"sincos": true,
}

// isQualifyExemptUse 判斷這個導入是否沿用既有命名規則，不參與「整模組導入
// 強制 module.fn」：std 由 checker 的 stdFuncModule 管，js / npm 走 JS 後端。
func isQualifyExemptUse(path string) bool {
	return path == "std" || strings.HasPrefix(path, "std/") ||
		strings.HasPrefix(path, "js/") || strings.HasPrefix(path, "npm/")
}

// prefixWholeModuleFunctions 把「整模組導入」帶進來的頂層自由函式從裸名
// `fn` 改名為 `module.fn`，並把該模組自己對這些函式的裸名呼叫一併改寫。
// 函式級導入（`# path.fn`）與 std 模組保持裸名，主程序永不改名。
//
// 這讓語言規則真正生效：整模組導入綁定的是模組名，跨模組裸呼叫不再解析；
// `module.fn(...)` 仍由 ResolveModuleCalls 憑回傳的 prefixedFns 改寫到同一
// 帶點識別字，與 prefixCollidingFunctions 的結果共用一條通道。
func prefixWholeModuleFunctions(merged *parser.Program, qualify map[string]bool) map[string]bool {
	if len(qualify) == 0 {
		return nil
	}
	type fnDef struct {
		stmt  parser.Statement
		bare  string
		owner string
	}
	var defs []fnDef
	for _, stmt := range merged.Statements {
		owner := merged.Sem.ModuleOwnerOf(stmt)
		if owner == "" || !qualify[owner] {
			continue
		}
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			if s.IsMethodDef || strings.Contains(s.Name, ".") {
				continue
			}
			defs = append(defs, fnDef{stmt, s.Name, owner})
		case *parser.LetStatement:
			if s.Name == nil || strings.Contains(s.Name.Value, ".") {
				continue
			}
			if _, isFn := s.Value.(*parser.FunctionLiteral); !isFn {
				continue
			}
			defs = append(defs, fnDef{stmt, s.Name.Value, owner})
		}
	}
	if len(defs) == 0 {
		return nil
	}
	prefixed := make(map[string]bool, len(defs))
	renameByModule := make(map[string]map[string]string)
	for _, d := range defs {
		full := d.owner + "." + d.bare
		switch s := d.stmt.(type) {
		case *parser.FunctionDefinition:
			s.Name = full
		case *parser.LetStatement:
			s.Name.Value = full
		}
		prefixed[full] = true
		if renameByModule[d.owner] == nil {
			renameByModule[d.owner] = make(map[string]string)
		}
		renameByModule[d.owner][d.bare] = full
	}
	// 模組內對自己函式的裸呼叫合法，改寫成 module.fn，與定義端對齊。
	for _, stmt := range merged.Statements {
		owner := merged.Sem.ModuleOwnerOf(stmt)
		if owner == "" {
			continue
		}
		rename := renameByModule[owner]
		if len(rename) == 0 {
			continue
		}
		renameBareFnRefsInStmt(stmt, rename)
	}
	return prefixed
}

// prefixCollidingFunctions renames module-level top-level functions whose
// bare name collides with another module's (or the main program's) top-level
// function, giving them a module prefix: `connect` → `proxy.connect`.
//
// 背景：f9eede0 將標準庫頂層函數改為短名（http2-connect → connect），多個
// 模組合併到同一命名空間後產生大量同名函數（connect×4、get×5、dial×4…），
// resolveModuleCalls 將 `proxy.connect()` 改寫為裸名 `connect()` 後，codegen
// 按名查找會解析到錯誤的定義（如 http2 的 connect），生成型別錯誤的 IR。
//
// 此外，C extern 函數（decl.go 中的 declare @connect 等）也佔用 LLVM 全局
// 符號表。若模組函數與 C extern 同名，LLVM IR 會同時有 declare 和 define，
// 引發 "invalid redefinition" 錯誤。cExternNames 記錄所有 C extern 名稱，
// 視同主程序函數參與衝突計數，使衝突的模組函數被改名為 module.fn。
//
// 設計原則（與型別的 typeOwner 機制對稱，但只處理衝突名）：
//   - 唯一的裸名保持不變 —— codegen 內部按裸名合成大量 std 呼叫
//     （@fmt-int、@fmt-str 等），全量加前綴會破壞這些內建通道。
//   - 主程序函數永不改名（ModuleOwner 無記錄 → owner 為空），只有模組側的
//     衝突定義改為 module.fn。主程序與模組同名時，模組側讓位。
//   - C extern 名稱也視同主程序佔位（owner = ""），模組側讓位。
//   - 改名後的呼叫方式與方法一致：扁平帶點 Identifier（"proxy.connect"），
//     codegen 原生支援帶點函數名。
//
// ModuleOwner 欄位記錄 merged 中每條模組語句的來源模組短名。
// 返回值 prefixedFns 的 key 為 "module.fn"，供 resolveModuleCalls 將
// `module.fn()` DotExpression 呼叫改寫為扁平帶點 Identifier（而非裸名）。
//
// 必須在 prefixMethodNames 之後執行：若先把 `join` 改為 `path.join`，
// prefixMethodNames 會把它誤認成 struct `path` 的方法再改成 `path.path.join`。
func prefixCollidingFunctions(merged *parser.Program) map[string]bool {
	// --- Pass 1: count bare top-level function names (module + main) ---
	type fnDef struct {
		stmt  parser.Statement
		name  string
		owner string // "" = main program
	}
	var defs []fnDef
	counts := make(map[string]int)
	// C extern 名稱視同主程序佔位：模組函數與 C extern 同名時衝突計數 > 1，
	// 模組側被改名為 module.fn，C extern 的 declare 保持裸名不動。
	for name := range cExternNames {
		counts[name]++
	}
	// A registered builtin occupies the Nolang bare-method-name space in exactly
	// the same way a C extern occupies the global LLVM symbol table. MIR dispatch
	// (codegen emitCall) only routes a bare callee to its builtin when NO module
	// function of that bare name is registered (KnownFuncs[callee]). The fs
	// open-file / read / write / close #{buildin} stubs are dropped from the
	// merged program before this pass, so a same-named free function living in a
	// DIFFERENT module (log.open-file) is the only "open-file" definition left:
	// counts==1, it keeps its bare name, registers as bare "open-file", and then
	// silently shadows the builtin — fs.open's internal `open-file(...)` binds to
	// log's ?bool function (wrong fd), leaking every fs write to stdout. Treating
	// bare builtin method names as main-program occupants (owner=="" already skips
	// renaming them) forces such collisions to be prefixed, keeping the builtin
	// path reachable. Qualified method names ("str.eq") are skipped — they never
	// appear as a bare callee and cannot shadow a global builtin.
	for i := range builtin.BuiltinMethodList {
		name := builtin.BuiltinMethodList[i].MethodName
		if name == "" || strings.Contains(name, ".") {
			continue
		}
		counts[name]++
	}
	for _, stmt := range merged.Statements {
		switch s := stmt.(type) {
		case *parser.FunctionDefinition:
			if s.IsMethodDef || strings.Contains(s.Name, ".") {
				continue
			}
			defs = append(defs, fnDef{stmt, s.Name, merged.Sem.ModuleOwnerOf(stmt)})
			counts[s.Name]++
		case *parser.LetStatement:
			if s.Name == nil || strings.Contains(s.Name.Value, ".") {
				continue
			}
			if _, isFn := s.Value.(*parser.FunctionLiteral); !isFn {
				continue
			}
			defs = append(defs, fnDef{stmt, s.Name.Value, merged.Sem.ModuleOwnerOf(stmt)})
			counts[s.Name.Value]++
		}
	}

	// --- Pass 2: rename colliding module-owned definitions ---
	prefixedFns := make(map[string]bool)
	renameByModule := make(map[string]map[string]string) // module → bare → full
	for _, d := range defs {
		if counts[d.name] <= 1 || d.owner == "" {
			continue
		}
		full := d.owner + "." + d.name
		switch s := d.stmt.(type) {
		case *parser.FunctionDefinition:
			s.Name = full
		case *parser.LetStatement:
			s.Name.Value = full
		}
		prefixedFns[full] = true
		if renameByModule[d.owner] == nil {
			renameByModule[d.owner] = make(map[string]string)
		}
		renameByModule[d.owner][d.name] = full
	}
	if len(prefixedFns) == 0 {
		return prefixedFns
	}

	// --- Pass 3: rewrite in-module bare call sites ---
	// 模組 M 內部對本模組被改名函數的裸名呼叫 `connect(...)` 改寫為
	// `M.connect(...)`（扁平帶點 Identifier）。模組內裸呼叫必屬本模組
	// （跨模組呼叫依語言規範必須帶模組前綴），無歧義。
	for _, stmt := range merged.Statements {
		owner := merged.Sem.ModuleOwnerOf(stmt)
		if owner == "" {
			continue
		}
		rename := renameByModule[owner]
		if len(rename) == 0 {
			continue
		}
		renameBareFnRefsInStmt(stmt, rename)
	}
	return prefixedFns
}

// renameBareFnRefsInStmt rewrites bare function-call references
// (`fn(...)` where fn ∈ rename) to the module-prefixed flat identifier.
func renameBareFnRefsInStmt(stmt parser.Statement, rename map[string]string) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				renameBareFnRefsInStmt(bs, rename)
			}
		}
	case *parser.LetStatement:
		if s.Value != nil {
			renameBareFnRefsInExpr(s.Value, rename)
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			renameBareFnRefsInExpr(s.Value, rename)
		}
		for _, tgt := range s.Targets {
			renameBareFnRefsInExpr(tgt, rename)
		}
	case *parser.UnwrapAssignStatement:
		// `x ?= fn(...)` / `a[i] ?= fn(...)` 也要改寫被呼叫的裸名函式。
		// 漏掉這一枝會讓模組內同名衝突時定義被改成 `module.fn`、
		// 呼叫點卻留著裸名，最後在 MIR 才報 unknown callee。
		// Name 是指派目標變數，不是函式參考，不改。
		if s.Target != nil {
			renameBareFnRefsInExpr(s.Target, rename)
		}
		if s.Value != nil {
			renameBareFnRefsInExpr(s.Value, rename)
		}
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			renameBareFnRefsInExpr(s.Expression, rename)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			renameBareFnRefsInStmt(s.Init, rename)
		}
		if s.Condition != nil {
			renameBareFnRefsInExpr(s.Condition, rename)
		}
		if s.Update != nil {
			renameBareFnRefsInStmt(s.Update, rename)
		}
		if s.IterRange != nil {
			if s.IterRange.Range != nil {
				renameBareFnRefsInExpr(s.IterRange.Range, rename)
			}
			if s.IterRange.RangeExpr != nil {
				renameBareFnRefsInExpr(s.IterRange.RangeExpr, rename)
			}
			for _, src := range s.IterRange.ChanSources {
				renameBareFnRefsInExpr(src, rename)
			}
		}
		if s.CountExpr != nil {
			renameBareFnRefsInExpr(s.CountExpr, rename)
		}
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				renameBareFnRefsInStmt(bs, rename)
			}
		}
	case *parser.BlockStatement:
		for _, bs := range s.Statements {
			renameBareFnRefsInStmt(bs, rename)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			renameBareFnRefsInExpr(s.ReturnValue, rename)
		}
	}
}

func renameBareFnRefsInExpr(expr parser.Expression, rename map[string]string) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.CallExpression:
		// 只改寫呼叫位置的裸名 Identifier；一般值位置的函數引用
		// （函數作為值傳遞）不改寫，避免誤傷同名局部變數。
		if ident, ok := e.Function.(*parser.Identifier); ok {
			if full, hit := rename[ident.Value]; hit {
				ident.Value = full
				ident.Token.Literal = full
			}
		} else {
			renameBareFnRefsInExpr(e.Function, rename)
		}
		for _, arg := range e.Arguments {
			renameBareFnRefsInExpr(arg, rename)
		}
	case *parser.PrefixExpression:
		renameBareFnRefsInExpr(e.Right, rename)
	case *parser.InfixExpression:
		renameBareFnRefsInExpr(e.Left, rename)
		renameBareFnRefsInExpr(e.Right, rename)
	case *parser.ConditionalExpression:
		renameBareFnRefsInExpr(e.Condition, rename)
		renameBareFnRefsInExpr(e.Consequence, rename)
		renameBareFnRefsInExpr(e.Alternative, rename)
	case *parser.GroupedExpression:
		renameBareFnRefsInExpr(e.Expression, rename)
	case *parser.DotExpression:
		renameBareFnRefsInExpr(e.Receiver, rename)
	case *parser.IndexExpression:
		renameBareFnRefsInExpr(e.Left, rename)
		renameBareFnRefsInExpr(e.Index, rename)
	case *parser.SliceExpression:
		renameBareFnRefsInExpr(e.Left, rename)
		if e.Range.Start != nil {
			renameBareFnRefsInExpr(e.Range.Start, rename)
		}
		if e.Range.End != nil {
			renameBareFnRefsInExpr(e.Range.End, rename)
		}
	case *parser.AssignExpression:
		renameBareFnRefsInExpr(e.Left, rename)
		renameBareFnRefsInExpr(e.Value, rename)
	case *parser.RangeExpression:
		renameBareFnRefsInExpr(e.Start, rename)
		renameBareFnRefsInExpr(e.End, rename)
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body，不校 Matched（與降糖 IfExpression 不校
		// MatchedExpr 一致）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				renameBareFnRefsInExpr(arm.Condition, rename)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					renameBareFnRefsInExpr(vp, rename)
				}
			}
			if arm.Body != nil {
				for _, bs := range arm.Body.Statements {
					renameBareFnRefsInStmt(bs, rename)
				}
			}
		}
	case *parser.IfExpression:
		renameBareFnRefsInExpr(e.Condition, rename)
		if e.Consequence != nil {
			for _, bs := range e.Consequence.Statements {
				renameBareFnRefsInStmt(bs, rename)
			}
		}
		if e.Alternative != nil {
			for _, bs := range e.Alternative.Statements {
				renameBareFnRefsInStmt(bs, rename)
			}
		}
	case *parser.FunctionLiteral:
		if e.Body != nil {
			for _, bs := range e.Body.Statements {
				renameBareFnRefsInStmt(bs, rename)
			}
		}
	case *parser.StructLiteral:
		for _, f := range e.Fields {
			if f.Value != nil {
				renameBareFnRefsInExpr(f.Value, rename)
			}
		}
	case *parser.CastExpression:
		renameBareFnRefsInExpr(e.Expr, rename)
	case *parser.MapLiteral:
		for _, pair := range e.Pairs {
			renameBareFnRefsInExpr(pair.Key, rename)
			renameBareFnRefsInExpr(pair.Value, rename)
		}
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			renameBareFnRefsInExpr(elem, rename)
		}
	}
}

// rewriteTypeRefs walks every statement in *stmts* and rewrites type
// references so that bare names registered in typeOwner are replaced by
// `module.name`.  This covers:
//   - NamedType.Value inside parameter / field / result / alias types
//   - StructLiteral.Type (string)
//   - StructDefinition.Implements and InterfaceDefinition.Implements ([]string)
//   - FunctionDefinition body statements (let declarations, cast expressions, …)
func rewriteTypeRefs(stmts []parser.Statement, typeOwner map[string]string) {
	if len(typeOwner) == 0 {
		return
	}
	for _, stmt := range stmts {
		rewriteTypeRefsInStmt(stmt, typeOwner)
	}
}

// excludeLocalTypes 從 typeOwner 中剔除 localTypes 佔用的裸名，返回可安全用於
// 主程序型別引用改寫的表。主程序自定義型別與模組同名時（如自定義 tree-set 與
// std/collection/tree-set），主程序中的裸名引用必須保持指向本地定義，否則會被
// 改寫成模組型別，令方法呼叫解析到模組前綴名而定義端仍是裸名，產生
// "use of undefined value" 的無效 IR。
func excludeLocalTypes(typeOwner map[string]string, localTypes map[string]bool) map[string]string {
	if len(localTypes) == 0 {
		return typeOwner
	}
	out := make(map[string]string, len(typeOwner))
	for k, v := range typeOwner {
		if localTypes[v] {
			continue
		}
		out[k] = v
	}
	return out
}

// prefixTypeName returns the module-prefixed form of a type name, or the
// original string if the name is built-in or unknown.
//
// typeOwner 的 key 為 "module.name"，value 為 bareName。查找規則：
//   - name 已含 "."：視為已帶模組前綴，直接返回（typeOwner 中可能記錄也可能未記錄）
//   - name 為 bare name：遍歷 typeOwner 查找 value == name 的鍵
//   - 恰好一個匹配 → 返回 "module.name"
//   - 多個匹配（同名結構體跨模組）→ bare name 無法消歧，保持原樣
//   - 零個匹配 → 保持原樣
func prefixTypeName(name string, typeOwner map[string]string) string {
	if name == "" || isModulePrefixBuiltinType(name) {
		return name
	}
	// 已含 "."：已帶模組前綴，直接返回
	if strings.Contains(name, ".") {
		return name
	}
	// bare name：遍歷 typeOwner 查找 value == name 的鍵
	match := ""
	count := 0
	for k, v := range typeOwner {
		if v == name {
			match = k
			count++
		}
	}
	if count == 1 {
		return match
	}
	// count == 0：未知型別，保持原樣
	// count > 1：同名結構體跨模組，bare name 無法消歧，保持原樣
	return name
}

// ---------------------------------------------------------------------------
// Statement walker
// ---------------------------------------------------------------------------

func rewriteTypeRefsInStmt(stmt parser.Statement, typeOwner map[string]string) {
	if stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *parser.FunctionDefinition:
		rewriteTypeRefsInFuncSig(&s.FuncSignature, typeOwner)
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				rewriteTypeRefsInStmt(bs, typeOwner)
			}
		}
	case *parser.LetStatement:
		if s.Type != nil {
			rewriteTypeRef(s.Type, typeOwner)
		}
		if s.Value != nil {
			rewriteTypeRefsInExpr(s.Value, typeOwner)
		}
	case *parser.MultiAssignStatement:
		if s.Value != nil {
			rewriteTypeRefsInExpr(s.Value, typeOwner)
		}
		// Target types (if any Type annotations) — MultiAssign targets are expressions
		for _, tgt := range s.Targets {
			rewriteTypeRefsInExpr(tgt, typeOwner)
		}
	case *parser.ExpressionStatement:
		if s.Expression != nil {
			rewriteTypeRefsInExpr(s.Expression, typeOwner)
		}
	case *parser.ForStatement:
		if s.Init != nil {
			rewriteTypeRefsInStmt(s.Init, typeOwner)
		}
		if s.Condition != nil {
			rewriteTypeRefsInExpr(s.Condition, typeOwner)
		}
		if s.Update != nil {
			rewriteTypeRefsInStmt(s.Update, typeOwner)
		}
		if s.IterRange != nil {
			if s.IterRange.Range != nil {
				rewriteTypeRefsInExpr(s.IterRange.Range, typeOwner)
			}
			if s.IterRange.RangeExpr != nil {
				rewriteTypeRefsInExpr(s.IterRange.RangeExpr, typeOwner)
			}
			for _, src := range s.IterRange.ChanSources {
				rewriteTypeRefsInExpr(src, typeOwner)
			}
		}
		if s.CountExpr != nil {
			rewriteTypeRefsInExpr(s.CountExpr, typeOwner)
		}
		if s.Body != nil {
			for _, bs := range s.Body.Statements {
				rewriteTypeRefsInStmt(bs, typeOwner)
			}
		}
	case *parser.BlockStatement:
		for _, bs := range s.Statements {
			rewriteTypeRefsInStmt(bs, typeOwner)
		}
	case *parser.ReturnStatement:
		if s.ReturnValue != nil {
			rewriteTypeRefsInExpr(s.ReturnValue, typeOwner)
		}
	case *parser.BreakStatement:
		// no type refs
	case *parser.ContinueStatement:
		// no type refs
	case *parser.ExternStatement:
		// Extern parameters/results may reference struct types
		for _, p := range s.Parameters {
			if p.Type != nil {
				rewriteTypeRef(p.Type, typeOwner)
			}
		}
		for _, r := range s.Results {
			if r.Type != nil {
				rewriteTypeRef(r.Type, typeOwner)
			}
		}
	}

	// Handle type-definition statements (struct / interface / alias / enum / tagged-enum)
	rewriteTypeRefsInTypeDef(stmt, typeOwner)
}

// rewriteTypeRefsInTypeDef handles type-definition statements.
func rewriteTypeRefsInTypeDef(stmt parser.Statement, typeOwner map[string]string) {
	switch s := stmt.(type) {
	case *parser.StructDefinition:
		// Rewrite field types
		for _, f := range s.Fields {
			if f.Type != nil {
				rewriteTypeRef(f.Type, typeOwner)
			}
		}
		// Rewrite Implements list
		for i, impl := range s.Implements {
			s.Implements[i] = prefixTypeName(impl, typeOwner)
		}
	case *parser.InterfaceDefinition:
		// Rewrite method signatures
		for _, m := range s.Methods {
			for _, p := range m.Parameters {
				if p.Type != nil {
					rewriteTypeRef(p.Type, typeOwner)
				}
			}
			for _, r := range m.Results {
				if r.Type != nil {
					rewriteTypeRef(r.Type, typeOwner)
				}
			}
		}
		// Rewrite Implements list
		for i, impl := range s.Implements {
			s.Implements[i] = prefixTypeName(impl, typeOwner)
		}
	case *parser.TypeAlias:
		if s.Type != nil {
			rewriteTypeRef(s.Type, typeOwner)
		}
		if s.Union != nil {
			for _, t := range s.Union.Types {
				rewriteTypeRef(t, typeOwner)
			}
		}
	case *parser.TaggedEnumDefinition:
		for _, v := range s.Variants {
			if v.Type != nil {
				rewriteTypeRef(v.Type, typeOwner)
			}
		}
	}
}

// rewriteTypeRefsInFuncSig rewrites type references in a FuncSignature.
func rewriteTypeRefsInFuncSig(sig *parser.FuncSignature, typeOwner map[string]string) {
	for _, p := range sig.Parameters {
		if p.Type != nil {
			rewriteTypeRef(p.Type, typeOwner)
		}
	}
	for _, r := range sig.Results {
		if r.Type != nil {
			rewriteTypeRef(r.Type, typeOwner)
		}
	}
}

// ---------------------------------------------------------------------------
// Type node rewriter
// ---------------------------------------------------------------------------

func rewriteTypeRef(t parser.Type, typeOwner map[string]string) {
	if t == nil {
		return
	}
	switch ty := t.(type) {
	case *parser.NamedType:
		ty.Value = prefixTypeName(ty.Value, typeOwner)
	case *parser.ArrayType:
		rewriteTypeRef(ty.Elem, typeOwner)
	case *parser.SliceType:
		rewriteTypeRef(ty.Elem, typeOwner)
	case *parser.MapType:
		rewriteTypeRef(ty.Key, typeOwner)
		rewriteTypeRef(ty.Value, typeOwner)
	case *parser.NullableType:
		rewriteTypeRef(ty.Type, typeOwner)
	case *parser.ViewType:
		rewriteTypeRef(ty.Type, typeOwner)
	case *parser.PointerType:
		rewriteTypeRef(ty.Type, typeOwner)
	case *parser.UnionType:
		for _, ut := range ty.Types {
			rewriteTypeRef(ut, typeOwner)
		}
	case *parser.FunctionType:
		for _, p := range ty.Params {
			if p.Type != nil {
				rewriteTypeRef(p.Type, typeOwner)
			}
		}
		for _, r := range ty.Results {
			if r.Type != nil {
				rewriteTypeRef(r.Type, typeOwner)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Expression walker
// ---------------------------------------------------------------------------

func rewriteTypeRefsInExpr(expr parser.Expression, typeOwner map[string]string) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *parser.Identifier:
		// no type ref
	case *parser.IntegerLiteral:
	case *parser.FloatLiteral:
	case *parser.StringLiteral:
	case *parser.CharLiteral:
	case *parser.BooleanLiteral:
	case *parser.NilLiteral:
	case *parser.PrefixExpression:
		rewriteTypeRefsInExpr(e.Right, typeOwner)
	case *parser.InfixExpression:
		rewriteTypeRefsInExpr(e.Left, typeOwner)
		rewriteTypeRefsInExpr(e.Right, typeOwner)
	case *parser.ConditionalExpression:
		rewriteTypeRefsInExpr(e.Condition, typeOwner)
		rewriteTypeRefsInExpr(e.Consequence, typeOwner)
		rewriteTypeRefsInExpr(e.Alternative, typeOwner)
	case *parser.GroupedExpression:
		rewriteTypeRefsInExpr(e.Expression, typeOwner)
	case *parser.CallExpression:
		rewriteTypeRefsInExpr(e.Function, typeOwner)
		for _, arg := range e.Arguments {
			rewriteTypeRefsInExpr(arg, typeOwner)
		}
	case *parser.DotExpression:
		rewriteTypeRefsInExpr(e.Receiver, typeOwner)
	case *parser.IndexExpression:
		rewriteTypeRefsInExpr(e.Left, typeOwner)
		rewriteTypeRefsInExpr(e.Index, typeOwner)
	case *parser.SliceExpression:
		rewriteTypeRefsInExpr(e.Left, typeOwner)
		if e.Range.Start != nil {
			rewriteTypeRefsInExpr(e.Range.Start, typeOwner)
		}
		if e.Range.End != nil {
			rewriteTypeRefsInExpr(e.Range.End, typeOwner)
		}
	case *parser.AssignExpression:
		rewriteTypeRefsInExpr(e.Left, typeOwner)
		rewriteTypeRefsInExpr(e.Value, typeOwner)
	case *parser.RangeExpression:
		rewriteTypeRefsInExpr(e.Start, typeOwner)
		rewriteTypeRefsInExpr(e.End, typeOwner)
	case *parser.SurfaceMatch:
		// S1：糖形態 match。對應 IfExpression 分支：只走各臂 Condition /
		// MultiValuePatterns / Body，不校 Matched（與降糖 IfExpression 不校
		// MatchedExpr 一致）。
		for i := range e.Arms {
			arm := &e.Arms[i]
			if arm.Condition != nil {
				rewriteTypeRefsInExpr(arm.Condition, typeOwner)
			}
			for _, vp := range arm.MultiValuePatterns {
				if vp != nil {
					rewriteTypeRefsInExpr(vp, typeOwner)
				}
			}
			if arm.Body != nil {
				for _, bs := range arm.Body.Statements {
					rewriteTypeRefsInStmt(bs, typeOwner)
				}
			}
		}
	case *parser.IfExpression:
		rewriteTypeRefsInExpr(e.Condition, typeOwner)
		if e.Consequence != nil {
			for _, bs := range e.Consequence.Statements {
				rewriteTypeRefsInStmt(bs, typeOwner)
			}
		}
		if e.Alternative != nil {
			for _, bs := range e.Alternative.Statements {
				rewriteTypeRefsInStmt(bs, typeOwner)
			}
		}
	case *parser.FunctionLiteral:
		rewriteTypeRefsInFuncSig(&e.FuncSignature, typeOwner)
		if e.Body != nil {
			for _, bs := range e.Body.Statements {
				rewriteTypeRefsInStmt(bs, typeOwner)
			}
		}
	case *parser.StructLiteral:
		// StructLiteral.Type is a string — rewrite it
		e.Type = prefixTypeName(e.Type, typeOwner)
		for _, f := range e.Fields {
			if f.Type != nil {
				rewriteTypeRef(f.Type, typeOwner)
			}
			if f.Value != nil {
				rewriteTypeRefsInExpr(f.Value, typeOwner)
			}
		}
	case *parser.CastExpression:
		rewriteTypeRefsInExpr(e.Expr, typeOwner)
		if e.Type != nil {
			rewriteTypeRef(e.Type, typeOwner)
		}
	case *parser.MapLiteral:
		if e.MapType != nil {
			rewriteTypeRef(e.MapType, typeOwner)
		}
		for _, pair := range e.Pairs {
			rewriteTypeRefsInExpr(pair.Key, typeOwner)
			rewriteTypeRefsInExpr(pair.Value, typeOwner)
		}
	case *parser.ArrayLiteral:
		for _, elem := range e.Elements {
			rewriteTypeRefsInExpr(elem, typeOwner)
		}
	}
}
