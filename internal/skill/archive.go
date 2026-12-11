// Package skill 实现 Agent Skill 的入库格式：一个 skill 目录 → ustar tar 归档，
// 以及对归档（含来自远端的不可信归档）的白名单校验。
//
// 归档约定：tar 根即 skill 根（根下直接是 SKILL.md 等，不多包一层目录名）。
// 只接受普通文件与目录；符号链接、硬链接、FIFO、设备、pax/GNU 扩展等一律拒绝。
package skill

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wii/senv/internal/storage"
)

const (
	// SkillFileName 是 skill 根下必须存在的说明文件。
	SkillFileName = "SKILL.md"
	// MaxArchiveBytes 是加密前归档载荷（tar.gz 或存量裸 tar）的大小上限（1 MiB）。
	MaxArchiveBytes = storage.MaxSkillPlaintext
	// MaxUncompressedArchiveBytes 是解压后 ustar tar 的大小上限（8 MiB，防 zip bomb）。
	MaxUncompressedArchiveBytes = 8 << 20
)

// Entry 描述归档中的一个条目（路径相对 skill 根，正斜杠分隔）。
type Entry struct {
	Path string
	Dir  bool
	Size int64
	// Mode 只含权限位（0o755 / 0o644 之类）；展开方不得据此还原 setuid/setgid/sticky。
	Mode fs.FileMode
}

// Archive 是通过校验的归档清单。
type Archive struct {
	Entries []Entry
	// SkillMD 是 SKILL.md 的内容，仅供校验 frontmatter，不应对外打印。
	SkillMD []byte
	// Compressed 表示归档是否为 gzip 压缩的 tar.gz（false 表示存量未压缩 ustar tar）。
	Compressed bool
	// UncompressedSize 是解压后 ustar tar 的字节数。
	UncompressedSize int
}

// FileCount 返回普通文件数量。
func (a *Archive) FileCount() int {
	n := 0
	for _, e := range a.Entries {
		if !e.Dir {
			n++
		}
	}
	return n
}

// ErrArchiveTooLarge 表示加密前归档载荷超过 1 MiB 上限。
var ErrArchiveTooLarge = errors.New("skill archive exceeds the 1 MiB plaintext limit")

// ErrUncompressedArchiveTooLarge 表示解压后 ustar tar 超过 8 MiB 上限。
var ErrUncompressedArchiveTooLarge = errors.New("skill archive exceeds the 8 MiB uncompressed tar limit")

func errTooLarge(size int64) error {
	return fmt.Errorf("%w (%d bytes > %d bytes)", ErrArchiveTooLarge, size, MaxArchiveBytes)
}

func errUncompressedTooLarge(size int64) error {
	return fmt.Errorf("%w (%d bytes > %d bytes)", ErrUncompressedArchiveTooLarge, size, MaxUncompressedArchiveBytes)
}

func isGzipArchive(data []byte) bool {
	return len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b
}

// decodeArchive 校验归档大小上限；若为 gzip 流则安全解压至 ustar tar 明文，
// 否则按存量未压缩 tar 原样返回。
func decodeArchive(archive []byte) (tarBytes []byte, compressed bool, err error) {
	if len(archive) > MaxArchiveBytes {
		return nil, false, errTooLarge(int64(len(archive)))
	}
	if !isGzipArchive(archive) {
		return archive, false, nil
	}
	gr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, true, fmt.Errorf("invalid gzip skill archive: %w", err)
	}
	defer func() { _ = gr.Close() }()

	raw, err := io.ReadAll(io.LimitReader(gr, MaxUncompressedArchiveBytes+1))
	if err != nil {
		return nil, true, fmt.Errorf("invalid gzip skill archive: %w", err)
	}
	if len(raw) > MaxUncompressedArchiveBytes {
		return nil, true, errUncompressedTooLarge(int64(len(raw)))
	}
	if err := gr.Close(); err != nil {
		return nil, true, fmt.Errorf("invalid gzip skill archive: %w", err)
	}
	return raw, true, nil
}

// Pack 把 srcDir 的内容打成确定性 ustar tar.gz：根即 skill 根，条目按路径字典序，
// 元数据归一化（uid/gid 为 0，mtime 为 epoch，普通文件权限为 0644 或带可执行位的 0755），
// 并自动跳过源目录根下的普通托管标记文件 .senv-owned。
// 源目录里出现符号链接或特殊文件、路径无法写入 ustar、超过大小上限都会拒绝。
// 返回前会用 Inspect 重新校验产物。
func Pack(srcDir string) ([]byte, error) {
	root, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		return nil, fmt.Errorf("resolve source directory: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("stat source directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("source %q is not a directory", srcDir)
	}

	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	var fileBytes int64
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if err := validateEntryPath(name); err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if name == OwnedMarker && fi.Mode().IsRegular() {
			return nil
		}
		switch {
		case fi.IsDir():
			return writeHeader(tw, &tar.Header{
				Typeflag: tar.TypeDir,
				Name:     name + "/",
				Mode:     0o755,
				ModTime:  time.Unix(0, 0),
				Format:   tar.FormatUSTAR,
			}, name)
		case fi.Mode().IsRegular():
			fileBytes += fi.Size()
			if fileBytes > MaxUncompressedArchiveBytes {
				return errUncompressedTooLarge(fileBytes)
			}
			mode := int64(0o644)
			if fi.Mode().Perm()&0o111 != 0 {
				mode = 0o755
			}
			if err := writeHeader(tw, &tar.Header{
				Typeflag: tar.TypeReg,
				Name:     name,
				Mode:     mode,
				Size:     fi.Size(),
				ModTime:  time.Unix(0, 0),
				Format:   tar.FormatUSTAR,
			}, name); err != nil {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			// 文件在遍历期间被改大时 tar.Writer 会报 ErrWriteTooLong，不会写出越界数据。
			if _, err := io.Copy(tw, f); err != nil {
				return fmt.Errorf("archive %q: %w", name, err)
			}
			return nil
		default:
			return fmt.Errorf("unsupported file type %s at %q: only regular files and directories are allowed", fi.Mode().Type(), name)
		}
	})
	if walkErr != nil {
		return nil, walkErr
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if tarBuf.Len() > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(int64(tarBuf.Len()))
	}

	var gzBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&gzBuf, gzip.DefaultCompression)
	if err != nil {
		return nil, fmt.Errorf("create gzip writer: %w", err)
	}
	gw.ModTime = time.Time{}
	gw.OS = 255
	if _, err := gw.Write(tarBuf.Bytes()); err != nil {
		return nil, fmt.Errorf("compress skill archive: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("finalize compressed skill archive: %w", err)
	}
	if gzBuf.Len() > MaxArchiveBytes {
		return nil, errTooLarge(int64(gzBuf.Len()))
	}
	if _, err := Inspect(gzBuf.Bytes()); err != nil {
		return nil, err
	}
	return gzBuf.Bytes(), nil
}

// PackSingleSkillMD 将单个 SKILL.md 字节内容打成确定性 ustar tar.gz（仅含根下 SKILL.md，0644）。
func PackSingleSkillMD(content []byte) ([]byte, error) {
	if len(content) > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(int64(len(content)))
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := writeHeader(tw, &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     SkillFileName,
		Mode:     0o644,
		Size:     int64(len(content)),
		ModTime:  time.Unix(0, 0),
		Format:   tar.FormatUSTAR,
	}, SkillFileName); err != nil {
		return nil, err
	}
	if _, err := tw.Write(content); err != nil {
		return nil, fmt.Errorf("archive %q: %w", SkillFileName, err)
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if tarBuf.Len() > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(int64(tarBuf.Len()))
	}

	var gzBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&gzBuf, gzip.DefaultCompression)
	if err != nil {
		return nil, fmt.Errorf("create gzip writer: %w", err)
	}
	gw.ModTime = time.Time{}
	gw.OS = 255
	if _, err := gw.Write(tarBuf.Bytes()); err != nil {
		return nil, fmt.Errorf("compress skill archive: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("finalize compressed skill archive: %w", err)
	}
	if gzBuf.Len() > MaxArchiveBytes {
		return nil, errTooLarge(int64(gzBuf.Len()))
	}
	if _, err := Inspect(gzBuf.Bytes()); err != nil {
		return nil, err
	}
	return gzBuf.Bytes(), nil
}

// PackPath 把本地目录（走 Pack）或单个 Markdown 文件（走 PackSingleSkillMD）打包为确定性 tar.gz。
func PackPath(srcPath string) ([]byte, error) {
	resolved, err := filepath.EvalSymlinks(srcPath)
	if err != nil {
		return nil, fmt.Errorf("resolve source path: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("stat source path: %w", err)
	}
	if info.IsDir() {
		return Pack(resolved)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("source %q is neither a directory nor a regular file", srcPath)
	}
	if info.Size() > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(info.Size())
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, fmt.Errorf("open source file: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxUncompressedArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read source file: %w", err)
	}
	if len(data) > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(int64(len(data)))
	}
	return PackSingleSkillMD(data)
}

func writeHeader(tw *tar.Writer, hdr *tar.Header, name string) error {
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("cannot store %q in ustar archive (non-ASCII or too-long path?): %w", name, err)
	}
	return nil
}

// validateEntryPath 校验归档内相对路径（不含目录条目的尾部斜杠）：
// 拒绝空路径、绝对路径、空段、"." / ".." 段，以及反斜杠、冒号、NUL 与控制字符
// （这些在 Windows 或终端上有路径/显示语义）。
func validateEntryPath(name string) error {
	if name == "" {
		return fmt.Errorf("empty archive path")
	}
	if strings.HasPrefix(name, "/") || filepath.IsAbs(name) {
		return fmt.Errorf("absolute archive path %q is not allowed", name)
	}
	for _, seg := range strings.Split(name, "/") {
		switch seg {
		case "":
			return fmt.Errorf("archive path %q has an empty segment", name)
		case ".", "..":
			return fmt.Errorf("archive path %q contains %q", name, seg)
		}
		if strings.ContainsAny(seg, "\\:") {
			return fmt.Errorf("archive path %q contains a forbidden character", name)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("archive path %q contains a control character", name)
			}
		}
	}
	return nil
}

// Inspect 对归档（tar.gz 或存量未压缩 tar）做白名单校验并返回清单。入库（Pack 之后）与展开（apply）
// 都应调用它：
//   - 归档载荷不超过 1 MiB，解压后 ustar tar 不超过 8 MiB；
//   - 条目类型只能是 TypeReg / TypeRegA / TypeDir，且必须是纯 ustar 头（无 pax/GNU 扩展）；
//   - 路径无绝对路径、空段、"."、".."；无重复条目，也不允许同一路径既是文件又是目录/父目录；
//   - 根下必须有普通文件 SKILL.md。
func Inspect(archive []byte) (*Archive, error) {
	tarBytes, compressed, err := decodeArchive(archive)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	result := &Archive{
		Compressed:       compressed,
		UncompressedSize: len(tarBytes),
	}
	files := map[string]bool{}
	dirs := map[string]bool{}         // 显式目录条目
	implicitDirs := map[string]bool{} // 由文件/子目录路径隐含的父目录
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid skill archive: %w", err)
		}
		isDir := false
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
		case tar.TypeDir:
			isDir = true
		default:
			return nil, fmt.Errorf("archive entry %q has unsupported type %q: only regular files and directories are allowed", hdr.Name, string(hdr.Typeflag))
		}
		if hdr.Format != tar.FormatUSTAR {
			return nil, fmt.Errorf("archive entry %q is not a plain ustar header (format %v)", hdr.Name, hdr.Format)
		}
		name := hdr.Name
		if isDir {
			name = strings.TrimSuffix(name, "/")
		}
		if err := validateEntryPath(name); err != nil {
			return nil, err
		}
		if files[name] || dirs[name] {
			return nil, fmt.Errorf("duplicate archive path %q", name)
		}
		if isDir {
			dirs[name] = true
		} else {
			if implicitDirs[name] {
				return nil, fmt.Errorf("archive path %q is both a file and a directory", name)
			}
			files[name] = true
		}
		segs := strings.Split(name, "/")
		for i := 1; i < len(segs); i++ {
			parent := strings.Join(segs[:i], "/")
			if files[parent] {
				return nil, fmt.Errorf("archive path %q is under file %q", name, parent)
			}
			implicitDirs[parent] = true
		}

		entry := Entry{Path: name, Dir: isDir, Mode: fs.FileMode(hdr.Mode).Perm()}
		if !isDir {
			entry.Size = hdr.Size
			if name == SkillFileName {
				content, err := io.ReadAll(io.LimitReader(tr, MaxUncompressedArchiveBytes+1))
				if err != nil {
					return nil, fmt.Errorf("invalid skill archive: %w", err)
				}
				result.SkillMD = content
			} else if _, err := io.Copy(io.Discard, tr); err != nil {
				return nil, fmt.Errorf("invalid skill archive: %w", err)
			}
		}
		result.Entries = append(result.Entries, entry)
	}
	if !files[SkillFileName] {
		return nil, fmt.Errorf("skill archive has no %s at its root", SkillFileName)
	}
	sort.Slice(result.Entries, func(i, j int) bool { return result.Entries[i].Path < result.Entries[j].Path })
	return result, nil
}

// ParseName 从 SKILL.md 的 YAML frontmatter（首行 "---" 到下一个 "---" 行）里取顶层 name。
// 只做按行扫描，不是完整 YAML：description 等字段里未加引号的冒号不会让解析失败。
// 不支持块标量写法（name: > 之类）。
func ParseName(skillMD []byte) (string, error) {
	text := strings.TrimPrefix(string(skillMD), "\ufeff")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return "", fmt.Errorf("%s has no YAML frontmatter (must start with ---)", SkillFileName)
	}
	closed := false
	name := ""
	found := false
	for _, line := range lines[1:] {
		if strings.TrimRight(line, " \t") == "---" {
			closed = true
			break
		}
		if found || !strings.HasPrefix(line, "name:") {
			continue
		}
		found = true
		value := strings.TrimSpace(strings.TrimPrefix(line, "name:"))
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		name = value
	}
	if !closed {
		return "", fmt.Errorf("%s frontmatter is not closed (missing second ---)", SkillFileName)
	}
	if !found || name == "" {
		return "", fmt.Errorf("%s frontmatter has no name", SkillFileName)
	}
	return name, nil
}

// ParseVersion 从 SKILL.md 的 YAML frontmatter 中提取 version（优先顶层 version:，
// 次选 metadata: 缩进块下的 version:）。缺失或 frontmatter 非法时返回空串。
func ParseVersion(skillMD []byte) string {
	text := strings.TrimPrefix(string(skillMD), "\ufeff")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return ""
	}
	inMetadata := false
	topVer := ""
	metaVer := ""
	closed := false
	for _, line := range lines[1:] {
		if strings.TrimRight(line, " \t") == "---" {
			closed = true
			break
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		isIndented := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		if !isIndented {
			inMetadata = false
			if topVer == "" && strings.HasPrefix(line, "version:") {
				topVer = unquoteFrontmatterValue(strings.TrimPrefix(line, "version:"))
				continue
			}
			if strings.TrimRight(line, " \t") == "metadata:" {
				inMetadata = true
			}
			continue
		}
		if inMetadata && metaVer == "" && strings.HasPrefix(trimmed, "version:") {
			metaVer = unquoteFrontmatterValue(strings.TrimPrefix(trimmed, "version:"))
		}
	}
	if !closed {
		return ""
	}
	if topVer != "" {
		return topVer
	}
	return metaVer
}

func unquoteFrontmatterValue(raw string) string {
	v := strings.TrimSpace(raw)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = v[1 : len(v)-1]
	}
	return strings.TrimSpace(v)
}

// ParseSkillRef 解析 <id> 或 <id>@<version> 引用。
func ParseSkillRef(raw string) (id, version string, err error) {
	if !strings.Contains(raw, storage.SkillVersionSep) {
		if err := storage.ValidateSkillID(raw); err != nil {
			return "", "", err
		}
		return raw, "", nil
	}
	idPart, verPart, _ := strings.Cut(raw, storage.SkillVersionSep)
	if err := storage.ValidateSkillID(idPart); err != nil {
		return "", "", err
	}
	ver, err := storage.ValidateSkillVersion(verPart)
	if err != nil {
		return "", "", err
	}
	if len(idPart)+1+len(ver) > storage.MaxSkillStorageKeyLen {
		return "", "", fmt.Errorf("skill version ref %q exceeds %d bytes", raw, storage.MaxSkillStorageKeyLen)
	}
	return idPart, ver, nil
}

// CheckName 要求 SKILL.md 的 frontmatter name 与 skill id 一致。
func CheckName(skillMD []byte, id string) error {
	name, err := ParseName(skillMD)
	if err != nil {
		return err
	}
	if name != id {
		return fmt.Errorf("%s frontmatter name %q does not match skill id %q", SkillFileName, name, id)
	}
	return nil
}

// Validate 是入库与展开共用的完整校验：白名单 + SKILL.md frontmatter name == id。
func Validate(archive []byte, id string) (*Archive, error) {
	a, err := Inspect(archive)
	if err != nil {
		return nil, err
	}
	if err := CheckName(a.SkillMD, id); err != nil {
		return nil, err
	}
	return a, nil
}

// ReadArchiveFiles 校验归档并返回清单及所有普通文件的 path->bytes 映射（只读，不落盘）。
// 透明支持确定性 ustar tar.gz 与存量未压缩 ustar tar，并受 8 MiB 解压上限保护。
func ReadArchiveFiles(archive []byte) (*Archive, map[string][]byte, error) {
	info, err := Inspect(archive)
	if err != nil {
		return nil, nil, err
	}
	tarBytes, _, err := decodeArchive(archive)
	if err != nil {
		return nil, nil, err
	}
	files := make(map[string][]byte, info.FileCount())
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("invalid skill archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, MaxUncompressedArchiveBytes+1))
		if err != nil {
			return nil, nil, fmt.Errorf("read archive entry %q: %w", hdr.Name, err)
		}
		files[hdr.Name] = data
	}
	return info, files, nil
}

// ExtractToDir 校验并将归档安全解包到 destDir（目录 0700，文件 0600 或 0700，不写 .senv-owned）。
func ExtractToDir(archive []byte, destDir string) (*Archive, error) {
	info, files, err := ReadArchiveFiles(archive)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return nil, fmt.Errorf("create extract dir: %w", err)
	}
	for _, entry := range info.Entries {
		if entry.Dir {
			target := filepath.Join(destDir, filepath.FromSlash(entry.Path))
			if err := os.MkdirAll(target, 0o700); err != nil {
				return nil, fmt.Errorf("create dir %q: %w", entry.Path, err)
			}
		}
	}
	for _, entry := range info.Entries {
		if entry.Dir {
			continue
		}
		target := filepath.Join(destDir, filepath.FromSlash(entry.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return nil, fmt.Errorf("create parent dir for %q: %w", entry.Path, err)
		}
		perm := fs.FileMode(0o600)
		if entry.Mode&0o111 != 0 {
			perm = 0o700
		}
		if err := os.WriteFile(target, files[entry.Path], perm); err != nil {
			return nil, fmt.Errorf("write file %q: %w", entry.Path, err)
		}
	}
	return info, nil
}

// ReadArchiveFilesWithModes 校验归档并返回清单、普通文件字节映射及可执行位映射。
func ReadArchiveFilesWithModes(archive []byte) (*Archive, map[string][]byte, map[string]bool, error) {
	info, files, err := ReadArchiveFiles(archive)
	if err != nil {
		return nil, nil, nil, err
	}
	execModes := make(map[string]bool, len(files))
	for _, e := range info.Entries {
		if !e.Dir {
			execModes[e.Path] = e.Mode&0o111 != 0
		}
	}
	return info, files, execModes, nil
}

// PackFiles 把内存中的 path->bytes 文件集合（含可选可执行位）打包为确定性 ustar tar.gz。
// 自动按字典序生成必需的父目录头，跳过根下的 .senv-owned 标记文件，并经 Inspect 校验。
func PackFiles(files map[string][]byte, execModes map[string]bool) ([]byte, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("cannot pack empty skill archive")
	}
	dirSet := make(map[string]bool)
	fileSet := make(map[string]bool, len(files))
	for rawPath := range files {
		if rawPath == OwnedMarker {
			continue
		}
		if err := validateEntryPath(rawPath); err != nil {
			return nil, err
		}
		fileSet[rawPath] = true
		segs := strings.Split(rawPath, "/")
		for i := 1; i < len(segs); i++ {
			dirSet[strings.Join(segs[:i], "/")] = true
		}
	}
	for d := range dirSet {
		if fileSet[d] {
			return nil, fmt.Errorf("archive path %q is both a file and a directory", d)
		}
	}

	type item struct {
		path  string
		isDir bool
	}
	items := make([]item, 0, len(fileSet)+len(dirSet))
	for d := range dirSet {
		items = append(items, item{path: d, isDir: true})
	}
	for f := range fileSet {
		items = append(items, item{path: f, isDir: false})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].path < items[j].path })

	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	var fileBytes int64
	for _, it := range items {
		if it.isDir {
			if err := writeHeader(tw, &tar.Header{
				Typeflag: tar.TypeDir,
				Name:     it.path + "/",
				Mode:     0o755,
				ModTime:  time.Unix(0, 0),
				Format:   tar.FormatUSTAR,
			}, it.path); err != nil {
				return nil, err
			}
			continue
		}
		data := files[it.path]
		fileBytes += int64(len(data))
		if fileBytes > MaxUncompressedArchiveBytes {
			return nil, errUncompressedTooLarge(fileBytes)
		}
		mode := int64(0o644)
		if execModes != nil && execModes[it.path] {
			mode = 0o755
		}
		if err := writeHeader(tw, &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     it.path,
			Mode:     mode,
			Size:     int64(len(data)),
			ModTime:  time.Unix(0, 0),
			Format:   tar.FormatUSTAR,
		}, it.path); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, fmt.Errorf("archive %q: %w", it.path, err)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if tarBuf.Len() > MaxUncompressedArchiveBytes {
		return nil, errUncompressedTooLarge(int64(tarBuf.Len()))
	}

	var gzBuf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&gzBuf, gzip.DefaultCompression)
	if err != nil {
		return nil, fmt.Errorf("create gzip writer: %w", err)
	}
	gw.ModTime = time.Time{}
	gw.OS = 255
	if _, err := gw.Write(tarBuf.Bytes()); err != nil {
		return nil, fmt.Errorf("compress skill archive: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("finalize compressed skill archive: %w", err)
	}
	if gzBuf.Len() > MaxArchiveBytes {
		return nil, errTooLarge(int64(gzBuf.Len()))
	}
	if _, err := Inspect(gzBuf.Bytes()); err != nil {
		return nil, err
	}
	return gzBuf.Bytes(), nil
}

// ExtractSubtree 从归档中提取 mount 挂载路径对应的文件集合与可执行位：
//   - mount == "." 返回全量归档；
//   - mount == "<rel/dir>" 返回以 "<rel/dir>/" 为前缀且已剥离该前缀的子树（不存在时返回空 map）。
func ExtractSubtree(archive []byte, mount string) (map[string][]byte, map[string]bool, error) {
	normMount, err := storage.ValidateSkillUpstreamMount(mount)
	if err != nil {
		return nil, nil, err
	}
	_, allFiles, allExec, err := ReadArchiveFilesWithModes(archive)
	if err != nil {
		return nil, nil, err
	}
	if normMount == storage.SkillUpstreamRootMount {
		return allFiles, allExec, nil
	}
	prefix := normMount + "/"
	subFiles := make(map[string][]byte)
	subExec := make(map[string]bool)
	for p, data := range allFiles {
		if strings.HasPrefix(p, prefix) {
			rel := strings.TrimPrefix(p, prefix)
			subFiles[rel] = data
			subExec[rel] = allExec[p]
		}
	}
	return subFiles, subExec, nil
}

// SubtreeHash 计算文件集合与可执行位的确定性内容 SHA-256（空集合返回空串），
// 与 tar/gzip 压缩头无关，适合用于子树漂移与本地修改检测。
func SubtreeHash(files map[string][]byte, execModes map[string]bool) string {
	if len(files) == 0 {
		return ""
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		mode := "644"
		if execModes != nil && execModes[p] {
			mode = "755"
		}
		data := files[p]
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(mode))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strconv.Itoa(len(data))))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ReplaceSubtree 在 baseArchive 中用 subFiles/subExec 替换 mount 对应子树并重打为确定性 tar.gz：
//   - mount == "." 时直接按 subFiles 重打整包；
//   - mount == "<rel/dir>" 时保留所有子树外文件，仅替换 "<rel/dir>/" 下的条目。
func ReplaceSubtree(baseArchive []byte, mount string, subFiles map[string][]byte, subExec map[string]bool) ([]byte, error) {
	normMount, err := storage.ValidateSkillUpstreamMount(mount)
	if err != nil {
		return nil, err
	}
	if normMount == storage.SkillUpstreamRootMount {
		return PackFiles(subFiles, subExec)
	}
	_, curFiles, curExec, err := ReadArchiveFilesWithModes(baseArchive)
	if err != nil {
		return nil, fmt.Errorf("read base archive: %w", err)
	}
	prefix := normMount + "/"
	mergedFiles := make(map[string][]byte, len(curFiles)+len(subFiles))
	mergedExec := make(map[string]bool, len(curFiles)+len(subFiles))
	for p, data := range curFiles {
		if p == normMount || strings.HasPrefix(p, prefix) {
			continue
		}
		mergedFiles[p] = data
		mergedExec[p] = curExec[p]
	}
	for rel, data := range subFiles {
		if rel == OwnedMarker {
			continue
		}
		fullPath := prefix + rel
		if err := validateEntryPath(fullPath); err != nil {
			return nil, err
		}
		mergedFiles[fullPath] = data
		if subExec != nil && subExec[rel] {
			mergedExec[fullPath] = true
		}
	}
	return PackFiles(mergedFiles, mergedExec)
}

// DiffFileMaps 比较两份文件映射与可执行位差异；若 mountPrefix 非空且非 "."，输出路径带 "<mountPrefix>/" 前缀。
func DiffFileMaps(curFiles, upFiles map[string][]byte, curExec, upExec map[string]bool, mountPrefix string) (bool, ArchiveDiff) {
	prefix := ""
	if mountPrefix != "" && mountPrefix != storage.SkillUpstreamRootMount {
		prefix = strings.TrimRight(mountPrefix, "/") + "/"
	}
	var diff ArchiveDiff
	for path, upData := range upFiles {
		curData, ok := curFiles[path]
		if !ok {
			diff.Added = append(diff.Added, prefix+path)
			continue
		}
		if !bytes.Equal(curData, upData) || curExec[path] != upExec[path] {
			diff.Modified = append(diff.Modified, prefix+path)
		}
	}
	for path := range curFiles {
		if _, ok := upFiles[path]; !ok {
			diff.Removed = append(diff.Removed, prefix+path)
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Modified)
	sort.Strings(diff.Removed)
	return !diff.Empty(), diff
}

// BuildStubRootSkillMD 为无 --source 且以 reference skill 模式新建的 skill 生成最小合法根 SKILL.md。
func BuildStubRootSkillMD(id, description string, upstreams []storage.SkillUpstream) []byte {
	desc := strings.TrimSpace(description)
	if desc == "" {
		if len(upstreams) == 1 {
			desc = fmt.Sprintf("Skill wrapping upstream reference %s", upstreams[0].Name)
		} else {
			desc = fmt.Sprintf("Skill aggregating %d upstream references", len(upstreams))
		}
	}
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", id)
	fmt.Fprintf(&b, "description: %s\n", strconv.Quote(desc))
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n\n", id)
	b.WriteString("## Local Notes\n\n")
	b.WriteString("<!-- Add deployment URLs, senv credential references, routing rules, and local conventions here. -->\n")
	if len(upstreams) > 0 {
		b.WriteString("\n## References\n\n")
		for _, u := range upstreams {
			if u.IsRoot() {
				continue
			}
			fmt.Fprintf(&b, "- `%s`: [`%s/SKILL.md`](%s/SKILL.md)\n", u.Name, u.Mount, u.Mount)
		}
	}
	return []byte(b.String())
}
