package skill

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	files, execModes, err := extractZipFilesWithLimits(zipData, BundledFetchLimits)
	if err != nil {
		return nil, err
	}
	return PackFiles(files, execModes)
}

func extractZipFilesWithLimits(zipData []byte, limits FetchLimits) (map[string][]byte, map[string]bool, error) {
	if len(zipData) == 0 {
		return nil, nil, fmt.Errorf("empty zip archive")
	}
	maxTotal := limits.MaxTotalBytes
	if maxTotal <= 0 {
		maxTotal = MaxUncompressedArchiveBytes
	}
	maxSingle := limits.MaxSingleFileBytes
	if maxSingle <= 0 || maxSingle > maxTotal {
		maxSingle = maxTotal
	}
	maxEntries := limits.MaxEntries
	if maxEntries <= 0 {
		maxEntries = MaxZipFiles
	}
	if int64(len(zipData)) > maxTotal {
		if maxTotal == MaxUncompressedArchiveBytes {
			return nil, nil, errUncompressedTooLarge(int64(len(zipData)))
		}
		return nil, nil, fmt.Errorf("zip archive exceeds size limit (%d > %d bytes)", len(zipData), maxTotal)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid zip archive: %w", err)
	}
	if len(zr.File) > maxEntries {
		return nil, nil, fmt.Errorf("zip archive contains too many entries (%d > %d)", len(zr.File), maxEntries)
	}

	files := make(map[string][]byte)
	execModes := make(map[string]bool)
	var totalBytes int64

	for _, f := range zr.File {
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, nil, fmt.Errorf("zip entry %q is a symlink: only regular files and directories are allowed", f.Name)
		}
		if mode&(os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe|os.ModeSocket) != 0 {
			return nil, nil, fmt.Errorf("zip entry %q has unsupported special file mode %s", f.Name, mode.Type())
		}

		rawName := f.Name
		if strings.ContainsAny(rawName, "\\:") {
			return nil, nil, fmt.Errorf("archive path %q contains a forbidden character", rawName)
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
			return nil, nil, fmt.Errorf("empty archive path in zip")
		}
		if isIgnoredZipPath(clean) {
			continue
		}
		if err := validateEntryPath(clean); err != nil {
			return nil, nil, err
		}
		if isDir {
			continue
		}
		if _, dup := files[clean]; dup {
			return nil, nil, fmt.Errorf("duplicate archive path %q in zip", clean)
		}

		rc, err := f.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("open zip entry %q: %w", clean, err)
		}
		remaining := maxTotal - totalBytes
		if remaining < 0 {
			_ = rc.Close()
			if maxTotal == MaxUncompressedArchiveBytes {
				return nil, nil, errUncompressedTooLarge(totalBytes + 1)
			}
			return nil, nil, fmt.Errorf("zip archive exceeds total size limit (%d > %d bytes)", totalBytes+1, maxTotal)
		}
		readLimit := remaining
		if readLimit > maxSingle {
			readLimit = maxSingle
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, readLimit+1))
		closeErr := rc.Close()
		if readErr != nil {
			return nil, nil, fmt.Errorf("read zip entry %q: %w", clean, readErr)
		}
		if closeErr != nil {
			return nil, nil, fmt.Errorf("close zip entry %q: %w", clean, closeErr)
		}
		if int64(len(data)) > maxSingle {
			if maxTotal == MaxUncompressedArchiveBytes {
				return nil, nil, errUncompressedTooLarge(int64(len(data)))
			}
			return nil, nil, fmt.Errorf("zip entry %q exceeds single-file limit (%d > %d bytes)", clean, len(data), maxSingle)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxTotal {
			if maxTotal == MaxUncompressedArchiveBytes {
				return nil, nil, errUncompressedTooLarge(totalBytes)
			}
			return nil, nil, fmt.Errorf("zip archive exceeds total size limit (%d > %d bytes)", totalBytes, maxTotal)
		}
		files[clean] = data
		if mode.Perm()&0o111 != 0 {
			execModes[clean] = true
		}
	}

	if len(files) == 0 {
		return nil, nil, fmt.Errorf("zip archive contains no skill files")
	}

	files, execModes = unwrapSingleZipRootDir(files, execModes)
	return files, execModes, nil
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

func extractGzipTarFilesWithLimits(gzipData []byte, limits FetchLimits) (map[string][]byte, map[string]bool, error) {
	maxTotal := limits.MaxTotalBytes
	if maxTotal <= 0 {
		maxTotal = MaxUncompressedArchiveBytes
	}
	maxSingle := limits.MaxSingleFileBytes
	if maxSingle <= 0 || maxSingle > maxTotal {
		maxSingle = maxTotal
	}
	maxEntries := limits.MaxEntries
	if maxEntries <= 0 {
		maxEntries = MaxZipFiles
	}
	gr, err := gzip.NewReader(bytes.NewReader(gzipData))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid gzip tar archive: %w", err)
	}
	defer func() { _ = gr.Close() }()

	lr := &io.LimitedReader{R: gr, N: maxTotal*2 + 1}
	tr := tar.NewReader(lr)

	files := make(map[string][]byte)
	execModes := make(map[string]bool)
	var (
		entryCount int
		totalBytes int64
	)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("invalid tar archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		isDir := false
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
		case tar.TypeDir:
			isDir = true
		case tar.TypeSymlink, tar.TypeLink:
			return nil, nil, fmt.Errorf("tar entry %q is a symlink: only regular files and directories are allowed", hdr.Name)
		default:
			return nil, nil, fmt.Errorf("tar entry %q has unsupported type %q", hdr.Name, string(hdr.Typeflag))
		}
		clean := strings.TrimPrefix(hdr.Name, "./")
		if isDir {
			clean = strings.TrimSuffix(clean, "/")
		}
		if clean == "" || clean == "." {
			if isDir {
				continue
			}
			return nil, nil, fmt.Errorf("empty archive path in tar")
		}
		if isIgnoredZipPath(clean) {
			continue
		}
		if err := validateEntryPath(clean); err != nil {
			return nil, nil, err
		}
		entryCount++
		if entryCount > maxEntries {
			return nil, nil, fmt.Errorf("tar archive contains too many entries (%d > %d)", entryCount, maxEntries)
		}
		if isDir {
			continue
		}
		if _, dup := files[clean]; dup {
			return nil, nil, fmt.Errorf("duplicate archive path %q in tar", clean)
		}
		remaining := maxTotal - totalBytes
		if remaining < 0 {
			return nil, nil, errLimitExceeded(maxTotal, totalBytes+1, "")
		}
		readLimit := remaining
		if readLimit > maxSingle {
			readLimit = maxSingle
		}
		data, rerr := io.ReadAll(io.LimitReader(tr, readLimit+1))
		if rerr != nil {
			return nil, nil, fmt.Errorf("read tar entry %q: %w", clean, rerr)
		}
		if int64(len(data)) > maxSingle {
			return nil, nil, errLimitExceeded(maxSingle, int64(len(data)), clean)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxTotal {
			return nil, nil, errLimitExceeded(maxTotal, totalBytes, "")
		}
		files[clean] = data
		if fs.FileMode(hdr.Mode).Perm()&0o111 != 0 {
			execModes[clean] = true
		}
	}
	if err := gr.Close(); err != nil {
		return nil, nil, fmt.Errorf("invalid gzip tar archive: %w", err)
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("tar archive contains no skill files")
	}
	files, execModes = unwrapSingleZipRootDir(files, execModes)
	return files, execModes, nil
}
