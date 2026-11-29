package pkg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFileInDir 與 writeFile 相同，但自動建立父目錄。
func writeFileInDir(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// TestValidateWorkspacePackages_AllValid 校驗所有映射值都指向含 package.noml
// 的目錄時通過。
func TestValidateWorkspacePackages_AllValid(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), `{
  foo: '/foo'
  bar: '/bar'
}`)
	writeFileInDir(t, filepath.Join(root, "foo", PackageManifestName), "{ name: 'foo' }\n")
	writeFileInDir(t, filepath.Join(root, "bar", PackageManifestName), "{ name: 'bar' }\n")

	if err := ValidateWorkspacePackages(root); err != nil {
		t.Fatalf("all-valid workspace must pass: %v", err)
	}
}

// TestValidateWorkspacePackages_MissingPackage 映射目錄存在但沒有
// package.noml 時報錯，且錯誤指出是哪個鍵。
func TestValidateWorkspacePackages_MissingPackage(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), `{
  good: '/good'
  bad: '/bad'
}`)
	writeFileInDir(t, filepath.Join(root, "good", PackageManifestName), "{ name: 'good' }\n")
	writeFileInDir(t, filepath.Join(root, "bad", "placeholder"), "")

	err := ValidateWorkspacePackages(root)
	if err == nil {
		t.Fatal("missing package.noml must be an error")
	}
	if !strings.Contains(err.Error(), "bad") || !strings.Contains(err.Error(), PackageManifestName) {
		t.Fatalf("error must name the offending key and manifest: %v", err)
	}
}

// TestValidateWorkspacePackages_MissingDir 映射目錄不存在時報錯。
func TestValidateWorkspacePackages_MissingDir(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), `{
  gone: '/does-not-exist'
}`)

	err := ValidateWorkspacePackages(root)
	if err == nil {
		t.Fatal("missing directory must be an error")
	}
	if !strings.Contains(err.Error(), "gone") {
		t.Fatalf("error must name the offending key: %v", err)
	}
}

// TestValidateWorkspacePackages_NoWorkspace 沒有 workspace.noml 時不報錯。
func TestValidateWorkspacePackages_NoWorkspace(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	if err := ValidateWorkspacePackages(root); err != nil {
		t.Fatalf("no workspace.noml must be a no-op: %v", err)
	}
}

// TestValidateWorkspacePackages_QuotedKeys 單引號鍵（含中劃線的包名）同樣校驗。
func TestValidateWorkspacePackages_QuotedKeys(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFile(t, filepath.Join(root, WorkspaceFileName), `{
  'mysql-driver': '/example/mysql-driver'
}`)
	writeFileInDir(t, filepath.Join(root, "example", "mysql-driver", PackageManifestName),
		"{ name: 'mysql-driver' }\n")

	if err := ValidateWorkspacePackages(root); err != nil {
		t.Fatalf("quoted-key valid workspace must pass: %v", err)
	}
}
