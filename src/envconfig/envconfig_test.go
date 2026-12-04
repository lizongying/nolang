package envconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "env")
	t.Setenv(ConfigEnv, p)
	ResetForTest()
	t.Cleanup(ResetForTest)
	return p
}

func TestRenderTemplateHasAllVarsCommented(t *testing.T) {
	body := RenderTemplate(nil)
	for _, v := range All() {
		line := "# " + v.Name + "=''"
		if !strings.Contains(body, line) {
			t.Errorf("template missing commented entry %q", line)
		}
	}
	if !strings.Contains(body, "# --- general ---") || !strings.Contains(body, "# --- debug (internal switches) ---") {
		t.Error("template missing group headers")
	}
}

func TestRenderTemplateHasDocAndExample(t *testing.T) {
	body := RenderTemplate(nil)
	for _, v := range All() {
		if v.Desc == "" {
			t.Errorf("%s: empty Desc", v.Name)
			continue
		}
		if !strings.Contains(body, "#   "+v.Desc+"\n") {
			t.Errorf("%s: template missing description %q", v.Name, v.Desc)
		}
		if v.Example == "" {
			t.Errorf("%s: empty Example", v.Name)
			continue
		}
		ex := "#   e.g. " + v.Name + "='" + v.Example + "'\n"
		if !strings.Contains(body, ex) {
			t.Errorf("%s: template missing example %q", v.Name, ex)
		}
	}
}

func TestReadFileIgnoresCommentsAndUnknown(t *testing.T) {
	p := testFile(t)
	src := "# comment\nNOLANG_MIR_OPT='2'\n\nUNKNOWN_KEY='x'\nNOLANG_LANG=\"zh-cn\"\n"
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := ReadFile()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["NOLANG_MIR_OPT"] != "2" {
		t.Errorf("NOLANG_MIR_OPT = %q", cfg["NOLANG_MIR_OPT"])
	}
	if cfg["NOLANG_LANG"] != "zh-cn" {
		t.Errorf("NOLANG_LANG = %q", cfg["NOLANG_LANG"])
	}
	if _, ok := cfg["UNKNOWN_KEY"]; ok {
		t.Error("unknown key was loaded")
	}
}

func TestApplyEnvironmentWinsOverConfig(t *testing.T) {
	p := testFile(t)
	if err := os.WriteFile(p, []byte("NOLANG_MIR_OPT='2'\nNOLANG_COMPTIME='0'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A real environment variable must win over the config file.
	t.Setenv("NOLANG_MIR_OPT", "1")
	os.Unsetenv("NOLANG_COMPTIME")

	Apply()
	cfg, env := Snapshots()

	if got := os.Getenv("NOLANG_MIR_OPT"); got != "1" {
		t.Errorf("env var overwritten by config: got %q, want 1", got)
	}
	if got := os.Getenv("NOLANG_COMPTIME"); got != "0" {
		t.Errorf("config not injected: got %q, want 0", got)
	}
	if _, from := lookup("NOLANG_MIR_OPT", cfg, env); from != "environment" {
		t.Errorf("origin = %q, want environment", from)
	}
	if v, from := lookup("NOLANG_COMPTIME", cfg, env); v != "0" || from != "config" {
		t.Errorf("lookup = (%q,%q), want (0,config)", v, from)
	}
}

func TestSetAndUnset(t *testing.T) {
	p := testFile(t)
	if err := Set("NOLANG_MIRRORS", "https://m1/,https://m2/"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("NOLANG_MIRRORS='https://m1/,https://m2/'")) {
		t.Fatalf("Set did not write value:\n%s", raw)
	}
	// Comments and all variables are preserved.
	if !bytes.Contains(raw, []byte("# --- debug (internal switches) ---")) {
		t.Error("Set dropped the debug group")
	}
	if got := os.Getenv("NOLANG_MIRRORS"); !strings.Contains(got, "https://m1/") {
		t.Errorf("Set did not update process env: %q", got)
	}
	// A second Set keeps the first value.
	if err := Set("NOLANG_MIR_OPT", "2"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := ReadFile()
	if cfg["NOLANG_MIRRORS"] != "https://m1/,https://m2/" {
		t.Errorf("second Set lost mirrors: %q", cfg["NOLANG_MIRRORS"])
	}
	if err := Unset("NOLANG_MIRRORS"); err != nil {
		t.Fatal(err)
	}
	cfg, _ = ReadFile()
	if _, ok := cfg["NOLANG_MIRRORS"]; ok {
		t.Error("Unset left the key in the file")
	}
	if os.Getenv("NOLANG_MIRRORS") != "" {
		t.Error("Unset left the process env set")
	}
}

func TestSetRejectsUnknown(t *testing.T) {
	testFile(t)
	if err := Set("NOT_A_VAR", "1"); err == nil {
		t.Error("Set accepted an unknown variable")
	}
	if err := Unset("NOT_A_VAR"); err == nil {
		t.Error("Unset accepted an unknown variable")
	}
}

func TestMirrorsSplit(t *testing.T) {
	testFile(t)
	os.Unsetenv("NOLANG_MIRRORS")
	if got := Mirrors(); len(got) != 0 {
		t.Errorf("Mirrors() = %v, want empty", got)
	}
	t.Setenv("NOLANG_MIRRORS", "https://a/, https://b/\nhttps://c/,,,")
	want := []string{"https://a/", "https://b/", "https://c/"}
	got := Mirrors()
	if len(got) != len(want) {
		t.Fatalf("Mirrors() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Mirrors()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestPrintShowsOrigin(t *testing.T) {
	var b bytes.Buffer
	cfg := map[string]string{"NOLANG_COMPTIME": "0"}
	env := map[string]string{"NOLANG_MIR_OPT": "2"}
	Print(&b, cfg, env)
	out := b.String()
	if !strings.Contains(out, "# from environment\nNOLANG_MIR_OPT=2\n") {
		t.Error("print missing environment origin above the value")
	}
	if !strings.Contains(out, "# from config file\nNOLANG_COMPTIME=0\n") {
		t.Error("print missing config origin above the value")
	}
	if strings.Contains(out, "'2'") || strings.Contains(out, "=2  #") {
		t.Error("print must use bare values with no trailing comment")
	}
}
