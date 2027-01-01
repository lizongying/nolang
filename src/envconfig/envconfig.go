// Package envconfig implements the user-level Nolang environment file (~/no/env)
// consumed by `no env` and by the compiler at startup.
//
// Design (mirrors Go's GOENV):
//
//   - The file is plain text, one KEY='value' per line, '#' starts a comment.
//   - $NOENV overrides the file path (like $GOENV); default is ~/no/env.
//   - Priority: process environment > config file > built-in default. At startup
//     Apply() copies each config entry into the process environment ONLY when the
//     variable is absent, so every existing os.Getenv call site obeys the priority
//     without modification. Explicit os.Setenv (CLI flags such as -opt) still wins.
//   - The registry lists Nolang-owned knobs plus a few closely tied external
//     names (NOHUB_SOURCES*, NOLANG_LANG). Truly external variables such as
//     WASI_SYSROOT are documented in the template comment but not managed here.
//
// The package deliberately does not import src/package (which would cycle once
// the package layer starts reading mirrors from here).
package envconfig

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Group names used by the registry and the printed output.
const (
	GroupGeneral = "general"
	GroupDebug   = "debug"
)

// Var describes one known environment variable.
// Desc is a one-line summary, Detail explains the accepted values/effect, and
// Example is a concrete, copy-pasteable value shown in the generated template.
type Var struct {
	Name         string
	Desc         string
	Detail       string
	Example      string
	ExampleLines []string // extra example lines, each rendered as "#   ..."; for lists too long for one line
	Group        string
}

// generalVars are the user-facing knobs. Order here is the order shown by
// `no env` and used in the generated template.
var generalVars = []Var{
	{
		Name:    "NOLANG_SRC",
		Desc:    "override the source directory used to resolve third-party modules",
		Detail:  "Compiler-local development only. Must point at a src/ directory.",
		Example: "/home/me/no/src",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_STD_SRC",
		Desc:    "override the std library source directory",
		Detail:  "When set, std is loaded from this directory instead of the blob embedded in the binary. Requires a matching StdSigKey when building.",
		Example: "/home/me/no/src/std",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_LINK_LIBS",
		Desc:    "extra libraries to pass to the linker",
		Detail:  "Comma-separated bare library names, without the -l prefix.",
		Example: "m,pthread",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_OPT_LEVEL",
		Desc:    "backend optimization level",
		Detail:  "Passed to clang/opt as -O0..-O3. Defaults to -O2 when unset.",
		Example: "-O2",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_KEEP_IR",
		Desc:    "keep the generated .ll files next to the output instead of deleting the temp dir",
		Detail:  "Any non-empty value enables it; unset removes the temporary directory after the build.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR_KEEP_IR",
		Desc:    "keep the generated MIR temporary files after lowering",
		Detail:  "Any non-empty value keeps the directory (m.ll, m_opt.ll, ...); unset deletes it.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_LEAK_DETECT",
		Desc:    "inject runtime leak-detection instrumentation into the linked binary",
		Detail:  "Must be exactly 1 to enable; any other value leaves it off.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_OPTION_PAYLOAD_INLINE_THRESHOLD",
		Desc:    "byte threshold for inlining a ?T payload instead of heap-allocating it",
		Detail:  "Integers. Default 256, minimum 8. The 8-byte tag is not counted; a 16-byte ?str therefore needs at least 16. The CLI flag --option-payload-inline-threshold wins over this.",
		Example: "256",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR",
		Desc:    "MIR backend mode",
		Detail:  "MIR is now the only backend: 1 dumps the lowering, while 0 and 2 are rejected with an error. Unset for a normal build.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR_OPT",
		Desc:    "MIR optimizer level",
		Detail:  "0/off/false = off (default); 1/on/true = constant folding and scalar cleanup; 2 = plus CFG cleanup. Unknown values are treated as off.",
		Example: "2",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR_OPT_STATS",
		Desc:    "print a one-line [miropt] optimization summary per compilation to stderr",
		Detail:  "Any non-empty value enables the summary.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR_OPT_VERIFY",
		Desc:    "re-check MIR dataflow invariants after optimization",
		Detail:  "Any non-empty value prints [miropt] VIOLATION lines when an invariant is broken.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR_TIER",
		Desc:    "dump the per-function S/C/R tier histogram from the MIR pipeline",
		Detail:  "Any non-empty value prints [tier] lines to stderr; off by default so normal builds stay byte-identical.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIR_PREFLIGHT",
		Desc:    "select the MIR preflight verification level",
		Detail:  "Set to full to run opt -passes=verify and a MIR/IR cross-check on the generated IR.",
		Example: "full",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_COMPTIME",
		Desc:    "enable compile-time constant folding",
		Detail:  "On by default; set to 0 (or false/no) to disable.",
		Example: "0",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_CORO",
		Desc:    "enable coroutine lowering",
		Detail:  "On by default; set to exactly 0 to disable PlanCoroutines.",
		Example: "0",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_ASYNC_GROUP",
		Desc:    "enable async-group lowering",
		Detail:  "On by default; set to exactly 0 to disable.",
		Example: "0",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_ASYNC_GO",
		Desc:    "enable go-spawn async lowering",
		Detail:  "On by default; set to exactly 0 to disable.",
		Example: "0",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_TY_STRICT",
		Desc:    "turn strict type-kind warnings into compiler panics",
		Detail:  "Set to 1 to panic instead of printing a warning — useful when debugging MIR type inference.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_FIELD_PTR",
		Desc:    "select the field-pointer layout in MIR",
		Detail:  "Any non-empty value switches the layout; unset uses the default.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_LLVM_CAPI",
		Desc:    "compile IR in-process through the LLVM C API instead of spawning clang",
		Detail:  "Set to 1 when the binary has the llvm_capi build tag; 0 or unset falls back to clang. The CLI flag --llvm-capi wins over this.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_MIRRORS",
		Desc:    "GitHub release asset mirrors, tried before the origin",
		Detail:  "Comma/newline-separated mirror base URLs in priority order; each is prefixed onto the full https://github.com/... asset URL (e.g. https://gh-proxy.com/https://github.com/...). Applies to ALL release assets: source packages, no install binaries, no add AST zips. The latest-version API stays direct, and GITHUB_TOKEN is never sent to mirrors. Unset = direct GitHub only.",
		Example: "https://gh-proxy.com",
		ExampleLines: []string{
			"Popular GitHub proxies (comma-separated, copy & uncomment to enable):",
			"  NOLANG_MIRRORS='https://gh-proxy.com,https://ghproxy.net,https://gh.llkk.cc,https://ghfast.top,https://ghproxy.cfd,https://gh.ddlc.top,https://gh.xxooo.cf,https://gh.api.99988866.xyz,https://gh.moeyy.xyz,https://github.moeyy.xyz,https://gh-proxy.llycloud.com,https://hub.gitmirror.com,https://gitproxy.oywl.xyz,https://gh.zhaoyi.run'",
			"  (bare hosts get https:// added automatically; 'shturl.' was dropped as malformed)",
		},
		Group: GroupGeneral,
	},
	{
		Name:    "NOLANG_AST_CACHE_DIR",
		Desc:    "directory for the on-disk AST cache",
		Detail:  "Defaults to ~/no/cache/ast when unset.",
		Example: "/home/me/.cache/nolang/ast",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_AST_CACHE_OFF",
		Desc:    "disable the AST disk cache entirely",
		Detail:  "Any non-empty value turns the cache off.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_AST_CACHE_MAX",
		Desc:    "maximum number of entries in the AST disk cache",
		Detail:  "Positive integer; values that are not positive integers are ignored.",
		Example: "500",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_AST_CACHE_VERIFY",
		Desc:    "verify cached AST entries against a fresh parse",
		Detail:  "Any non-empty value reports stale entries (a hit that disagrees with a fresh parse; with SrcSigKey invalidation this should never fire).",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_REUSE_STD_AST",
		Desc:    "reuse the embedded std Program when the source content hash matches",
		Detail:  "Set to 1 to enable; mainly used by `no vet src/std`.",
		Example: "1",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_LSP_PPROF",
		Desc:    "address on which the LSP server exposes the pprof endpoint",
		Detail:  "host:port. Unset means the endpoint is not started.",
		Example: "127.0.0.1:6060",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_LANG",
		Desc:    "default language for CLI messages",
		Detail:  "Language tag such as zh-cn or en. Precedence: --lang > NOLANG_LANG > compiler.lang > system locale.",
		Example: "zh-cn",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_NOHUB_SOURCES",
		Desc:    "nohub source base URLs, overriding ~/no/sources.noml",
		Detail:  "Comma- or newline-separated base URLs, tried in order.",
		Example: "https://nohub.example.com/,https://mirror.example.com/nohub/",
		Group:   GroupGeneral,
	},
	{
		Name:    "NOLANG_NOHUB_SOURCES_FILE",
		Desc:    "override the path of the nohub sources list file",
		Detail:  "Defaults to ~/no/sources.noml. NOLANG_NOHUB_SOURCES, when set, wins over the file entirely.",
		Example: "/home/me/no/sources.noml",
		Group:   GroupGeneral,
	},
}

// debugVars are internal switches. They stay visible in `no env` and in the
// template (commented out) but are not part of the everyday configuration.
var debugVars = []Var{
	{
		Name:    "NOLANG_DEBUG_SELF",
		Desc:    "debug self-host compilation",
		Detail:  "Any non-empty value turns on diagnostics for the noc self-host build.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_DEBUG_IT",
		Desc:    "debug inferred-type propagation",
		Detail:  "Any non-empty value traces how inferred types flow through the HIR.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_DEBUG_IDX",
		Desc:    "debug index operations",
		Detail:  "Any non-empty value traces index lowering and bounds checks.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_DEBUG_ALIAS",
		Desc:    "debug alias resolution",
		Detail:  "Any non-empty value traces alias expansion.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_DEBUG_DEVIRT",
		Desc:    "debug devirtualization",
		Detail:  "Any non-empty value traces devirtualization decisions.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_DEBUG_RC_STACK",
		Desc:    "capture stacks in reference-count diagnostics",
		Detail:  "Any non-empty value attaches stack traces to RC diagnostics.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DEBUG",
		Desc:    "verbose MIR codegen diagnostics",
		Detail:  "Any non-empty value enables verbose MIR lowering logs.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DEBUG_CSTR",
		Desc:    "debug C string emission",
		Detail:  "Any non-empty value traces C-string literal emission in MIR codegen.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DEBUG_UNDEF",
		Desc:    "debug undefined values in MIR",
		Detail:  "Any non-empty value reports undefined-value origins.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DUMP_BAD",
		Desc:    "dump MIR modules that failed verification",
		Detail:  "Any non-empty value writes rejected modules out for inspection.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DUMP_HIR",
		Desc:    "dump the lowered HIR",
		Detail:  "Any non-empty value writes the HIR text before MIR lowering.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DUMP_MIR",
		Desc:    "dump the generated MIR",
		Detail:  "Any non-empty value writes the MIR text module.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DUMP_LL",
		Desc:    "dump the generated LLVM IR",
		Detail:  "Any non-empty value keeps and prints the emitted .ll text.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_NO_DF_GATE",
		Desc:    "disable the MIR dominance/dataflow gate",
		Detail:  "Any non-empty value skips the dominance and dataflow invariant checks — for isolating failures only.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_NO_DESC_GATE",
		Desc:    "disable the MIR descriptor gate",
		Detail:  "Any non-empty value skips the descriptor invariant checks — for isolating failures only.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_SPAWN_GRAPH",
		Desc:    "dump the async spawn graph",
		Detail:  "Any non-empty value prints [spawn] edges to stderr; off by default.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_SPAWN_ARG_MOVE",
		Desc:    "report spawn argument moves",
		Detail:  "Any non-empty value logs how arguments are moved into spawned tasks.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_MAY_MOVED",
		Desc:    "probe may-moved dataflow analysis",
		Detail:  "Any non-empty value emits may-moved analysis results.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DUP_DROP",
		Desc:    "probe duplicate-drop analysis",
		Detail:  "Any non-empty value reports values that may be dropped more than once.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_MIR_DUP_DROP_GATE",
		Desc:    "gate duplicate-drop analysis",
		Detail:  "Any non-empty value enables the duplicate-drop verification gate.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_AUDIT_AST_WRITES",
		Desc:    "audit AST disk-cache writes",
		Detail:  "Any non-empty value logs each cache write.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_AUDIT_AST_WRITES_VERBOSE",
		Desc:    "verbose AST cache write audit",
		Detail:  "Any non-empty value adds detail to the AST write audit log.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_THIR_SHADOW",
		Desc:    "shadow-check the THIR pass",
		Detail:  "Any non-empty value runs the THIR shadow verification.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_UNION_DEBUG",
		Desc:    "debug union monomorphization",
		Detail:  "Any non-empty value traces union monomorphization.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_DBG_SHADOW",
		Desc:    "debug shadowed declarations",
		Detail:  "Any non-empty value reports shadowed declarations.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_FMTDBG",
		Desc:    "debug the formatter",
		Detail:  "Any non-empty value turns on `no fmt` diagnostics.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_FIXDBG",
		Desc:    "debug `no fix` passes",
		Detail:  "Any non-empty value turns on diagnostics for `no fix`.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_LV_INDEX",
		Desc:    "allow index lvalue projections",
		Detail:  "Any non-empty value permits debug index-lvalue projections in MIR.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_LV_FIELD",
		Desc:    "allow field lvalue projections",
		Detail:  "Any non-empty value permits debug field-lvalue projections in MIR.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_LV_RECV",
		Desc:    "allow receiver lvalue projections",
		Detail:  "Any non-empty value permits debug receiver-lvalue projections in MIR.",
		Example: "1",
		Group:   GroupDebug,
	},
	// Test-only knobs are kept last so they never distract everyday users.
	{
		Name:    "NOLANG_FMT_AB_FILE",
		Desc:    "test: filter the formatter A/B corpus",
		Detail:  "Path to a file restricting which formatter A/B cases run.",
		Example: "tests/fmt/case.no",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_KEEP_WASM_RAW_SCRATCH",
		Desc:    "test: keep raw wasm scratch files",
		Detail:  "Any non-empty value prevents the wasm scratch directory from being removed.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_ASYNC_GROUP_CORPUS",
		Desc:    "test: run the async-group corpus",
		Detail:  "Any non-empty value enables the async-group corpus tests.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_CENSUS_PATHS",
		Desc:    "test: dump parser census paths",
		Detail:  "Any non-empty value writes the parser census path list.",
		Example: "1",
		Group:   GroupDebug,
	},
	{
		Name:    "NOLANG_CENSUS_TRACES",
		Desc:    "test: dump parser census traces",
		Detail:  "Any non-empty value writes the parser census traces.",
		Example: "1",
		Group:   GroupDebug,
	},
}

// All returns the full registry: general variables first, then debug ones.
func All() []Var {
	out := make([]Var, 0, len(generalVars)+len(debugVars))
	out = append(out, generalVars...)
	out = append(out, debugVars...)
	return out
}

// Known reports whether name is in the registry.
func Known(name string) bool {
	for _, v := range All() {
		if v.Name == name {
			return true
		}
	}
	return false
}

// ConfigEnv is the variable that overrides the config file path (like GOENV).
const ConfigEnv = "NOENV"

// ConfigPath returns the effective config file path.
func ConfigPath() string {
	if p := strings.TrimSpace(os.Getenv(ConfigEnv)); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", "no", "env")
	}
	return filepath.Join(home, "no", "env")
}

// parseLine parses one file line into a KEY=value pair. It returns ok=false
// for blank lines and comments.
func parseLine(line string) (key, value string, ok bool) {
	line = strings.TrimRight(line, "\r")
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	eq := strings.IndexByte(trimmed, '=')
	if eq < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(trimmed[:eq])
	if key == "" {
		return "", "", false
	}
	value = strings.TrimSpace(trimmed[eq+1:])
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		value = value[1 : len(value)-1]
	} else if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	if !Known(key) {
		return "", "", false
	}
	return key, value, true
}

// ReadFile returns the config entries. A missing file is not an error.
func ReadFile() (map[string]string, error) {
	return readPath(ConfigPath())
}

func readPath(path string) (map[string]string, error) {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := parseLine(sc.Text()); ok {
			out[k] = v
		}
	}
	return out, sc.Err()
}

// startup state: captured once, before Apply mutates the environment, so
// `no env` can report the true origin of every value.
var (
	applyOnce sync.Once
	cfgSnap   map[string]string
	envSnap   map[string]string
)

// Apply reads the config file, snapshots the process environment BEFORE
// injection, then copies config entries into the environment only when absent.
// Call once at startup, before any os.Getenv reader runs. Safe to call twice.
func Apply() {
	applyOnce.Do(func() {
		cfg, _ := ReadFile()
		cfgSnap = cfg
		envSnap = SnapshotEnv()
		for k, v := range cfg {
			if _, exists := envSnap[k]; !exists {
				_ = os.Setenv(k, v)
			}
		}
	})
}

// ResetForTest clears the startup state (used by tests only).
func ResetForTest() {
	applyOnce = sync.Once{}
	cfgSnap = nil
	envSnap = nil
}

// Snapshots returns the config entries and the pre-injection environment.
// Call after Apply; both maps are non-nil.
func Snapshots() (cfg, env map[string]string) {
	if cfgSnap == nil {
		cfgSnap = map[string]string{}
	}
	if envSnap == nil {
		envSnap = SnapshotEnv()
	}
	return cfgSnap, envSnap
}

// RenderTemplate builds the commented template for a fresh config file. If
// cfg is non-nil, values present there are rendered uncommented.
func RenderTemplate(cfg map[string]string) string {
	var b strings.Builder
	b.WriteString("# Nolang environment configuration\n")
	b.WriteString("# One KEY='value' per line. '#' starts a comment.\n")
	b.WriteString("# Priority: process environment > this file > built-in default.\n")
	b.WriteString("# Run `no env` to print effective values, `no env -w KEY=VALUE` to set one.\n")
	b.WriteString("# $NOENV overrides this file path.\n")
	b.WriteString("#\n")
	b.WriteString("# WASI_SYSROOT is a wasi-sdk variable, not a Nolang setting: `no` reads it\n")
	b.WriteString("# from the process environment only (for wasm32-wasi builds with clang), so\n")
	b.WriteString("# it cannot be set here. Export it in your shell instead, e.g.\n")
	b.WriteString("#   export WASI_SYSROOT=/opt/homebrew/share/wasi-sysroot\n")
	b.WriteString("# (with -cc zig no sysroot is needed -- zig ships its own wasi-libc.)\n\n")

	writeGroup := func(label string, vars []Var) {
		b.WriteString("# --- " + label + " ---\n")
		for _, v := range vars {
			// Comment block: what the variable does, how it is interpreted,
			// and a concrete example the user can uncomment and edit.
			b.WriteString("#\n")
			b.WriteString("# " + v.Name + "\n")
			b.WriteString("#   " + v.Desc + "\n")
			if v.Detail != "" {
				b.WriteString("#   " + v.Detail + "\n")
			}
			if v.Example != "" {
				b.WriteString("#   e.g. " + v.Name + "='" + v.Example + "'\n")
			}
			for _, line := range v.ExampleLines {
				b.WriteString("#   " + line + "\n")
			}
			if val, ok := cfg[v.Name]; ok {
				b.WriteString(v.Name + "='" + escapeValue(val) + "'\n")
			} else {
				b.WriteString("# " + v.Name + "=''\n")
			}
		}
		b.WriteString("\n")
	}
	writeGroup("general", generalVars)
	writeGroup("debug (internal switches)", debugVars)
	return b.String()
}

func escapeValue(v string) string {
	return strings.ReplaceAll(v, "'", "'\\''")
}

// Set writes KEY='value' to the config file, creating the commented template
// on first use. Existing comments and unrelated entries are preserved through
// re-rendering from the parsed map. The process environment is also updated so
// the change is visible immediately.
func Set(name, value string) error {
	if !Known(name) {
		return fmt.Errorf("unknown variable %q (run `no env` to list known variables)", name)
	}
	path := ConfigPath()
	cfg, err := readPath(path)
	if err != nil {
		return err
	}
	cfg[name] = value
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(RenderTemplate(cfg)), 0o644); err != nil {
		return err
	}
	_ = os.Setenv(name, value)
	return nil
}

// Unset removes an entry from the config file and from the current process
// environment, so the value falls back to the built-in default.
func Unset(name string) error {
	if !Known(name) {
		return fmt.Errorf("unknown variable %q (run `no env` to list known variables)", name)
	}
	path := ConfigPath()
	cfg, err := readPath(path)
	if err != nil {
		return err
	}
	delete(cfg, name)
	if err := os.WriteFile(path, []byte(RenderTemplate(cfg)), 0o644); err != nil {
		return err
	}
	_ = os.Unsetenv(name)
	return nil
}

// Print writes all known variables with their effective values, grouped.
// A leading "#" line labels each group; values are bare KEY=value (like go env),
// so the output stays pasteable into a shell. When a value comes from the
// environment or the config file, a "# from ..." comment line is emitted on
// its own immediately above that variable -- never trailing the value line.
func Print(w io.Writer, cfg, env map[string]string) {
	writeVars := func(label string, vars []Var) {
		fmt.Fprintf(w, "# --- %s ---\n", label)
		for _, v := range vars {
			value, from := lookup(v.Name, cfg, env)
			if from != "" {
				origin := from
				if from == "config" {
					origin = "config file"
				}
				fmt.Fprintf(w, "# from %s\n", origin)
				fmt.Fprintf(w, "%s=%s\n", v.Name, value)
			} else {
				fmt.Fprintf(w, "%s=\n", v.Name)
			}
		}
		fmt.Fprintln(w)
	}
	writeVars("general", generalVars)
	writeVars("debug (internal switches)", debugVars)
}

// lookup resolves name from (environment, config), in that order.
func lookup(name string, cfg, env map[string]string) (string, string) {
	if v, ok := env[name]; ok {
		return v, "environment"
	}
	if v, ok := cfg[name]; ok {
		return v, "config"
	}
	return "", ""
}

// LookupValue returns the effective value and origin ("environment", "config",
// or "") using the captured startup snapshots. Used by `no env KEY`.
func LookupValue(name string) (string, string) {
	cfg, env := Snapshots()
	return lookup(name, cfg, env)
}

// SnapshotEnv returns a copy of the process environment as a map.
func SnapshotEnv() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out
}

// SortedNames returns all known variable names, sorted.
func SortedNames() []string {
	all := All()
	names := make([]string, 0, len(all))
	for _, v := range all {
		names = append(names, v.Name)
	}
	sort.Strings(names)
	return names
}

// Mirrors returns the package download mirrors from NOLANG_MIRRORS, split on
// commas and newlines (same convention as NOLANG_NOHUB_SOURCES).
func Mirrors() []string {
	raw := strings.TrimSpace(os.Getenv("NOLANG_MIRRORS"))
	if raw == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
