package skill

import (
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

	"github.com/wii/senv/internal/storage"
)

const (
	// MaxExternalSkillBytes 是 external 指针型 skill 解压/物化后的内容总字节上限（128 MiB）。
	// 不进 vault 密文，但保留防 zip-bomb 与恶意超大仓的安全阈值。
	MaxExternalSkillBytes int64 = 128 << 20
	// MaxExternalSingleFileBytes 是 external 指针型 skill 单文件字节上限（32 MiB）。
	MaxExternalSingleFileBytes int64 = 32 << 20
	// MaxExternalSkillFiles 是 external 指针型 skill 允许的最大条目数（目录+文件）。
	MaxExternalSkillFiles = 8192

	// externalCacheDirEnv 允许覆写本机 external skill 内容缓存根目录（便于隔离或测试）。
	externalCacheDirEnv = "SENV_SKILL_CACHE_DIR"
)

// FetchLimits 控制上游拉取与解包的安全体积和条目上限。
type FetchLimits struct {
	MaxTotalBytes      int64
	MaxSingleFileBytes int64
	MaxEntries         int
}

// BundledFetchLimits 是入 vault 密文（bundled 模式）的既有上限。
var BundledFetchLimits = FetchLimits{
	MaxTotalBytes:      MaxUncompressedArchiveBytes,
	MaxSingleFileBytes: MaxUncompressedArchiveBytes,
	MaxEntries:         MaxZipFiles,
}

// ExternalFetchLimits 是 external 指针型 skill（不入 vault，仅落本机缓存与目标目录）的安全上限。
var ExternalFetchLimits = FetchLimits{
	MaxTotalBytes:      MaxExternalSkillBytes,
	MaxSingleFileBytes: MaxExternalSingleFileBytes,
	MaxEntries:         MaxExternalSkillFiles,
}

// FetchedTree 是从远端上游拉取并完成安全与 frontmatter 校验的原始文件树（不经 ustar tar.gz 打包）。
type FetchedTree struct {
	Files         map[string][]byte
	ExecModes     map[string]bool
	SubtreeSHA256 string
	Version       string
	Fingerprint   string
	FileCount     int
	TotalBytes    int64
}

// ValidateFetchedTree 校验内存文件树的路径安全、非冲突、根 SKILL.md 与可选 frontmatter name==id。
func ValidateFetchedTree(parentID string, files map[string][]byte, execModes map[string]bool, requireName bool) (fileCount int, totalBytes int64, skillMD []byte, err error) {
	if len(files) == 0 {
		return 0, 0, nil, fmt.Errorf("skill tree contains no files")
	}
	implicitDirs := make(map[string]bool)
	for name, data := range files {
		if name == OwnedMarker || strings.HasPrefix(name, OwnedMarker+"/") {
			return 0, 0, nil, fmt.Errorf("skill tree uses reserved name %q", OwnedMarker)
		}
		if err := validateEntryPath(name); err != nil {
			return 0, 0, nil, err
		}
		segs := strings.Split(name, "/")
		for i := 1; i < len(segs); i++ {
			parent := strings.Join(segs[:i], "/")
			implicitDirs[parent] = true
		}
		fileCount++
		totalBytes += int64(len(data))
	}
	for name := range files {
		if implicitDirs[name] {
			return 0, 0, nil, fmt.Errorf("skill path %q is both a file and a directory", name)
		}
	}
	skillMD, ok := files[SkillFileName]
	if !ok {
		return 0, 0, nil, fmt.Errorf("skill tree has no %s at its root", SkillFileName)
	}
	if requireName {
		gotName, err := ParseName(skillMD)
		if err != nil {
			return 0, 0, nil, err
		}
		if gotName != parentID {
			return 0, 0, nil, fmt.Errorf("%s frontmatter name %q does not match skill id %q", SkillFileName, gotName, parentID)
		}
	}
	_ = execModes
	return fileCount, totalBytes, skillMD, nil
}

// DefaultExternalCacheDir 返回本机 external skill 内容缓存根目录。
func DefaultExternalCacheDir() (string, error) {
	if envDir := strings.TrimSpace(os.Getenv(externalCacheDirEnv)); envDir != "" {
		return filepath.Clean(envDir), nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", fmt.Errorf("resolve external skill cache dir: %w", err)
		}
		return filepath.Join(home, ".cache", "senv", "skills"), nil
	}
	return filepath.Join(base, "senv", "skills"), nil
}

// ResolveExternalCacheDir 解析本次操作使用的 external 内容缓存根目录。
func ResolveExternalCacheDir(opts FetchOptions) (string, error) {
	if d := strings.TrimSpace(opts.CacheDir); d != "" {
		return filepath.Clean(d), nil
	}
	return DefaultExternalCacheDir()
}

// ExternalCacheTreeDir 返回指定 SubtreeSHA256 对应的缓存文件树路径。
func ExternalCacheTreeDir(cacheDir, subtreeSHA256 string) string {
	return filepath.Join(cacheDir, "trees", subtreeSHA256)
}

func isValidCacheSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// LookupExternalCache 检查指定 SubtreeSHA256 是否已在本机缓存完整落盘。
func LookupExternalCache(cacheDir, subtreeSHA256 string) (string, bool) {
	if strings.TrimSpace(cacheDir) == "" || !isValidCacheSHA256(subtreeSHA256) {
		return "", false
	}
	dir := ExternalCacheTreeDir(cacheDir, subtreeSHA256)
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
		return "", false
	}
	sf, err := os.Lstat(filepath.Join(dir, SkillFileName))
	if err != nil || !sf.Mode().IsRegular() || sf.Mode()&fs.ModeSymlink != 0 {
		return "", false
	}
	return dir, true
}

// WriteExternalCache 将已校验的文件树原子写入内容寻址缓存目录 <cacheDir>/trees/<subtreeSHA256>/。
func WriteExternalCache(cacheDir, id, expectedSHA256 string, files map[string][]byte, execModes map[string]bool) (string, error) {
	if !isValidCacheSHA256(expectedSHA256) {
		return "", fmt.Errorf("invalid cache sha256 %q", expectedSHA256)
	}
	if actual := SubtreeHash(files, execModes); actual != expectedSHA256 {
		return "", fmt.Errorf("external cache digest mismatch for %q: got %s, want %s", id, actual, expectedSHA256)
	}
	if existing, ok := LookupExternalCache(cacheDir, expectedSHA256); ok {
		return existing, nil
	}
	treesRoot := filepath.Join(cacheDir, "trees")
	tmpRoot := filepath.Join(cacheDir, "tmp")
	if err := os.MkdirAll(treesRoot, 0o700); err != nil {
		return "", fmt.Errorf("create external skill cache dir: %w", err)
	}
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return "", fmt.Errorf("create external skill cache tmp dir: %w", err)
	}
	work, err := os.MkdirTemp(tmpRoot, id+"-*")
	if err != nil {
		return "", fmt.Errorf("create external cache staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	staged := filepath.Join(work, "tree")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		return "", fmt.Errorf("create staged tree dir: %w", err)
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		if err := validateEntryPath(rel); err != nil {
			return "", err
		}
		if rel == OwnedMarker || strings.HasPrefix(rel, OwnedMarker+"/") {
			continue
		}
		dst := filepath.Join(staged, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", fmt.Errorf("create parent dir for %q: %w", rel, err)
		}
		perm := fs.FileMode(0o644)
		if execModes[rel] {
			perm = 0o755
		}
		if err := os.WriteFile(dst, files[rel], perm); err != nil {
			return "", fmt.Errorf("write cached file %q: %w", rel, err)
		}
	}

	target := ExternalCacheTreeDir(cacheDir, expectedSHA256)
	if err := os.Rename(staged, target); err != nil {
		// 并发写入同一内容寻址目录时，若目标已完整就绪则直接复用。
		if existing, ok := LookupExternalCache(cacheDir, expectedSHA256); ok {
			return existing, nil
		}
		return "", fmt.Errorf("commit external skill cache %q: %w", target, err)
	}
	return target, nil
}

// ReadDirTree 读取本机目录（如缓存目录）为内存文件树，拒绝 symlink 与特殊文件，跳过 .senv-owned。
func ReadDirTree(dir string, limits FetchLimits) (map[string][]byte, map[string]bool, int, int64, error) {
	files := make(map[string][]byte)
	execModes := make(map[string]bool)
	var (
		entryCount int
		totalBytes int64
	)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == OwnedMarker {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("directory entry %q is a symlink: only regular files and directories are allowed", name)
		}
		if err := validateEntryPath(name); err != nil {
			return err
		}
		entryCount++
		if limits.MaxEntries > 0 && entryCount > limits.MaxEntries {
			return fmt.Errorf("skill directory contains too many entries (%d > %d)", entryCount, limits.MaxEntries)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("directory entry %q has unsupported file type %s", name, d.Type())
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if limits.MaxSingleFileBytes > 0 && fi.Size() > limits.MaxSingleFileBytes {
			return fmt.Errorf("file %q exceeds single-file limit (%d > %d bytes)", name, fi.Size(), limits.MaxSingleFileBytes)
		}
		totalBytes += fi.Size()
		if limits.MaxTotalBytes > 0 && totalBytes > limits.MaxTotalBytes {
			return fmt.Errorf("skill directory exceeds total size limit (%d > %d bytes)", totalBytes, limits.MaxTotalBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[name] = data
		if fi.Mode().Perm()&0o111 != 0 {
			execModes[name] = true
		}
		return nil
	})
	if err != nil {
		return nil, nil, 0, 0, err
	}
	return files, execModes, len(files), totalBytes, nil
}

// VerifyCachedTreeHash 流式重算缓存目录的确定性 SubtreeHash（与 archive.go:SubtreeHash 字节级一致），
// 核验磁盘缓存未被篡改或损坏。
func VerifyCachedTreeHash(dir, expectedSHA256 string) (bool, error) {
	if !isValidCacheSHA256(expectedSHA256) {
		return false, nil
	}
	type fileMeta struct {
		rel  string
		path string
		size int64
		exec bool
	}
	var list []fileMeta
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == OwnedMarker {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("cached entry %q is a symlink", name)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("cached entry %q is not a regular file", name)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		list = append(list, fileMeta{
			rel:  name,
			path: path,
			size: fi.Size(),
			exec: fi.Mode().Perm()&0o111 != 0,
		})
		return nil
	})
	if err != nil {
		return false, err
	}
	if len(list) == 0 {
		return false, nil
	}
	sort.Slice(list, func(i, j int) bool { return list[i].rel < list[j].rel })
	h := sha256.New()
	for _, f := range list {
		mode := "644"
		if f.exec {
			mode = "755"
		}
		_, _ = h.Write([]byte(f.rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(mode))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strconv.FormatInt(f.size, 10)))
		_, _ = h.Write([]byte{0})
		fp, err := os.Open(f.path)
		if err != nil {
			return false, err
		}
		n, cerr := io.Copy(h, fp)
		_ = fp.Close()
		if cerr != nil {
			return false, cerr
		}
		if n != f.size {
			return false, nil
		}
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)) == expectedSHA256, nil
}

// InspectDirEntries 遍历缓存目录生成与 Archive.Entries 兼容的文件清单。
func InspectDirEntries(dir string) ([]Entry, int, int64, error) {
	var (
		entries    []Entry
		fileCount  int
		totalBytes int64
	)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == OwnedMarker {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("cached entry %q is a symlink", name)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			entries = append(entries, Entry{Path: name, Dir: true, Mode: fi.Mode().Perm()})
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fileCount++
		totalBytes += fi.Size()
		entries = append(entries, Entry{Path: name, Dir: false, Size: fi.Size(), Mode: fi.Mode().Perm()})
		return nil
	})
	if err != nil {
		return nil, 0, 0, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, fileCount, totalBytes, nil
}

func validateExternalEntryUpstream(id string, up storage.SkillUpstream) error {
	if !up.IsRoot() {
		return fmt.Errorf("external skill %q requires root mount %q (got %q)", id, storage.SkillUpstreamRootMount, up.Mount)
	}
	if !storage.IsRemoteSkillUpstream(up.Source) {
		return fmt.Errorf("external skill %q upstream %q must be a remote source (github://, skillhub://, or http(s)://)", id, up.Source)
	}
	return nil
}

func isArchiveLimitError(err error) bool {
	return errors.Is(err, ErrArchiveTooLarge) || errors.Is(err, ErrUncompressedArchiveTooLarge)
}
