package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	nbuild "github.com/lizongying/nolang/build"
	nllvmapi "github.com/lizongying/nolang/build/llvmapi"
	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/checker/stdastembed"
	"github.com/lizongying/nolang/envconfig"
	nfmt "github.com/lizongying/nolang/fmt"
	"github.com/lizongying/nolang/fmtflow"
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/i18n/catalog"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/mmast"
	pkg "github.com/lizongying/nolang/package"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/parser/dump"
)

// localizedVersionLabel returns the localized "version:" label, keeping the
// trailing colon so callers can splice it straight into a printf.
//
// The label goes through the message catalog (ID v3n8qk2d) rather than a
// per-language switch so that every locale translating the CLI translates this
// too, and a locale without the key falls back to the inline English default
// instead of silently mixing languages. The ID must stay a literal here: the
// catalog generator reads IDs from the call site.
func localizedVersionLabel() string {
	return i18n.P("v3n8qk2d", "version:")
}

type ProjectConfig struct {
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Category     string            `json:"category"`
	Keywords     []string          `json:"keywords"`
	Author       string            `json:"author"`
	Email        string            `json:"email"`
	Organization string            `json:"organization"`
	Repository   string            `json:"repository"`
	Homepage     string            `json:"homepage"`
	License      string            `json:"license"`
	Publish      bool              `json:"publish"`
	Dependencies map[string]string `json:"dependencies"`
	Compiler     CompilerConfig    `json:"compiler"`
	Output       string            `json:"output"`
	Ignore       []string          `json:"ignore"`
}

type CompilerConfig struct {
	Version string `json:"version"`
}

// parseOptFlag extracts the global `-opt[=N]` switch from args and exports it as
// NOLANG_MIR_OPT, the variable the MIR optimiser itself reads.
//
// The switch has two spellings on purpose. The environment variable is what a
// script or the LSP sets; the CLI flag is the discoverable form for a human, and
// it simply writes the variable so there is exactly ONE source of truth (and
// therefore no way for the flag and the pass to disagree).
//
//	-opt      -> level 1 (constant folding + dead scalar elimination)
//	-opt=0    -> off
//	-opt=2    -> level 1 + control-flow cleanup
//
// The flag is global (handled in main, like -v) because build, run and test all
// reach the optimiser through the same lowering path; a per-subcommand flag
// would have to be added three times and could drift.
func parseOptFlag(args []string) []string {
	var filtered []string
	for _, arg := range args {
		if arg == "-opt" {
			os.Setenv("NOLANG_MIR_OPT", "1")
			continue
		}
		if strings.HasPrefix(arg, "-opt=") {
			os.Setenv("NOLANG_MIR_OPT", arg[len("-opt="):])
			continue
		}
		filtered = append(filtered, arg)
	}
	return filtered
}

// parseLangFlag extracts the global `--lang=<tag>` switch from args.
//
// It is global for the same reason -opt is: build, run, test, vet and fmt all
// produce diagnostics through the same lowering path, so a per-subcommand flag
// would have to be added nine times and could drift. Stripping it here is also
// what makes `no build main.no --lang=zh-cn` work at all — Go's flag package
// stops at the first non-flag token, so a FlagSet-based flag would be silently
// swallowed as a file argument.
//
// Both spellings are accepted (`--lang=X`, `-lang=X`, and the space-separated
// forms). A bare `--` terminates parsing so `no run prog.no -- --lang=x` still
// forwards the flag to the program being run.
func parseLangFlag(args []string) (out []string, lang string, set bool, err error) {
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			filtered = append(filtered, args[i:]...)
			break
		}
		switch {
		case arg == "--lang" || arg == "-lang":
			if i+1 >= len(args) {
				return nil, "", false, i18n.Errorf("o630714m", "%s requires a value (e.g. %s=zh-cn)", arg, arg)
			}
			i++
			lang, set = args[i], true
		case strings.HasPrefix(arg, "--lang=") || strings.HasPrefix(arg, "-lang="):
			lang, set = arg[strings.IndexByte(arg, '=')+1:], true
			if lang == "" {
				return nil, "", false, i18n.Errorf("paiorrdo", "--lang requires a value (e.g. --lang=zh-cn)")
			}
		default:
			filtered = append(filtered, arg)
		}
	}
	return filtered, lang, set, nil
}

// localeSearchDirs lists the directories searched for `locales/<tag>.noml`.
// Kept as a thin wrapper so the CLI reads naturally at the call site; the logic
// lives in catalog so `no` and the LSP cannot disagree about precedence.
func localeSearchDirs() []string { return catalog.ProjectDirs() }

func main() {
	// 安裝烤进二进制的 std AST blob（Tier 0 增量编译缓存）。blob 缺失/过期时
	// checker.StdASTFor 自动回退到从 StdFS 解析，构建不受影响。
	checker.SetStdASTBlob(stdastembed.Blob)

	// 配置注入必须在任何 os.Getenv 读者之前：~/no/env 的条目只在变量缺席时
	// 写入进程环境，保证「环境变量 > 配置 > 默认」。NOLANG_LANG 也由此生效，
	// 所以这一步要在 catalog.Init 之前。
	envconfig.Apply()

	// 全局 flags
	os.Args = parseOptFlag(os.Args)

	// --lang 必須在任何診斷產生之前生效（含 printUsage），且必須在 os.Args 被
	// 各子命令的 FlagSet 解析之前剝離：Go 的 flag 在第一個非 flag 參數處停止，
	// `no build main.no --lang=zh-cn` 否則會被當成檔案參數靜默忽略。
	var langFlag string
	var langSet bool
	var langErr error
	os.Args, langFlag, langSet, langErr = parseLangFlag(os.Args)
	if langErr != nil {
		fmt.Fprintf(os.Stderr, "no: %v\n", langErr)
		os.Exit(2)
	}
	if err := catalog.Init(catalog.Options{
		Lang:        langFlag,
		LangSet:     langSet,
		ProjectLang: catalog.ProjectLang(),
		ProjectDirs: localeSearchDirs(),
		Warn: func(msg string) {
			fmt.Fprintf(os.Stderr, "no: warning: %s\n", msg)
		},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "no: %v\n", err)
		os.Exit(2)
	}

	for i, arg := range os.Args[1:] {
		if arg == "-v" {
			verbose = true
			// 從 os.Args 移除 -v
			os.Args = append(os.Args[:i+1], os.Args[i+2:]...)
			break
		}
	}

	if len(os.Args) < 2 {
		printUsage()
		return
	}

	command := os.Args[1]

	switch command {
	case "version":
		versionCommand()
		return
	case "env":
		envCommand(os.Args[2:])
		return
	case "init":
		initProject()
	case "new":
		if len(os.Args) < 3 {
			fmt.Println(i18n.P("8emu38e0", "Usage: no new <package-name>"))
			return
		}
		newProject(os.Args[2])
	case "add":
		if len(os.Args) < 3 {
			fmt.Println(i18n.P("mmcrtoio", "Usage: no add <tool>[:<version>]@<host>/<owner>/<repo>"))
			fmt.Println("")
			fmt.Println(i18n.P("rpazw1l7", "Add a dependency (prebuilt AST package: <tool>-ast.zip)."))
			fmt.Println("")
			fmt.Println(i18n.P("7tcn8wox", "Examples:"))
			fmt.Println(i18n.P("5ci3l7h9", "  no add nogit:v0.1.33@github.com/lizongying/notools"))
			fmt.Println(i18n.P("kg4qzfdu", "  no add nogit@github.com/lizongying/notools        latest release"))
			fmt.Println(i18n.P("8r4nnper", "  no add nogit@lizongying/notools                   host defaults to github.com"))
			return
		}
		addDependency(os.Args[2])
	case "remove":
		if len(os.Args) < 3 {
			fmt.Println(i18n.P("yqmj7czp", "Usage: no remove <package-name>"))
			return
		}
		removeDependency(os.Args[2])
	case "update":
		if len(os.Args) < 3 {
			fmt.Println(i18n.P("edsub23j", "Usage: no update <pkg>"))
			return
		}
		updateDependency(os.Args[2])
	case "update-all":
		updateAllDependencies()
	case "list":
		listDependencies()
	case "install":
		installCommand(os.Args[2:])
	case "uninstall":
		uninstallCommand(os.Args[2:])
	case "pub":
		pubCommand(os.Args[2:])
	case "pack":
		packCommand(os.Args[2:])
	case "sync":
		syncDependencies()
	case "fmt":
		fmtCommand(os.Args[2:])
	case "build":
		buildCommand(os.Args[2:])
	case "run":
		runCommand(os.Args[2:])
	case "test":
		testCommand(os.Args[2:])
	case "vet":
		vetCommand(os.Args[2:])
	case "fix":
		fixCommand(os.Args[2:])
	case "ast":
		astCommand(os.Args[2:])
	case "cache":
		cacheCommand(os.Args[2:])
	case "info":
		if len(os.Args) > 2 {
			hubInfoCommand(os.Args[2:])
		} else {
			infoCommand()
		}
	case "search":
		hubSearchCommand(os.Args[2:])
	case "docs":
		hubDocsCommand(os.Args[2:])
	default:
		printUsage()
	}
}

func printUsage() {
	if s, ok := catalog.LoadCompilerHelp(i18n.Lang()); ok {
		fmt.Printf(s, version)
		return
	}
	fmt.Printf("Nolang - A Programming Language (version %s)\n", version)
	fmt.Println("")
	fmt.Println("Usage:")
	fmt.Println("Global flags:")
	fmt.Println("  -v    Verbose mode (apply to all commands)")
	fmt.Println("  --lang=<tag>  Message language, e.g. --lang=zh-cn, --lang=en.")
	fmt.Println("                Defaults to the system locale ($LC_ALL / $LANG);")
	fmt.Println("                English is the fallback. Also settable via $NOLANG_LANG.")
	fmt.Println("")
	fmt.Println("  no version           Print version information")
	fmt.Println("  no init              Define a workspace (creates workspace.noml, no package.noml)")
	fmt.Println("  no new <name>        Create a package in the workspace (subdir + package.noml, registered in workspace.noml)")
	fmt.Println("")
	fmt.Println("  no fmt [flags] <file|dir>  Format source files")
	fmt.Println("    With no args in a terminal:")
	fmt.Println("      - if workspace.noml exists, format all its project dirs;")
	fmt.Println("      - otherwise, default to the current directory.")
	fmt.Println("    With piped stdin, reads from stdin (e.g. echo 'x=1' | no fmt).")
	fmt.Println("    Directories are processed recursively automatically.")
	fmt.Println("    Flags:")
	fmt.Println("      -w    write result to source file (in-place)")
	fmt.Println("      -d    output colored diff instead of formatted result")
	fmt.Println("      -fix=<class>  apply automatic fixes for one problem class:")
	fmt.Println("                      overflow    add #{overflow=wrap} to unannotated integer arithmetic")
	fmt.Println("                      redundant   remove type annotations equal to the inferred type")
	fmt.Println("                      match       add missing nil/err arms to non-exhaustive option matches")
	fmt.Println("                      unwrap      consume option bindings never propagated or unwrapped")
	fmt.Println("                      main        hoist a top-level main body to top-level statements")
	fmt.Println("      -loop-style=<s>  default loop spelling: prefix (default) or suffix")
	fmt.Println("      -md   also format Nolang code blocks inside Markdown files (.md/.mdx)")
	fmt.Println("    Examples:")
	fmt.Println("      no fmt                      list files in current dir needing formatting")
	fmt.Println("      no fmt -w                   format all .no files in current dir in-place")
	fmt.Println("      no fmt main.no              format and print to stdout")
	fmt.Println("      no fmt -w main.no           format file in-place")
	fmt.Println("      no fmt -d main.no           show colored diff")
	fmt.Println("      no fmt src/                 list .no files in src/ needing formatting")
	fmt.Println("      no fmt -w src/              format all .no files in src/ in-place")
	fmt.Println("      no fmt -d src/              show diff for all .no files in src/")
	fmt.Println("      no fmt -fix=overflow -w src/    add overflow annotations in src/ in-place")
	fmt.Println("      no fmt -fix=redundant main.no   preview redundant annotation removal")
	fmt.Println("      no fmt -fix=match -w src/       add missing match arms in src/ in-place")
	fmt.Println("      echo 'x=1' | no fmt         format from stdin")
	fmt.Println("      no fmt -w package.noml      format a NOML config file in-place")
	fmt.Println("      no fmt -loop-style=suffix f.no  format loops as '{ } (cond)' / '{ } * N'")
	fmt.Println("      no fmt --md -w docs/        format Nolang blocks in every .md/.mdx under docs/")
	fmt.Println("")
	fmt.Println("  no build [flags] [<file|dir>]  Build a Nolang project")
	fmt.Println("    If no file/dir is given and workspace.noml exists,")
	fmt.Println("    all projects in workspace.noml are built in parallel.")
	fmt.Println("    Flags:")
	fmt.Println("      -o <file>     Output file path")
	fmt.Println("      -cc <s>       C compiler: clang (default), zig")
	fmt.Println("      -target <s>   Target triple for cross-compilation")
	fmt.Println("                      e.g. x86_64-linux-gnu, aarch64-macos-gnu,")
	fmt.Println("                      x86_64-windows-gnu, wasm32-wasi")
	fmt.Println("      -js            Use JS backend (emit JavaScript, no LLVM toolchain)")
	fmt.Println("      -browser       Generate browser-targeted output (HTML + JS, use with -js)")
	fmt.Println("      -ld-KEY=VALUE   Inject a compile-time global constant (see -ld section below)")
	fmt.Println("    Use -v to emit LLVM IR (.ll) files for analysis alongside the build.")
	fmt.Println("    For wasm32-wasi target, set $WASI_SYSROOT to your wasi-sysroot path.")
	fmt.Println("    Default: build current directory or workspace.noml projects")
	fmt.Println("    Examples:")
	fmt.Println("      no build")
	fmt.Println("      no build main.no")
	fmt.Println("      no build -o output main.no")
	fmt.Println("      no build -cc zig main.no")
	fmt.Println("      no build -target x86_64-linux-gnu main.no")
	fmt.Println("      no build -target wasm32-wasi main.no")
	fmt.Println("      no build --js main.no                     emit JavaScript (type erasure)")
	fmt.Println("      no build --js --browser main.no           emit browser JS + HTML wrapper")
	fmt.Println("      no build -ld-VERSION=0.1.2 main.no         inject VERSION as a global constant")
	fmt.Println("")
	fmt.Println("  no run [<file|dir>]          Build and run")
	fmt.Println("    If directory, requires main.no (entry point).")
	fmt.Println("    Flags:")
	fmt.Println("      -js            Use JS backend (run with node)")
	fmt.Println("      -browser       Open in browser (use with -js)")
	fmt.Println("    Examples:")
	fmt.Println("      no run                     build and run main.no in current dir")
	fmt.Println("      no run main.no             build and run main.no")
	fmt.Println("      no run -cc zig main.no     build and run with Zig compiler")
	fmt.Println("      no run --js main.no            build via JS backend then run with node")
	fmt.Println("      no run --js --browser main.no  build browser JS + HTML and open in browser")
	fmt.Println("")
	fmt.Println("  no test [<file>]            Run tests")
	fmt.Println("    Defaults to tests/ directory.")
	fmt.Println("    Flags:")
	fmt.Println("      -cc <s>       C compiler: clang (default), zig")
	fmt.Println("      -target <s>   Target triple for cross-compilation")
	fmt.Println("                      e.g. x86_64-linux-gnu, aarch64-macos-gnu,")
	fmt.Println("                      x86_64-windows-gnu, wasm32-wasi")
	fmt.Println("      -ld-KEY=VALUE  Inject a compile-time global constant (see -ld section below)")
	fmt.Println("    Examples:")
	fmt.Println("      no test")
	fmt.Println("      no test tests/my-test.no")
	fmt.Println("      no test -cc zig")
	fmt.Println("      no test -target x86_64-linux-gnu")
	fmt.Println("      no test -target wasm32-wasi")
	fmt.Println("")
	fmt.Println("  no vet [--strict] [<file|dir> ...]  Validate source files + lints")
	fmt.Println("    --strict               treat warnings/hints as errors")
	fmt.Println("    Examples:")
	fmt.Println("      no vet                     validate main.no in current dir")
	fmt.Println("      no vet main.no             validate main.no")
	fmt.Println("      no vet --strict src/std/   fail on any lint")
	fmt.Println("")
	fmt.Println("  no ast <file>          Print the parsed AST for debugging")
	fmt.Println("    Examples:")
	fmt.Println("      no ast main.no             print AST for main.no")
	fmt.Println("      no ast src/std/vec.no      print AST for vec.no")
	fmt.Println("")
	fmt.Println("  no env [KEY]        Print environment variables (like go env)")
	fmt.Println("    -w KEY=VALUE      Write a value to ~/no/env (config file)")
	fmt.Println("    -u KEY            Remove a value from ~/no/env")
	fmt.Println("    -l                List all known variable names")
	fmt.Println("    $NOENV overrides the config file path; env vars take precedence.")
	fmt.Println("")
	fmt.Println("  no info               Show environment and source directory info")
	fmt.Println("  no search <query>   Search community packages from the nohub registry")
	fmt.Println("  no info <pkg>       Show metadata of a registry package")
	fmt.Println("  no docs <pkg>       Print a registry package's documentation URL")
	fmt.Println("  Sources: ~/no/sources.noml  ($NOLANG_NOHUB_SOURCES overrides; -source <name> selects)")
	fmt.Println("")
	fmt.Println("  no add <tool>[:<version>]@<host>/<owner>/<repo>")
	fmt.Println("                    Add a dependency (prebuilt AST: <tool>-ast.zip)")
	fmt.Println("                    Version omitted = latest release; key written to")
	fmt.Println("                    package.noml is <tool>@<host>/<owner>/<repo>.")
	fmt.Println("    Examples:")
	fmt.Println("      no add nogit@github.com/lizongying/notools")
	fmt.Println("      no add nogit:v0.1.33@github.com/lizongying/notools")
	fmt.Println("      no add nogit@lizongying/notools   host defaults to github.com")
	fmt.Println("  no remove <pkg>     Remove a dependency")
	fmt.Println("  no update <pkg>     Update a specific dependency")
	fmt.Println("  no update-all        Update all dependencies")
	fmt.Println("  no list              List dependencies")
	fmt.Println("  no install [-u] [<tool>[:<version>]@<host>/<owner>/<repo>]")
	fmt.Println("                    Install a binary (store in ~/no/bin/, symlink in /usr/local/bin/)")
	fmt.Println("                    Downloads a prebuilt GitHub release asset for the platform")
	fmt.Println("                    that `no` runs on (<tool>-<os>-<arch>-<version>, e.g. nogit-darwin-arm64-v0.1.33).")
	fmt.Println("                    With no argument: build and install the current package.")
	fmt.Println("                    -u    force re-download and re-install")
	fmt.Println("    Examples:")
	fmt.Println("      no install nogit@github.com/lizongying/notools")
	fmt.Println("      no install nogit:v0.1.33@github.com/lizongying/notools")
	fmt.Println("      no install nogit@lizongying/notools   host defaults to github.com")
	fmt.Println("      no install -u nogit@github.com/lizongying/notools")
	fmt.Println("  no uninstall <name>")
	fmt.Println("                    Remove installed binary and symlink")
	fmt.Println("    Examples:")
	fmt.Println("      no uninstall nogit")
	fmt.Println("  no sync              Sync/download dependencies")
	fmt.Println("  no pack [-o <file>] [<dir|file.no>]")
	fmt.Println("                    Pack a module's AST as <tool>-ast.zip (gob + zip).")
	fmt.Println("                    Lexer+parser only — no LLVM toolchain, safe for CI.")
	fmt.Println("    Examples:")
	fmt.Println("      no pack                     pack current package -> dist/<name>-ast.zip")
	fmt.Println("      no pack -o nogit-ast.zip    explicit output path (CI friendly)")
	fmt.Println("      no pack nogit.no            pack a single source file")
	fmt.Println("  no pub [-o <file>]  Pack (same as no pack) and publish; registry upload")
	fmt.Println("                    is not implemented yet, so it only packs today")
	fmt.Println("")
	fmt.Println("  -ld-KEY=VALUE  Inject compile-time global constants (build, run, test)")
	fmt.Println("    Multiple -ld flags can be used. The -ld prefix is stripped, and")
	fmt.Println("    KEY=VALUE is injected as a top-level global constant in the Nolang")
	fmt.Println("    source, as if you had written `KEY = VALUE` at the top of main.no.")
	fmt.Println("")
	fmt.Println("    Value type inference:")
	fmt.Println("      - Integers (e.g. 42)         -> i64")
	fmt.Println("      - Floats   (e.g. 3.14)       -> f64")
	fmt.Println("      - Booleans (true/false)      -> bool")
	fmt.Println("      - Other    (e.g. 0.1.2)      -> str (single-quoted string literal)")
	fmt.Println("")
	fmt.Println("    Boolean shorthand: -ld-DEBUG (no =VALUE) is equivalent to -ld-DEBUG=true")
	fmt.Println("")
	fmt.Println("    Examples:")
	fmt.Println("      no build -ld-VERSION=0.1.2 -ld-NAME='nolang' main.no")
	fmt.Println("      no run -ld-DEBUG=true main.no")
	fmt.Println("      no run -ld-RELEASE main.no")
	fmt.Println("")
	fmt.Println("")
}

// verbose 為全局 -v 旗標
var verbose = false

// version is injected at build time via -ldflags
var version = "dev"

// buildDate is injected at build time via -ldflags
var buildDate = ""

// parseLDFlags extracts all -ld-KEY=VALUE arguments from the given args slice.
// It returns a map of KEY→VALUE pairs and a filtered slice with -ld arguments removed.
// The -ld prefix is stripped: "-ld-VERSION=0.1.2" → {"VERSION": "0.1.2"}.
// Multiple -ld flags are allowed: -ld-VERSION=0.1.2 -ld-DEBUG=true
func parseLDFlags(args []string) (map[string]string, []string) {
	ldFlags := map[string]string{}
	var filtered []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-ld-") {
			// Strip the "-ld-" prefix, parse KEY=VALUE
			kv := arg[4:] // remove "-ld-"
			if kv == "" {
				// Just "-ld-" with no key, skip
				continue
			}
			idx := strings.IndexByte(kv, '=')
			if idx < 0 {
				// No '=' sign: treat as boolean true flag: -ld-DEBUG → {"DEBUG": "true"}
				ldFlags[kv] = "true"
			} else {
				key := kv[:idx]
				val := kv[idx+1:]
				if key != "" {
					ldFlags[key] = val
				}
			}
		} else {
			filtered = append(filtered, arg)
		}
	}
	return ldFlags, filtered
}

// parseLLVMCAPIFlag 摘出 --llvm-capi / -llvm-capi 旗標，轉寫成環境變數
// NOLANG_LLVM_CAPI，讓 build / run / test 三個命令共用同一個開關，而無需在各自的
// FlagSet 裡重複定義（與 -ld-KEY=VALUE 的預處理慣例一致：旗標解析前先從 args 摘出）。
//
// 對應後端：非 debug（未加 -v）模式下改用 LLVM C API 在進程內把 IR 編成 .o。
// 默認關閉；且只有以 `make no-capi`（-tags llvm_capi）構建的二進位才真正可用，
// 否則會印一行 warning 並回退到既有 clang 路徑。
func parseLLVMCAPIFlag(args []string) []string {
	var filtered []string
	for _, arg := range args {
		switch strings.ToLower(arg) {
		case "--llvm-capi", "-llvm-capi", "--llvm-capi=1", "-llvm-capi=1", "--llvm-capi=on", "-llvm-capi=on":
			nllvmapi.SetEnabled(true)
		case "--llvm-capi=0", "-llvm-capi=0", "--llvm-capi=off", "-llvm-capi=off":
			nllvmapi.SetEnabled(false)
		default:
			filtered = append(filtered, arg)
		}
	}
	return filtered
}

func versionCommand() {
	if buildDate != "" {
		if sec, err := strconv.ParseInt(buildDate, 10, 64); err == nil {
			t := time.Unix(sec, 0).UTC()
			fmt.Printf("%s %s(%s)\n", localizedVersionLabel(), version, t.Format("2006-01-02 15:04:05"))
			return
		}
	}
	fmt.Printf("%s %s\n", localizedVersionLabel(), version)
}

// envCommand implements `no env`, modelled on `go env`:
//
//	no env                       print all known variables with their origin
//	no env KEY                   print one value (bare, for shell substitution)
//	no env -w KEY=VALUE [KEY=…]  persist values to ~/no/env
//	no env -u KEY [KEY…]         remove values from ~/no/env
//	no env -l                    list known variable names
func envCommand(args []string) {
	mode := "print" // print | query | write | unset | list
	var keys []string

	for _, arg := range args {
		switch {
		case arg == "-w" || arg == "--write":
			mode, keys = "write", nil
		case arg == "-u" || arg == "--unset":
			mode, keys = "unset", nil
		case arg == "-l" || arg == "--list":
			mode, keys = "list", nil
		case arg == "-h" || arg == "--help":
			fmt.Println(i18n.P("noenv001", "Usage:"))
			fmt.Println(i18n.P("noenv002", "  no env                    print all variables and their values"))
			fmt.Println(i18n.P("noenv003", "  no env KEY                print the value of one variable"))
			fmt.Println(i18n.P("noenv004", "  no env -w KEY=VALUE       write a value to ~/no/env"))
			fmt.Println(i18n.P("noenv005", "  no env -u KEY             remove a value from ~/no/env"))
			fmt.Println(i18n.P("noenv006", "  no env -l                 list all known variable names"))
			fmt.Println(i18n.P("noenv007", "  Config file: ~/no/env ($NOENV overrides)"))
			return
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(os.Stderr, "no env: %s %q\n", i18n.P("noenv008", "unknown flag"), arg)
			os.Exit(2)
		default:
			if mode == "print" {
				mode = "query"
			}
			keys = append(keys, arg)
		}
	}

	switch mode {
	case "list":
		for _, name := range envconfig.SortedNames() {
			fmt.Println(name)
		}
	case "write":
		if len(keys) == 0 {
			fmt.Fprintln(os.Stderr, i18n.P("noenv009", "no env -w requires KEY=VALUE"))
			os.Exit(2)
		}
		for _, spec := range keys {
			eq := strings.IndexByte(spec, '=')
			if eq <= 0 {
				fmt.Fprintf(os.Stderr, "no env: %s %q\n", i18n.P("noenv010", "expected KEY=VALUE, got"), spec)
				os.Exit(2)
			}
			if err := envconfig.Set(spec[:eq], spec[eq+1:]); err != nil {
				fmt.Fprintf(os.Stderr, "no env: %v\n", err)
				os.Exit(1)
			}
		}
	case "unset":
		if len(keys) == 0 {
			fmt.Fprintln(os.Stderr, i18n.P("noenv011", "no env -u requires KEY"))
			os.Exit(2)
		}
		for _, name := range keys {
			if err := envconfig.Unset(name); err != nil {
				fmt.Fprintf(os.Stderr, "no env: %v\n", err)
				os.Exit(1)
			}
		}
	case "query":
		if len(keys) != 1 {
			fmt.Fprintln(os.Stderr, i18n.P("noenv013", "no env KEY takes exactly one variable name"))
			os.Exit(2)
		}
		name := keys[0]
		if !envconfig.Known(name) {
			fmt.Fprintf(os.Stderr, "no env: %s %q\n", i18n.P("noenv012", "unknown variable"), name)
			os.Exit(1)
		}
		value, _ := envconfig.LookupValue(name)
		fmt.Println(value)
	default:
		cfg, env := envconfig.Snapshots()
		envconfig.Print(os.Stdout, cfg, env)
	}
}

func infoCommand() {
	// Labels are resolved first so the value column can be as wide as the widest
	// label of THIS language: German or Japanese labels overflow a fixed 13-column
	// field, and a clipped column would no longer line up. English stays at 13.
	versionLbl := localizedVersionLabel()
	binaryLbl := i18n.P("z26oe20t", "binary:")
	stdSourceLbl := i18n.P("wo8qw0ac", "std source:")
	sourceLbl := i18n.P("tdkcr7i9", "source:")
	workdirLbl := i18n.P("4dquj9mu", "workdir:")
	stdModulesLbl := i18n.P("qkj01y3s", "std modules:")
	resolvedLbl := i18n.P("jlv0jw10", "resolved:")
	width := infoWidth(versionLbl, binaryLbl, stdSourceLbl, sourceLbl, workdirLbl, stdModulesLbl)

	// Version
	label := infoLabel(versionLbl, width)
	if buildDate != "" {
		if sec, err := strconv.ParseInt(buildDate, 10, 64); err == nil {
			t := time.Unix(sec, 0).UTC()
			fmt.Printf("%s%s (%s)\n", label, version, t.Format("2006-01-02 15:04:05"))
		} else {
			fmt.Printf("%s%s\n", label, version)
		}
	} else {
		fmt.Printf("%s%s\n", label, version)
	}

	// Binary path
	if exe, err := os.Executable(); err == nil {
		fmt.Printf("%s%s\n", infoLabel(binaryLbl, width), exe)
	}

	// Std library source directory
	stdDir, stdSrc := nbuild.GetStdSourceDir()
	fmt.Printf("%s%s\n", infoLabel(stdSourceLbl, width), stdDir)
	stdSuffix := ""
	if stdSrc == "env" {
		stdSuffix = fmt.Sprintf(" ($%s)", pkg.NOLANG_STD_SRC)
	}
	fmt.Printf("  %s%s%s\n", infoLabel(resolvedLbl, width-2),
		fmt.Sprintf(i18n.P("exeja3ad", "via %s"), resolvedSourceLabel(stdSrc)), stdSuffix)

	// Source directory (third-party / local development)
	srcDir, srcSrc := nbuild.GetSourceDir()
	fmt.Printf("%s%s\n", infoLabel(sourceLbl, width), srcDir)
	srcSuffix := ""
	if srcSrc == "env" {
		srcSuffix = fmt.Sprintf(" ($%s)", pkg.NOLANG_SRC)
	}
	fmt.Printf("  %s%s%s\n", infoLabel(resolvedLbl, width-2),
		fmt.Sprintf(i18n.P("exeja3ad", "via %s"), resolvedSourceLabel(srcSrc)), srcSuffix)

	// Environment variables
	notSet := i18n.P("oyfkw3qi", "(not set)")
	stdEnvVal := os.Getenv(pkg.NOLANG_STD_SRC)
	if stdEnvVal != "" {
		fmt.Printf("$%s: %s\n", pkg.NOLANG_STD_SRC, stdEnvVal)
	} else {
		fmt.Printf("$%s: %s\n", pkg.NOLANG_STD_SRC, notSet)
	}
	srcEnvVal := os.Getenv(pkg.NOLANG_SRC)
	if srcEnvVal != "" {
		fmt.Printf("$%s:  %s\n", pkg.NOLANG_SRC, srcEnvVal)
	} else {
		fmt.Printf("$%s:  %s\n", pkg.NOLANG_SRC, notSet)
	}

	// Working directory
	if cwd, err := os.Getwd(); err == nil {
		fmt.Printf("%s%s\n", infoLabel(workdirLbl, width), cwd)
	}

	// Std module count
	modules := checker.GetStdModules()
	fmt.Printf("%s%d\n", infoLabel(stdModulesLbl, width), len(modules))

	// Package info (if in a project)
	cwd, _ := os.Getwd()
	if pkg, _ := nbuild.LoadPackage(cwd); pkg != nil {
		fmt.Println()
		fmt.Println(i18n.P("v8tulbl4", "project:"))
		fmt.Printf("  %s%s\n", infoLabel(i18n.P("4bopl5am", "root:"), width-2), pkg.RootDir)
		if len(pkg.Dependencies) > 0 {
			fmt.Printf("  %s%d\n", infoLabel(i18n.P("3xe1wjrw", "deps:"), width-2), len(pkg.Dependencies))
			for name, ver := range pkg.Dependencies {
				fmt.Printf("    %s@%s\n", name, ver)
			}
		}
	}
}

// resolvedSourceLabel renders one of the provenance identifiers that
// package.GetStdSourceDir / GetSourceDir return ("env", "binary", "default").
//
// Those strings are a return-value contract (stdpath.go documents them and the
// resolver compares against them), so they stay stable ASCII identifiers; only
// the human-facing rendering in `no info` is translated. An unknown value falls
// through verbatim rather than becoming an empty label.
func resolvedSourceLabel(source string) string {
	switch source {
	case "env":
		return i18n.P("k3envsrc", "env")
	case "binary":
		return i18n.P("b1narysr", "binary")
	case "default":
		return i18n.P("d4faltsr", "default")
	}
	return source
}

// infoLabel 把 `no info` 的标签右侧补空格到固定显示宽度，让取值列在各种语言下
// 都对齐：东亚全角字符（CJK 汉字、假名、谚文、全角标点）按 2 列计，其余按 1 列
// 计。英文标签本身已按 13 列排版，所以补空后输出与旧格式逐字节相同。
func infoLabel(text string, width int) string {
	w := 0
	for _, r := range text {
		if wideRune(r) {
			w += 2
		} else {
			w++
		}
	}
	if w >= width {
		return text + " "
	}
	return text + strings.Repeat(" ", width-w)
}

// infoWidth 返回 `no info` 取值列的宽度：最宽标签的显示宽度再加一列空格。
// 英文标签最宽为 12 列（"std modules:"），因此结果仍是 13，与旧输出逐字节相同。
func infoWidth(labels ...string) int {
	max := 0
	for _, s := range labels {
		w := 0
		for _, r := range s {
			if wideRune(r) {
				w += 2
			} else {
				w++
			}
		}
		if w > max {
			max = w
		}
	}
	return max + 1
}

// wideRune 报告 r 在等宽终端里是否占两列（East Asian Wide / Fullwidth）。
func wideRune(r rune) bool {
	switch {
	case r < 0x1100:
		return false
	case r <= 0x115F, r == 0x2329, r == 0x232A,
		r >= 0x2E80 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE30 && r <= 0xFE6F,
		r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1F64F,
		r >= 0x1F900 && r <= 0x1F9FF,
		r >= 0x20000 && r <= 0x3FFFD:
		return true
	}
	return false
}

func initProject() {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}

	// `no init` only defines the workspace: it creates workspace.noml (if missing)
	// and does NOT generate a package.noml. Packages are added later via `no new`.
	createWorkspaceFile()

	fmt.Printf(i18n.P("l332fwh9", "Workspace initialized in %s\n"), dir)
	fmt.Println("")
	fmt.Println(i18n.P("tho8xc47", "Files created:"))
	fmt.Println(i18n.P("nzkc7scw", "  - workspace.noml (workspace definition)"))
	fmt.Println("")
	fmt.Println(i18n.P("glytw3eo", "Next: create a package with `no new <name>`"))
}

// defaultCompilerVersion is written into newly generated package.noml files.
// "latest" tracks the newest compiler release instead of pinning a version.
const defaultCompilerVersion = "latest"

// newProjectConfig builds the manifest config for `no new <name>`.
func newProjectConfig(name string, gitInfo GitInfo) ProjectConfig {
	return ProjectConfig{
		Name:         name,
		Publish:      true,
		Author:       gitInfo.Author,
		Email:        gitInfo.Email,
		Repository:   gitInfo.Repository,
		Homepage:     gitInfo.Homepage,
		Dependencies: map[string]string{},
		Compiler: CompilerConfig{
			Version: defaultCompilerVersion,
		},
	}
}

func newProject(name string) {
	// Register this package in the workspace (defined by `no init`) before changing
	// into the new package directory. The package directory itself is created next.
	registerPackageInWorkspace(name)

	err := os.MkdirAll(name, 0755)
	if err != nil {
		fmt.Printf(i18n.P("i56j6g3g", "Error creating directory: %v\n"), err)
		return
	}

	err = os.Chdir(name)
	if err != nil {
		fmt.Printf(i18n.P("gx8l0tdu", "Error changing directory: %v\n"), err)
		return
	}

	// 從 git 和環境變數中探測作者、郵箱、倉庫等信息
	gitInfo := detectGitInfo()

	config := newProjectConfig(name, gitInfo)

	createConfigFile(config)
	createMainFile()
	createSrcDirectory()
	createLibFile(name)
	createTestDirectory()

	fmt.Printf(i18n.P("fcs3wo7u", "Package created: %s\n"), name)
	fmt.Println("")
	fmt.Println(i18n.P("tho8xc47", "Files created:"))
	fmt.Println(i18n.P("qh4i3y4v", "  - package.noml (package configuration)"))
	fmt.Println(i18n.P("gszz9tke", "  - main.no (main entry file)"))
	fmt.Println(i18n.P("2bg0n0e0", "  - lib.no (library export file)"))
	fmt.Println(i18n.P("is8zuoph", "  - src/ (source directory)"))
	fmt.Println(i18n.P("j00dw84u", "  - tests/ (test directory)"))
	fmt.Println("")
	if gitInfo.Author != "" || gitInfo.Email != "" || gitInfo.Repository != "" {
		fmt.Println(i18n.P("4r3ghy7k", "Pre-filled from git/environment:"))
		if gitInfo.Author != "" {
			fmt.Printf(i18n.P("7camjpuc", "  author:     %s\n"), gitInfo.Author)
		}
		if gitInfo.Email != "" {
			fmt.Printf(i18n.P("o2lua0kh", "  email:      %s\n"), gitInfo.Email)
		}
		if gitInfo.Repository != "" {
			fmt.Printf(i18n.P("1iye2j55", "  repository: %s\n"), gitInfo.Repository)
		}
		if gitInfo.Homepage != "" {
			fmt.Printf(i18n.P("ygsvytn5", "  homepage:   %s\n"), gitInfo.Homepage)
		}
		fmt.Println("")
	}
	fmt.Printf(i18n.P("h8dvlp9i", "Registered '%s' in workspace.noml\n"), name)
}

func createConfigFile(config ProjectConfig) {

	content := renderPackageNoml(config)

	err := os.WriteFile(pkg.PackageManifestName, []byte(content), 0644)
	if err != nil {
		fmt.Printf(i18n.P("v57cjup3", "Error writing config file: %v\n"), err)
	}
}

// GitInfo holds author/repository information detected from git config and environment.
type GitInfo struct {
	Author     string
	Email      string
	Repository string
	Homepage   string
}

// detectGitInfo tries to obtain author name, email, and repository URL from:
//  1. `git config user.name` / `git config user.email` / `git config remote.origin.url`
//  2. Environment variables: $GIT_AUTHOR_NAME, $GIT_AUTHOR_EMAIL,
//     $USER (or $USERNAME on Windows), $EMAIL
//
// For remote URLs in SSH format (git@host:org/repo.git) or HTTPS format,
// the homepage is derived as an https URL.
func detectGitInfo() GitInfo {
	var info GitInfo

	// --- Author ---
	// 優先使用 git config user.name
	if out, err := exec.Command("git", "config", "user.name").Output(); err == nil {
		info.Author = strings.TrimSpace(string(out))
	}
	// 回退到環境變數
	if info.Author == "" {
		info.Author = os.Getenv("GIT_AUTHOR_NAME")
	}
	if info.Author == "" {
		info.Author = os.Getenv("USER")
	}
	if info.Author == "" {
		info.Author = os.Getenv("USERNAME")
	}

	// --- Email ---
	if out, err := exec.Command("git", "config", "user.email").Output(); err == nil {
		info.Email = strings.TrimSpace(string(out))
	}
	if info.Email == "" {
		info.Email = os.Getenv("GIT_AUTHOR_EMAIL")
	}
	if info.Email == "" {
		info.Email = os.Getenv("EMAIL")
	}

	// --- Repository & Homepage ---
	if out, err := exec.Command("git", "config", "remote.origin.url").Output(); err == nil {
		repoURL := strings.TrimSpace(string(out))
		if repoURL != "" {
			info.Repository = repoURL
			info.Homepage = gitURLToHTTPS(repoURL)
		}
	}

	return info
}

// gitURLToHTTPS converts a git remote URL (SSH or HTTPS) to an https:// URL suitable
// for the "homepage" field. Returns "" if the URL cannot be normalized.
//
//	git@github.com:org/repo.git  -> https://github.com/org/repo
//	https://github.com/org/repo.git -> https://github.com/org/repo
//	git@gitlab.com:org/repo.git  -> https://gitlab.com/org/repo
func gitURLToHTTPS(url string) string {
	url = strings.TrimSpace(url)

	// SSH format: git@host:org/repo.git
	if strings.HasPrefix(url, "git@") || strings.HasPrefix(url, "ssh://") {
		// git@host:path -> host/path
		s := strings.TrimPrefix(url, "ssh://")
		s = strings.TrimPrefix(s, "git@")
		s = strings.Replace(s, ":", "/", 1)
		// 移除 .git 後綴
		s = strings.TrimSuffix(s, ".git")
		return "https://" + s
	}

	// HTTPS format: https://github.com/org/repo.git
	if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
		return strings.TrimSuffix(url, ".git")
	}

	return ""
}

func createMainFile() {
	content := `// Main entry point
print('Hello, Nolang!')
`
	err := os.WriteFile("main.no", []byte(content), 0644)
	if err != nil {
		fmt.Printf(i18n.P("cw8xkrj9", "Error writing main file: %v\n"), err)
	}
}

// createWorkspaceFile generates a workspace.noml in the current directory if one
// does not already exist. A freshly initialized workspace starts empty (no packages
// yet); packages are added via `no new`, which also registers them here. An existing
// workspace.noml is never overwritten.
func createWorkspaceFile() {
	wsFile := pkg.WorkspaceFileName
	if _, err := os.Stat(wsFile); err == nil {
		// workspace.noml already exists; keep the user's configuration intact.
		return
	}
	content := `{
}
`
	if err := os.WriteFile(wsFile, []byte(content), 0644); err != nil {
		fmt.Printf(i18n.P("sh7h3f59", "Error writing workspace file: %v\n"), err)
	}
}

// registerPackageInWorkspace records the new package in the nearest workspace.noml
// (searched upward from the current directory). If no workspace.noml is found, one
// is created in the current directory so the package is always registered.
func registerPackageInWorkspace(name string) {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	wsRoot, ok := findWorkspaceRoot(cwd)
	if !ok {
		// No workspace.noml found anywhere upward; create one in cwd.
		wsRoot = cwd
	}

	wsFile := filepath.Join(wsRoot, pkg.WorkspaceFileName)
	ws := map[string]string{}
	if raw, err := os.ReadFile(wsFile); err == nil && len(raw) > 0 {
		// Use the noml parser so that ';' comments and string values are
		// handled natively without json.Unmarshal.
		parsed, perr := nomlParseMap(raw)
		if perr != nil {
			fmt.Printf(i18n.P("qa8z0cwo", "Warning: parsing workspace.noml: %v\n"), perr)
		} else {
			ws = parsed
		}
	}
	if ws == nil {
		ws = make(map[string]string)
	}

	rel, err := filepath.Rel(wsRoot, filepath.Join(cwd, name))
	if err != nil {
		rel = name
	}
	ws[name] = "./" + rel

	if err := os.WriteFile(wsFile, []byte(nomlMarshalMap(ws)), 0644); err != nil {
		fmt.Printf(i18n.P("sh7h3f59", "Error writing workspace file: %v\n"), err)
	}
}

// findWorkspaceRoot walks up from start looking for a workspace.noml file.
func findWorkspaceRoot(start string) (string, bool) {
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, pkg.WorkspaceFileName)); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

// resolveRunTarget interprets the `no run` positional argument as one of:
//  1. an existing .no file                 -> run that file
//  2. an existing directory                -> run its main.no
//  3. a package name in the nearest workspace.noml -> run that package's main.no
//
// An empty argument (or ".") defaults to the current directory (folder semantics).
// It returns the path to the entry .no file to build & run, or an error if the
// argument does not match any of the three forms.
func resolveRunTarget(arg string) (string, error) {
	// 無參數或 "."：目前目錄（資料夾語意）。
	if arg == "" || arg == "." {
		if _, werr := os.Stat(pkg.WorkspaceFileName); werr == nil {
			if _, merr := os.Stat("main.no"); merr != nil {
				return "", i18n.Errorf("o41t34tn", "current directory is a workspace root with no main.no; run a package with: no run <package>")
			}
		}
		return ".", nil
	}

	// 1. 已存在的檔案
	if info, err := os.Stat(arg); err == nil && !info.IsDir() {
		return arg, nil
	}

	// 2. 已存在的資料夾 -> 其 main.no
	if info, err := os.Stat(arg); err == nil && info.IsDir() {
		mainPath := filepath.Join(arg, "main.no")
		if _, err := os.Stat(mainPath); err != nil {
			return "", i18n.Errorf("zpgykko6", "main.no not found in %s", arg)
		}
		if p, _ := nbuild.LoadPackage(arg); p != nil && p.IsIgnored(mainPath) {
			return "", fmt.Errorf("entry file %s is ignored by package.noml", mainPath)
		}
		return mainPath, nil
	}

	// 3. 最近 workspace.noml 中註冊的套件名稱
	if cwd, err := os.Getwd(); err == nil {
		if wsRoot, ok := findWorkspaceRoot(cwd); ok {
			wsFile := filepath.Join(wsRoot, pkg.WorkspaceFileName)
			if raw, rerr := os.ReadFile(wsFile); rerr == nil && len(raw) > 0 {
				ws, perr := nomlParseMap(raw)
				if perr == nil && len(ws) > 0 {
					if rel, found := ws[arg]; found {
						dir := rel
						if !filepath.IsAbs(dir) {
							dir = filepath.Join(wsRoot, rel)
						}
						mainPath := filepath.Join(dir, "main.no")
						if _, serr := os.Stat(mainPath); serr != nil {
							return "", i18n.Errorf("cccby88i", "main.no not found in package %q (%s)", arg, dir)
						}
						if p, _ := nbuild.LoadPackage(dir); p != nil && p.IsIgnored(mainPath) {
							return "", fmt.Errorf("entry file %s is ignored by package.noml", mainPath)
						}
						return mainPath, nil
					}
				}
			}
		}
	}

	return "", i18n.Errorf("sgk4yra9", "no such file, directory, or package: %s", arg)
}

func createGitIgnore() {
	content := `# Nolang project
dist/

# IDE
.vscode/
.idea/

# vim swap
*.sw[ponm]
*~

# OS
.DS_Store
Thumbs.db
`
	err := os.WriteFile(".gitignore", []byte(content), 0644)
	if err != nil {
		fmt.Printf(i18n.P("dufa8bnf", "Error writing .gitignore: %v\n"), err)
	}
}

func createSrcDirectory() {
	err := os.MkdirAll("src", 0755)
	if err != nil {
		fmt.Printf(i18n.P("1rk772tt", "Error creating src directory: %v\n"), err)
		return
	}

	content := `; Example module
greet = (name str) {
    print('Hello, ' - name)
}
`
	err = os.WriteFile("src/utils.no", []byte(content), 0644)
	if err != nil {
		fmt.Printf(i18n.P("m4re9802", "Error writing utils.no: %v\n"), err)
	}
}

func createLibFile(name string) {
	content := fmt.Sprintf(`; Export declarations
@ %s/src/utils.greet greet
`, name)
	err := os.WriteFile("lib.no", []byte(content), 0644)
	if err != nil {
		fmt.Printf(i18n.P("qagmala2", "Error writing lib.no: %v\n"), err)
	}
}

func createTestDirectory() {
	err := os.MkdirAll("tests", 0755)
	if err != nil {
		fmt.Printf(i18n.P("7f6c9808", "Error creating tests directory: %v\n"), err)
		return
	}

	content := `; Test example
; test-greet = () {
;     print('test passed')
; }
`
	err = os.WriteFile("tests/test.no", []byte(content), 0644)
	if err != nil {
		fmt.Printf(i18n.P("202eioh0", "Error writing test file: %v\n"), err)
	}
}

// addDependency 加入一個依賴，spec 與 `no install` 同形：
//
//	<tool>[:<version>]@<host>/<owner>/<repo>
//
// package.noml 裡的鍵是 `<tool>@<host>/<owner>/<repo>`，值是具體版本
// （省略版本時查 releases/latest 解析成具體 tag，不寫 "*"，避免下次解析漂移）。
func addDependency(specStr string) {
	spec, err := pkg.ParseToolSpec(specStr)
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}

	version := spec.Version
	if version == "" {
		version, err = pkg.LatestReleaseTag(spec.Host, spec.Owner, spec.Repo)
		if err != nil {
			fmt.Printf(i18n.P("amyp0ig8", "Error resolving latest release: %v\n"), err)
			return
		}
		fmt.Printf(i18n.P("b3ucznjm", "Latest release of %s/%s: %s\n"), spec.Owner, spec.Repo, version)
	}

	config, err := loadProjectConfig()
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}
	if config.Dependencies == nil {
		config.Dependencies = make(map[string]string)
	}

	key := spec.DepKey()
	config.Dependencies[key] = version
	createConfigFile(*config)
	refreshSumAfterChange(config.Dependencies)
	fmt.Printf(i18n.P("20xgyqyu", "Added dependency: %s = %s\n"), key, version)
	fmt.Printf(i18n.P("76fao0mm", "  asset: %s\n"), pkg.ReleaseASTZipURL(spec, version))
}

func loadProjectConfig() (*ProjectConfig, error) {
	data, err := os.ReadFile(pkg.PackageManifestName)
	if err != nil {
		return nil, i18n.Errorf("hr40fh5v", "package.noml not found. Run 'no new <name>' to create a package, or cd into a package directory")
	}
	return nomlParseProjectConfig(data)
}

func removeDependency(name string) {
	config, err := loadProjectConfig()
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}
	if config.Dependencies == nil {
		fmt.Println(i18n.P("nejhwtgd", "No dependencies found."))
		return
	}
	if _, ok := config.Dependencies[name]; !ok {
		fmt.Printf(i18n.P("oaslpd20", "Dependency %q not found.\n"), name)
		return
	}
	delete(config.Dependencies, name)
	createConfigFile(*config)
	refreshSumAfterChange(config.Dependencies)
	fmt.Printf(i18n.P("c6eld4s3", "Removed dependency: %s\n"), name)
}

// resolvedDepVersion 計算依賴鍵更新後應寫回 package.noml 的版本。
//
// 預編 AST 依賴鍵（<tool>@<host>/<owner>/<repo>，如
// glossary@github.com/lizongying/nolang）有對應的 GitHub release，查 releases/latest
// 得到具體 tag 並寫回——與 add / install 的語義一致，避免把 latest / * 寫進 manifest
// 造成下次解析漂移。其餘鍵（本地路徑、workspace 套件、普通原始碼依賴）沒有單一
// release tag 可尋，維持 "*"（見 pkg.warnWorkspaceDepVersion 的約定）。
//
// latest 以參數注入，便於單測不依賴網路。
func resolvedDepVersion(key string, latest func(host, owner, repo string) (string, error)) (string, error) {
	if !pkg.IsASTDependencyKey(key) {
		return "*", nil
	}
	spec, err := pkg.ParseToolSpec(key)
	if err != nil {
		return "", err
	}
	return latest(spec.Host, spec.Owner, spec.Repo)
}

func updateDependency(key string) {
	config, err := loadProjectConfig()
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}
	if _, ok := config.Dependencies[key]; !ok {
		fmt.Printf(i18n.P("t5l89pst", "Dependency %s not found.\n"), key)
		return
	}
	newVer, err := resolvedDepVersion(key, pkg.LatestReleaseTag)
	if err != nil {
		fmt.Printf(i18n.P("amyp0ig8", "Error resolving latest release: %v\n"), err)
		return
	}
	config.Dependencies[key] = newVer
	createConfigFile(*config)
	refreshSumAfterChange(config.Dependencies)
	fmt.Printf(i18n.P("0lur3tbm", "Updated %s\n"), key)
	fmt.Printf("  version: %s\n", newVer)
}

func updateAllDependencies() {
	config, err := loadProjectConfig()
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}
	if len(config.Dependencies) == 0 {
		fmt.Println(i18n.P("uvvox4pk", "No dependencies to update."))
		return
	}
	fmt.Println(i18n.P("ex8l4y2k", "Updating dependencies..."))
	for name := range config.Dependencies {
		newVer, err := resolvedDepVersion(name, pkg.LatestReleaseTag)
		if err != nil {
			// 不寫回：避免部分依賴已改、部分未改的不一致狀態。
			fmt.Printf(i18n.P("amyp0ig8", "Error resolving latest release: %v\n"), err)
			return
		}
		config.Dependencies[name] = newVer
		fmt.Printf(i18n.P("7mckxr6e", "  Updated %s\n"), name)
	}
	createConfigFile(*config)
	refreshSumAfterChange(config.Dependencies)
	fmt.Println(i18n.P("61bm2pzr", "All dependencies updated to latest."))
}

func listDependencies() {
	config, err := loadProjectConfig()
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}
	if len(config.Dependencies) == 0 {
		fmt.Println(i18n.P("xmd4iv30", "No dependencies."))
		return
	}
	fmt.Println(i18n.P("ufqsnwdw", "Dependencies:"))
	for name, version := range config.Dependencies {
		fmt.Printf("  %s: %s\n", name, version)
	}
}

func syncDependencies() {
	fmt.Println(i18n.P("vhmg22wa", "Syncing dependencies..."))

	p, err := nbuild.LoadPackage(".")
	if err != nil {
		fmt.Printf(i18n.P("060maaj0", "Error: %v\n"), err)
		return
	}
	if p == nil {
		fmt.Println(i18n.P("ibiol93t", "Error: package.noml not found. Run 'no new <name>' to create a package, or cd into a package directory"))
		return
	}
	if len(p.Dependencies) == 0 {
		fmt.Println(i18n.P("tnj4py6b", "No dependencies to sync."))
		return
	}

	graph, err := p.EnsureDependencies(10)
	if err != nil {
		fmt.Printf(i18n.P("8y7pdnc9", "Error syncing dependencies: %v\n"), err)
		return
	}

	count := len(graph.Resolved())

	// 預編 AST 依賴不進依賴圖（沒有原始碼套件可下載），在這裡單獨預取
	// <tool>-ast.zip 並解壓快取到 ~/no/cache/ast/...，讓後續編譯離線可用。
	// 一個包可含多模組：一次抓整包並註冊全部模組，不逐模組重複下載。
	// workspace.noml 有可用本機覆寫時略過下載（編譯期改用本機原始碼）。
	astCount := 0
	for key, ver := range p.Dependencies {
		if !pkg.IsASTDependencyKey(key) {
			continue
		}
		if _, found, err := pkg.ResolveASTWorkspaceOverride(key, p.WorkspaceRoot()); err == nil && found {
			// 本機覆寫可用：編譯期會用本機原始碼，不必預取 ast.zip。
			// 沿用既有 xev7d0na 文案（含換行），避免 i18n key 映射到兩種文本。
			fmt.Printf(i18n.P("xev7d0na", "  ast  %s %s\n"), key, ver+" (workspace override)")
			continue
		}
		spec, err := pkg.ParseToolSpec(key)
		if err != nil {
			fmt.Printf(i18n.P("dupns7pb", "Error syncing AST dependency %s: %v\n"), key, err)
			return
		}
		set, err := mmast.FetchModuleSet(spec, ver)
		if err != nil {
			fmt.Printf(i18n.P("dupns7pb", "Error syncing AST dependency %s: %v\n"), key, err)
			return
		}
		if len(set.Modules) == 0 {
			fmt.Printf(i18n.P("zz69r7h9", "Error syncing AST dependency %s: empty module\n"), key)
			return
		}
		mmast.RegisterModuleAST(key, set)
		astCount++
		fmt.Printf(i18n.P("xev7d0na", "  ast  %s %s\n"), key, ver)
	}
	count += astCount

	fmt.Printf(i18n.P("xj7auj8a", "Synced %d dependencies.\n"), count)
	fmt.Println(i18n.P("kvp8bxoc", "Lock file and integrity sums saved."))
}

// nolangBinDir 返回 ~/no/bin 目錄
func nolangBinDir() string {
	return filepath.Join(nbuild.NoHomeDir(), "bin")
}

// stdinIsPiped 報告 stdin 是否為管道或重定向（非交互式終端）。
// 用於區分 `echo 'x=1' | no fmt`（管道）和直接運行 `no fmt`（終端）。
func stdinIsPiped() bool {
	stat, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	// char device = 交互式終端；管道/重定向不是 char device
	return (stat.Mode() & os.ModeCharDevice) == 0
}

func fmtCommand(args []string) {
	fs := flag.NewFlagSet("fmt", flag.ExitOnError)
	writeInPlace := fs.Bool("w", false, i18n.P("e0r5thlw", "write result to source file"))
	diffMode := fs.Bool("d", false, i18n.P("k3g4ofs4", "output colored diff instead of formatted result"))
	fixClass := fs.String("fix", "", i18n.P("7usot77o", "apply automatic fixes for one problem class: 'overflow' (adds #{overflow=wrap} to unannotated integer arithmetic), 'redundant' (removes type annotations that equal the inferred type, e.g. `x str = ''` -> `x = ''`), 'match' (adds the missing nil/err arms to non-exhaustive option matches), or 'unwrap' (consumes option bindings that are never propagated or unwrapped: `x ?= expr` when the function already has a ?T result, otherwise `x-opt = expr` + a statement match `x-opt: { ok -> x = it -> }` on the following lines), or 'main' (omits a top-level `main = () { ... }` wrapper by hoisting its body statements to the top level; skipped when main has params/results or a direct return)"))
	loopStyle := fs.String("loop-style", "prefix", i18n.P("en9zq76f", "default loop spelling: 'prefix' -> '(cond) { }', 'N * { }', '!! { }', '! { }'; 'suffix' -> '{ } (cond)', '{ } * N', '{ } (true)', '{ } ()'"))
	mdMode := fs.Bool("md", false, i18n.P("aze4pgle", "also format Nolang code blocks inside Markdown files (.md/.mdx)"))
	fs.Usage = func() {
		fmt.Println(i18n.P("6svrp0le", "Usage: no fmt [flags] <file|dir>"))
		fmt.Println("")
		fmt.Println(i18n.P("es55egn6", "Format Nolang source files."))
		fmt.Println(i18n.P("kfxfk3n1", "When no file/dir is given and stdin is a terminal:"))
		fmt.Println(i18n.P("b9iqtopl", "  - if workspace.noml exists, format all its project dirs;"))
		fmt.Println(i18n.P("gccy7ull", "  - otherwise, default to the current directory."))
		fmt.Println(i18n.P("63lrmg48", "When stdin is piped (e.g. echo 'x=1' | no fmt), reads from stdin."))
		fmt.Println(i18n.P("uzugz5vn", "Directories are processed recursively automatically."))
		fmt.Println("")
		// 整段作為**一條**消息：它是同一個說明，拆成多條會把譯文的語序切碎
		// （每種語言的斷句位置不同），也讓 catalog 多出一堆半句。genen 要求
		// 預設文字是單一字串字面量（不能拼接），故整段寫成一行、用 \n 斷行。
		fmt.Println(i18n.P("46fhe9ez", "Markdown (.md/.mdx), only with -md: only the body of ```no / ```nolang fences is\nformatted. Fence lines and every other line are preserved byte for byte; a block that\nfails to parse is left untouched and reported on stderr, so formatting is always\nsafe. Mark a deliberate pseudo-code or wrong-usage example with a '#{fmt-skip}'\nline at the top of the block: it is then neither validated nor modified.\n(```no skip and a '; nolang-fmt:skip' line are older spellings of the same thing.)\n-md ignores -fix."))
		fmt.Println("")
		fmt.Println(i18n.P("n0mlfmt3", "NOML config files (.noml) are formatted too, with their own layout-preserving\nrules: comments, key order and the single-line/multi-line choice are kept, while\nindentation (2 spaces per level), the space after ':' and trailing whitespace are\nnormalised. A file with an unterminated raw string or block comment is reported\nand left unchanged. -fix does not apply to them.\n  no fmt -w package.noml      format a NOML config file in-place\n  no fmt -d src/              show diffs for .no and .noml files under src/"))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("htdgzowm", "  no fmt                      format current dir (list files needing formatting)"))
		fmt.Println(i18n.P("jc3psu5g", "  no fmt -w                   format all .no files in current dir in-place"))
		fmt.Println(i18n.P("q76kxtef", "  no fmt -d                   show diff for all .no files in current dir"))
		fmt.Println(i18n.P("lehy8lls", "  no fmt main.no              format and print to stdout"))
		fmt.Println(i18n.P("9yqaweku", "  no fmt -w main.no           format file in-place"))
		fmt.Println(i18n.P("wbsevkfk", "  no fmt -d main.no           show colored diff"))
		fmt.Println(i18n.P("klplh4cw", "  no fmt src/                 list .no files in src/ needing formatting"))
		fmt.Println(i18n.P("nmke5ijp", "  no fmt -w src/              format all .no files in src/ in-place"))
		fmt.Println(i18n.P("zlotlakj", "  no fmt -d src/              show diff for all .no files in src/"))
		fmt.Println(i18n.P("djuq12bh", "  echo 'x=1' | no fmt         format from stdin"))
		fmt.Println(i18n.P("jx1w7b52", "  no fmt -fix=overflow -w src/    add overflow annotations in src/ in-place"))
		fmt.Println(i18n.P("lzgs7cds", "  no fmt -fix=redundant main.no   preview redundant annotation removal"))
		fmt.Println(i18n.P("u3if6wak", "  no fmt -fix=match -w src/       add missing match arms in src/ in-place"))
		fmt.Println(i18n.P("mh9jwcfu", "  no fmt -loop-style=suffix f.no  format loops as '{ } (cond)' / '{ } * N'"))
		fmt.Println(i18n.P("awc98kqh", "  no fmt -md README.md        format Nolang blocks in one Markdown file"))
		fmt.Println(i18n.P("6c01vyr1", "  no fmt -md -w docs/         format Nolang blocks in every .md/.mdx under docs/"))
		fmt.Println(i18n.P("69wny890", "  cat api.md | no fmt -md     format Nolang blocks from stdin"))
	}
	_ = fs.Parse(args)

	style, ok := nfmt.LoopStyleFromName(*loopStyle)
	if !ok {
		fmt.Fprintf(os.Stderr, "fmt: unknown -loop-style %q (want 'prefix' or 'suffix')\n", *loopStyle)
		os.Exit(1)
	}
	if *mdMode && *fixClass != "" {
		// --fix 的每一類修復都要走 checker/AST（型別推導、option 資料流），
		// Markdown 片段沒有可修的東西；與其靜默忽略，不如直接拒絕。
		fmt.Fprintln(os.Stderr, i18n.P("ttdybn5d", "fmt: -md cannot be combined with -fix (automatic fixes apply to .no sources only)"))
		os.Exit(1)
	}

	remaining := fs.Args()
	// 一次 fmt 執行共用一組跨模組簽名載入器（按 package 快取）。
	sigCtx := newFmtSigContext()

	if len(remaining) == 0 {
		if stdinIsPiped() {
			// stdin 是管道/重定向（如 echo 'x=1' | no fmt），從 stdin 讀取
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error reading stdin: %v\n", err)
				os.Exit(1)
			}
			original := string(data)
			if *mdMode {
				// stdin 沒有檔名可判斷型別，-md 就是「這份輸入是 Markdown」的宣告。
				result, skipped := nfmt.FormatMarkdownFileWithLoopStyle(original, style)
				reportMdSkipped("stdin", skipped)
				if *diffMode {
					fmt.Print(generateDiff("stdin", original, result))
				} else {
					fmt.Print(result)
				}
				return
			}
			// 與檔案模式共用同一個入口：stdin 也做移除冗餘標註 / stringConcat
			// 翻轉 / overflow 註解清理，不再只剩排版。
			// stdin 沒有檔名，故以「當前工作目錄」為 package root（configFor(".")）；
			// 檔案模式用的是檔案所在目錄。兩者 root 相同時輸出才逐位元組一致——
			// 從子目錄把檔案餵進管道時，請在該 package 根目錄下執行（見 AGENTS.md §5.3）。
			result, perrs := computeFmtResult(original, style, sigCtx.configFor(".", original))
			if len(perrs) > 0 {
				for _, e := range perrs {
					fmt.Fprintf(os.Stderr, "format error: %s\n", e)
				}
				os.Exit(1)
			}
			if *diffMode {
				fmt.Print(generateDiff("stdin", original, result))
			} else {
				fmt.Print(result)
			}
			return
		}
		// 交互式終端：先檢查 workspace.noml，有則按其中目錄找，否則用 ./
		// （與 build 命令的 workspace 模式行為一致）
		if ws, _ := nbuild.LoadWorkspaceFile("."); ws != nil && len(ws) > 0 {
			fmt.Fprintf(os.Stderr, "fmt: workspace.noml found, formatting %d project(s)\n", len(ws))
			for _, relPath := range ws {
				remaining = append(remaining, relPath)
			}
		} else {
			remaining = []string{"."}
		}
	}

	hadError := false
	for _, arg := range remaining {
		// .noml 是工具鏈的配置格式，走自己的排版规则（保留註釋、鍵序與單/多行
		// 佈局，只規範縮進與空白）；它與 .no 的語法格式化完全無關，所以先分派
		// 出去，後面所有 .no / Markdown 的判斷都不適用於它。
		if nfmt.IsNomlPath(arg) {
			if *fixClass != "" {
				fmt.Fprintln(os.Stderr, i18n.P("n0mlfmt1", "fmt: -fix applies to Nolang sources only; .noml files have no automatic fixes"))
				hadError = true
				continue
			}
			if err := fmtProcessNomlFile(arg, *writeInPlace, *diffMode); err != nil {
				fmt.Fprintf(os.Stderr, "Error processing file %s: %v\n", arg, err)
				hadError = true
			}
			continue
		}
		// Markdown 是「另一個世界」：只有顯式 -md 才處理，否則給提示而不是
		// 靜默略過——使用者明確點名了一個 .md，卻什麼都沒發生會很困惑。
		if nfmt.IsMarkdownPath(arg) && !*mdMode {
			fmt.Fprintln(os.Stderr, i18n.T("m7q3keu7", "fmt: %s is a Markdown file; pass -md to format its Nolang code blocks", arg))
			continue
		}
		// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
		if verr := validateFmtPath(arg); verr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", verr)
			hadError = true
			continue
		}
		info, err := os.Stat(arg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error accessing %s: %v\n", arg, err)
			hadError = true
			continue
		}

		if info.IsDir() {
			if err := fmtProcessDirectory(arg, *writeInPlace, *diffMode, *fixClass, style, *mdMode, sigCtx); err != nil {
				fmt.Fprintf(os.Stderr, "Error processing directory %s: %v\n", arg, err)
				hadError = true
			}
		} else if nfmt.IsMarkdownPath(arg) {
			if err := fmtProcessMarkdownFile(arg, *writeInPlace, *diffMode, style); err != nil {
				fmt.Fprintf(os.Stderr, "Error processing file %s: %v\n", arg, err)
				hadError = true
			}
		} else {
			if err := fmtProcessFile(arg, *writeInPlace, *diffMode, *fixClass, style, sigCtx); err != nil {
				fmt.Fprintf(os.Stderr, "Error processing file %s: %v\n", arg, err)
				hadError = true
			}
		}
	}
	if hadError {
		os.Exit(1)
	}
}

// computeFmtResult 是 `no fmt` 對一份 .no 原始碼的**唯一**格式化入口：
// 移除冗餘標註 / stringConcat 翻轉 / overflow 註解清理 → 渲染。
//
// 長期決策：檔案模式、stdin 管道、目錄檢查模式三條路徑都呼叫它，而它本身
// 只是 fmtflow.Format 的薄封裝 —— LSP format-on-save 呼叫的是同一個函式，
// 所以「存檔自動格式化」與 `no fmt -w` 不可能再各自漂移。perrs 保留給呼叫端
// 決定怎麼回報（檔案要帶檔名、stdin 不帶），格式化產物本身只有一份。
func computeFmtResult(src string, loopStyle nfmt.LoopStyle, cfg nfmt.ParseConfig) (string, []string) {
	return fmtflow.Format(src, cfg, fmtflow.DefaultOptions(loopStyle))
}

func fmtProcessFile(filename string, writeInPlace bool, diffMode bool, fixClass string, loopStyle nfmt.LoopStyle, sigCtx *fmtSigContext) error {
	// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
	if verr := validateFmtPath(filename); verr != nil {
		return verr
	}
	if fixClass != "" {
		return fmtProcessFixFile(filename, writeInPlace, diffMode, fixClass, sigCtx)
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}

	original := string(data)
	// 跨模組簽名配置：一次算好，餵給「移除冗餘標註 / 預解析 / fallback 格式化」
	// 三個站點，保證同一份 no fmt 裡的所有解析看到同一張簽名表。
	cfg := sigCtx.configFor(filename, original)
	result, perrs := computeFmtResult(original, loopStyle, cfg)
	if len(perrs) > 0 {
		for _, e := range perrs {
			fmt.Fprintf(os.Stderr, "%s: format error: %s\n", filename, e)
		}
		return i18n.Errorf("0ik1j9cf", "format failed: %d parse error(s)", len(perrs))
	}

	if diffMode {
		diff := generateDiff(filename, original, result)
		if diff != "" {
			fmt.Print(diff)
		}
		return nil
	}

	if writeInPlace {
		return os.WriteFile(filename, []byte(result), 0644)
	}
	fmt.Print(result)
	return nil
}

// fmtProcessMarkdownFile 格式化一個 Markdown / MDX 文件裡的 Nolang 代碼塊。
//
// 它不碰 checker：Markdown 片段無型別資訊，也只做「排版」這一件事，所以不需要
// 冗餘型別標註移除、overflow 相關性計算那些 AST 側的前處理（那些恰好也是
// .no 才會有的東西）。
func fmtProcessMarkdownFile(filename string, writeInPlace bool, diffMode bool, loopStyle nfmt.LoopStyle) error {
	if verr := validateFmtPath(filename); verr != nil {
		return verr
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	original := string(data)
	result, skipped := nfmt.FormatMarkdownFileWithLoopStyle(original, loopStyle)
	reportMdSkipped(filename, skipped)
	if diffMode {
		if diff := generateDiff(filename, original, result); diff != "" {
			fmt.Print(diff)
		}
		return nil
	}
	if writeInPlace {
		if result == original {
			return nil
		}
		return os.WriteFile(filename, []byte(result), 0644)
	}
	fmt.Print(result)
	return nil
}

// reportMdSkipped 把「解析不了、原樣留底」的代碼塊回報給作者，並給出靜音寫法。
//
// 這不是錯誤：文檔裡大量片段是示意偽碼，格式化對它們只做 best-effort，整棵
// docs/ 樹因此永遠可以冪等執行。真正的語法錯誤仍會由 `no build` / `no vet` 抓。
func reportMdSkipped(filename string, skipped []nfmt.MdSkippedBlock) {
	if len(skipped) == 0 {
		return
	}
	for _, s := range skipped {
		reason := s.Reason
		if reason == "" {
			reason = i18n.P("hleyeurx", "not parseable as Nolang")
		}
		fmt.Fprintln(os.Stderr, i18n.T("cn2p79sm", "%s:%d: skipped Nolang code block: %s", filename, s.Line, reason))
	}
	fmt.Fprintln(os.Stderr, i18n.P("5i2q1afu", "  hint: skipped blocks are left as-is; mark a deliberate pseudo-code or wrong-usage example with '#{fmt-skip}' on the first line of the block"))
}

// validateFmtPath 是 `no fmt` 的路徑命名檢查。
//
// .no 走源碼命名規範（全段校驗）；Markdown 與 noml 都不是 Nolang 源碼
// （README.md / CHANGELOG.md 這類帶大寫的檔名是慣例、也不構成模組；
// package.noml / workspace.noml 同理由工具鏈約定），故只校驗**目錄段**。
// 目錄參數與這兩類檔案一樣放行 `.agents` 這類隱藏目錄（工具鏈約定名，見
// pkg.ValidateDirPathName）。
func validateFmtPath(path string) error {
	if nfmt.IsMarkdownPath(path) || nfmt.IsNomlPath(path) {
		return pkg.ValidateMarkdownDirName(path)
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return pkg.ValidateDirPathName(path)
	}
	return pkg.ValidateSourcePathName(path)
}

// formatNomlSource 是 `no fmt` 對 .noml 的唯一入口：package.noml 先補齊／移除
// 欄位（保留鍵序、註解與 #{...}），再交給排版格式化器。其他 .noml 只做排版。
// 第三個返回值是非致命警告（欄位差異），呼叫端寫 stderr，不影響退出碼。
func formatNomlSource(filename, src string) (string, []nfmt.NomlProblem, []string) {
	var warnings []string
	if filepath.Base(filename) == pkg.PackageManifestName {
		normalized, issues, err := pkg.NormalizeManifestFields(src)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: warning: package.noml field check skipped: %v", filename, err))
		} else {
			if !issues.Empty() {
				warnings = append(warnings, fmt.Sprintf("%s: warning: package.noml field set: %s (no fmt will fix)", filename, issues.Describe()))
			}
			src = normalized
		}
	}
	result, probs := nfmt.FormatNomlFile(src)
	return result, probs, warnings
}

// fmtProcessNomlFile 格式化一份 .noml 配置檔。
//
// 與 .no / Markdown 兩條路徑的關鍵差別：noml 的格式化器是「排版規範化」而非
// 語法重排（見 src/fmt/noml.go 的檔頭），所以既不需要 checker，也不需要跨模組
// 簽名表。遇到未閉合的原始字串或塊註釋時它會退回原文並回報行號——這裡把檔案
// 原樣留底並回非零，避免把一份殘缺結構寫回磁碟。
func fmtProcessNomlFile(filename string, writeInPlace bool, diffMode bool) error {
	if verr := validateFmtPath(filename); verr != nil {
		return verr
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	original := string(data)
	result, probs, warnings := formatNomlSource(filename, original)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, w)
	}
	if len(probs) > 0 {
		for _, p := range probs {
			fmt.Fprint(os.Stderr, i18n.T("n0mlfmt4", "%s:%d: noml: %s\n", filename, p.Line, p.Reason))
		}
		return i18n.Errorf("n0mlfmt2", "cannot format %s: %d problem(s), file left unchanged", filename, len(probs))
	}
	if diffMode {
		if diff := generateDiff(filename, original, result); diff != "" {
			fmt.Print(diff)
		}
		return nil
	}
	if writeInPlace {
		if result == original {
			return nil
		}
		return os.WriteFile(filename, []byte(result), 0644)
	}
	fmt.Print(result)
	return nil
}

func fmtProcessDirectory(dirname string, writeInPlace bool, diffMode bool, fixClass string, loopStyle nfmt.LoopStyle, mdMode bool, sigCtx *fmtSigContext) error {
	if fixClass != "" {
		return fmtProcessFixDirectory(dirname, writeInPlace, diffMode, fixClass, sigCtx)
	}
	var firstErr error
	checked := 0
	needFormat := 0
	mdChecked := 0
	// 無 -w 且無 -d 時為「檢查模式」：只列出需要格式化的文件名，
	// 不把所有文件內容拼接到 stdout（多文件拼接沒有意義）。
	checkMode := !writeInPlace && !diffMode
	// 載入 package 配置以套用 ignore 列表
	fmtPkg, _ := nbuild.LoadPackage(dirname)
	// 收集 .gitignore 規則：跳過被 git 排除的暫存／產物目錄（tmp、dist 等），
	// 避免把殘檔當成源碼格式化而冒出大量假 parse error 誤導他人。
	gitIgnored := loadGitIgnoreFiles(dirname)
	_ = filepath.Walk(dirname, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if isPathIgnored(gitIgnored, path, info.IsDir()) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			// 底線開頭的目錄（如 _drafts）整棵跳過，不格式化、不報錯。
			if pkg.IsIgnoredSourceDir(info.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		// Markdown 只在顯式 -md 時參與；.noml 配置檔與 .no 一起處理；其餘略過。
		isMd := nfmt.IsMarkdownPath(path)
		isNoml := nfmt.IsNomlPath(path)
		if isMd && !mdMode {
			return nil
		}
		if !isMd && !isNoml && !strings.HasSuffix(path, ".no") {
			return nil
		}
		// 底線開頭的 .no 檔（或其上層底線目錄）是被忽略檔（草稿 / 私有），不格式化、不報錯。
		if !isMd && !isNoml && pkg.IsIgnoredSourcePath(path) {
			return nil
		}
		// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
		if verr := validateFmtPath(path); verr != nil {
			fmt.Fprintf(os.Stderr, "%s: format error: %s\n", path, verr)
			if firstErr == nil {
				firstErr = verr
			}
			return nil
		}
		// 跳過 ignore 列表中匹配的檔案
		if fmtPkg != nil && fmtPkg.IsIgnored(path) {
			return nil
		}
		checked++
		if isMd {
			mdChecked++
		}
		if checkMode {
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				if firstErr == nil {
					firstErr = rerr
				}
				return nil
			}
			if isMd {
				// 檢查模式：只比對，不寫回；跳過的塊照樣回報（作者需要知道）。
				mdOut, mdSkipped := nfmt.FormatMarkdownFileWithLoopStyle(string(data), loopStyle)
				reportMdSkipped(path, mdSkipped)
				if mdOut != string(data) {
					fmt.Println(path)
					needFormat++
				}
				return nil
			}
			if isNoml {
				// 檢查模式與 -w 共用同一個格式化入口，兩者不可能分歧。
				nomlOut, probs, warnings := formatNomlSource(path, string(data))
				for _, w := range warnings {
					fmt.Fprintln(os.Stderr, w)
				}
				if len(probs) > 0 {
					for _, p := range probs {
						fmt.Fprint(os.Stderr, i18n.T("n0mlfmt4", "%s:%d: noml: %s\n", path, p.Line, p.Reason))
					}
					if firstErr == nil {
						firstErr = i18n.Errorf("n0mlfmt2", "cannot format %s: %d problem(s), file left unchanged", path, len(probs))
					}
					return nil
				}
				if nomlOut != string(data) {
					fmt.Println(path)
					needFormat++
				}
				return nil
			}
			src := string(data)
			// 檢查模式與檔案模式共用同一份簽名配置**與同一個格式化入口**，
			// 否則「檢查說不用改、真跑 -w 卻改了」會在同一份檔案上分歧。
			cfg := sigCtx.configFor(path, src)
			result, perrs := computeFmtResult(src, loopStyle, cfg)
			if len(perrs) > 0 {
				for _, e := range perrs {
					fmt.Fprintf(os.Stderr, "%s: format error: %s\n", path, e)
				}
				if firstErr == nil {
					firstErr = i18n.Errorf("h27jskdm", "format failed: %d parse error(s) in %s", len(perrs), path)
				}
				return nil
			}
			if result != src {
				fmt.Println(path)
				needFormat++
			}
			return nil
		}
		if isMd {
			if ferr := fmtProcessMarkdownFile(path, writeInPlace, diffMode, loopStyle); ferr != nil && firstErr == nil {
				firstErr = ferr
			}
			return nil
		}
		if isNoml {
			if ferr := fmtProcessNomlFile(path, writeInPlace, diffMode); ferr != nil && firstErr == nil {
				firstErr = ferr
			}
			return nil
		}
		if ferr := fmtProcessFile(path, writeInPlace, diffMode, fixClass, loopStyle, sigCtx); ferr != nil && firstErr == nil {
			firstErr = ferr
		}
		return nil
	})
	if mdMode && mdChecked == 0 {
		// 使用者顯式要求處理 Markdown，樹裡卻一個都沒有：說一聲，免得他以為
		// 命令沒生效（例如漏了副檔名或走錯目錄）。
		fmt.Fprintln(os.Stderr, i18n.T("thdxbnrt", "fmt: no Markdown files (.md/.mdx) found under %s", dirname))
	}
	if checkMode && checked > 0 {
		if needFormat == 0 {
			fmt.Fprintf(os.Stderr, "all %d file(s) already formatted\n", checked)
		} else {
			fmt.Fprintf(os.Stderr, "%d/%d file(s) need formatting\n", needFormat, checked)
		}
	}
	return firstErr
}

// fmtProcessFixFile 對單一檔案套用 --fix。修復集合以「package 目錄」的合併 vet
// 為準（見 fmtOverflowFixes），故能修到單檔 vet 漏報的站點。
func fmtProcessFixFile(filename string, writeInPlace bool, diffMode bool, fixClass string, sigCtx *fmtSigContext) error {
	data, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	original := string(data)
	result := original
	fixes, ferr := fmtOverflowFixes(filename, fixClass, sigCtx)
	if ferr != nil {
		return ferr
	}
	if abs, aerr := filepath.Abs(filename); aerr == nil {
		if fx, ok := fixes[filepath.Clean(abs)]; ok {
			result = fx
		}
	}
	if diffMode {
		if diff := generateDiff(filename, original, result); diff != "" {
			fmt.Print(diff)
		}
		return nil
	}
	if writeInPlace {
		if result == original {
			return nil
		}
		return os.WriteFile(filename, []byte(result), 0644)
	}
	fmt.Print(result)
	return nil
}

// fmtProcessFixDirectory 對目錄套用 --fix：以合併 vet 取得全部修復（檔名 -> 修復後源碼），
// 再依 -w / -d / 檢查模式處理每個有變動的檔案。
func fmtProcessFixDirectory(dirname string, writeInPlace bool, diffMode bool, fixClass string, sigCtx *fmtSigContext) error {
	fixes, err := fmtOverflowFixes(dirname, fixClass, sigCtx)
	if err != nil {
		return err
	}
	if len(fixes) == 0 {
		return nil
	}
	fmtPkg, _ := nbuild.LoadPackage(dirname)
	checkMode := !writeInPlace && !diffMode
	// 穩定順序輸出。
	files := make([]string, 0, len(fixes))
	for f := range fixes {
		files = append(files, f)
	}
	sort.Strings(files)
	var firstErr error
	for _, f := range files {
		if fmtPkg != nil && fmtPkg.IsIgnored(f) {
			continue
		}
		data, rerr := os.ReadFile(f)
		if rerr != nil {
			if firstErr == nil {
				firstErr = rerr
			}
			continue
		}
		original := string(data)
		result := fixes[f]
		if result == original {
			continue
		}
		switch {
		case diffMode:
			if diff := generateDiff(f, original, result); diff != "" {
				fmt.Print(diff)
			}
		case writeInPlace:
			if werr := os.WriteFile(f, []byte(result), 0644); werr != nil && firstErr == nil {
				firstErr = werr
			}
		default:
			if checkMode {
				fmt.Println(f)
			}
		}
	}
	return firstErr
}

// fmtOverflowFixes 對未標註 #{overflow} 的整數溢位運算做「手術式」文字插入，
// 回傳「絕對檔名 -> 修復後源碼」。只有真正未標註的整數運算才會被插入
// `#{overflow=wrap}`（若該陳述上方緊鄰已有其它單行註解，則合併為單行），
// 不污染無溢出的陳述、不改排版、不改動其它註解。重跑冪等：已標註的陳述不再被報告。
//
// 分析來源是「磁碟檔案自身」：解析後跑 checker.ValidateIntOverflow。這與 `no vet`
// 的實質報告一致（`no vet` 原始輸出會把同一站點因模組重複引用而印很多次，去重後
// 的行號完全相同）。刻意不呼叫 `no vet <pkg>` 取行號：`no vet src/std` 對 std 模組
// 走的是內嵌 StdFS，磁碟修改必須重編 bin/no 才會反映，否則報告行號與磁碟檔錯位，
// 會把註解插到錯誤的陳述上。
func fmtOverflowFixes(arg string, fixClass string, sigCtx *fmtSigContext) (map[string]string, error) {
	if fixClass == "redundant" {
		return fixRedundantTypeFixes(arg, sigCtx), nil
	}
	if fixClass == "match" {
		fx, ferr := fixMatchArmsFixes(arg)
		return fx, ferr
	}
	if fixClass == "unwrap" {
		return fixUnwrapFixes(arg), nil
	}
	if fixClass == "main" {
		return fixMainFixes(arg), nil
	}
	if fixClass != "overflow" {
		return nil, i18n.Errorf("hc3a6zzw", "unknown fix class %q (supported: overflow, redundant, match, unwrap, main)", fixClass)
	}
	info, err := os.Stat(arg)
	if err != nil {
		return nil, err
	}
	var files []string
	if info.IsDir() {
		walkErr := filepath.Walk(arg, func(path string, fi os.FileInfo, werr error) error {
			if werr != nil || fi == nil || fi.IsDir() {
				return nil
			}
			if strings.HasSuffix(path, ".no") {
				files = append(files, path)
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	} else {
		files = append(files, arg)
	}
	sort.Strings(files)
	fixes := map[string]string{}
	for _, f := range files {
		fixed, ok := fixOverflowInFile(f)
		if !ok {
			continue
		}
		abs, aerr := filepath.Abs(f)
		if aerr != nil {
			abs = f
		}
		fixes[filepath.Clean(abs)] = fixed
	}
	return fixes, nil
}

// parseProgramForFmt 以與 formatter 內部一致的選項（S4 起為 SkipLowering，
// 即完全不降糖的糖 AST）解析源碼，回傳 *parser.Program；解析失敗（含任何 parser
// 錯誤）時回傳 nil，供呼叫方退回舊的格式化/錯誤回報路徑。
//
// ⚠️ 這裡的選項必須與 nfmt 內部解析（fmt/api.go formatProgramWithLoopStyle）
// 保持一致，否則「先解析算 overflow 相關性、再交給 formatter 重解析」的兩次
// 解析會看到不同形狀的樹。
func parseProgramForFmt(src string) *parser.Program {
	return parseProgramForFmtWithConfig(src, nfmt.ParseConfig{})
}

// parseProgramForFmtWithConfig 同上，但在 ParseProgram 之前套用跨模組簽名配置。
// 直接復用 nfmt.ParseSourceWithConfig，讓 CLI 的預解析與 fmt 內部解析共用
// 同一份注入協定，不會再出現「一邊注入、一邊裸 parse」的樹形狀漂移。
func parseProgramForFmtWithConfig(src string, cfg nfmt.ParseConfig) *parser.Program {
	program, errs := nfmt.ParseSourceWithConfig(src, cfg)
	if len(errs) > 0 {
		return nil
	}
	return program
}

// fixOverflowInFile 讀入單檔（磁碟內容），將其未標註的整數運算所在陳述的首行上方
// 插入 `#{overflow=wrap}`（或合併到緊鄰的 `#{...}` 行），回傳修復後源碼。
// 若無任何可插入處則回傳 ok=false。
//
// 形態：S4 起翻到糖形態（SkipLowering），與 formatter 內部解析
// （fmt/api.go）及 parseProgramForFmt 一致——`--fix=overflow` 的兩次解析
// （這裡算目標行、formatter 算註解相關性）看到同一形狀的樹。翻轉前的量測：
// 532 份語料上 fixOverflowSource 兩形態逐檔相同（見
// no_fix_shape_gate_test.go 的 TestFixOverflowRuleIsShapeParityEndToEnd）。
func fixOverflowInFile(filename string) (string, bool) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return "", false
	}
	return fixOverflowSource(string(data))
}

// fixOverflowSource 是 fixOverflowInFile 的純字串版（正式路徑，糖形態）。
func fixOverflowSource(src string) (string, bool) {
	return fixOverflowSourceShape(src)
}

// fixOverflowSourceShape 是 fixOverflowInFile 的純字串版（正式路徑，糖形態）。
// §4.3 已刪除 SkipUnwrapLowering / SkipSafeIndexLowering 兩旗標與 surface 形態，
// 糖形態（SkipLowering）是唯一形態。
//
// 兩步：① 先摘掉寫在作用域級宿主（函式頭 / 塊頭）上的 #{overflow=...}——codegen 與
// 編譯期檢查都不認它，它只是讓 `no vet` 以為整棵子樹已標註（見
// stripScopeOverflowAnnotations 的實測），留著會讓 ② 看不到塊內真正缺標的
// 運算；② 再按逐條陳述補行注解（原邏輯）。
func fixOverflowSourceShape(src string) (string, bool) {
	stripped, removed := stripScopeOverflowAnnotations(src)
	if removed > 0 {
		src = stripped
	}
	if out, inserted := insertLineOverflowAnnotations(src); inserted {
		return out, true
	}
	return stripped, removed > 0
}

// insertLineOverflowAnnotations 對未標註 #{overflow} 的整數溢位運算做「手術式」
// 文字插入：在該陳述首行上方插入 `#{overflow=wrap}`（若上方緊鄰已有其它單行註解，
// 則合併為單行）。無可插入處回傳 ok=false。
func insertLineOverflowAnnotations(src string) (string, bool) {
	lx := lexer.New(src)
	p := parser.New(lx)
	p.SkipLowering = true
	program := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return "", false
	}
	results := checker.ValidateIntOverflow(program)
	if len(results) == 0 {
		return "", false
	}
	targets := map[parser.Statement]bool{}
	for _, r := range results {
		if stmt := findFixTargetNode(program, r.Line); stmt != nil {
			if os.Getenv("NOLANG_FIXDBG") != "" {
				fmt.Fprintf(os.Stderr, "[FIXDBG] report line=%d col=%d -> %T span=%d..%d\n",
					r.Line, r.Column, stmt, stmt.Pos().Line, stmt.EndPos().Line)
			}
			targets[stmt] = true
		} else if os.Getenv("NOLANG_FIXDBG") != "" {
			fmt.Fprintf(os.Stderr, "[FIXDBG] report line=%d col=%d -> NO TARGET\n", r.Line, r.Column)
		}
	}
	if len(targets) == 0 {
		return "", false
	}
	lines := strings.Split(src, "\n")
	type insertOp struct {
		beforeLine int
		fullLine   string
	}
	inserts := []insertOp{}
	merges := map[int]string{} // 原始行號(1-based) -> 要插入到該行 `#{...}` 的內容
	for stmt := range targets {
		firstLine := stmt.Pos().Line
		if firstLine < 1 || firstLine > len(lines) {
			continue
		}
		indent := leadingWhitespace(lines[firstLine-1])
		// 尋找緊鄰上方（跳過空白行）的 `#{...}` 註解行，若有則合併為單行。
		mergeAt := 0
		for k := firstLine - 2; k >= 0; k-- {
			t := strings.TrimSpace(lines[k])
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "#{") && !strings.Contains(t, "overflow") {
				mergeAt = k + 1
			}
			break // 遇到第一個非空行即停止（無論是否為註解）
		}
		if mergeAt > 0 {
			merges[mergeAt] = ", overflow=wrap"
		} else {
			inserts = append(inserts, insertOp{beforeLine: firstLine, fullLine: indent + "#{overflow=wrap}"})
		}
	}
	if len(inserts) == 0 && len(merges) == 0 {
		return "", false
	}
	build := func(ops []insertOp) (string, map[int]int) {
		// lineOf：beforeLine（原始行號）-> 插入行在結果中的 1-based 行號。
		lineOf := map[int]int{}
		out := make([]string, 0, len(lines)+len(ops))
		for i := 1; i <= len(lines); i++ {
			for _, ins := range ops {
				if ins.beforeLine == i {
					out = append(out, ins.fullLine)
					lineOf[i] = len(out)
				}
			}
			if add, ok := merges[i]; ok {
				out = append(out, mergeAnnotationLine(lines[i-1], add))
			} else {
				out = append(out, lines[i-1])
			}
		}
		return strings.Join(out, "\n"), lineOf
	}
	out, lineOf := build(inserts)
	// 自驗證：插完再解析一次，把「插了但沒附著上」的注解撤回。
	//
	// parser 只接受 IDENT / USE / IN / RARROW / DOT / 陣列型別方法起首的陳述為附加目標；
	// findFixTargetNode 給回的目標可能起首是 `{`（語句位置裸塊、帶括號 match 的
	// 臂組）或 `(`（`(cond) { }` 迴圈頭）。這兩種插了就是死行，而且它們本來就是
	// L2 區塊宿主——`#{overflow}` 只認 L3，不該為了插得進去就把 L2 語義合法化
	// （見 docs/docs/lang/annotation-scope.md §8 第 4b 步）。
	if len(inserts) > 0 && out != src {
		vp := parser.New(lexer.New(out))
		vp.SkipLowering = true
		vprog := vp.ParseProgram()
		if len(vp.Errors()) == 0 {
			if dead := overflowAnnotationDeadLines(vp, vprog, strings.Split(out, "\n")); len(dead) > 0 {
				kept := make([]insertOp, 0, len(inserts))
				for _, ins := range inserts {
					if ln, ok := lineOf[ins.beforeLine]; ok && dead[ln] {
						if os.Getenv("NOLANG_FIXDBG") != "" {
							fmt.Fprintf(os.Stderr, "[FIXDBG] revert dead insert before=%d (result line %d)\n", ins.beforeLine, ln)
						}
						continue
					}
					kept = append(kept, ins)
				}
				if len(kept) != len(inserts) {
					inserts = kept
					if len(inserts) == 0 && len(merges) == 0 {
						return "", false
					}
					out, _ = build(inserts)
				}
			}
		}
	}
	return out, true
}

// scopeLevelOverflowHost 報告該陳述是否是「作用域級」的 overflow 宿主：
// 函式/方法定義（L1），或塊頭陳述（L2：for、if 組、match、語句位置裸塊）。
//
// 只有**塊形式**才算——`cond -> 單條陳述` 的 body 與單行陳述等價（規範 §2.3），
// 註解留在那裡是合法的 L3，摘掉再補會來回震盪（不冪等）。
func scopeLevelOverflowHost(s parser.Statement) bool {
	switch v := s.(type) {
	case *parser.FunctionDefinition:
		return true
	case *parser.ForStatement:
		return true
	case *parser.BlockStatement:
		return !v.IsInline // 語句位置裸塊（協程組）
	case *parser.ExpressionStatement:
		switch e := v.Expression.(type) {
		case *parser.IfExpression:
			return e.Consequence != nil && !e.Consequence.IsInline
		case *parser.SurfaceMatch:
			for i := range e.Arms {
				if e.Arms[i].IsBlockBody {
					return true
				}
			}
			return false
		}
	}
	return false
}

// visitNestedStatementLists 下鑽一條陳述所擁有的全部**語句列表**（不進運算式）。
// 作用域級宿主（函式 / for / 裸塊 / if / match / `{ ... }: { ... }`）只出現在語句
// 位置，所以不必遞迴任意運算式，覆蓋這幾類容器即可。
func visitNestedStatementLists(s parser.Statement, visit func([]parser.Statement)) {
	switch v := s.(type) {
	case *parser.FunctionDefinition:
		if v.Body != nil {
			visit(v.Body.Statements)
		}
	case *parser.ForStatement:
		if v.Init != nil {
			visit([]parser.Statement{v.Init})
		}
		if v.Update != nil {
			visit([]parser.Statement{v.Update})
		}
		if v.Body != nil {
			visit(v.Body.Statements)
		}
	case *parser.BlockStatement:
		visit(v.Statements)
	case *parser.BlockMatchStatement:
		// `{ ... }: { ... }`（try/catch 形態）：語句在 Body，臂在 Match。
		// 漏掉它會讓「塊內死行」與「塊內運算」整段隱形（heap.no 的 push 即此）。
		if v.Body != nil {
			visit(v.Body.Statements)
		}
		if v.Match != nil {
			for i := range v.Match.Arms {
				if v.Match.Arms[i].Body != nil {
					visit(v.Match.Arms[i].Body.Statements)
				}
			}
		}
	case *parser.ExpressionStatement:
		switch e := v.Expression.(type) {
		case *parser.IfExpression:
			if e.Consequence != nil {
				visit(e.Consequence.Statements)
			}
			if e.Alternative != nil {
				visit(e.Alternative.Statements)
			}
		case *parser.SurfaceMatch:
			for i := range e.Arms {
				if e.Arms[i].Body != nil {
					visit(e.Arms[i].Body.Statements)
				}
			}
		}
	}
}

// isSoleOverflowAnnotationLine 報告該行是否為「只有 overflow 一個鍵」的獨立注解行。
// 多鍵同行（`#{overflow=wrap, mac-arm64}`）與尾隨寫法保守不動：刪整行會連帶丟掉
// 別的鍵，而逐鍵改寫屬於另一種編輯。
func isSoleOverflowAnnotationLine(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "#{") || !strings.HasSuffix(t, "}") {
		return false
	}
	inner := strings.TrimSpace(t[2 : len(t)-1])
	if strings.Contains(inner, ",") {
		return false
	}
	if i := strings.IndexByte(inner, '='); i >= 0 {
		inner = inner[:i]
	}
	return strings.TrimSpace(inner) == "overflow"
}

// overflowAnnotationDeadLines 回傳「死行」的行號集合：注解退化成獨立的
// `*parser.AnnotationStatement`，沒有附著到任何節點。
//
// 判據是**結構**而非位置猜測：parser 的 parseAnnotationStatement 只認
// IDENT / USE / IN / RARROW / DOT / 陣列型別方法起首的陳述為附加目標。起首 token
// 不在其中時（實測確認的兩種：語句位置裸塊 `{` 與帶括號 match 的 `{`、`(cond) { }`
// 的 `(`），注解既沒掛到那條陳述上、也沒被丟棄，而是自成一條 AnnotationStatement。
// 這種注解對 codegen、編譯期檢查、`no vet` 三者都是純死行：
//
//	#{overflow=wrap}      ; ← 死行（`{` 不在附加目標之列）
//	{
//	    .n = .n + 1
//	}
//
// 反例（DOT 加入附加目標後已不再是死行，2026-11-12.1 起）：
//
//	#{overflow=wrap}      ; ← 掛得上 `.n = .n + 1`
//	.n = .n + 1
//
// 驗證方式：把 `#{overflow=wrap}` 放在 `i + 1 >= n -> {` 上方（IDENT 起首，能掛）時
// 站點閉嘴；同一個注解放在 `{` 上方時站點照報。故「獨立 AnnotationStatement +
// 整行只有 overflow」⇒ 摘掉它不改變任何編譯/檢查結果。
//
// p 必須是解析出 program 的那個 parser（沿用其註解索引）；lines 是 src 的行切分。
func overflowAnnotationDeadLines(p *parser.Parser, program *parser.Program, lines []string) map[int]bool {
	dead := map[int]bool{}
	if program == nil {
		return dead
	}
	var visit func(stmts []parser.Statement)
	visit = func(stmts []parser.Statement) {
		for _, s := range stmts {
			if s == nil {
				continue
			}
			if as, ok := s.(*parser.AnnotationStatement); ok {
				for _, e := range as.Entries {
					if e == nil || e.Key != "overflow" || e.Trailing {
						continue
					}
					ln := e.Pos().Line
					if ln >= 1 && ln <= len(lines) && isSoleOverflowAnnotationLine(lines[ln-1]) {
						dead[ln] = true
					}
				}
			}
			visitNestedStatementLists(s, visit)
		}
	}
	visit(program.Statements)
	return dead
}

// stripScopeOverflowAnnotations 移除**不起作用**的 #{overflow=...} 注解行，讓
// --fix=overflow 的逐條插入成為唯一來源。兩類都摘：
//
//	① 掛在作用域級宿主上的（函式頭 L1、for 頭 / if 組頭 / match 臂頭 / 語句位置
//	   裸塊 L2）。`#{overflow}` 只支持行作用域（單條陳述）。寫在函式頭（L1）或
//	   塊頭（L2）時，codegen 不讀它、編譯期檢查也不認它——實測「`for` 頭加
//	   #{overflow=wrap} 而體內寫 `x i8 = a + a`」與「刪掉那一行」報出逐字相同的
//	   15w45dqk。它唯一的副作用是讓 `no vet` 的 stmtOverflowAnnotated →
//	   effOverflow 一路閉嘴，即純遮蔽。不摘掉，逐條補齊那一步就看不到塊內真正
//	   缺標的運算；摘掉之後塊內運算暴露出來，由逐條插入按 checker 的報告補回，
//	   語意即作者在塊頭寫下的那個模式（wrap），而 codegen / vet / parser 自此
//	   同一個答案。
//
//	② 死行：注解沒附著到任何節點、退化成獨立 `*parser.AnnotationStatement`
//	   （`{` / `.` 起首的陳述不在 parser 的附加目標之列）。語意上與不存在等價，
//	   留著只會讓「塊级注解下推」看起來沒做完。判據與實測見
//	   overflowAnnotationDeadLines。
//
// 保守邊界：只刪「整行只有 overflow 一個鍵」的行（多鍵同行刪整行會連帶丟掉別的
// 鍵），也不碰尾隨寫法（同一行後方的 `#{...}` 要就地改寫，屬另一種編輯；存量裡
// 沒有作用域級尾隨注解）。
//
// 回傳（瘦身後源碼, 刪除條數）。解析失敗時原樣回傳。
func stripScopeOverflowAnnotations(src string) (string, int) {
	lx := lexer.New(src)
	p := parser.New(lx)
	p.SkipLowering = true
	program := p.ParseProgram()
	if len(p.Errors()) > 0 || program == nil {
		return src, 0
	}
	lines := strings.Split(src, "\n")
	// 形態②（死行）先併進來，形態①再補：兩者可能同時命中同一行（冗餘無害）。
	drop := overflowAnnotationDeadLines(p, program, lines)
	// markDrop 只刪「整行只有 overflow 一個鍵」的注解行；多鍵同行保守不動。
	markDrop := func(e *parser.AnnotationEntry) {
		if e == nil || e.Key != "overflow" || e.Trailing {
			return
		}
		ln := e.Pos().Line
		if ln < 1 || ln > len(lines) {
			return
		}
		if isSoleOverflowAnnotationLine(lines[ln-1]) {
			drop[ln] = true
		}
	}
	var visit func([]parser.Statement)
	visit = func(stmts []parser.Statement) {
		for _, s := range stmts {
			if s == nil {
				continue
			}
			// 形態①：注解直接掛在作用域級宿主上（函式頭、for 頭、if 組頭、
			// match 臂頭）。parseAnnotationStatement 的附加目標含 IDENT / IN /
			// RARROW，這些頭的起首 token 都在其中。
			if scopeLevelOverflowHost(s) {
				for _, e := range p.RawAnnotationsOf(s) {
					markDrop(e)
				}
			}
			visitNestedStatementLists(s, visit)
		}
	}
	visit(program.Statements)
	if len(drop) == 0 {
		return src, 0
	}
	out := make([]string, 0, len(lines)-len(drop))
	for i := 1; i <= len(lines); i++ {
		if drop[i] {
			continue
		}
		out = append(out, lines[i-1])
	}
	return strings.Join(out, "\n"), len(drop)
}

// fixMatchArmsFixes 對 `no fmt --fix=match` 收集單檔/目錄下所有待修檔案的修復結果。
func fixMatchArmsFixes(arg string) (map[string]string, error) {
	info, err := os.Stat(arg)
	if err != nil {
		return nil, err
	}
	var files []string
	if info.IsDir() {
		walkErr := filepath.Walk(arg, func(path string, fi os.FileInfo, werr error) error {
			if werr != nil || fi == nil || fi.IsDir() {
				return nil
			}
			if strings.HasSuffix(path, ".no") {
				files = append(files, path)
			}
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	} else {
		files = append(files, arg)
	}
	sort.Strings(files)
	fixes := map[string]string{}
	for _, f := range files {
		fixed, ok := fixMatchArmsInFile(f)
		if !ok {
			continue
		}
		abs, aerr := filepath.Abs(f)
		if aerr != nil {
			abs = f
		}
		fixes[filepath.Clean(abs)] = fixed
	}
	return fixes, nil
}

// fixMatchArmsInFile 讀入單檔（磁碟內容）後委托 fixMatchArmsSource（糖形態）。
func fixMatchArmsInFile(filename string) (string, bool) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return "", false
	}
	return fixMatchArmsSource(string(data))
}

// fixMatchArmsSource 是 fixMatchArmsInFile 的核心。
//
// 對每個被 checker.CollectNonExhaustiveMatches 判為「非窮盡」的 option match，
// 在其收尾 `}` 之前插入缺失的 arm（`nil -> print('nil')` / `err -> print('err')`），
// 回傳修復後源碼；無可插入處則回傳 ok=false。
//
// 修復完全由 AST 驅動：判定（哪些 match 缺哪些 variant）與插入點（match 收尾
// `}` 的確切行列）都取自 checker/parser，不做任何正則或行文本推斷；只有「縮排」
// 需要從原始行複製，以盡量貼近手寫風格。重跑冪等：補齊後 match 不再被報告。
//
// 形態（§4.3 收尾）：糖形態（SkipLowering）是唯一形態，插入點取自
// SurfaceMatch.RBracePos。規則側（match_exhaustive.go）的糖路徑
// （collectSugarNonExhaustiveMatches）對 13 個 match 形狀的
// Pos/End/主體/缺失變體與降糖路徑逐字段一致，fixer 只讀
// NonExhaustiveMatch.Pos / .End 這兩個欄位，不再碰 Root。
//
// 與 --fix=overflow 一樣刻意以「磁碟檔案自身」為分析來源（不經 `no vet <pkg>`），
// 避免內嵌 std / 合併模組造成行號錯位而把 arm 插到錯誤的區塊。
func fixMatchArmsSource(src string) (string, bool) {
	lx := lexer.New(src)
	p := parser.New(lx)
	p.SkipLowering = true
	program := p.ParseProgram()
	if len(p.Errors()) > 0 {
		return "", false
	}
	matches := checker.CollectNonExhaustiveMatches(program)
	if len(matches) == 0 {
		return "", false
	}
	lines := strings.Split(src, "\n")
	// line(1-based) -> 替換後的完整內容（可含換行）
	edits := map[int]string{}
	for _, m := range matches {
		end := m.End
		// End 為 0 表示這個 match 沒有對應的源碼 `}`（合成節點或異常 AST），
		// 源碼裡沒有可插入處，跳過。
		if end.Line < 1 || end.Line > len(lines) || end.Column < 1 {
			continue
		}
		cur := lines[end.Line-1]
		if end.Column-1 > len(cur) {
			continue
		}
		if _, taken := edits[end.Line]; taken {
			continue // 兩個 match 收在同一行：只修第一個，避免互相覆蓋
		}
		prefix := cur[:end.Column-1]
		rest := cur[end.Column-1:]
		indent := leadingWhitespace(cur)
		armIndent := matchArmIndent(lines, m.Pos.Line, end.Line, indent)
		arms := make([]string, 0, len(m.Missing))
		for _, v := range m.Missing {
			arms = append(arms, armIndent+v+" -> print('"+v+"')")
		}
		// formatter 的規範是「arm 之間空一行」，故插入的 arm 塊統一以空行開頭
		// （除非緊鄰上方本來就是空行），讓修復結果直接是 no fmt 的定點，不再被重排。
		block := strings.Join(arms, "\n\n")
		if strings.TrimSpace(prefix) == "" {
			// `}` 獨自一行：在其上方插入 arm 行，原行原樣保留。
			if end.Line-2 >= 0 && strings.TrimSpace(lines[end.Line-2]) != "" {
				block = "\n" + block
			}
			edits[end.Line] = block + "\n" + cur
		} else {
			// `}` 與最後一條 arm 同行：先斷行，再插入 arm，最後補回 `}` 行。
			edits[end.Line] = strings.TrimRight(prefix, " \t") + "\n\n" + block +
				"\n" + indent + rest
		}
	}
	if len(edits) == 0 {
		return "", false
	}
	out := make([]string, 0, len(lines)+len(edits))
	for i := 1; i <= len(lines); i++ {
		if rep, ok := edits[i]; ok {
			out = append(out, rep)
		} else {
			out = append(out, lines[i-1])
		}
	}
	return strings.Join(out, "\n"), true
}

// matchArmIndent 推斷 match 內部 arm 行的縮排：在 [startLine, endLine) 區間內
// 找「比 `}` 所在行縮排更深」的最小縮排，也就是 arm 所在的那一層。
// 找不到（例如整條 match 擠在一行）時回退到 braceIndent + 一個縮排單位。
func matchArmIndent(lines []string, startLine, endLine int, braceIndent string) string {
	best := ""
	for i := startLine; i < endLine; i++ {
		if i < 1 || i > len(lines) {
			continue
		}
		if strings.TrimSpace(lines[i-1]) == "" {
			continue
		}
		ws := leadingWhitespace(lines[i-1])
		if len(ws) <= len(braceIndent) {
			continue
		}
		if best == "" || len(ws) < len(best) {
			best = ws
		}
	}
	if best != "" {
		return best
	}
	if strings.ContainsRune(braceIndent, '\t') {
		return braceIndent + "\t"
	}
	return braceIndent + "    "
}

// isOverflowFixableType 報告該陳述型別是否可被 #{overflow} 註解標註
// （checker.overflowAnnotatedNode 認可的型別：Let/Expression/Return/For/MultiAssign）。
func isOverflowFixableType(s parser.Statement) bool {
	switch s.(type) {
	case *parser.LetStatement, *parser.ExpressionStatement, *parser.ReturnStatement,
		*parser.ForStatement, *parser.MultiAssignStatement:
		return true
	}
	return false
}

// findFixTargetNode 在程式中尋找「包含 line 行」的最小（最內層）可標註陳述節點。
// 用 span 包含而非精確行號比對，可正確處理跨行陳述（算術在續行）與嵌套：
// 例如 `val[j] = .byte(start + j)` 跨多行時，取其最小 span 的陳述。
// 找不到可標註節點（如同行只有 break 等非運算陳述）時回傳 nil（該報告跳過）。
//
// 下鑽範圍：函式體、for 的 init/update/body、裸塊、if 的兩臂、函式字面量，
// 以及 **塊形式臂體**（`cond -> {` 的 `{ ... }` 內）。最後一項是「把塊級註解
// 下推進塊內」的前提：不下鑽時，臂體內的報告只能拿回整個 match/if 陳述，
// 注解被插回塊頭（`cond -> {` 那行或裸塊的 `{` 那行）——那些位置 parser 無法
// 附著，插了也是死行（實測：把 `#{overflow=wrap}` 放在 `i + 1 >= n -> {` 上方，
// 該站點照樣被報告）。下鑽到臂體陳述後，注解落在真正的 L3 位置。
//
// ⚠️ **只下鑽塊形式臂**（IsBlockBody）。行內臂體（`w i64 -> w + 1`）的陳述與臂
// 模式同一行，插到它上方等於插進 match、落在臂模式行之前，位置不可取；停在整個
// match 陳述上方反而正確（語句級注解對整棵子樹生效，checker 的
// overflowAnnotatedNode 提前返回即覆蓋臂體）。
//
// ⚠️ **臂條件**（`i + j >= n -> {` 的 `i + j`）仍拿不回可標註節點：它的行就是
// 臂頭行，而臂模式不是陳述、parser 也不接受在臂頭上方附加注解。這類報告只能
// 停在容器陳述上（現階段無解，需語言層放寬，見 docs/docs/lang/annotation-scope.md §7）。
func findFixTargetNode(program *parser.Program, line int) parser.Statement {
	var best parser.Statement
	bestSpan := 1 << 30
	var walk func(stmts []parser.Statement)
	walk = func(stmts []parser.Statement) {
		for _, s := range stmts {
			if s == nil {
				continue
			}
			pl, pe := s.Pos().Line, s.EndPos().Line
			if line >= pl && line <= pe && isOverflowFixableType(s) {
				span := pe - pl + 1
				if span < bestSpan {
					bestSpan = span
					best = s
				}
			}
			switch v := s.(type) {
			case *parser.FunctionDefinition:
				if v.Body != nil {
					walk(v.Body.Statements)
				}
			case *parser.ForStatement:
				if v.Init != nil {
					walk([]parser.Statement{v.Init})
				}
				if v.Update != nil {
					walk([]parser.Statement{v.Update})
				}
				if v.Body != nil {
					walk(v.Body.Statements)
				}
			case *parser.BlockStatement:
				walk(v.Statements)
			case *parser.BlockMatchStatement:
				// `{ ... }: { ... }`：Body 內的陳述照常是插入目標；臂只認塊形式。
				if v.Body != nil {
					walk(v.Body.Statements)
				}
				if v.Match != nil {
					for i := range v.Match.Arms {
						if v.Match.Arms[i].IsBlockBody && v.Match.Arms[i].Body != nil {
							walk(v.Match.Arms[i].Body.Statements)
						}
					}
				}
			case *parser.ExpressionStatement:
				walkFixNestedExprBody(v.Expression, walk)
			case *parser.LetStatement:
				if fl, ok := v.Value.(*parser.FunctionLiteral); ok && fl.Body != nil {
					walk(fl.Body.Statements)
				}
				walkFixNestedExprBody(v.Value, walk)
			}
		}
	}
	walk(program.Statements)
	return best
}

// walkFixNestedExprBody 下鑽一條「陳述位置運算式」所擁有的**塊形式**語句列表：
// if 的兩臂、match 的塊形式臂體。行內臂體與行內 body 一律跳過（理由見
// findFixTargetNode 註釋）。
func walkFixNestedExprBody(e parser.Expression, walk func([]parser.Statement)) {
	switch v := e.(type) {
	case *parser.IfExpression:
		if v.Consequence != nil && !v.Consequence.IsInline {
			walk(v.Consequence.Statements)
		}
		if v.Alternative != nil && !v.Alternative.IsInline {
			walk(v.Alternative.Statements)
		}
	case *parser.SurfaceMatch:
		for i := range v.Arms {
			if !v.Arms[i].IsBlockBody || v.Arms[i].Body == nil {
				continue
			}
			walk(v.Arms[i].Body.Statements)
		}
	}
}

// mergeAnnotationLine 在 `#{...}` 行的最後一個 `}` 前插入 add（如 ", overflow=wrap"），
// 實現「多註解合併成單行」。
func mergeAnnotationLine(s, add string) string {
	idx := strings.LastIndex(s, "}")
	if idx < 0 {
		return s + add
	}
	return s[:idx] + add + s[idx:]
}

// fixRedundantTypeFixes 對被 checker.ValidateRedundantTypeAnnotation 標記為「與推斷型別相同、
// 可省略」的型別標註做「手術式」文本移除（如 `x str = ”` 的 `str`），回傳
// 「絕對檔名 -> 修復後源碼」。只刪除型別標註本身及其前導空白，不重排、不動其它註解/排版，
// 因此對 std 這類手寫風格檔案安全；重跑冪等：已移除的標註不再被報告。
//
// 分析來源是「磁碟檔案自身」：解析後跑 checker.ValidateRedundantTypeAnnotation。這與 `no vet`
// 的實質報告一致。刻意不呼叫 `no vet <pkg>` 取行號：`no vet src/std` 對 std 模組走的是內嵌
// StdFS，磁碟修改必須重編 bin/no 才會反映，否則報告行號與磁碟檔錯位，會把標註從錯誤的位置刪除。
func fixRedundantTypeFixes(arg string, sigCtx *fmtSigContext) map[string]string {
	info, err := os.Stat(arg)
	if err != nil {
		return nil
	}
	var files []string
	if info.IsDir() {
		_ = filepath.Walk(arg, func(path string, fi os.FileInfo, werr error) error {
			if werr != nil || fi == nil || fi.IsDir() {
				return nil
			}
			if strings.HasSuffix(path, ".no") {
				files = append(files, path)
			}
			return nil
		})
	} else {
		files = append(files, arg)
	}
	sort.Strings(files)
	fixes := map[string]string{}
	for _, f := range files {
		fixed, ok := fixRedundantTypeInFile(f, sigCtx)
		if !ok {
			continue
		}
		abs, aerr := filepath.Abs(f)
		if aerr != nil {
			abs = f
		}
		fixes[filepath.Clean(abs)] = fixed
	}
	return fixes
}

// fmtRemoval 記錄一處待移除的 [start, end) byte 區間（型別標註 + 前導空白）。
type fmtRemoval struct {
	start int
	end   int
}

// fixRedundantTypeSource 對單份源碼字串移除「標註型別 == 推斷型別」的型別標註，
// 回傳修復後源碼與 ok（無可移除處時 ok=false、回傳空字串）。
//
// 只服務 `no fmt --fix=redundant`（fixRedundantTypeInFile 的 Path 1）；預設
// `no fmt` 不再走文字手術，而是 fmtflow.Format 的節點表渲染。兩條路徑共用
// fmt.RedundantTypeAnnotationSafe 的「能不能省」判定，只有達成方式不同。
//
// S4：解析形態改為 SkipLowering，與隨後真正做格式化的 parseProgramForFmt 同一形態
// （此前是 surface ⇒ 同一份源碼在一次 `no fmt` 裡被解析兩次、兩種形態，正是設計稿
// §21.7 第 4 條記的不一致）。等價性已量測：ValidateRedundantTypeAnnotation 在 532
// 份語料上兩形態逐條相同，且三個 fixture（overflow / redundant / match）都確認能
// 觸發對應 fix（尺子非空洞）。
func fixRedundantTypeSource(src string) (string, bool) {
	return fixRedundantTypeSourceWithConfig(src, nfmt.ParseConfig{})
}

// fixRedundantTypeSourceWithConfig 同上，但解析時注入跨模組簽名，讓
// checker 的型別推斷看得見 mod.fn 的回傳型別（見 fmt_signatures.go）。
func fixRedundantTypeSourceWithConfig(src string, cfg nfmt.ParseConfig) (string, bool) {
	program, errs := nfmt.ParseSourceWithConfig(src, cfg)
	if len(errs) > 0 || program == nil {
		return "", false
	}
	results := checker.ValidateRedundantTypeAnnotationWithExtern(program, externTablesFromConfig(cfg))
	if len(results) == 0 {
		return "", false
	}
	lineStarts := buildLineStarts(src)
	var removals []fmtRemoval
	for _, r := range results {
		node := parser.FindLetByTypePos(program, r.Line, r.Column)
		if node == nil {
			continue
		}
		rm, ok := computeRedundantTypeRemoval(src, node, lineStarts)
		if !ok {
			continue
		}
		removals = append(removals, rm)
	}
	if len(removals) == 0 {
		return "", false
	}
	reduced := applyRemovals(src, removals)
	// 防禦：移除後的源碼若無法再解析（典型情況：map / set 字面量 `m [str]i64 =
	// {...}` 的型別標註被移除後，parser 無法從字面量推斷型別而誤讀，產生
	// 解析錯誤）。這類「冗餘」標註其實不可省——checker 的型別推斷能算出型別，
	// 但 parser 需要顯式標註才能建出正確 AST。一旦移除會破壞原合法檔案，且錯誤
	// 位置會指向被改寫後的源碼（欄位移位），造成「報錯位置不對」。
	// 故這裡驗證 reduced 仍可解析；解析失敗則視為不可移除，退回原檔（由上層
	// 對 original 報錯，位置才正確）。
	if !sourceParses(reduced) {
		return "", false
	}
	return reduced, true
}

// computeRedundantTypeRemoval 計算 LetStatement 的型別標註在源碼中待移除的
// [start, end) byte 區間（型別文本 + 前導空白 + 前導 `?`）。回傳 ok=false 表示
// 不可移除（位置不符 / 跨行 / 含十六進位字面量等防禦條件觸發）。
//
// 此函式被兩條路徑共用：
//  1. fixRedundantTypeSource（standalone 解析，linter 報告驅動）；
//  2. fixRedundantTypeInFileWithVet（package-context vet 報告驅動）。
//
// 十六進位字面量防禦（AST 與文本雙重檢查）：linter 對十六進位字面量採
// 「0xNN -> byte」啟發式（checker.inferExprType），與編譯器「無標註時整数字面量
// 預設 i64」的實際語義不一致。因此 `t [4]byte = [0x01, ...]` 會被誤判成「標註冗餘」，
// 一旦移除，字面量便退化成 i64 元素，導致 `expected '[]byte', got '[]i64'` 型別錯誤。
// 值運算式含十六進位字面量時一律不移除——寧可保守，不可改壞語義。
func computeRedundantTypeRemoval(src string, node *parser.LetStatement, lineStarts []int) (fmtRemoval, bool) {
	if node == nil || node.Type == nil || node.Value == nil || node.Name == nil {
		return fmtRemoval{}, false
	}
	// AST 層的「這個標註能不能省」由 fmt 套件單一判定，與 LSP format-on-save
	// 共用（過去兩邊各寫一份、條件不一致，同一檔案的存檔格式化與 no fmt -w
	// 會給出不同結果）。定長陣列 / map 字面值 / hex / 合成型別在這裡一次擋掉。
	if !nfmt.RedundantTypeAnnotationSafe(node) {
		return fmtRemoval{}, false
	}
	// 十六進位字面量防禦的**源碼層**兜底：AST 走查只看得到字面量節點，
	// 值運算式若把 hex 藏在二元 / 呼叫運算元裡（如 `f(0x01)`），由這段
	// span 文字掃描補上（見本函式頂部註釋）。故一律不移除——寧可保守。
	if containsHexLiteral(src, lineStarts, node.Value) {
		return fmtRemoval{}, false
	}
	pos := node.Type.Pos()
	sl, sc := pos.Line, pos.Column
	if sl < 1 || sl > len(lineStarts) {
		return fmtRemoval{}, false
	}
	// 防禦：推斷/合成的型別（如 parser 為 `q = p.self-view()` 蓋上的 `&view-point`）
	// 其 Pos() 與變數名重合（從未寫入原始碼），沒有可移除的真實型別文本——若照常
	// 「從型別位置往後掃描移除」，會把變數名 `q` 本身刪掉、腐化原始碼（見
	// tests/view-basic.no 的回歸）。只有當型別嚴格位於變數名之後（中間至少隔一個
	// 分隔符）時，才存在可供移除的書寫型別標註。
	namePos := node.Name.Pos()
	nameEndCol := namePos.Column + len(node.Name.Value)
	if pos.Line != namePos.Line || pos.Column <= nameEndCol {
		return fmtRemoval{}, false
	}
	// 型別標註首 byte。注意：NamedType.EndPos() 與 Pos() 相同（都回傳 token 起點），
	// 無法取得型別文本長度；故改為從 typeStart 向前掃描，直到遇到分隔符
	// （空白 / = / ; / ) / 換行），精準圈出型別文本。型別標註在源碼中緊鄰這些分隔符，
	// 且型別本身不含空白，因此掃描可靠。
	typeStart := lineStarts[sl-1] + (sc - 1)
	typeEndExcl := typeStart
	for typeEndExcl < len(src) {
		c := src[typeEndExcl]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' ||
			c == '=' || c == ';' || c == ')' || c == '}' {
			break
		}
		typeEndExcl++
	}
	if typeEndExcl >= len(src) {
		// 未遇分隔符（型別位於檔案末端且無 = ）—— 理論上不應發生（lint 要求有值），跳過。
		return fmtRemoval{}, false
	}
	if src[typeEndExcl] == '\n' || src[typeEndExcl] == '\r' {
		// 跨行型別標註（極少見）：跳過，避免破壞排版，交由手動處理。
		return fmtRemoval{}, false
	}
	if typeEndExcl <= typeStart {
		return fmtRemoval{}, false
	}
	// 移除型別前導空白（name 與型別之間的空格/tab）；型別後的空白（即 `=` 前的分隔）
	// 保留，因此結果為 `name = value`，恰好一個空格。
	//
	// 可空型別 `?T`：NamedType.Pos() 指向 `T`（`?` 之後），故移除起點必須往回延伸
	// 吃掉 `?` 及其前導空白，否則會留下懸空 `?` 造成語法錯：
	//   `c ?conn = f()` -> （未修正）`c ? = f()`  ✗  -> （修正後）`c = f()`  ✓
	wsStart := typeStart
	for {
		for wsStart-1 >= lineStarts[sl-1] && (src[wsStart-1] == ' ' || src[wsStart-1] == '\t') {
			wsStart--
		}
		if wsStart-1 >= lineStarts[sl-1] && src[wsStart-1] == '?' {
			wsStart--
			continue // 支援 ??T 等多層可空
		}
		break
	}
	return fmtRemoval{wsStart, typeEndExcl}, true
}

// containsHexLiteral 回傳值運算式是否含蓄十六進位字面量（0xNN）。
// 雙重檢查：(1) AST 走查 IntegerLiteral.Raw 前綴（fmt.ExpressionHasHexLiteral，
// 與 LSP 共用，精準，不會把字串裡的 "0x" 誤判）；(2) 值源碼 span 文字掃描兜底，
// 捕捉 AST 走查未涵蓋的巢狀形態（如二元/呼叫運算元中的 hex）。任一命中即視為含 hex。
func containsHexLiteral(src string, lineStarts []int, e parser.Expression) bool {
	if e == nil {
		return false
	}
	if nfmt.ExpressionHasHexLiteral(e) {
		return true
	}
	start, end := exprSpan(lineStarts, e)
	if start >= 0 && end > start && end <= len(src) {
		sub := src[start:end]
		if strings.Contains(sub, "0x") || strings.Contains(sub, "0X") {
			return true
		}
	}
	return false
}

// exprSpan 回傳表達式在 src 中覆蓋的 [start, end) byte 區間（由行/列經 lineStarts
// 換算）。無法定位時回傳 (-1, -1)。EndPos 取最末 token 的起點列，已足夠包含該
// token 的 "0x" 前綴，故文字掃描不會漏判 hex。
func exprSpan(lineStarts []int, e parser.Expression) (int, int) {
	pos := e.Pos()
	end := e.EndPos()
	if pos.Line < 1 || pos.Line > len(lineStarts) || end.Line < 1 || end.Line > len(lineStarts) {
		return -1, -1
	}
	start := lineStarts[pos.Line-1] + (pos.Column - 1)
	endOff := lineStarts[end.Line-1] + (end.Column - 1)
	if start < 0 || endOff < start {
		return -1, -1
	}
	return start, endOff
}

// sourceParses 回傳 source 是否可在 formatter 的解析選項下成功解析（無解析錯誤）。
// 這裡複製 fmt 路徑的選項（S4 起為 SkipLowering），與 parseProgramForFmt 保持一致，
// 避免選項差異造成誤判。
//
// 🔴 刻意「不」注入跨模組簽名（2026-11-16 實測）：帶 cfg 的 parse 會多報
// 「option match must handle all branches … missing: err」這類語義診斷——裸
// parse 看不到 fs.write-str 回 ?bool，會靜默通過。本函式只用來回驗「移除標註
// 後是否仍可解析」，補 cfg 反而會把大量合法移除誤判成不可解析，連帶讓
// fixRedundantTypeSourceWithConfig 直接退回原檔。別順手把 cfg 傳進來。
func sourceParses(source string) bool {
	lx := lexer.New(source)
	p := parser.New(lx)
	p.SkipLowering = true
	p.ParseProgram()
	return len(p.Errors()) == 0
}

// applyRemovals 按升序拼接移除區間，得到修復後源碼。區間互不重疊（同一陳述至多一個冗餘標註）。
func applyRemovals(src string, removals []fmtRemoval) string {
	sort.Slice(removals, func(i, j int) bool { return removals[i].start < removals[j].start })
	var b strings.Builder
	prev := 0
	for _, rm := range removals {
		if rm.start < prev {
			continue // 防禦：理論上不重疊
		}
		b.WriteString(src[prev:rm.start])
		prev = rm.end
	}
	b.WriteString(src[prev:])
	return b.String()
}

// fixRedundantTypeInFile 讀入單檔（磁碟內容），移除冗餘型別標註，回傳修復後源碼。
// 若無任何可移除處則回傳 ok=false。
//
// 兩段式策略：
//  1. Path 1（standalone）：先嘗試磁碟檔自身獨立解析。快且保守，適用於能獨立解析
//     的檔（無 expect: 標記 / 可解析的 import）。
//  2. Path 2（package-context vet）：若 standalone 失敗（多數測試 fixture 無法獨立
//     解析），改以 nbuild.VetFileWithLints 取 tcpoxtfd 報告（會解析 import、跨模組
//     推斷型別），只對「歸屬本檔」的 tcpoxtfd 套用移除。這讓 --fix=redundant 能清除
//     測試檔中那些「標註確實冗餘但因 standalone 解析不過而未被工具處理」的提示
//     （如 `?yaml.yaml`、`[str]`、純量標註），與 `no vet` 的報告對齊。
func fixRedundantTypeInFile(filename string, sigCtx *fmtSigContext) (string, bool) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return "", false
	}
	src := string(data)

	// Path 1: standalone parse (fast, conservative). 與預設 `no fmt` 的
	// computeFmtResult 共用同一份注入協定；sigCtx 為 nil（單元測試 / 舊呼叫）
	// 時 configFor 回零配置，行為與從前逐位元組一致。
	cfg := sigCtx.configFor(filename, src)
	if reduced, ok := fixRedundantTypeSourceWithConfig(src, cfg); ok {
		return reduced, true
	}

	// Path 2: package-context vet (handles files that don't parse standalone).
	return fixRedundantTypeInFileWithVet(filename, src)
}

// fixRedundantTypeInFileWithVet 以 package-context vet 驅動的冗餘型別標註移除。
// 流程：nbuild.VetFileWithLints(filename) 取得 lint 清單 → 過濾 TraceID=="tcpoxtfd"
// 且 File 歸屬本檔者 → 用本檔自身（允許錯誤恢復的）解析定位 LetStatement 節點 →
// 複用 computeRedundantTypeRemoval 計算 byte 區間並套用移除。
//
// 關鍵：vet 的 tcpoxtfd 行號取自 checker.checkRedundantTypeInStmt（s.Type.Pos()），
// 與 findRedundantTypeNode 的定位完全一致，故能精準對位。File 為空時視為本檔（單檔
// vet 時主檔語句的 SourceFile 可能為空，回退到輸入路徑），非本檔（依賴模組）則跳過，
// 避免誤改他人程式碼。
//
// 回歸驗證：移除後把 reduced 寫入原檔同目錄的暫存 .no，再用 vet 確認 (a) 我們鎖定的
// tcpoxtfd 已消失；(b) 本檔 error 數未增加。這比 standalone 路徑的 sourceParses 更權威：
// 能容許 expect: 標記等「原檔本就無法由 formatter parser 獨立解析」的測試 fixture，
// 同時仍能擋下 map/set 字面量移除型別後編譯器確實會報錯的真壞情況。
func fixRedundantTypeInFileWithVet(filename, src string) (string, bool) {
	abs, aerr := filepath.Abs(filename)
	if aerr != nil {
		abs = filename
	}
	absClean := filepath.Clean(abs)

	lints, err := nbuild.VetFileWithLints(filename, nbuild.BuildOptions{})
	if err != nil {
		return "", false
	}

	// 原始檔案層級的 error 數（用於事後回歸對照：移除後不得引入新 error）。
	origErrs := 0
	for _, l := range lints {
		if l.Severity != checker.LintError {
			continue
		}
		lf := l.File
		if lf == "" {
			lf = filename
		}
		if la, e := filepath.Abs(lf); e == nil && filepath.Clean(la) == absClean {
			origErrs++
		}
	}

	type pos struct{ line, col int }
	var positions []pos
	for _, l := range lints {
		if l.TraceID != "tcpoxtfd" {
			continue
		}
		lf := l.File
		if lf == "" {
			lf = filename
		}
		lfAbs, _ := filepath.Abs(lf)
		if filepath.Clean(lfAbs) != absClean {
			continue
		}
		positions = append(positions, pos{l.Line, l.Column})
	}
	if len(positions) == 0 {
		return "", false
	}

	// 用本檔自身解析（允許錯誤恢復：ParseProgram 在遇到解析錯誤時仍回傳已解析的
	// 語句）定位節點，並以 node.Value 再次確認非十六進位字面量（防禦 in depth）。
	// S4：糖形態（SkipLowering），與 standalone 路徑的 fixRedundantTypeSource 及
	// formatter 內部解析同形態；findRedundantTypeNode 為此補了 SurfaceMatch 下鑽
	// （否則臂內的冗餘標註在糖形態下定位不到 ⇒ Path 2 靜默漏修）。
	lx := lexer.New(src)
	p := parser.New(lx)
	p.SkipLowering = true
	program := p.ParseProgram()

	lineStarts := buildLineStarts(src)
	var removals []fmtRemoval
	for _, pp := range positions {
		node := parser.FindLetByTypePos(program, pp.line, pp.col)
		rm, ok := computeRedundantTypeRemoval(src, node, lineStarts)
		if !ok {
			continue
		}
		removals = append(removals, rm)
	}
	if len(removals) == 0 {
		return "", false
	}
	reduced := applyRemovals(src, removals)

	// 回歸驗證：把 reduced 寫入原檔同目錄的暫存 .no，再用 vet 確認無副作用。
	// map 字面量 `m [str]i64 = {..}` 的型別標註不可移除，已由
	// computeRedundantTypeRemoval 的 MapLiteral 檢查在上方擋下；此處再以防禦性
	// re-vet 確認移除後不引入任何新 error（例如其它非預期的解析/編譯退化）。
	// 注意：此處「不」使用 sourceParses(reduced) 做整檔守衛——Path 2 專門處理
	// 無法獨立解析的檔（多數測試 fixture 含 expect: 標記等），standalone 解析本就
	// 不過；要求 reduced 可獨立解析會把 Path 2 的所有合法移除一併拒掉。
	tmp, terr := os.CreateTemp(filepath.Dir(filename), ".fix-redundant-*.no")
	if terr != nil {
		return "", false
	}
	tmpName := tmp.Name()
	_, _ = tmp.WriteString(reduced)
	_ = tmp.Close()
	defer os.Remove(tmpName)

	tmpAbsClean := filepath.Clean(tmpName)
	reducedLints, rerr := nbuild.VetFileWithLints(tmpName, nbuild.BuildOptions{})
	if rerr != nil {
		// 無法驗證：保守不動。
		return "", false
	}
	// (a) 鎖定的 tcpoxtfd 是否仍存在（以 line,col 判定；暫存檔為單檔 vet，歸屬皆本檔）。
	remaining := map[int]map[int]bool{}
	for _, l := range reducedLints {
		if l.TraceID != "tcpoxtfd" {
			continue
		}
		lf := l.File
		if lf == "" {
			lf = tmpName
		}
		if la, e := filepath.Abs(lf); e == nil && filepath.Clean(la) == tmpAbsClean {
			if remaining[l.Line] == nil {
				remaining[l.Line] = map[int]bool{}
			}
			remaining[l.Line][l.Column] = true
		}
	}
	for _, pp := range positions {
		if remaining[pp.line][pp.col] {
			// 該 tcpoxtfd 仍被報告 → 移除無效，整檔退回（保守）。
			return "", false
		}
	}
	// (b) 本檔 error 數不得增加。
	newErrs := 0
	for _, l := range reducedLints {
		if l.Severity != checker.LintError {
			continue
		}
		lf := l.File
		if lf == "" {
			lf = tmpName
		}
		if la, e := filepath.Abs(lf); e == nil && filepath.Clean(la) == tmpAbsClean {
			newErrs++
		}
	}
	if newErrs > origErrs {
		return "", false
	}
	return reduced, true
}

// findRedundantTypeNode 在程式中尋找「型別標註位置恰好為 (line, col)」的 LetStatement。
// 與 checker.ValidateRedundantTypeAnnotation 的報告位置對齊（該報告的 Line/Column 即取自
// s.Type.Pos()），因此能精準定位要移除的型別節點。

// buildLineStarts 回傳每行（1-based）起始的 byte 偏移；lineStarts[i] 為第 i+1 行的起點。
func buildLineStarts(src string) []int {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// leadingWhitespace 傳回字串開頭的空白（縮排），用於新插入註解行對齊陳述。
func leadingWhitespace(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, " \t"))]
}

// prepareCLICompile 在真实编译命令（build / run / test / vet）進入前端前做
// 兩件事：
//  1. 開啟 `#` 導入的嚴格模式（必須以包名開頭，禁止 `/` 本地地址）；
//  2. 校驗 workspace.noml 的每個映射值都指向含 package.noml 的合法 package。
//
// 從目前工作目錄向上找 workspace 根；找不到 workspace.noml 時不校驗。校驗
// 失敗直接以非零碼結束。此函式只由 CLI 命令層呼叫——編譯器自身的單元測試
// 直接呼叫 Transpiler.Compile，不開啟嚴格模式，以保留對 `# /tmp-mod` 這類
// 本地路徑夾具的支援（這些夾具驗證的是編譯器底層跨模組機制，非使用者專案）。
func prepareCLICompile() {
	nbuild.SetEnforcePackageImports(true)
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	wsRoot, ok := pkg.FindWorkspaceRoot(cwd)
	if !ok {
		return
	}
	if err := pkg.ValidateWorkspacePackages(wsRoot); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func buildCommand(args []string) {
	prepareCLICompile()
	nbuild.ClearCaches()
	// Extract -ld-KEY=VALUE pairs before flag parsing
	ldFlags, args := parseLDFlags(args)
	args = parseLLVMCAPIFlag(args)
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	outputFile := fs.String("o", "", i18n.P("vffhhi55", "Output file path"))
	cc := fs.String("cc", "clang", i18n.P("7k5x9q9a", "C compiler: clang (default), zig"))
	target := fs.String("target", "", i18n.P("g2ex1gxt", "Target triple (e.g. x86_64-linux-gnu, aarch64-macos-gnu, x86_64-windows-gnu, wasm32-wasi)"))
	unsafe := fs.Bool("unsafe", false, i18n.P("5o3x4h4d", "Skip bounds checks for maximum performance (unsafe)"))
	optPayloadInlineThreshold := fs.Int("option-payload-inline-threshold", 0, i18n.P("aazb9b1n", "Byte threshold for inlining an option (?T) payload, measured over the PAYLOAD only (the 8-byte tag area is not counted). Default 256, minimum 8; larger payloads are heap-boxed"))
	wasmDirect := fs.Bool("wasm-direct", false, i18n.P("23ki71z9", "Use Direct WASM backend (no LLVM toolchain required, browser-compatible)"))
	jsBackend := fs.Bool("js", false, i18n.P("2u63w9uc", "Use JS backend (emit JavaScript source, no LLVM toolchain required)"))
	browserMode := fs.Bool("browser", false, i18n.P("2psk9dma", "Generate browser-targeted output (HTML + JS, requires --js)"))
	esmCDN := fs.String("esm-cdn", "", i18n.P("pa3bgtjn", "CDN base for browser ESM import maps (default https://esm.sh; also settable via package.noml compiler.esm-cdn)"))
	shared := fs.Bool("shared", false, i18n.P("n1cabi10", "Build a shared library (.dylib/.so/.dll) exposing #{cabi} functions; also emits a C header"))
	header := fs.String("header", "", i18n.P("n1cabi11", "Output path for the generated C ABI header (default: <output>.h)"))
	checkOnly := fs.Bool("check", false, i18n.P("d8c4hm2k", "Run the full compile pipeline but write no output files (no binary, JS, WASM, header or IR)"))
	fs.Usage = func() {
		fmt.Println(i18n.P("let8mtmo", "Usage: no build [flags] <file|directory>"))
		fmt.Println("")
		fmt.Println(i18n.P("64bt3a50", "Build Nolang source files to an executable."))
		fmt.Println(i18n.P("4eyd78yc", "If no file/directory is specified and workspace.noml exists,"))
		fmt.Println(i18n.P("wu70c4w0", "all projects in workspace.noml are built in parallel."))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println(i18n.P("iqszywlc", "For wasm32-wasi target, set $WASI_SYSROOT to your wasi-sysroot path."))
		fmt.Println(i18n.P("3rob7gjj", "Use --wasm-direct to bypass LLVM toolchain and emit WASM directly (browser-compatible)."))
		fmt.Println(i18n.P("hoal6bo9", "Use --js to bypass LLVM toolchain and emit JavaScript source (Node.js/browser-compatible)."))
		fmt.Println(i18n.P("squ5w5co", "Use --browser with --js to generate browser-targeted JS and an HTML wrapper."))
		fmt.Println(i18n.P("18uic4sz", "Use -v to emit LLVM IR (.ll) files for analysis alongside the build."))
		fmt.Println(i18n.P("74e32kaz", "Use --llvm-capi to compile IR in-process via the LLVM C API (non-debug builds only; off by default)."))
		fmt.Println(i18n.P("n1cabi12", "Use --shared with #{cabi='symbol'} functions to build a shared library and its C header."))
		fmt.Println(i18n.P("f3n0v6q1", "Use --check to validate a full build (including codegen) without writing any artifacts."))
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("elep1kra", "  no build                  build current directory or workspace.noml projects"))
		fmt.Println(i18n.P("zr0vmo3q", "  no build main.no"))
		fmt.Println(i18n.P("58nk14b4", "  no build -o output main.no"))
		fmt.Println(i18n.P("8h17gwzn", "  no build -cc zig main.no"))
		fmt.Println(i18n.P("rdl2c2x2", "  no build -target x86_64-linux-gnu main.no"))
		fmt.Println(i18n.P("nmxsz1go", "  no build -target wasm32-wasi main.no"))
		fmt.Println(i18n.P("eqsalj72", "  no build -unsafe main.no  build without bounds checks (max performance)"))
		fmt.Println(i18n.P("wcoza64y", "  no build --option-payload-inline-threshold=16 main.no   box every ?T payload bigger than 16 bytes"))
		fmt.Println(i18n.P("mt377i94", "  no build --wasm-direct -target wasm32-wasi main.no  emit WASM without LLVM toolchain"))
		fmt.Println(i18n.P("emlptf1e", "  no build --wasm-direct -o out.wasm main.no        Direct WASM backend with explicit output"))
		fmt.Println(i18n.P("yoq1krwy", "  no build --js main.no                              emit JavaScript (type erasure)"))
		fmt.Println(i18n.P("hvuu1dxx", "  no build --js -o app.js main.no                    JS backend with explicit output"))
		fmt.Println(i18n.P("r5fkc5h1", "  no build --js --browser main.no                    emit browser JS + HTML wrapper"))
		fmt.Println(i18n.P("n1cabi13", "  no build --shared -o dist/libdemo.dylib main.no    shared library + dist/libdemo.h"))
		fmt.Println(i18n.P("q9f2s7wa", "  no build --check main.no                           validate the whole build, write nothing"))
		fmt.Println("")
		fmt.Println(i18n.P("shw0oc0z", "Third-party ESM imports (JS backend only): pull in npm packages with"))
		fmt.Println(i18n.P("i9bcpk5g", "  # npm/lodash               the whole module object (use lodash.get(...))"))
		fmt.Println(i18n.P("r1wo1izg", "  # npm/lodash.get as get    one named/exported binding"))
		fmt.Println(i18n.P("pgwm8msy", "  # npm/lodash.default as d  the package default export"))
		fmt.Println(i18n.P("603y6hgq", "Each package must be declared in package.noml dependencies (or"))
		fmt.Println(i18n.P("i31bp0tk", "devDependencies) and installed with npm install before `no run --js`."))
		fmt.Println(i18n.P("0gl7izq7", "Browser output resolves them through an import map; point it at"))
		fmt.Println(i18n.P("capaq6dh", "another CDN with --esm-cdn (e.g. https://cdn.jsdelivr.net/npm)."))
	}
	_ = fs.Parse(args)
	if *shared && (*wasmDirect || *jsBackend) {
		fmt.Fprintln(os.Stderr, "Error: --shared requires the LLVM backend (incompatible with --js / --wasm-direct)")
		os.Exit(1)
	}

	var inputPath string
	if len(fs.Args()) == 0 {
		inputPath = "."
	} else {
		inputPath = fs.Args()[0]
	}
	// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
	if inputPath != "." {
		if verr := pkg.ValidateSourcePathName(inputPath); verr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", verr)
			os.Exit(1)
		}
	}
	// 未指定 target 時自動檢測當前平台
	targetStr := *target
	if targetStr == "" {
		targetStr = nbuild.DetectTarget()
	}

	// 後端選擇（JS / Direct-WASM / LLVM 的 auto-detect）已集中至 build 層的
	// nbuild.ResolveBackend；此處不再複製 package.noml emit=="js" 的判斷邏輯
	// （見下方 ResolveBackend 呼叫）。

	opts := nbuild.BuildOptions{
		CC:                           *cc,
		Target:                       targetStr,
		Verbose:                      verbose,
		Output:                       *outputFile,
		NoBoundsCheck:                *unsafe,
		OptionPayloadInlineThreshold: *optPayloadInlineThreshold,
		UseDirectWasm:                *wasmDirect,
		UseJS:                        *jsBackend,
		BrowserMode:                  *browserMode,
		CompilerVersion:              version,
		LDFlags:                      ldFlags,
		ESMCDN:                       *esmCDN,
		Shared:                       *shared,
		Header:                       *header,
		CheckOnly:                    *checkOnly,
	}

	// 後端決策集中化：ResolveBackend 是唯一決策點（Direct-WASM > JS > LLVM），
	// BuildBackend 是唯一分發點。命令層不再複製三後端的判斷與寫盤邏輯。
	// 無參數時，優先檢查 workspace.noml 並行編譯（workspace 模式不走 BuildBackend）。
	if len(fs.Args()) == 0 {
		if _, err := os.Stat(pkg.WorkspaceFileName); err == nil {
			if err := nbuild.BuildWorkspace(".", opts); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	// 為 ResolveBackend 載入 package（emit=="js" 自動偵測與目錄→main.no 解析）。
	checkDir := inputPath
	if info, err := os.Stat(inputPath); err == nil && !info.IsDir() {
		checkDir = filepath.Dir(inputPath)
	}
	pkg, _ := nbuild.LoadPackage(checkDir)

	kind := nbuild.ResolveBackend(opts, pkg)
	// 確保後端子函式拿到正確開關（BuildBackend 依 kind 分發，但 BuildJS /
	// BuildDirectWasm 仍會讀 opts 旗標）。
	if kind == nbuild.BackendJS {
		opts.UseJS = true
	} else if kind == nbuild.BackendWASMDirect {
		opts.UseDirectWasm = true
	}

	outPath, berr := nbuild.BuildBackend(kind, inputPath, opts)
	if berr != nil {
		if de, ok := asBuildDiagnostic(berr); ok {
			// 結構化診斷：與 no vet 同格式（見 #6 follow-up）。
			printLintResults([]nbuild.LintResult{{File: inputPath, Lints: de.Lints}})
		} else {
			fmt.Fprintf(os.Stderr, "Error: %v\n", berr)
		}
		os.Exit(1)
	}

	// --check 沒有產物，印出檢查成功而非「Build successful: <path>」。
	if *checkOnly {
		fmt.Printf(i18n.P("t4y7k2m8", "Check successful: %s\n"), inputPath)
		return
	}

	// Part B：始終顯示產物路徑（原僅 -v 才印 Build successful）。
	// Browser 模式額外印 .js 與「Open in browser」提示（buildJSBackend 回傳 .html 路徑）。
	if kind == nbuild.BackendJS && opts.BrowserMode {
		jsPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".js"
		fmt.Printf(i18n.P("8r9be4h9", "Built: %s\n"), jsPath)
		fmt.Printf(i18n.P("8r9be4h9", "Built: %s\n"), outPath)
		fmt.Printf(i18n.P("zdbv29a2", "Open in browser: %s\n"), outPath)
	} else {
		fmt.Printf(i18n.P("dhae25dd", "Build successful: %s\n"), outPath)
	}

	// 第三方 ESM：build 只警告不攔截——產物本身就是合法的 ESM，缺包只影響
	// `no run --js` 執行期能否解析到模組（browser 走 CDN import map，通常無感）。
	if kind == nbuild.BackendJS {
		if missing, _, derr := nbuild.CheckESMDeps(inputPath); derr == nil && len(missing) > 0 {
			fmt.Fprintf(os.Stderr, "Warning: ESM module(s) not installed: %s (run: npm install %s)\n",
				strings.Join(missing, ", "), strings.Join(missing, " "))
		}
	}
}

func runCommand(args []string) {
	prepareCLICompile()
	nbuild.ClearCaches()
	// Extract -ld-KEY=VALUE pairs before flag parsing
	ldFlags, args := parseLDFlags(args)
	args = parseLLVMCAPIFlag(args)
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cc := fs.String("cc", "clang", i18n.P("7k5x9q9a", "C compiler: clang (default), zig"))
	target := fs.String("target", "", i18n.P("g2ex1gxt", "Target triple (e.g. x86_64-linux-gnu, aarch64-macos-gnu, x86_64-windows-gnu, wasm32-wasi)"))
	unsafe := fs.Bool("unsafe", false, i18n.P("5o3x4h4d", "Skip bounds checks for maximum performance (unsafe)"))
	optPayloadInlineThreshold := fs.Int("option-payload-inline-threshold", 0, i18n.P("aazb9b1n", "Byte threshold for inlining an option (?T) payload, measured over the PAYLOAD only (the 8-byte tag area is not counted). Default 256, minimum 8; larger payloads are heap-boxed"))
	wasmDirect := fs.Bool("wasm-direct", false, i18n.P("23ki71z9", "Use Direct WASM backend (no LLVM toolchain required, browser-compatible)"))
	jsBackend := fs.Bool("js", false, i18n.P("dre61zsd", "Use JS backend (emit JavaScript, run with --js-runtime; default node)"))
	browserMode := fs.Bool("browser", false, i18n.P("ci3l2aku", "Open in browser (requires --js)"))
	esmCDN := fs.String("esm-cdn", "", i18n.P("pa3bgtjn", "CDN base for browser ESM import maps (default https://esm.sh; also settable via package.noml compiler.esm-cdn)"))
	jsRuntime := fs.String("js-runtime", defaultJSRuntime, i18n.P("deuvryn0", "JS runtime used by --js runs: node (default), bun, deno, ... (extra args allowed, e.g. \"deno run --allow-read\")"))
	fs.Usage = func() {
		fmt.Println(i18n.P("k2wgp5l6", "Usage: no run [<package|dir|file>]"))
		fmt.Println("")
		fmt.Println(i18n.P("99vq7t38", "Build and run a Nolang project."))
		fmt.Println(i18n.P("m0nvgkbt", "The argument is resolved in this order:"))
		fmt.Println(i18n.P("suhqncsk", "  1. an existing .no file        -> run that file"))
		fmt.Println(i18n.P("eu5v0rj9", "  2. an existing directory       -> run its main.no"))
		fmt.Println(i18n.P("iztes0wp", "  3. a package name in workspace  -> run that package's main.no"))
		fmt.Println(i18n.P("vjj66evx", "With no argument, runs main.no in the current directory."))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println(i18n.P("iqszywlc", "For wasm32-wasi target, set $WASI_SYSROOT to your wasi-sysroot path."))
		fmt.Println(i18n.P("3rob7gjj", "Use --wasm-direct to bypass LLVM toolchain and emit WASM directly (browser-compatible)."))
		fmt.Println(i18n.P("5nlhrsc7", "Use --js to bypass LLVM toolchain and emit JavaScript (run with node)."))
		fmt.Println(i18n.P("srpc0cgx", "Use --js --browser to emit browser JS + HTML and open in the default browser."))
		fmt.Println(i18n.P("mlyz11mg", "Use --js-runtime <cmd> to choose the JS runtime for `no run --js` (node, bun, deno, ...)."))
		fmt.Println(i18n.P("74e32kaz", "Use --llvm-capi to compile IR in-process via the LLVM C API (non-debug builds only; off by default)."))
		fmt.Println("")
		fmt.Println(i18n.P("1zgxpqk7", "Third-party ESM imports (--js): import npm packages with `# npm/lodash`,"))
		fmt.Println(i18n.P("vkq3r0r2", "`# npm/lodash.get as get` or `# npm/lodash.default as d`. Declare them in"))
		fmt.Println(i18n.P("vuvokhaa", "package.noml dependencies and npm install first; `no run --js` fails with"))
		fmt.Println(i18n.P("yu5ep241", "an install hint when a package is missing."))
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("zy88y2ur", "  no run                       build and run main.no in current dir"))
		fmt.Println(i18n.P("w826wv42", "  no run foo                   run package 'foo' (from workspace.noml)"))
		fmt.Println(i18n.P("yxf3nmjr", "  no run ./foo                 run the ./foo directory's main.no"))
		fmt.Println(i18n.P("p08xevlx", "  no run main.no               build and run main.no"))
		fmt.Println(i18n.P("wttj7qs9", "  no run -cc zig main.no       build and run with Zig compiler"))
		fmt.Println(i18n.P("b978wrdx", "  no run -target wasm32-wasi main.no"))
		fmt.Println(i18n.P("3u2xl8v7", "  no run --wasm-direct main.no  build via Direct WASM backend then run with wasmtime (if available)"))
		fmt.Println(i18n.P("ne9gyl5c", "  no run --js main.no            build via JS backend then run with node"))
		fmt.Println(i18n.P("ol21t36r", "  no run --js --js-runtime bun main.no     same, with bun (node, bun, deno, ...)"))
		fmt.Println(i18n.P("e01glh6p", "  no run --js --browser main.no  build browser JS + HTML and open in default browser"))
	}
	_ = fs.Parse(args)

	// 解析執行目標：包名（來自最近 workspace.noml）/ 資料夾 / 檔案。
	// 無參數時預設為目前目錄（資料夾語意，執行其中的 main.no）。
	var runArg string
	if len(fs.Args()) > 0 {
		runArg = fs.Args()[0]
	}
	// fs.Args()[0] 是執行目標（檔 / 目錄 / 包名），其餘才是要轉交給編譯產物的
	// 程式參數。`no run`（無參數）時 Args 為空，直接切片 [1:] 會越界 panic。
	runProgramArgs := fs.Args()
	if len(runProgramArgs) > 0 {
		runProgramArgs = runProgramArgs[1:]
	}
	// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線（見 ValidateSourcePathName）。
	if runArg != "" && runArg != "." {
		if verr := pkg.ValidateSourcePathName(runArg); verr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", verr)
			os.Exit(1)
		}
	}
	inputPath, rerr := resolveRunTarget(runArg)
	if rerr != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", rerr)
		os.Exit(1)
	}

	tmpDir, err := os.MkdirTemp("", "nolang-run")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv("NOLANG_KEEP_IR") == "" {
		defer os.RemoveAll(tmpDir)
	} else {
		fmt.Fprintf(os.Stderr, "[debug] keep run tmp dir: %s\n", tmpDir)
	}

	// 未指定 target 時自動檢測當前平台
	targetStr := *target
	if targetStr == "" {
		targetStr = nbuild.DetectTarget()
	}

	// 後端決策集中化：ResolveBackend 是唯一決策點（Direct-WASM > JS > LLVM），
	// BuildBackend 是唯一分發點。命令層只做「依 kind 選擇執行方式」（node /
	// 瀏覽器 / wasmtime / 原生二進位），不再複製三後端的判斷與寫盤邏輯。
	opts := nbuild.BuildOptions{
		CC:                           *cc,
		Target:                       targetStr,
		Verbose:                      verbose,
		NoBoundsCheck:                *unsafe,
		OptionPayloadInlineThreshold: *optPayloadInlineThreshold,
		UseDirectWasm:                *wasmDirect,
		UseJS:                        *jsBackend,
		BrowserMode:                  *browserMode,
		CompilerVersion:              version,
		LDFlags:                      ldFlags,
		ESMCDN:                       *esmCDN,
	}

	// 為 ResolveBackend 載入 package（emit=="js" 自動偵測與目錄→main.no 解析）。
	checkDir := filepath.Dir(inputPath)
	if info, err := os.Stat(inputPath); err == nil && info.IsDir() {
		checkDir = inputPath
	}
	pkg, _ := nbuild.LoadPackage(checkDir)
	kind := nbuild.ResolveBackend(opts, pkg)

	// 依後端決定暫存產物路徑（run/test 統一產出到 tmpDir）。
	switch kind {
	case nbuild.BackendJS:
		if *browserMode {
			baseName := strings.TrimSuffix(filepath.Base(inputPath), ".no")
			if baseName == "main" {
				if p, _ := nbuild.LoadPackage(filepath.Dir(inputPath)); p != nil && p.Name != "" {
					baseName = p.Name
				}
			}
			opts.Output = filepath.Join(tmpDir, baseName+".js")
		} else {
			opts.Output = filepath.Join(tmpDir, "out.js")
		}
	case nbuild.BackendWASMDirect:
		opts.Output = filepath.Join(tmpDir, "out.wasm")
	default: // BackendLLVM
		opts.Output = filepath.Join(tmpDir, "out")
	}

	// wasip1 瀏覽器沙箱不支援 spawn 子行程，除 LLVM 靜態產出外皆不可執行。
	if runtime.GOOS == "wasip1" && kind != nbuild.BackendLLVM {
		fmt.Fprintln(os.Stderr, "Error: running compiled output not supported in browser playground")
		os.Exit(1)
	}

	outPath, berr := nbuild.BuildBackend(kind, inputPath, opts)
	if berr != nil {
		if de, ok := asBuildDiagnostic(berr); ok {
			// 結構化診斷：與 no vet 同格式，直接消費 *build.DiagnosticError 的
			// Lints，取代扁平的 err.Error() 印出（見 #6 follow-up）。
			printLintResults([]nbuild.LintResult{{File: inputPath, Lints: de.Lints}})
		} else {
			fmt.Fprintf(os.Stderr, "Error: %v\n", berr)
		}
		os.Exit(1)
	}

	switch kind {
	case nbuild.BackendJS:
		// 第三方 ESM（# npm/…）在執行期有兩個硬性要求：
		// 1. node 版本：bundle 在 tmpDir 內，向上找不到專案的 node_modules，
		//    必須先把 node_modules 鏈接進來；缺包直接報錯並給安裝提示。
		// 2. browser 版本：<script type="module"> 在 file:// 下被 CORS 攔截，
		//    必須起本地 http 服務再打開。無 ESM 時兩條路徑保持原行為。
		esmMissing, esmNM, esmErr := nbuild.CheckESMDeps(inputPath)
		hasESM := esmErr == nil && (len(esmMissing) > 0 || esmNM != "")
		if *browserMode {
			if hasESM {
				serveESMAndOpen(tmpDir, outPath)
				return
			}
			// Open in default browser
			var openCmd *exec.Cmd
			switch runtime.GOOS {
			case "darwin":
				openCmd = exec.Command("open", outPath)
			case "linux":
				openCmd = exec.Command("xdg-open", outPath)
			case "windows":
				openCmd = exec.Command("cmd", "/c", "start", outPath)
			default:
				fmt.Printf(i18n.P("zdbv29a2", "Open in browser: %s\n"), outPath)
				return
			}
			if err := openCmd.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to open browser: %v\n", err)
				fmt.Printf(i18n.P("n48cusda", "Open manually: %s\n"), outPath)
			}
			return
		}
		if hasESM && len(esmMissing) > 0 {
			fmt.Fprintf(os.Stderr, "Error: ESM module(s) not installed: %s\nRun: npm install %s\n",
				strings.Join(esmMissing, ", "), strings.Join(esmMissing, " "))
			os.Exit(1)
		}
		if hasESM && esmNM != "" {
			link := filepath.Join(tmpDir, "node_modules")
			if _, lerr := os.Lstat(link); lerr != nil {
				if err := os.Symlink(esmNM, link); err != nil {
					fmt.Fprintf(os.Stderr, "Warning: could not link node_modules for module resolution: %v\n", err)
				}
			}
		}
		// 本地檔案形態的 ESM 依賴（`wasm = './math-wasm.mjs'`）不在
		// node_modules 裡，而是相對 bundle 自身位置解析，所以必須把專案目錄
		// 下的同一個檔案鏈接進 tmpDir。其自身的相對導入（例如 wrapper 裡的
		// `./math.wasm`）由 node 的 symlink realpath 行為自然回到專案目錄解析。
		if localAssets, aerr := nbuild.LocalESMAssets(inputPath); aerr == nil {
			if projectDir, aerr2 := filepath.Abs(filepath.Dir(inputPath)); aerr2 == nil {
				for _, spec := range localAssets {
					target := filepath.Join(projectDir, filepath.FromSlash(spec))
					link := filepath.Join(tmpDir, filepath.FromSlash(spec))
					if _, serr := os.Stat(target); serr != nil {
						fmt.Fprintf(os.Stderr, "Warning: local module %s not found (expected %s)\n", spec, target)
						continue
					}
					if _, lerr := os.Lstat(link); lerr == nil {
						continue
					}
					if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
						fmt.Fprintf(os.Stderr, "Warning: could not link local module %s: %v\n", spec, err)
						continue
					}
					if err := os.Symlink(target, link); err != nil {
						fmt.Fprintf(os.Stderr, "Warning: could not link local module %s: %v\n", spec, err)
					}
				}
			}
		}
		// 以 --js-runtime 指定的 JS 執行期跑編譯產物（預設 node；可換 bun/deno 等）。
		// spec 的第一個 token 是可執行檔，其餘是腳本路徑前的額外參數
		// （如 "deno run --allow-read"）。缺執行期時給出明確提示。
		rtExe, rtArgs, rtOK := resolveJSRuntime(*jsRuntime, exec.LookPath)
		if !rtOK {
			fmt.Fprintf(os.Stderr, "Built: %s\n", outPath)
			fmt.Fprintf(os.Stderr, "Error: JS runtime %q not found in PATH; install it, or pick another with --js-runtime (node, bun, deno, ...)\n", rtExe)
			os.Exit(1)
		}
		runArgs := append(append([]string{}, rtArgs...), outPath)
		runArgs = append(runArgs, runProgramArgs...)
		cmd := exec.Command(rtExe, runArgs...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	case nbuild.BackendWASMDirect:
		// 以 wasmtime 執行編譯產物（若不可用則提示使用者手動執行）。
		if _, lerr := exec.LookPath("wasmtime"); lerr != nil {
			fmt.Fprintf(os.Stderr, "Built: %s\n", outPath)
			fmt.Fprintln(os.Stderr, "Error: wasmtime not in PATH; run manually: wasmtime run "+outPath)
			os.Exit(1)
		}
		cmd := exec.Command("wasmtime", append([]string{"run", outPath}, runProgramArgs...)...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	default: // BackendLLVM
		if runtime.GOOS == "wasip1" {
			// WASM 下無法執行編譯產物（瀏覽器沙箱不支援 spawn 子行程）。
			fmt.Fprintln(os.Stderr, "Error: running compiled binary not supported in browser playground")
			os.Exit(1)
		}
		runCmd := exec.Command(outPath, runProgramArgs...)
		runCmd.Stdin = os.Stdin
		runCmd.Stdout = os.Stdout
		runCmd.Stderr = os.Stderr
		if runErr := runCmd.Run(); runErr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", runErr)
			os.Exit(1)
		}
	}
}

// defaultJSRuntime is the runtime `no run --js` uses when --js-runtime is not
// given. It is the single source of truth: the flag default and the fallback in
// jsRuntimeSpec both reference it.
const defaultJSRuntime = "node"

// jsRuntimeSpec splits a --js-runtime value into the executable and the extra
// arguments that must precede the script path. The first whitespace-separated
// token is the runtime ("node", "bun", "deno", a path, ...); the rest are
// runtime flags, so subcommand-style runtimes work too
// ("deno run --allow-read"). An empty spec falls back to the default runtime,
// keeping the historical `no run --js` behavior bit-for-bit.
func jsRuntimeSpec(spec string) (exe string, extraArgs []string) {
	fields := strings.Fields(spec)
	if len(fields) == 0 {
		return defaultJSRuntime, nil
	}
	return fields[0], fields[1:]
}

// resolveJSRuntime picks the executable for a --js-runtime spec. When the spec
// is left at the default and `node` is absent, Debian/Ubuntu's `nodejs` binary
// is accepted as the same runtime; an explicit --js-runtime is never
// overridden, and extra runtime args also disable the fallback (a spec like
// "node --enable-source-maps" was written on purpose).
func resolveJSRuntime(spec string, lookPath func(string) (string, error)) (exe string, extraArgs []string, ok bool) {
	exe, extraArgs = jsRuntimeSpec(spec)
	if _, err := lookPath(exe); err == nil {
		return exe, extraArgs, true
	}
	if exe == defaultJSRuntime && len(extraArgs) == 0 {
		if _, err := lookPath("nodejs"); err == nil {
			return "nodejs", extraArgs, true
		}
	}
	return exe, extraArgs, false
}

// packageDirForInput 回報查找 package.noml 的起點：目錄輸入查自己，檔案輸入查上層。
func packageDirForInput(inputPath string, isDir bool) string {
	if isDir {
		return inputPath
	}
	return filepath.Dir(inputPath)
}

func testCommand(args []string) {
	prepareCLICompile()
	nbuild.ClearCaches()
	// Extract -ld-KEY=VALUE pairs before flag parsing
	ldFlags, args := parseLDFlags(args)
	args = parseLLVMCAPIFlag(args)
	fs := flag.NewFlagSet("test", flag.ExitOnError)
	cc := fs.String("cc", "clang", i18n.P("7k5x9q9a", "C compiler: clang (default), zig"))
	target := fs.String("target", "", i18n.P("g2ex1gxt", "Target triple (e.g. x86_64-linux-gnu, aarch64-macos-gnu, x86_64-windows-gnu, wasm32-wasi)"))
	wasmDirect := fs.Bool("wasm-direct", false, i18n.P("23ki71z9", "Use Direct WASM backend (no LLVM toolchain required, browser-compatible)"))
	timeoutSec := fs.Int("timeout", 60, i18n.P("l6euu21x", "per-test run timeout in seconds (0 = unlimited); a single hang is killed and reported, not fatal to the whole run"))
	fs.Usage = func() {
		fmt.Println(i18n.P("su2q9at6", "Usage: no test [<file>]"))
		fmt.Println("")
		fmt.Println(i18n.P("2ixluoth", "Run tests."))
		fmt.Println(i18n.P("73myjkcm", "  no test                     run all .no files in tests/ directory"))
		fmt.Println(i18n.P("531ftg4b", "  no test tests/my-test.no    run a single test file"))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println(i18n.P("iqszywlc", "For wasm32-wasi target, set $WASI_SYSROOT to your wasi-sysroot path."))
		fmt.Println(i18n.P("3rob7gjj", "Use --wasm-direct to bypass LLVM toolchain and emit WASM directly (browser-compatible)."))
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("8ehrkmgn", "  no test"))
		fmt.Println(i18n.P("g6phjqek", "  no test tests/my-test.no"))
		fmt.Println(i18n.P("55szl0aa", "  no test -cc zig"))
		fmt.Println(i18n.P("iubb5mnf", "  no test -target x86_64-linux-gnu"))
		fmt.Println(i18n.P("ibl465o8", "  no test -target wasm32-wasi"))
		fmt.Println(i18n.P("f5gbhit6", "  no test --wasm-direct       run tests via Direct WASM backend with wasmtime"))
		fmt.Println(i18n.P("ve2dzkxe", "  no test -timeout 90 test-std/src   run a whole dir sequentially; each file capped at 90s"))
	}
	_ = fs.Parse(args)

	var inputPath string
	if len(fs.Args()) > 0 {
		inputPath = fs.Args()[0]
	} else {
		inputPath = filepath.Join(".", "tests")
	}

	// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
	if verr := pkg.ValidateSourcePathName(inputPath); verr != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", verr)
		os.Exit(1)
	}

	info, err := os.Stat(inputPath)
	if err != nil {
		if len(fs.Args()) == 0 {
			fmt.Fprintf(os.Stderr, "Error: tests/ directory not found\n")
		} else {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
		os.Exit(1)
	}

	// 載入 package 配置以套用 ignore 列表。目錄模式要從該目錄本身找
	// package.noml；只有明確指定單一檔案時才回退到其上層目錄。
	testPkg, _ := nbuild.LoadPackage(packageDirForInput(inputPath, info.IsDir()))

	var testFiles []string
	if info.IsDir() {
		// 目錄：遞迴掃描所有 .no 文件，排除 main.no 和 lib.no
		err = filepath.WalkDir(inputPath, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// 底線開頭的目錄（如 _drafts）與 package.noml ignore 命中的目錄整棵跳過。
			if d.IsDir() {
				if pkg.IsIgnoredSourceDir(d.Name()) {
					return filepath.SkipDir
				}
				if testPkg != nil && testPkg.IsIgnoredDir(path) {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".no") {
				return nil
			}
			if name == "main.no" || name == "lib.no" {
				return nil
			}
			// 底線開頭的 .no 檔（或其上層底線目錄）是被忽略檔（草稿 / 私有），不編入測試。
			if pkg.IsIgnoredSourcePath(path) {
				return nil
			}
			// 跳過 ignore 列表中匹配的檔案
			if testPkg != nil && testPkg.IsIgnored(path) {
				return nil
			}
			// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
			if verr := pkg.ValidateSourcePathName(path); verr != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", verr)
				os.Exit(1)
			}
			testFiles = append(testFiles, path)
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if len(testFiles) == 0 {
			fmt.Println(i18n.P("fu1ow141", "No test files found in ") + inputPath)
			return
		}
	} else {
		// 單一文件
		testFiles = append(testFiles, inputPath)
	}

	// 未指定 target 時自動檢測當前平台
	targetStr := *target
	if targetStr == "" {
		targetStr = nbuild.DetectTarget()
	}

	// Direct WASM 後端路徑：編譯為 .wasm 後以 wasmtime 執行每個測試。
	// 觸發條件與 buildCommand 一致。
	useDirectWasm := *wasmDirect || (runtime.GOOS == "wasip1" && strings.Contains(targetStr, "wasm32"))
	if useDirectWasm && !*wasmDirect && runtime.GOOS == "wasip1" {
		fmt.Fprintln(os.Stderr, "[warn] wasip1 runtime: auto-switching to Direct WASM backend (LLVM toolchain unavailable)")
	}
	// wasip1 瀏覽器沙箱不支援 spawn 子行程，無法執行測試產物。
	if useDirectWasm && runtime.GOOS == "wasip1" {
		fmt.Fprintln(os.Stderr, "Error: running test binaries not supported in browser playground")
		os.Exit(1)
	}
	if useDirectWasm {
		if _, lerr := exec.LookPath("wasmtime"); lerr != nil {
			fmt.Fprintln(os.Stderr, "Error: --wasm-direct test mode requires wasmtime in PATH")
			os.Exit(1)
		}
	}

	hadFailure := false

	// 順序執行（不再並行構建）：每個測試文件依序「編譯 + 執行」。
	// 這避免了並行共享全域 token/AST 緩存造成的資源衝突（「防止衝突」）。
	// 單一文件若超過 -timeout（run 階段）會被連同其 process group 一併乾淨殺掉，
	// 因此整個目錄（如 test-std/src/）可以安全 gate，不會被單一 hang 卡死。
	reportBuildErr := func(tf string, berr error) {
		if de, ok := asBuildDiagnostic(berr); ok {
			// 結構化診斷：與 no vet 同格式（見 #6 follow-up）。
			fmt.Fprintf(os.Stderr, "FAIL: %s\n", tf)
			printLintResults([]nbuild.LintResult{{File: tf, Lints: de.Lints}})
		} else {
			fmt.Fprintf(os.Stderr, "FAIL: %s\n  %v\n", tf, berr)
		}
	}

	for _, tf := range testFiles {
		if verbose {
			fmt.Printf(i18n.P("8wygofht", "Testing: %s\n"), tf)
		}

		tmpDir, err := os.MkdirTemp("", "nolang-test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAIL: %s\n  %v\n", tf, err)
			hadFailure = true
			continue
		}

		var binPath string
		if useDirectWasm {
			binPath = filepath.Join(tmpDir, "out.wasm")
			if _, berr := nbuild.BuildBackend(nbuild.BackendWASMDirect, tf, nbuild.BuildOptions{
				Target:        targetStr,
				UseDirectWasm: true,
				Verbose:       false,
				LDFlags:       ldFlags,
				Output:        binPath,
			}); berr != nil {
				reportBuildErr(tf, berr)
				hadFailure = true
				os.RemoveAll(tmpDir)
				continue
			}
		} else {
			binPath = filepath.Join(tmpDir, "out")
			opts := nbuild.BuildOptions{
				CC:            *cc,
				Target:        targetStr,
				Output:        binPath,
				Verbose:       false,
				UseDirectWasm: *wasmDirect,
				LDFlags:       ldFlags,
			}
			if _, berr := nbuild.BuildBackend(nbuild.BackendLLVM, tf, opts); berr != nil {
				reportBuildErr(tf, berr)
				hadFailure = true
				os.RemoveAll(tmpDir)
				continue
			}
		}

		// WASM 下無法執行編譯產物（瀏覽器沙箱不支援 spawn 子行程）。
		if runtime.GOOS == "wasip1" {
			fmt.Fprintln(os.Stderr, "Error: running compiled binary not supported in browser playground")
			os.Exit(1)
		}

		var runCmd *exec.Cmd
		if useDirectWasm {
			runCmd = exec.Command("wasmtime", "run", binPath)
		} else {
			runCmd = exec.Command(binPath)
		}
		runCmd.Stdout = os.Stdout
		runCmd.Stderr = os.Stderr
		// 以獨立 process group 執行：超時時 killProcGroup(-pid) 可連同被測二進制
		// 及其孫程序一併殺掉，不殘留孤兒行程（平台差異由 procgroup_*.go 封装）。
		runCmd.SysProcAttr = procGroupAttr()
		if err := runCmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "FAIL: %s (start: %v)\n", tf, err)
			hadFailure = true
			os.RemoveAll(tmpDir)
			continue
		}
		done := make(chan error, 1)
		go func() { done <- runCmd.Wait() }()
		if *timeoutSec > 0 {
			select {
			case werr := <-done:
				if werr != nil {
					fmt.Fprintf(os.Stderr, "FAIL: %s (exit code %v)\n", tf, werr)
					hadFailure = true
				}
			case <-time.After(time.Duration(*timeoutSec) * time.Second):
				_ = killProcGroup(runCmd.Process.Pid)
				fmt.Fprintf(os.Stderr, "FAIL: %s (timed out after %ds)\n", tf, *timeoutSec)
				hadFailure = true
			}
		} else {
			if werr := <-done; werr != nil {
				fmt.Fprintf(os.Stderr, "FAIL: %s (exit code %v)\n", tf, werr)
				hadFailure = true
			}
		}
		os.RemoveAll(tmpDir)
	}

	if hadFailure {
		os.Exit(1)
	}
}

func vetCommand(args []string) {
	prepareCLICompile()
	nbuild.ClearCaches()
	fs := flag.NewFlagSet("vet", flag.ExitOnError)
	reuseStdAST := fs.Bool("reuse-std-ast", false, i18n.P("m13ljyfp", "reuse already-parsed std Program AST for 'no vet src/std' (experimental, skips re-parsing each std module)"))
	strict := fs.Bool("strict", false, i18n.P("izzihnrp", "upgrade lint warnings/hints to errors"))
	jsonMode := fs.Bool("json", false, i18n.P("easgxbye", "emit machine-readable JSON diagnostics instead of text"))
	fs.Usage = func() {
		fmt.Println(i18n.P("qogvayg4", "Usage: no vet [--strict] [--json] [<file|dir> ...]"))
		fmt.Println("")
		fmt.Println(i18n.P("1cg8g9ic", "Validate Nolang source files without producing output."))
		fmt.Println(i18n.P("zm87x8w0", "If directory, validates all .no files in that directory. Every path given is validated."))
		fmt.Println(i18n.P("bikq8xen", "Output format: file:line:col: [SEVERITY] source: message"))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fmt.Println(i18n.P("7l372tkw", "  --strict         upgrade all lint warnings/hints to errors"))
		fmt.Println(i18n.P("r96s24ec", "  --reuse-std-ast  reuse already-parsed std Program AST (experimental)"))
		fmt.Println(i18n.P("ki6qzzsx", "  --json           emit structured JSON diagnostics (CI/tooling friendly)"))
		fmt.Println("")
		fmt.Println(i18n.P("2lxm8j4k", "Backend:"))
		fmt.Println(i18n.P("e3xplf89", "  A package declaring compiler.emit = \"js\" in package.noml is validated with"))
		fmt.Println(i18n.P("4pj8z50l", "  the JS backend's module resolution, so `# npm/<pkg>` ESM imports and native"))
		fmt.Println(i18n.P("mwhgbhbp", "  package imports (#{bind = ffi|wasm}) resolve instead of failing — LLVM cannot"))
		fmt.Println(i18n.P("1ea3hwsu", "  link JS modules. No flag needed; the manifest drives it."))
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("1gmy3g9v", "  no vet                     validate main.no in current dir"))
		fmt.Println(i18n.P("pev2j4v9", "  no vet main.no             validate main.no"))
		fmt.Println(i18n.P("ehsahzu5", "  no vet src/std/            validate all .no files in src/std/"))
		fmt.Println(i18n.P("trahnyuh", "  no vet --strict src/std/   fail if any lint warning/hint is found"))
		fmt.Println(i18n.P("yyh1cd5z", "  no vet --json src/std/     emit diagnostics as JSON"))
	}
	_ = fs.Parse(args)

	// --reuse-std-ast 開關：轉為環境變量，由 CompileTarget 直接讀取，
	// 避免透傳到編譯鏈多層簽名（VetFile → compiler.Compile → CompileTarget）。
	if *reuseStdAST {
		os.Setenv("NOLANG_REUSE_STD_AST", "1")
	}

	// 路徑可以有多個：每個都要驗，結果合併後統一輸出。
	// 舊版只取 fs.Args()[0]，於是 `no vet src/std example test` 只閘了
	// src/std —— example / test 從未被這條閘覆蓋（CI build.yml 正是這樣調用）。
	paths := fs.Args()
	if len(paths) == 0 {
		paths = []string{"."}
	}

	// 後端由 package.noml 的 compiler.emit 決定（見 VetFileWithLints）：
	// emit = "js" 的套件走 JS 模組解析，`# npm/...` 才不會硬錯。不需要 --js 旗標。
	opts := nbuild.BuildOptions{
		Verbose: verbose,
		Strict:  *strict,
	}

	// lintResults 收集所有路徑的 lint 結果，最後統一輸出
	allLints, hadFailure := vetAllPaths(paths, opts)

	// 輸出結構化診斷到 stdout（與 LSP vet 格式一致），統計到 stderr
	if *jsonMode {
		errorCount := printLintResultsJSON(allLints)
		if errorCount > 0 || hadFailure {
			os.Exit(1)
		}
		return
	}

	errorCount := printLintResults(allLints)

	if errorCount > 0 || hadFailure {
		os.Exit(1)
	}

	if verbose {
		fmt.Println(i18n.P("v0avn8e4", "Validation successful"))
	}
}

// vetAllPaths 對**每個**路徑跑一次 vetPath，把結果合併。
//
// 這是 `no vet a b c` 的多路徑主體：舊版只取 fs.Args()[0]，其餘路徑被靜默
// 忽略，於是 CI 的 `./bin/no vet src/std example test` 只閘了 src/std，
// example 與 test 從未被這條閘覆蓋（單獨跑 `no vet example test` 立刻露出
// 6 條既有 error）。單一路徑的 fatal error（stat 失敗 / 目錄裡沒有 .no 檔）
// 不吞掉其餘路徑的診斷：印出來、記為失敗、繼續下一個，最後以非零碼結束。
func vetAllPaths(paths []string, opts nbuild.BuildOptions) ([]nbuild.LintResult, bool) {
	var all []nbuild.LintResult
	hadFailure := false
	for _, inputPath := range paths {
		lints, perr := vetPath(inputPath, opts)
		all = append(all, lints...)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "%v\n", perr)
			hadFailure = true
		}
	}
	return all, hadFailure
}

// vetPath 驗證**單一**路徑（檔案或目錄），返回該路徑下所有檔案的 lint 結果。
//
// 抽出來是為了多路徑：`no vet a b c` 過去只取 fs.Args()[0]，其餘路徑被靜默
// 忽略——CI 的 `./bin/no vet src/std example test` 因此只閘了 src/std，example
// 與 test 從未被這條閘覆蓋（單獨跑 `no vet example test` 會立刻露出 6 條既有
// error）。回傳的 error 是該路徑的 fatal（stat 失敗、遞迴失敗、I/O 失敗、目錄裡
// 沒有 .no 檔）；呼叫方決定是否中止整條命令——單一路徑失敗不該吞掉其餘路徑的
// 診斷輸出。
func vetPath(inputPath string, opts nbuild.BuildOptions) ([]nbuild.LintResult, error) {
	// 檢查是文件還是目錄
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, fmt.Errorf("Error: %v", err)
	}

	// 載入 package 配置以套用 ignore 列表 + 解析依賴
	vetPkg, _ := nbuild.LoadPackage(inputPath)
	if vetPkg != nil && info.IsDir() {
		if _, derr := vetPkg.EnsureDependencies(10); derr != nil {
			return nil, fmt.Errorf("Error: dependency resolution failed: %v", derr)
		}
	}

	var allLints []nbuild.LintResult

	if info.IsDir() {
		// 目錄模式：遞迴驗證所有 .no 文件（與 testCommand/fmtProcessDirectory/BuildWorkspace 一致）
		var files []string
		err = filepath.WalkDir(inputPath, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// 底線開頭的目錄（如 _drafts / _scratch）整棵跳過：
			// 給一條 HINT 說明，然後 SkipDir 不遞迴其子樹。
			if d.IsDir() && pkg.IsIgnoredSourceDir(d.Name()) {
				allLints = append(allLints, nbuild.LintResult{
					File: path,
					Lints: []checker.LintResult{{
						Severity: checker.LintHint,
						Source:   "nolang-lint",
						Message:  fmt.Sprintf("directory name starts with '_': %s/ — this directory is ignored by nolang and its contents will be skipped", path),
						TraceID:  "jfo4w2df",
					}},
				})
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(path, ".no") {
				// 底線開頭的 .no 檔是被忽略檔（草稿 / 私有），工具鏈跳過；
				// 給一條 HINT 說明，而不是把底線當成命名違規報 ERROR。
				if pkg.IsIgnoredSourcePath(path) {
					allLints = append(allLints, nbuild.LintResult{
						File: path,
						Lints: []checker.LintResult{{
							Severity: checker.LintHint,
							Source:   "nolang-lint",
							Message:  fmt.Sprintf("source file name starts with '_': %s — this file is ignored by nolang and will be skipped (rename without the leading underscore to include it)", path),
							TraceID:  "jfo4w2df",
						}},
					})
					return nil
				}
				// 跳過 ignore 列表中匹配的檔案
				if vetPkg != nil && vetPkg.IsIgnored(path) {
					return nil
				}
				// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
				if verr := pkg.ValidateSourcePathName(path); verr != nil {
					allLints = append(allLints, nbuild.LintResult{
						File: path,
						Lints: []checker.LintResult{{
							Severity: checker.LintError,
							Source:   "nolang-lint",
							Message:  verr.Error(),
							TraceID:  "jfo4w2df",
						}},
					})
				}
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return allLints, fmt.Errorf("Error: %v", err)
		}
		if len(files) == 0 {
			// 若只是全部被忽略（如根目錄本身是以 '_' 開頭的被忽略目錄），不報錯；
			// 其 HINT 已收集在 allLints，下方會正常輸出並以 exit 0 結束。
			if len(allLints) == 0 {
				return allLints, fmt.Errorf("Error: no .no files found in %s", inputPath)
			}
		}
		// 並行驗證：每個文件獨立編譯，使用 worker pool 並行處理。
		// vet 模式下跳過 ClearModuleCache，全域 parseProgramFileCache 為執行緒安全
		// （mutex 保護），可跨文件復用。
		var wg sync.WaitGroup
		sem := make(chan struct{}, runtime.NumCPU())
		var errMu sync.Mutex
		var firstErr error
		var lintMu sync.Mutex
		for _, file := range files {
			wg.Add(1)
			sem <- struct{}{}
			go func(f string) {
				defer wg.Done()
				defer func() { <-sem }()
				lints, e := nbuild.VetFileWithLints(f, opts)
				if e != nil {
					// I/O error（讀文件失敗等），作為 fatal error
					errMu.Lock()
					if firstErr == nil {
						firstErr = i18n.Errorf("ddutfwr8", "Error in %s: %w", f, e)
					}
					errMu.Unlock()
				}
				if len(lints) > 0 {
					lintMu.Lock()
					allLints = append(allLints, nbuild.LintResult{
						File:  f,
						Lints: lints,
					})
					lintMu.Unlock()
				}
			}(file)
		}
		wg.Wait()
		if firstErr != nil {
			return allLints, firstErr
		}
		return allLints, nil
	}

	// 文件模式：驗證單個文件
	if pkg.IsIgnoredSourcePath(inputPath) {
		// 底線開頭的 .no 檔（或其上層底線目錄）是被忽略檔：給一條 HINT 說明，不驗證、不編譯。
		allLints = append(allLints, nbuild.LintResult{
			File: inputPath,
			Lints: []checker.LintResult{{
				Severity: checker.LintHint,
				Source:   "nolang-lint",
				Message:  fmt.Sprintf("source file name starts with '_': %s — this file is ignored by nolang and will be skipped (rename without the leading underscore to include it)", inputPath),
				TraceID:  "jfo4w2df",
			}},
		})
		return allLints, nil
	}
	// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
	if verr := pkg.ValidateSourcePathName(inputPath); verr != nil {
		allLints = append(allLints, nbuild.LintResult{
			File: inputPath,
			Lints: []checker.LintResult{{
				Severity: checker.LintError,
				Source:   "nolang-lint",
				Message:  verr.Error(),
				TraceID:  "jfo4w2df",
			}},
		})
	}
	lints, err := nbuild.VetFileWithLints(inputPath, opts)
	if err != nil {
		return allLints, fmt.Errorf("Error: %v", err)
	}
	if len(lints) > 0 {
		allLints = append(allLints, nbuild.LintResult{
			File:  inputPath,
			Lints: lints,
		})
	}
	return allLints, nil
}

// vetDiagnostic 是單條診斷的機器可讀表示（JSON 輸出用）。
// 欄位直接對應 checker.LintResult 的富結構，便於 CI / LSP / 工具消費。
type vetDiagnostic struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndColumn int    `json:"endColumn,omitempty"`
	Severity  string `json:"severity"` // error | warning | hint（小寫，對齊 LintSeverity 枚舉）
	Rule      string `json:"rule"`     // 規則代碼，例如 nolang-index / nolang-overflow
	Message   string `json:"message"`
	TraceID   string `json:"traceId,omitempty"`
	// Fix 是該診斷的首選修復建議（Nolang 源片段 + 替換 span）。為空表示無修復。
	Fix parser.DiagnosticFix `json:"fix,omitempty"`
}

// vetReport 是 `no vet --json` 的頂層結構：扁平診斷陣列 + 嚴重性摘要。
type vetReport struct {
	// Lang is the message language, omitted for English so that the default
	// (untranslated) output stays byte-identical to earlier releases.
	Lang        string          `json:"lang,omitempty"`
	Diagnostics []vetDiagnostic `json:"diagnostics"`
	Summary     vetSummary      `json:"summary"`
}

// vetSummary 統計各嚴重性級別的診斷數量。
type vetSummary struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
	Hints    int `json:"hints"`
}

// firstFix 取修復列表中的首條可用修復（Snippet 非空）。無則返回零值。
func firstFix(fixes []parser.DiagnosticFix) parser.DiagnosticFix {
	for _, f := range fixes {
		if f.Snippet != "" {
			return f
		}
	}
	if len(fixes) > 0 {
		return fixes[0]
	}
	return parser.DiagnosticFix{}
}

// canonicalVetPath 把診斷的源碼路徑歸一化為**唯一且穩定**的相對寫法，讓同一個
// 源碼位置無論是從哪條 lint 鏈抵達都得到同一個字串。
//
// 背景：merged 程式裡同一份 std 檔可能同時帶兩種 SourceFile——內嵌 blob 的
// 絕對路徑（/…/src/std/str.no）與工作區磁碟的相對路徑（src/std/str.no）。vet
// 目錄模式又用 worker pool 並行驗證每個入口，誰先產生診斷誰的路徑寫法就被保留，
// 於是同一位置在輸出中時而是絕對、時而是相對。「按包去重」因此不穩：去重鍵若用
// filepath.Abs 還能合併，但輸出 File 仍是先到者的写法。
//
// 歸一規則：
//   - cwd 內的絕對路徑 → 相對 cwd（ToSlash）；
//   - 相對路徑 → Clean + ToSlash；
//   - cwd 外的絕對路徑（如內嵌 blob 的編譯期路徑）→ 截取 src/std/ 或 std/ 尾巴，
//     統一成 src/std/… 形式，與工作區磁碟路徑對齊。
//
// 這樣去重鍵與輸出 File 共用同一個值，同一源碼位置只有一種寫法。
func canonicalVetPath(f string) string {
	if f == "" {
		return ""
	}
	slash := filepath.ToSlash(filepath.Clean(f))
	if !filepath.IsAbs(f) {
		return slash
	}
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, f); err == nil &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	// cwd 外：把 std 檔統一成 src/std/… 形式。
	for _, marker := range []string{"/src/std/", "/std/"} {
		if i := strings.LastIndex(slash, marker); i >= 0 {
			return "src/std/" + slash[i+len(marker):]
		}
	}
	return slash
}

// flattenLints 將文件級聚合結果拍平為單條診斷陣列，並做去重與嚴重性計數。
// 去重邏輯與舊版文字輸出一致：vet 目錄模式下，每個檔案的 merged 程式都包含
// 同一批導入模組，同一條診斷會隨依賴鏈重複產生；且主檔副本（相對路徑）與合併
// 副本（絕對路徑）路徑寫法不同。所有路徑先經 canonicalVetPath 歸一，去重鍵與
// 輸出 File 共用該值，故同一源碼位置跨界到達時既能合併、也只報告唯一寫法。
// 返回順序為遍歷順序（不排序），呼叫方可自行決定輸出排序。
func flattenLints(results []nbuild.LintResult) (diags []vetDiagnostic, errors, warnings, hints int) {
	diags = make([]vetDiagnostic, 0)
	seen := map[string]bool{}
	for _, fileResult := range results {
		for _, l := range fileResult.Lints {
			// 優先使用 lint 結果攜帶的 File（來自 merged 程式中語句的原始檔案路徑），
			// 為空時回退到 fileResult.File（vet 命令遍歷的輸入檔案路徑），最後歸一化
			// 成唯一相對寫法（見 canonicalVetPath）。
			filePath := l.File
			if filePath == "" {
				filePath = fileResult.File
			}
			filePath = canonicalVetPath(filePath)
			sev := strings.ToUpper(string(l.Severity))
			dedupKey := fmt.Sprintf("%s:%d:%d:%s:%s:%s", filePath, l.Line, l.Column, sev, l.Source, l.Message)
			if seen[dedupKey] {
				continue
			}
			seen[dedupKey] = true
			diags = append(diags, vetDiagnostic{
				File:      filePath,
				Line:      l.Line,
				Column:    l.Column,
				EndColumn: l.EndColumn,
				Severity:  string(l.Severity),
				Rule:      l.Source,
				Message:   l.Message,
				TraceID:   l.TraceID,
				Fix:       firstFix(l.Fixes),
			})
			switch l.Severity {
			case nbuild.LintError:
				errors++
			case nbuild.LintWarning:
				warnings++
			case nbuild.LintHint:
				hints++
			}
		}
	}
	return diags, errors, warnings, hints
}

// printLintResults 輸出結構化診斷到 stdout（格式與 LSP vet 一致），
// 統計摘要到 stderr。返回 error 數量。
func printLintResults(results []nbuild.LintResult) int {
	// 按文件、行、列排序
	sort.Slice(results, func(i, j int) bool {
		if results[i].File != results[j].File {
			return results[i].File < results[j].File
		}
		if results[i].Lints == nil || len(results[i].Lints) == 0 {
			return true
		}
		if results[j].Lints == nil || len(results[j].Lints) == 0 {
			return false
		}
		return true
	})

	diags, errorCount, warnCount, hintCount := flattenLints(results)
	for _, d := range diags {
		sev := strings.ToUpper(d.Severity)
		if d.Line > 0 {
			fmt.Printf("%s:%d:%d: [%s] %s: %s%s\n",
				d.File, d.Line, d.Column, sev, d.Rule, d.Message, checker.TraceSuffix(d.TraceID))
		} else {
			fmt.Printf("%s: [%s] %s: %s%s\n",
				d.File, sev, d.Rule, d.Message, checker.TraceSuffix(d.TraceID))
		}
		// 建議修復：在錯誤行下方縮進打印可套用代碼片段（Fixes 為結構化欄位，
		// 不進入 [traceID] 尾綴，故不破壞既有輸出契約）。
		if d.Fix.Snippet != "" {
			fmt.Printf("    %s\n", i18n.P("fixlabel", "fix:"))
			for _, fl := range strings.Split(d.Fix.Snippet, "\n") {
				fmt.Printf("      | %s\n", fl)
			}
		} else if d.Fix.Description != "" {
			fmt.Printf("    %s %s\n", i18n.P("fixlabel", "fix:"), d.Fix.Description)
		}
	}
	if errorCount > 0 || warnCount > 0 || hintCount > 0 {
		fmt.Fprintf(os.Stderr, "\n%s\n",
			i18n.T("9v43hxr2", "%d error(s), %d warning(s), %d hint(s)",
				errorCount, warnCount, hintCount))
	} else {
		fmt.Println(i18n.P("7zfvvuin", "No issues found."))
	}
	return errorCount
}

// buildVetReport 由聚合結果構建 JSON 報告（拍平 + 去重 + 按 file/line/column 排序）。
func buildVetReport(results []nbuild.LintResult) (vetReport, int) {
	diags, errors, warnings, hints := flattenLints(results)
	sort.SliceStable(diags, func(i, j int) bool {
		if diags[i].File != diags[j].File {
			return diags[i].File < diags[j].File
		}
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		return diags[i].Column < diags[j].Column
	})
	lang := i18n.Lang()
	if lang == "en" {
		lang = "" // omit for the default language: keeps en JSON byte-identical
	}
	return vetReport{
		Lang:        lang,
		Diagnostics: diags,
		Summary:     vetSummary{Errors: errors, Warnings: warnings, Hints: hints},
	}, errors
}

// printLintResultsJSON 以機器可讀 JSON 輸出診斷（頂層含 diagnostics 陣列與
// summary 摘要），供 CI / LSP / 外部工具消費。返回 error 數量。
func printLintResultsJSON(results []nbuild.LintResult) int {
	report, errorCount := buildVetReport(results)
	out, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to marshal diagnostics: %v\n", err)
		return errorCount
	}
	fmt.Println(string(out))
	return errorCount
}

// asBuildDiagnostic 從編譯錯誤鏈中解包 *nbuild.DiagnosticError。
// BuildBackend 的錯誤以 "compilation error: %w" 包裝（見 build/builder.go），
// 因此可透過 errors.As 穿透取回結構化 Lints，供 run/test 以與 no vet 一致的
// 結構化格式呈現，取代扁平 err.Error()。無結構化診斷（或 Lints 為空）時回傳 false。
func asBuildDiagnostic(err error) (*nbuild.DiagnosticError, bool) {
	var de *nbuild.DiagnosticError
	if errors.As(err, &de) {
		return de, len(de.Lints) > 0
	}
	return nil, false
}

// packAST 把一個包（或單個 .no 檔）打包成預編 AST 包 <tool>-ast.zip。
//
// target 可以是：
//   - 目錄（預設 "."）：讀 package.noml 取 name/入口（main 欄位，預設 main.no），
//     並遞迴打包目錄下所有 .no 作為模組；模組路徑 = 相對包根的路徑（去 .no，
//     "/" 分隔），入口模組的 key 固定為 ""。尊重 package.noml 的 ignore；
//     遇到巢狀 package.noml 的子目錄視為獨立包，跳過（不吞進父包）。
//   - 單一 .no 檔：只打包該檔為入口模組——CI 常這樣用，不必有 package.noml。
//
// out 為空時輸出到 dist/<tool>-ast.zip。回傳實際寫出的 zip 路徑與統計。
// 這是 `no pack` 與 `no pub`（打包 + 上傳）共用的唯一打包入口。
func packAST(target, out string) (string, *mmast.ZipStats, error) {
	// parseOne 與 build 管線一致的解析入口（見 build/builder.go BuildDirectWasm）：
	// 只需要 lexer+parser，不需要 LLVM 工具鏈，因此可以直接在 CI 裡跑。
	parseOne := func(src string) (*parser.Program, error) {
		raw, err := os.ReadFile(src)
		if err != nil {
			return nil, i18n.Errorf("k1h5kums", "reading %s: %w", src, err)
		}
		pp := parser.New(lexer.NewCached(src, string(raw)))
		pp.Filename = filepath.Base(src)
		prog := pp.ParseProgram()
		if prog == nil {
			return nil, i18n.Errorf("umcsmsz6", "%s: parser returned nil program", src)
		}
		if errs := pp.Errors(); len(errs) > 0 {
			return nil, fmt.Errorf("%s: %v", src, errs[0])
		}
		return prog, nil
	}

	mods := map[string]*parser.Program{}
	var name string
	var pkgNoml []byte

	if strings.HasSuffix(target, ".no") {
		// 單檔：模組名就是檔名（不含 .no），沒有「入口模組」這個概念。
		name = strings.TrimSuffix(filepath.Base(target), ".no")
		prog, err := parseOne(target)
		if err != nil {
			return "", nil, err
		}
		prog.SourcePath = filepath.Base(target)
		mods[name] = prog
	} else {
		p, err := nbuild.LoadPackage(target)
		if err != nil || p == nil {
			return "", nil, i18n.Errorf("dk195kbk", "package.noml not found in %s", target)
		}
		name = p.Name

		// 隨包分發原始清單：消費端 no add 不解仓库就能拿到 name/version/dependencies。
		// 讀失敗不致命（AST 本身已完整），缺了條目只是少帶清單。
		if raw, err := os.ReadFile(filepath.Join(p.RootDir, pkg.PackageManifestName)); err == nil {
			pkgNoml = raw
		}

		// 遞迴掃描包根下所有 .no。巢狀 package.noml 子目錄視為獨立包跳過。
		err = filepath.WalkDir(target, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(target, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel != "." {
					// 巢狀包：跳過整個子樹。
					if _, e := os.Stat(filepath.Join(path, pkg.PackageManifestName)); e == nil {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".no") {
				return nil
			}
			if p.IsIgnored(path) {
				return nil
			}
			prog, err := parseOne(path)
			if err != nil {
				return err
			}
			// 隱式註解：實際檔案路徑（包內相對）+ 模組路徑（由 stampModulePaths 補）。
			prog.SourcePath = rel
			module := strings.TrimSuffix(rel, ".no")
			mods[module] = prog
			return nil
		})
		if err != nil {
			return "", nil, err
		}
	}

	dst := out
	if dst == "" {
		dst = filepath.Join("dist", name+"-ast.zip")
	}
	if dir := filepath.Dir(dst); dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", nil, err
		}
	}
	f, err := os.Create(dst)
	if err != nil {
		return "", nil, err
	}
	st, err := mmast.WriteModuleASTZip(f, mods, pkgNoml)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return "", nil, err
	}
	return dst, st, nil
}

func packCommand(args []string) {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	out := fs.String("o", "", i18n.P("uf368nh9", "Output zip path (default: dist/<tool>-ast.zip)"))
	fs.Usage = func() {
		fmt.Println(i18n.P("e9ab330i", "Usage: no pack [-o <file>] [<dir|file.no>]"))
		fmt.Println("")
		fmt.Println(i18n.P("wfua2ax8", "Pack a module's AST as gob + zip (<tool>-ast.zip)."))
		fmt.Println(i18n.P("izc6aklk", "Only lexing/parsing is needed — no LLVM toolchain — so this runs"))
		fmt.Println(i18n.P("zpeqou62", "in CI to produce the asset `no add` downloads:"))
		fmt.Println(i18n.P("phqmamrn", "  <host>/<owner>/<repo>/releases/download/<version>/<tool>-ast.zip"))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("ufmw3i5q", "  no pack                          pack current package -> dist/<name>-ast.zip"))
		fmt.Println(i18n.P("9smrnsbd", "  no pack -o nogit-ast.zip         explicit output (CI friendly)"))
		fmt.Println(i18n.P("nx1476j3", "  no pack nogit.no                 pack a single source file"))
		fmt.Println(i18n.P("9novjn6s", "  no pack ./nogit                  pack a package directory"))
	}
	_ = fs.Parse(args)

	target := "."
	if rest := fs.Args(); len(rest) > 0 {
		target = rest[0]
	}
	dst, st, err := packAST(target, *out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf(i18n.P("sv3fw1hp", "Packed AST: %s\n"), dst)
	fmt.Printf(i18n.P("gmlatduc", "  bytes:  %d\n  nodes:  %d\n"), st.Bytes, st.Nodes)
}

// pubCommand 把當前包打包成預編 AST 包 <name>-ast.zip（gob + zip）。
// 這是 `no add <tool>@<host>/<owner>/<repo>` 會去 GitHub Releases 抓的產物
// （見 docs/design/nolang-mm-ast.md）。上傳 registry 尚未實作：給了
// --registry/--token 也只會提示，不會靜默假裝成功。
func pubCommand(args []string) {
	fs := flag.NewFlagSet("pub", flag.ExitOnError)
	token := fs.String("token", "", i18n.P("mbnaky32", "Registry authentication token (unused: upload not implemented)"))
	registry := fs.String("registry", "", i18n.P("vas3pyce", "Package registry URL (unused: upload not implemented)"))
	out := fs.String("o", "", i18n.P("1wsc2hed", "Output zip path (default: dist/<name>-ast.zip)"))
	fs.Usage = func() {
		fmt.Println(i18n.P("dqrzfvyt", "Usage: no pub [-o <file>]"))
		fmt.Println("")
		fmt.Println(i18n.P("fxc0tilj", "Package the current package's AST as gob + zip."))
		fmt.Println(i18n.P("n08bzk5j", "The result is what `no add <tool>@<host>/<owner>/<repo>` downloads:"))
		fmt.Println(i18n.P("4en75r71", "<host>/<owner>/<repo>/releases/download/<version>/<tool>-ast.zip"))
		fmt.Println("")
		fmt.Println(i18n.P("5nhzzuch", "Flags:"))
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("tbfsq7ph", "  no pub                       write dist/<name>-ast.zip"))
		fmt.Println(i18n.P("q06zlcbx", "  no pub -o nogit-ast.zip      write an explicit path"))
	}
	_ = fs.Parse(args)

	// 打包與 `no pack` 共用同一個入口；pub 只多一步「上傳」（尚未實作）。
	dst, st, err := packAST(".", *out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf(i18n.P("sv3fw1hp", "Packed AST: %s\n"), dst)
	fmt.Printf(i18n.P("gmlatduc", "  bytes:  %d\n  nodes:  %d\n"), st.Bytes, st.Nodes)
	if *registry != "" || *token != "" {
		fmt.Println(i18n.P("velk9bjg", "Note: registry upload is not implemented yet; upload this zip to a GitHub release."))
	}
}

func astCommand(args []string) {
	fs := flag.NewFlagSet("ast", flag.ExitOnError)
	annotations := fs.Bool("annotations", false,
		i18n.P("cfmyuhe8", "also dump the #{...} annotation entries attached to each node"))
	fs.Usage = func() {
		fmt.Println(i18n.P("x6snirjy", "Usage: no ast [-annotations] <file>"))
		fmt.Println("")
		fmt.Println(i18n.P("2q3wfrie", "Parse a Nolang source file and print its AST to stdout."))
		fmt.Println(i18n.P("3zh3tuv8", "This is the L2 oracle of the self-hosting effort: the output is"))
		fmt.Println(i18n.P("8ux5w599", "compared byte-for-byte against `noc ast`, so the format is a spec."))
		fmt.Println("")
		fmt.Println(i18n.P("juu3smx0", "The #{...} annotation system lives in a semantic side-table rather"))
		fmt.Println(i18n.P("oaei2lx7", "than in the node fields, so it is omitted by default; pass"))
		fmt.Println(i18n.P("gjsrgyn8", "-annotations to include it."))
		fmt.Println("")
		fmt.Println(i18n.P("ymwfqb9o", "⚠️ Flags must precede the file name (Go's flag package stops"))
		fmt.Println(i18n.P("urxylcac", "   parsing at the first positional argument)."))
		fmt.Println("")
		fmt.Println(i18n.P("7tcn8wox", "Examples:"))
		fmt.Println(i18n.P("20szn23y", "  no ast main.no                    print AST for main.no"))
		fmt.Println(i18n.P("aqrceaf2", "  no ast -annotations main.no       ... including #{...} annotations"))
		fmt.Println(i18n.P("hun7qbmc", "  no ast src/std/vec.no             print AST for vec.no"))
	}
	_ = fs.Parse(args)

	if len(fs.Args()) == 0 {
		fs.Usage()
		os.Exit(1)
	}

	inputPath := fs.Args()[0]
	// 路徑命名規範：目錄與檔名只能含小寫字母、數字、中劃線，禁止底線。
	if verr := pkg.ValidateSourcePathName(inputPath); verr != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", verr)
		os.Exit(1)
	}
	source, err := os.ReadFile(inputPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	l := lexer.New(string(source))
	p := parser.New(l)
	p.Filename = filepath.Base(inputPath)
	program := p.ParseProgram()

	if errs := p.Errors(); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "Parse error: %s\n", e)
		}
		os.Exit(1)
	}

	fmt.Println(dump.DumpWithOptions(program, dump.Options{
		Annotations: *annotations,
		Sem:         program.Sem,
	}))
}

// validateSourcePathName 已取代本函式（見 package.ValidateSourcePathName，同時檢查目錄名），
// 保留此處僅為向後相容的段落標記。
//
// isValidFileName 檢查檔案名（不含 .no 副檔名）是否符合變量名規則：
// 只允許小寫字母 (a-z)、數字 (0-9) 和中劃線 (-)，且不以中劃線開頭或結尾。
func isValidFileName(name string) bool {
	if name == "" {
		return false
	}
	// 不以中劃線開頭或結尾
	if name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	// 不允許連續中劃線
	if strings.Contains(name, "--") {
		return false
	}
	for _, c := range name {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}
