package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	nbuild "github.com/lizongying/nolang/build"
	pkg "github.com/lizongying/nolang/package"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/proc"
)

// installCommand 處理 `no install`：
//
//	no install                                        以當前目錄的套件建構並安裝
//	no install [-u] <tool>[:<version>]@<host>/<owner>/<repo>
//	                                                  從 GitHub Releases 下載預編二進位
//
// 遠端形式抓的是**二進位**而不是源碼：資產名由工具名 + `no` 自身所在平台 + release
// tag 決定（<tool>-<goos>-<goarch>-<version>，Windows 帶 .exe），因此裝進來的就是
// 可直接執行的檔案，不需要本地 LLVM 工具鏈、也不需要該工具是 Nolang 寫的。
func installCommand(args []string) {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	update := fs.Bool("u", false, "force re-download / re-install")
	expectSHA := fs.String("sha256", "", "expected SHA-256 of the downloaded asset; install is refused on mismatch")
	fs.Usage = func() {
		fmt.Println("Usage: no install [-u] [<tool>[:<version>]@<host>/<owner>/<repo>]")
		fmt.Println("")
		fmt.Println("Install a versioned binary into ~/no/bin/<tool>-<version>, keep")
		fmt.Println("~/no/bin/<tool> as a stable symlink to the active version, and link")
		fmt.Println("that stable symlink into /usr/local/bin/ so versions can coexist.")
		fmt.Println("")
		fmt.Println("With no argument: build the package in the current directory and")
		fmt.Println("install the resulting binary (needs a local LLVM toolchain).")
		fmt.Println("")
		fmt.Println("With a tool spec: download a prebuilt release asset for the platform")
		fmt.Println("`no` itself runs on — no toolchain, no sources, the tool need not be")
		fmt.Println("written in Nolang.")
		fmt.Println("")
		fmt.Println("Spec format:")
		fmt.Println("  <tool>[:<version>]@<host>/<owner>/<repo>")
		fmt.Println("    tool             asset name prefix; also the installed command name")
		fmt.Println("    version          release tag, e.g. v0.1.33 (default: latest release)")
		fmt.Println("    host/owner/repo  GitHub repository; 'github.com' may be omitted")
		fmt.Println("")
		fmt.Println("Asset lookup: <tool>-<os>-<arch>-<version> (plus .exe on Windows), where")
		fmt.Println("<os>-<arch> is the platform of the running `no` and <version> is the")
		fmt.Println("resolved release tag (e.g. v0.4.35), e.g.:")
		fmt.Println("  no-darwin-amd64-v0.4.35, nogit-linux-arm64-v0.1.33, nogit-windows-amd64-v0.1.33.exe")
		fmt.Println("")
		fmt.Println("Flags:")
		fs.PrintDefaults()
		fmt.Println("")
		fmt.Println("Examples:")
		fmt.Println("  no install                                       build & install current package")
		fmt.Println("  no install -u                                    force rebuild current package")
		fmt.Println("  no install nogit@github.com/lizongying/notools   install latest nogit")
		fmt.Println("  no install nogit:v0.1.33@github.com/lizongying/notools")
		fmt.Println("  no install nogit@lizongying/notools              host defaults to github.com")
		fmt.Println("  no install -u nogit@github.com/lizongying/notools  force re-download")
		fmt.Println("  no install nocalc:v0.1.5@github.com/lizongying/nocalc  keep versions side by side")
		fmt.Println("")
		fmt.Println("Set $GITHUB_TOKEN (or $GH_TOKEN) to avoid GitHub API rate limits.")
		fmt.Println("Set $NOLANG_MIRRORS to use release-asset mirrors (see `no env NOLANG_MIRRORS`).")
	}
	_ = fs.Parse(args)

	remaining := fs.Args()
	if len(remaining) == 0 {
		installCurrentPackage(*update)
		return
	}

	code := 0
	for _, spec := range remaining {
		if err := installReleaseBinary(spec, *update, *expectSHA); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			code = 1
		}
	}
	if code != 0 {
		os.Exit(code)
	}
}

// installCurrentPackage 建構當前目錄的套件並把產物裝進 ~/no/bin/。
func installCurrentPackage(force bool) {
	p, err := nbuild.LoadPackage(".")
	if err != nil || p == nil {
		fmt.Fprintf(os.Stderr, "Error: package.noml not found in current directory\n")
		return
	}
	name := p.Name
	if force {
		fmt.Printf("Updating current package: %s\n", name)
	} else {
		fmt.Printf("Installing current package: %s\n", name)
	}

	tmpDir, err := os.MkdirTemp("", "nolang-install")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return
	}
	if os.Getenv("NOLANG_KEEP_IR") == "" {
		defer os.RemoveAll(tmpDir)
	} else {
		fmt.Fprintf(os.Stderr, "[debug] keep build tmp dir: %s\n", tmpDir)
	}

	outPath := filepath.Join(tmpDir, name)
	opts := nbuild.BuildOptions{
		CC:              "clang",
		Output:          outPath,
		Verbose:         verbose,
		CompilerVersion: version,
	}

	fmt.Printf("Building %s...\n", name)
	if _, err := nbuild.BuildFile(".", opts); err != nil {
		fmt.Fprintf(os.Stderr, "Error building: %v\n", err)
		return
	}
	if err := installBuiltBinary(outPath, name); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	}
}

// installReleaseBinary 解析 spec、定位 release 資產、下載並安裝。
// expectSHA 非空時強制校驗下載內容的 SHA-256，不符即拒絕安裝。
func installReleaseBinary(specStr string, force bool, expectSHA string) error {
	spec, err := pkg.ParseToolSpec(specStr)
	if err != nil {
		return err
	}

	// 先解析 tag，才能算出版本化的實體檔名。穩定命令名（binName）保持不變，
	// 讓 ~/no/bin/<tool> 成爲可反覆改指向的軟鏈接。
	ver := spec.Version
	if ver == "" {
		ver, err = pkg.LatestReleaseTag(spec.Host, spec.Owner, spec.Repo)
		if err != nil {
			return i18n.Errorf("jl86npdd", "resolving latest release: %w", err)
		}
		fmt.Printf("Latest release of %s/%s: %s\n", spec.Owner, spec.Repo, ver)
	}

	binName := pkg.ToolBinaryName(spec.Name, runtime.GOOS)
	storedName := versionedBinaryName(binName, ver, runtime.GOOS)
	binDir := nolangBinDir()
	dst := filepath.Join(binDir, storedName)

	if !force {
		if _, serr := os.Stat(dst); serr == nil {
			return i18n.Errorf("u4oybn9r", "%s already installed (%s); use -u to reinstall or update", spec.Name, dst)
		}
	}

	url := pkg.ReleaseAssetURL(spec, ver, runtime.GOOS, runtime.GOARCH)
	fmt.Printf("Downloading %s %s (%s-%s)...\n", spec.Name, ver, runtime.GOOS, runtime.GOARCH)
	fmt.Printf("  %s\n", url)
	data, err := pkg.DownloadReleaseAsset(url)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return i18n.Errorf("j9ir46ed", "downloaded asset is empty: %s", url)
	}

	// 一律計算並列印 SHA-256 以便審計；提供期望哈希時強制校驗，
	// 不符即拒絕安裝（防安裝被投毒／篡改的二進位）。
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	fmt.Printf("  sha256:   %s\n", actual)
	if want := strings.TrimSpace(expectSHA); want != "" {
		if !strings.EqualFold(actual, want) {
			return i18n.Errorf("ssddj3qk", "checksum mismatch for %s: want %s, got %s (refusing to install)",
				spec.Name, want, actual)
		}
		fmt.Printf("  checksum: verified\n")
	}

	if err := installVersionedBytes(data, storedName, binName); err != nil {
		return err
	}
	fmt.Printf("Installed %s %s\n", spec.Name, ver)
	fmt.Printf("  binary:  %s\n", dst)
	fmt.Printf("  symlink: %s -> %s\n", filepath.Join(binDir, binName), dst)
	fmt.Printf("  command: %s\n", filepath.Join(pathBinDir(), binName))
	return nil
}

// installBuiltBinary 把已建構在 srcPath 的二進位搬到 ~/no/bin/ 並建立軟鏈接。
func installBuiltBinary(srcPath, name string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return i18n.Errorf("tgz86gvc", "reading built binary: %w", err)
	}
	return installBytes(data, pkg.ToolBinaryName(name, runtime.GOOS))
}

// versionedBinaryName 回傳 ~/no/bin 中的實體檔名：<name>-<version>（Windows 保留 .exe）。
// version 只充當檔名的一節：非檔名安全字元一律換成底線，避免 `../` 之類的 tag 逸出 bin 目錄。
func versionedBinaryName(binName, version, goos string) string {
	ext := ""
	if goos == "windows" && strings.HasSuffix(strings.ToLower(binName), ".exe") {
		ext = ".exe"
		binName = binName[:len(binName)-4]
	}
	var b strings.Builder
	b.WriteString(binName)
	b.WriteByte('-')
	for i := 0; i < len(version); i++ {
		c := version[i]
		safe := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '_' || c == '-' || c == '+'
		if safe {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	b.WriteString(ext)
	return b.String()
}

// writeBinaryAtomic 把 data 寫成 binDir/name（0755）。
// 用 temp + rename 而不是 WriteFile：dst 可能是上一版的軟鏈接，直接寫會穿過去改到版本化實體。
func writeBinaryAtomic(binDir, name string, data []byte) error {
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return i18n.Errorf("p763k84p", "creating %s: %w", binDir, err)
	}
	dst := filepath.Join(binDir, name)
	if runtime.GOOS == "windows" {
		// Windows 的 rename 不覆蓋已存在的目的檔，先移除（軟鏈接亦一併清掉）。
		if _, err := os.Lstat(dst); err == nil {
			if rerr := removePathEntry(dst); rerr != nil {
				return i18n.Errorf("zae1l26t", "writing %s: %w", dst, rerr)
			}
		}
	}
	tmp, err := os.CreateTemp(binDir, "."+name+".tmp-")
	if err != nil {
		return i18n.Errorf("zae1l26t", "writing %s: %w", dst, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return i18n.Errorf("zae1l26t", "writing %s: %w", dst, err)
	}
	if err := tmp.Chmod(0755); err != nil {
		tmp.Close()
		return i18n.Errorf("zae1l26t", "writing %s: %w", dst, err)
	}
	if err := tmp.Close(); err != nil {
		return i18n.Errorf("zae1l26t", "writing %s: %w", dst, err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return i18n.Errorf("zae1l26t", "writing %s: %w", dst, err)
	}
	return nil
}

// replaceBinSymlink 讓 binDir/<linkName> 成爲指向 binDir/<storedName> 的軟鏈接。
// 已指向同一目標時直接返回，避免無謂重建（macOS provenance 下重建需要 rm 特權）。
func replaceBinSymlink(binDir, linkName, storedName string) error {
	link := filepath.Join(binDir, linkName)
	target := filepath.Join(binDir, storedName)
	if fi, err := os.Lstat(link); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if cur, rerr := os.Readlink(link); rerr == nil && cur == target {
				return nil
			}
		}
		if rerr := removePathEntry(link); rerr != nil {
			return fmt.Errorf("replacing %s: %w", link, rerr)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspecting %s: %w", link, err)
	}
	if err := os.Symlink(target, link); err != nil {
		return fmt.Errorf("creating symlink %s: %w", link, err)
	}
	return nil
}

// installVersionedBytes 安裝版本化二進位：實體 <storedName>、~/no/bin 內的穩定鏈接
// <linkName>，再由 symlinkIntoPathBin 把 /usr/local/bin/<linkName> 指向該穩定鏈接。
func installVersionedBytes(data []byte, storedName, linkName string) error {
	binDir := nolangBinDir()
	if err := writeBinaryAtomic(binDir, storedName, data); err != nil {
		return err
	}
	if err := replaceBinSymlink(binDir, linkName, storedName); err != nil {
		return err
	}
	return symlinkIntoPathBin(filepath.Join(binDir, linkName), linkName)
}

// installBytes 把本機建構的二進位寫進 ~/no/bin/<name>（0755）並在 /usr/local/bin/ 建立軟鏈接。
// 本機建構沒有 release tag，沿用穩定名作實體（舊行爲）；寫入仍走 atomic rename，
// 以免覆蓋既有軟鏈接時寫穿到別的版本。
func installBytes(data []byte, name string) error {
	binDir := nolangBinDir()
	if err := writeBinaryAtomic(binDir, name, data); err != nil {
		return err
	}
	return symlinkIntoPathBin(filepath.Join(binDir, name), name)
}

// symlinkIntoPathBin 在 /usr/local/bin/<name> 建立指向 dst 的軟鏈接。
// 權限不足時不視為致命錯誤：二進位已經裝好，印出可手動執行的命令即可。
func symlinkIntoPathBin(dst, name string) error {
	dir := pathBinDir()
	symlink := filepath.Join(dir, name)
	if lerr := os.MkdirAll(dir, 0755); lerr != nil {
		fmt.Fprintf(os.Stderr, "Warning: cannot create %s: %v\n", dir, lerr)
		fmt.Printf("Try: sudo ln -sf %s %s\n", dst, symlink)
		return nil
	}
	// 同名條目已存在時必須先移除，否則 os.Symlink 會報 EEXIST（即便是軟鏈接）。
	if _, err := os.Lstat(symlink); err == nil {
		if rerr := removePathEntry(symlink); rerr != nil {
			fmt.Fprintf(os.Stderr, "Warning: cannot replace %s: %v\n", symlink, rerr)
			fmt.Printf("Try: sudo ln -sf %s %s\n", dst, symlink)
			return nil
		}
	}
	if err := os.Symlink(dst, symlink); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: cannot create symlink %s: %v\n", symlink, err)
		fmt.Printf("Try: sudo ln -sf %s %s\n", dst, symlink)
		return nil
	}
	return nil
}

// removePathEntry 移除 path 下的條目（軟鏈接或檔案）。
//
// macOS 26 起 /usr/local/bin 下新建的條目會被系統打上 com.apple.provenance
// 擴展屬性，unlink 只允許持有對應 entitlement 的進程執行；我們的 Go 二進位
// 拿 EPERM（rename 覆蓋同樣被拒），但 Apple 簽名的 /bin/rm 可以。故先試
// os.Remove，失敗則退回 `rm -f`，兩者都失敗才回報錯誤。
func removePathEntry(p string) error {
	err := os.Remove(p)
	if err == nil {
		return nil
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "wasip1" {
		if rerr := proc.Run(exec.Command("rm", "-f", p)); rerr == nil {
			return nil
		}
	}
	return err
}

// pathBinDir 返回放置軟鏈接的系統目錄 /usr/local/bin。
func pathBinDir() string { return "/usr/local/bin" }

func uninstallCommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: no uninstall <name>")
		fmt.Println("")
		fmt.Println("Remove an installed binary and its symlink.")
		fmt.Println("")
		fmt.Println("Examples:")
		fmt.Println("  no uninstall nogit    remove active version, ~/no/bin/nogit and /usr/local/bin/nogit")
		return
	}

	name := args[0]
	binDir := nolangBinDir()
	binName := pkg.ToolBinaryName(name, runtime.GOOS)
	symlink := filepath.Join(pathBinDir(), binName)

	removed := false

	// 移除軟鏈接。失敗不中斷——binary 仍應被清掉（見 removePathEntry 關於
	// macOS provenance 的說明）。
	if _, err := os.Lstat(symlink); err == nil {
		if err := removePathEntry(symlink); err != nil {
			fmt.Fprintf(os.Stderr, "Error removing symlink %s: %v\n", symlink, err)
			fmt.Printf("Try: sudo rm -f %s\n", symlink)
		} else {
			fmt.Printf("Removed symlink: %s\n", symlink)
			removed = true
		}
	} else {
		fmt.Printf("Symlink not found: %s\n", symlink)
	}

	// ~/no/bin/<name> 在新布局下是「當前版本」的軟鏈接；先記下它指向哪個版本，
	// 只清掉該版本。其他版本刻意保留，重新 install 舊 tag 即可切換回去。
	stable := filepath.Join(binDir, binName)
	active := ""
	if fi, err := os.Lstat(stable); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			active, _ = os.Readlink(stable)
			if active != "" && !filepath.IsAbs(active) {
				active = filepath.Join(binDir, active)
			}
		}
		if rerr := removePathEntry(stable); rerr != nil {
			fmt.Fprintf(os.Stderr, "Error removing %s: %v\n", stable, rerr)
			fmt.Printf("Try: rm -f %s\n", stable)
			return
		}
		if active != "" {
			fmt.Printf("Removed active link: %s\n", stable)
		} else {
			fmt.Printf("Removed binary: %s\n", stable)
		}
		removed = true
	} else {
		fmt.Printf("Binary not found: %s\n", stable)
	}

	if active != "" {
		if _, err := os.Lstat(active); err == nil {
			if rerr := removePathEntry(active); rerr != nil {
				fmt.Fprintf(os.Stderr, "Error removing %s: %v\n", active, rerr)
			} else {
				fmt.Printf("Removed binary: %s\n", active)
			}
		}
	}

	if !removed {
		fmt.Printf("%s is not installed.\n", name)
	}
}
