package main

import (
	"fmt"

	"github.com/lizongying/nolang/mmast"
	pkg "github.com/lizongying/nolang/package"
)

// refreshSumFile 依目前 package.noml 的依賴集合全量重建 sum.noml。
//
// 條目 key 是 "<key>@<version>"，與 pkg.CheckSumFile 的查法一致。舊 sum.noml
// 中同 key 的 SHA256 會保留（源碼依賴的 hash 由 EnsureDependencies 寫入，這裡
// 不重算）；AST 依賴的 SHA256 取解壓快取目錄 meta 內保存的原始 release zip 雜湊，快取不存在才下載。
//
// 全量重建（而非增量追加）是必須的：remove 掉的依賴、update 前的舊版本鍵都要
// 從 sum.noml 消失，否則 sum 與 manifest 會漂移。
func refreshSumFile(deps map[string]string) error {
	old, _ := pkg.LoadSumFile(".")
	packages := make(map[string]pkg.SumPkg, len(deps))
	for key, version := range deps {
		name := key + "@" + version
		entry := pkg.SumPkg{Key: key, Version: version}
		if old != nil {
			if prev, ok := old.Packages[name]; ok {
				entry.SHA256 = prev.SHA256
			}
		}
		if pkg.IsASTDependencyKey(key) {
			if hash, err := astZipSHA256(key, version); err != nil {
				// 離線 / 下載失敗不阻斷 add/remove/update：保留舊 hash，
				// sum.noml 仍然寫出，下次 sync 或 build 可補齊。
				fmt.Printf("Warning: failed to compute checksum for %s: %v\n", name, err)
			} else if hash != "" {
				entry.SHA256 = hash
			}
		}
		packages[name] = entry
	}
	return pkg.SaveSumPackages(".", packages)
}

// refreshSumAfterChange 在 add/remove/update 改完 package.noml 後同步 sum.noml。
// 寫檔失敗只警告，不讓依赖管理命令本身失敗（manifest 已經寫入）。
func refreshSumAfterChange(deps map[string]string) {
	if err := refreshSumFile(deps); err != nil {
		fmt.Printf("Warning: failed to update %s: %v\n", pkg.SumFileName, err)
	}
}

// astZipSHA256 回傳 AST 依賴 <key>@<version> 的 **原始 release zip** SHA256。
// 浮動版本（""/"*"/"latest"）先解析為具體 release tag；解析失敗時回傳空字串
// （離線不阻斷 add/remove/update）。快取命中直接從解壓目錄的 meta 讀，
// 不重複解碼 gob。sum.noml 記錄的仍是 zip 位元組的 hash，與快取格式無關。
func astZipSHA256(key, version string) (string, error) {
	spec, err := pkg.ParseToolSpec(key)
	if err != nil {
		return "", err
	}
	resolved, err := mmast.ResolveASTVersion(spec, version)
	if err != nil {
		return "", nil
	}
	version = resolved
	hash, cacheErr := mmast.ASTCacheZipSHA256(spec, version)
	if cacheErr != nil {
		// FetchModuleSet 內部處理快取目錄、下載、解壓與寫入；這裡只處理 miss。
		if _, err := mmast.FetchModuleSet(spec, version); err != nil {
			return "", err
		}
		hash, cacheErr = mmast.ASTCacheZipSHA256(spec, version)
		if cacheErr != nil {
			return "", cacheErr
		}
	}
	return hash, nil
}
