package build

// 「方法未宣告 `(self)` 卻修改接收者」必須在 build 路徑就攔下。
//
// 這條規則原本只在 `no vet`（RunAllLints 的 self-mutation 步）與 `no fmt`
// （fmtflow → SelfMutFormatErrors，報 0ik1j9cf）可見，`no build` 一路放行：
// MIR 把接收者當唯讀借用傳進來，寫入落在他人的槽位上，行為未定義卻靜默通過。
// checkSelfMutation 是 build / vet 共用的硬錯誤閘，這裡釘住它的判定與
// merged program（含 `#` 導入模組）上的覆蓋。

import (
	"strings"
	"testing"
)

// 寫欄位但未宣告 (self)：必須是硬錯誤。
func TestBuildRejectsSelfFieldWriteWithoutSelfDecl(t *testing.T) {
	prog := parseGlobalCase(t, `point {
    n i64
}

point.bump = (by i64) {
    .n = by
}

p = point{n: 0}
p.bump(3)
print(p.n.to-str())
`)
	err := checkSelfMutation(prog, "probe.no")
	if err == nil {
		t.Fatal("method writing a field on self without '(self)' was accepted by the build gate")
	}
	msg := err.Error()
	for _, want := range []string{"point.bump", "writes field '.n'", "(self)"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("diagnostic missing %q: %s", want, msg)
		}
	}
}

// 宣告了 (self)：同一個方法必須放行（否則合法程式碼會被誤攔）。
func TestBuildAcceptsSelfFieldWriteWithSelfDecl(t *testing.T) {
	prog := parseGlobalCase(t, `point {
    n i64
}

point.bump = (by i64) (self) {
    .n = by
}

p = point{n: 0}
p.bump(3)
print(p.n.to-str())
`)
	if err := checkSelfMutation(prog, "probe.no"); err != nil {
		t.Fatalf("legal mutable method rejected by the build gate: %v", err)
	}
}

// 只讀 self 的方法不受影響（本規則只管寫入）。
func TestBuildAcceptsReadOnlySelf(t *testing.T) {
	prog := parseGlobalCase(t, `point {
    n i64
}

point.get = () (v i64) {
    v = .n
}

p = point{n: 7}
print(p.get().to-str())
`)
	if err := checkSelfMutation(prog, "probe.no"); err != nil {
		t.Fatalf("read-only method rejected by the build gate: %v", err)
	}
}

// 在 self 上呼叫可變方法（傳遞性違規）同樣要攔。
func TestBuildRejectsMutableCallWithoutSelfDecl(t *testing.T) {
	prog := parseGlobalCase(t, `bag {
    items []i64
}

bag.add = (v i64) (self) {
    .items.push(v)
}

bag.add-twice = (v i64) {
    .add(v)
    .add(v)
}

b = bag{}
b.add-twice(1)
print(b.items.len().to-str())
`)
	err := checkSelfMutation(prog, "probe.no")
	if err == nil {
		t.Fatal("calling a mutable method on self without '(self)' was accepted by the build gate")
	}
	if !strings.Contains(err.Error(), "bag.add-twice") {
		t.Fatalf("diagnostic does not name the violating method: %v", err)
	}
}

// merged program 上的檢查必須覆蓋 `#` 導入模組：導入檔的方法體在合併後
// 才進 merged，且 SourceFile 由合併 pass 寫入，診斷要歸屬到模組檔。
func TestBuildRejectsSelfMutationInImportedModule(t *testing.T) {
	prog := parseGlobalCase(t, `b = box{n: 0}
b.set(5)
print(b.n.to-str())
`)
	mod := parseGlobalCase(t, `box {
    n i64
}

box.set = (v i64) {
    .n = v
}
`)
	for _, stmt := range mod.Statements {
		prog.Sem.SetSourceFileOf(stmt, "mylib/helper.no")
		prog.Sem.SetModuleOwnerOf(stmt, "mylib")
		prog.Statements = append(prog.Statements, stmt)
	}
	err := checkSelfMutation(prog, "main.no")
	if err == nil {
		t.Fatal("self mutation inside an imported module was not diagnosed")
	}
	msg := err.Error()
	if !strings.Contains(msg, "mylib/helper.no") {
		t.Fatalf("diagnostic is not attributed to the imported module file: %s", msg)
	}
	if !strings.Contains(msg, "box.set") {
		t.Fatalf("diagnostic does not name the imported module's method: %s", msg)
	}
}

// std 歸屬的診斷必須被過濾：std 有獨立閘門（`no vet src/std`），且其
// `#{overflow}` 註解在 merged 下查不到會產生假警報。這裡模擬「合併帶進來的
// std 函數體違規」，確認 build 不會因此變紅。
func TestBuildIgnoresStdAttributedSelfMutation(t *testing.T) {
	prog := parseGlobalCase(t, `print('hi')
`)
	mod := parseGlobalCase(t, `box {
    n i64
}

box.set = (v i64) {
    .n = v
}
`)
	for _, stmt := range mod.Statements {
		prog.Sem.SetSourceFileOf(stmt, "std/box.no")
		prog.Statements = append(prog.Statements, stmt)
	}
	if err := checkSelfMutation(prog, "main.no"); err != nil {
		t.Fatalf("std-attributed diagnostic leaked into the build gate: %v", err)
	}
}
