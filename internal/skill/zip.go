package skill

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	// MaxZipFiles 限制单份上游 zip 归档允许包含的最大条目数，防海量零字节文件攻击。
	MaxZipFiles = 1024
)

func isZipArchive(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	return data[0] == 'P' && data[1] == 'K' &&
		((data[2] == 0x03 && data[3] == 0x04) || (data[2] == 0x05 && data[3] == 0x06))
}

func isIgnoredZipPath(name string) bool {
	if name == OwnedMarker || name == ".skillhub" || strings.HasPrefix(name, ".skillhub/") {
		return true
	}
	if name == "__MACOSX" || strings.HasPrefix(name, "__MACOSX/") {
		return true
	}
	return false
}

// PackZipBytes 安全解包内存中的 zip 归档并重打为确定性 ustar tar.gz：
//   - 仅接受普通文件与目录，严格拒绝符号链接与特殊文件；
//   - 拒绝绝对路径、'..' 穿越段、非法字符、重复路径及超出 MaxUncompressedArchiveBytes / MaxZipFiles 的 zip bomb；
//   - 自动跳过 SkillHub 元目录（.skillhub/）、macOS 元目录（__MACOSX/）与根下 .senv-owned；
//   - 若根下不存在 SKILL.md 但全部文件位于唯一顶层目录 <dir>/ 且存在 <dir>/SKILL.md，自动剥离该单一外层目录；
//   - 保留可执行位，最终交给 PackFiles 执行确定性打包与 Inspect 白名单校验。
func PackZipBytes(zipData []byte) ([]byte, error) {
	if len(zipData) == 0 {
		return nil, fmt.Errorf("empty zip archive")
	}
	if len(zipData) > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(int64(len(zipData)))
	}
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, fmt.Errorf("invalid zip archive: %w", err)
	}
	if len(zr.File) > MaxZipFiles {
		return nil, fmt.Errorf("zip archive contains too many entries (%d > %d)", len(zr.File), MaxZipFiles)
	}

	files := make(map[string][]byte)
	execModes := make(map[string]bool)
	var totalBytes int64

	for _, f := range zr.File {
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("zip entry %q is a symlink: only regular files and directories are allowed", f.Name)
		}
		if mode&(os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe|os.ModeSocket) != 0 {
			return nil, fmt.Errorf("zip entry %q has unsupported special file mode %s", f.Name, mode.Type())
		}

		rawName := f.Name
		if strings.ContainsAny(rawName, "\\:") {
			return nil, fmt.Errorf("archive path %q contains a forbidden character", rawName)
		}
		isDir := strings.HasSuffix(rawName, "/") || f.FileInfo().IsDir()
		clean := strings.TrimPrefix(rawName, "./")
		if isDir {
			clean = strings.TrimSuffix(clean, "/")
		}
		if clean == "" || clean == "." {
			if isDir {
				continue
			}
			return nil, fmt.Errorf("empty archive path in zip")
		}
		if isIgnoredZipPath(clean) {
			continue
		}
		if err := validateEntryPath(clean); err != nil {
			return nil, err
		}
		if isDir {
			continue
		}
		if _, dup := files[clean]; dup {
			return nil, fmt.Errorf("duplicate archive path %q in zip", clean)
		}

		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w", clean, err)
		}
		remaining := int64(MaxUncompressedArchiveBytes) - totalBytes
		if remaining < 0 {
			_ = rc.Close()
			return nil, errUncompressedTooLarge(totalBytes + 1)
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, remaining+1))
		closeErr := rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read zip entry %q: %w", clean, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close zip entry %q: %w", clean, closeErr)
		}
		totalBytes += int64(len(data))
		if totalBytes > MaxUncompressedArchiveBytes {
			return nil, errUncompressedTooLarge(totalBytes)
		}
		files[clean] = data
		if mode.Perm()&0o111 != 0 {
			execModes[clean] = true
		}
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("zip archive contains no skill files")
	}

	files, execModes = unwrapSingleZipRootDir(files, execModes)
	return PackFiles(files, execModes)
}

// unwrapSingleZipRootDir 在 zip 根下不存在 SKILL.md、但所有文件均共享唯一顶层目录 <top>/
// 且存在 <top>/SKILL.md 时剥离该冗余顶层目录，并在剥离后再次跳过可能暴露出的 .skillhub/ 与 .senv-owned。
func unwrapSingleZipRootDir(files map[string][]byte, execModes map[string]bool) (map[string][]byte, map[string]bool) {
	if _, hasRoot := files[SkillFileName]; hasRoot {
		return files, execModes
	}
	var commonTop string
	for p := range files {
		top, _, hasSlash := strings.Cut(p, "/")
		if !hasSlash || top == "" {
			return files, execModes
		}
		if commonTop == "" {
			commonTop = top
		} else if commonTop != top {
			return files, execModes
		}
	}
	if commonTop == "" {
		return files, execModes
	}
	if _, ok := files[commonTop+"/"+SkillFileName]; !ok {
		return files, execModes
	}

	prefix := commonTop + "/"
	outFiles := make(map[string][]byte, len(files))
	outExec := make(map[string]bool, len(execModes))
	for p, data := range files {
		rel := strings.TrimPrefix(p, prefix)
		if rel == "" || isIgnoredZipPath(rel) {
			continue
		}
		outFiles[rel] = data
		if execModes[p] {
			outExec[rel] = true
		}
	}
	return outFiles, outExec
}
