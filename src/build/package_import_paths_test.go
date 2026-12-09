package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStrictImportPaths_RejectsLocalPath 驗證 CLI 嚴格模式（SetEnforcePackageImports）
// 下，`#` 導入以 "/" 開頭時被硬拒絕，並給出改用包名的提示。
func TestStrictImportPaths_RejectsLocalPath(t *testing.T) {
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "workspace.noml"),
		[]byte("{ mod: '.' }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tmp, "main.no")
	src := "#/local-mod\n\nprint('x')\n"
	if err := os.WriteFile(mainPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	SetEnforcePackageImports(true)
	t.Cleanup(func() { SetEnforcePackageImports(false) })

	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	_, err := tr.Compile(src)
	if err == nil {
		t.Fatal("strict mode must reject a '/'-prefixed import")
	}
	if !strings.Contains(err.Error(), "no longer allowed") || !strings.Contains(err.Error(), "workspace.noml") {
		t.Fatalf("error must explain the package-name requirement: %v", err)
	}
}

// TestStrictExportPaths_RejectsLocalPath 驗證 CLI 嚴格模式下，`@` 導出以 "/"
// 開頭時被硬拒絕。導出路徑由 lib.no 解析，所以要跨包導入才會走過來。
func TestStrictExportPaths_RejectsLocalPath(t *testing.T) {
	tmp := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("workspace.noml", "{ mod: '/mod' }\n")
	write("mod/package.noml", "{ name: 'mod' }\n")
	write("mod/lib.no", "@/mod/helper.h\n")
	write("mod/helper.no", "h = () (r i64) {\n    r = 42\n}\n")
	mainPath := filepath.Join(tmp, "app", "main.no")
	write("app/main.no", "# mod/helper\n\nprint(helper.h())\n")

	SetEnforcePackageImports(true)
	t.Cleanup(func() { SetEnforcePackageImports(false) })

	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	_, err := tr.Compile("# mod/helper\n\nprint(helper.h())\n")
	if err == nil {
		t.Fatal("strict mode must reject a '/'-prefixed export in lib.no")
	}
	if !strings.Contains(err.Error(), "no longer allowed") || !strings.Contains(err.Error(), "workspace.noml") {
		t.Fatalf("error must explain the package-name requirement: %v", err)
	}
}

// TestLenientImportPaths_AcceptsLocalPath 驗證未開啟嚴格模式時（編譯器測試
// 夾具的路徑），`# /xxx` 本地導入仍可解析——保護既有跨模組測試基建。
func TestLenientImportPaths_AcceptsLocalPath(t *testing.T) {
	t.Setenv("NOLANG_COMPTIME", "0")
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "workspace.noml"),
		[]byte("{ test: '.' }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "helper.no"),
		[]byte("h = () (r i64) {\n    r = 42\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tmp, "main.no")
	src := "# /helper\n\nprint(helper.h())\n"
	if err := os.WriteFile(mainPath, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	SetEnforcePackageImports(false)
	tr := NewTranspiler(nil)
	tr.sourcePath = mainPath
	if _, err := tr.Compile(src); err != nil {
		t.Fatalf("lenient mode must accept a '/'-prefixed import: %v", err)
	}
}

// `# /包名/...` 混用了「目前包內模組」與「包名路徑」兩種語義：空格 + '/'
// 表示目前包內的相對模組，路径不得再以包名開頭。嚴格模式下必須硬拒絕並
// 給出 `# 包名/...` 的改寫建議；`# /src/helper` 這類合法寫法不受影響。
func TestStrictImportPaths_RejectsPackageNameInCurrentPackagePath(t *testing.T) {
	tmp := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("workspace.noml", "{ app: './app' }\n")
	write("app/package.noml", "{ name: 'app' }\n")
	helper := "h = () (r i64) {\n    r = 42\n}\n"
	write("app/helper.no", helper)
	write("app/src/helper.no", helper)

	SetEnforcePackageImports(true)
	t.Cleanup(func() { SetEnforcePackageImports(false) })

	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{"package-name-prefix", "# /app/helper\n\nprint(helper.h())\n", true},
		{"plain-current-package-path", "# /src/helper\n\nprint(helper.h())\n", false},
		{"package-name-path", "# app/helper\n\nprint(helper.h())\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTranspiler(nil)
			tr.sourcePath = filepath.Join(tmp, "app", "main.no")
			_, err := tr.Compile(tc.src)
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("unexpected rejection: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected a package-name prefix in a current-package path to be rejected")
			}
			msg := err.Error()
			for _, want := range []string{"must not start with a package name", "# app/helper"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("diagnostic missing %q: %s", want, msg)
				}
			}
		})
	}
}
