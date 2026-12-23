package skill

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wii/senv/internal/env"
	"github.com/wii/senv/internal/ref"
	"github.com/wii/senv/internal/storage"
	"github.com/wii/senv/internal/text"
)

const (
	// allowInsecureUpstreamHTTPEnv 显式豁免公网明文 http upstream URL（与 provider 共用约定）。
	allowInsecureUpstreamHTTPEnv = "SENV_ALLOW_INSECURE_HTTP"
	// defaultUpstreamHTTPTimeout 是 HTTP 拉取上游 SKILL.md 的默认超时。
	defaultUpstreamHTTPTimeout = 15 * time.Second
	// maxUpstreamRedirects 是跟随 HTTP 重定向的最大跳数。
	maxUpstreamRedirects = 5
	// maxUpstreamHTTPURLLen 限制运行时 HTTP(S) 目标 URL（SkillHub resolve/downloadUrl 与重定向目标）
	// 的最大字节数（16 KiB），避免 S3/OSS/STS 预签名下载地址撞上索引源地址长度上限，同时防止异常超长 URL。
	maxUpstreamHTTPURLLen = 16 * 1024
)

// ErrUpstreamMissing 表示本地上游路径在本机不存在（例如未克隆仓库的机器）。
var ErrUpstreamMissing = errors.New("skill upstream path does not exist on this machine")

// UpstreamKind 表示上游源的形态。
type UpstreamKind string

const (
	UpstreamKindNone     UpstreamKind = ""
	UpstreamKindPath     UpstreamKind = "path"
	UpstreamKindHTTP     UpstreamKind = "http"
	UpstreamKindSkillHub UpstreamKind = "skillhub"
	UpstreamKindGitHub   UpstreamKind = "github"
)

// UpstreamStatus 表示 check-upstream 对单条上游或整条 skill 的检查结论。
type UpstreamStatus string

const (
	UpstreamUpToDate   UpstreamStatus = "up-to-date"
	UpstreamOutdated   UpstreamStatus = "outdated"
	UpstreamConflict   UpstreamStatus = "conflict"
	UpstreamNoUpstream UpstreamStatus = "no-upstream"
	UpstreamMissing    UpstreamStatus = "missing"
	UpstreamError      UpstreamStatus = "error"
)

// ArchiveDiff 描述两个归档或子树之间的文件差异（路径均为相对 skill 根的正斜杠路径）。
type ArchiveDiff struct {
	Added    []string `json:"added,omitempty"`
	Modified []string `json:"modified,omitempty"`
	Removed  []string `json:"removed,omitempty"`
}

// Empty 报告内容是否完全一致。
func (d ArchiveDiff) Empty() bool {
	return len(d.Added) == 0 && len(d.Modified) == 0 && len(d.Removed) == 0
}

// Summary 返回紧凑的文件变动统计（如 "+1 ~2 -0"）。
func (d ArchiveDiff) Summary() string {
	return fmt.Sprintf("+%d ~%d -%d", len(d.Added), len(d.Modified), len(d.Removed))
}

func mergeArchiveDiffs(diffs ...ArchiveDiff) ArchiveDiff {
	var out ArchiveDiff
	for _, d := range diffs {
		out.Added = append(out.Added, d.Added...)
		out.Modified = append(out.Modified, d.Modified...)
		out.Removed = append(out.Removed, d.Removed...)
	}
	sort.Strings(out.Added)
	sort.Strings(out.Modified)
	sort.Strings(out.Removed)
	return out
}

// FetchOptions 控制上游拉取的运行时覆盖（测试或自定义环境使用）。
type FetchOptions struct {
	HTTPClient *http.Client
	HomeDir    string
	// SecretResolver 解析 {{env:...}} / {{text:...}} 凭据引用；Manager 方法会自动注入默认实现。
	SecretResolver func(refExpr string) (string, error)
	// Cache 为同批次 check-upstream / pull 共享 GitHub commit SHA 与整仓 tarball 缓存（nil 时退化为单次请求）。
	Cache *UpstreamFetchCache
	// GitHubAPIBase 覆写 GitHub REST API 基础地址（默认 https://api.github.com，供测试注入）。
	GitHubAPIBase string
	// CacheDir 覆写 external 指针型 skill 的本机内容寻址缓存根目录（空值回落默认 XDG cache 目录）。
	CacheDir string
}

// CheckOptions 控制 CheckUpstreamWithOptions 的检查行为。
type CheckOptions struct {
	Fetch     FetchOptions
	Upstreams []string // 可选：仅检查指定名称的上游子集
}

// FetchedUpstream 是从上游拉取、打包并通过安全校验的归档。
type FetchedUpstream struct {
	Archive       []byte
	Parsed        *Archive
	Files         map[string][]byte
	ExecModes     map[string]bool
	SHA256        string
	SubtreeSHA256 string
	// Version 是上游声明的版本（优先 SKILL.md frontmatter，次选 SkillHub resolve / HTTP X-Skill-Version）。
	Version string
	// Fingerprint 是上游返回的远端内容指纹（如 SkillHub resolve fingerprint）。
	Fingerprint string
}

// UpstreamItemCheckResult 描述单个 (name, source, mount) 上游的对账结果。
type UpstreamItemCheckResult struct {
	Name                  string         `json:"name"`
	Source                string         `json:"source"`
	Mount                 string         `json:"mount"`
	Auth                  string         `json:"auth,omitempty"`
	Status                UpstreamStatus `json:"status"`
	UpstreamVersion       string         `json:"upstream_version,omitempty"`
	UpstreamFingerprint   string         `json:"upstream_fingerprint,omitempty"`
	CurrentSHA256         string         `json:"current_sha256,omitempty"`
	UpstreamSHA256        string         `json:"upstream_sha256,omitempty"`
	LastSyncedSHA         string         `json:"last_synced_sha256,omitempty"`
	LastSyncedFingerprint string         `json:"last_synced_fingerprint,omitempty"`
	LocalModified         bool           `json:"local_modified,omitempty"`
	Diff                  ArchiveDiff    `json:"diff,omitempty"`
	Error                 string         `json:"error,omitempty"`

	fetchedFiles      map[string][]byte
	fetchedExec       map[string]bool
	fetchedFileCount  int
	fetchedTotalBytes int64
}

// UpstreamCheckResult 描述对一条 skill（含其 0~N 个上游）的汇总对账结果。
type UpstreamCheckResult struct {
	ID                  string                    `json:"id"`
	Group               string                    `json:"group"`
	StorageMode         string                    `json:"storage_mode,omitempty"`
	Upstream            string                    `json:"upstream,omitempty"`
	Status              UpstreamStatus            `json:"status"`
	CurrentVersion      string                    `json:"current_version,omitempty"`
	UpstreamVersion     string                    `json:"upstream_version,omitempty"`
	NextVersion         string                    `json:"next_version,omitempty"`
	CurrentFingerprint  string                    `json:"current_fingerprint,omitempty"`
	UpstreamFingerprint string                    `json:"upstream_fingerprint,omitempty"`
	CurrentSHA256       string                    `json:"current_sha256,omitempty"`
	UpstreamSHA256      string                    `json:"upstream_sha256,omitempty"`
	Diff                ArchiveDiff               `json:"diff,omitempty"`
	Error               string                    `json:"error,omitempty"`
	Upstreams           []UpstreamItemCheckResult `json:"upstreams,omitempty"`
}

// IsExternal 报告该检查结果对应的 skill 是否处于 external 指针模式。
func (r *UpstreamCheckResult) IsExternal() bool {
	return r != nil && r.StorageMode == storage.SkillStorageExternal
}

// ChangeSummary 返回面向人类阅读的变更摘要：
//   - bundled 模式输出文件级统计（如 "+1 ~2 -0"）；
//   - external 模式输出指针与树哈希变更（仅在本机旧缓存命中且有文件差异时追加文件统计，避免误导性 "+0 ~0 -0"）。
func (r *UpstreamCheckResult) ChangeSummary() string {
	if r == nil {
		return ""
	}
	if r.IsExternal() {
		return FormatExternalChangeSummary(r.CurrentFingerprint, r.UpstreamFingerprint, r.CurrentSHA256, r.UpstreamSHA256, r.Diff)
	}
	return r.Diff.Summary()
}

// ChangeSummary 返回单条上游的变更摘要（external 模式优先展示指针与树哈希状态）。
func (u UpstreamItemCheckResult) ChangeSummary(external bool) string {
	if external {
		return FormatExternalChangeSummary(u.LastSyncedFingerprint, u.UpstreamFingerprint, u.CurrentSHA256, u.UpstreamSHA256, u.Diff)
	}
	return u.Diff.Summary()
}

// FormatExternalChangeSummary 格式化 external 指针模式的变更摘要。
// 旧树未命中本机缓存时 diff 为空，此时只展示 pointer 与 tree sha256 状态，绝不输出 "+0 ~0 -0"。
func FormatExternalChangeSummary(prevFP, newFP, prevSHA, newSHA string, diff ArchiveDiff) string {
	var parts []string
	if prevFP != "" || newFP != "" {
		switch {
		case prevFP != "" && newFP != "" && strings.EqualFold(prevFP, newFP):
			parts = append(parts, fmt.Sprintf("pointer: %s (unchanged)", shortDigest(newFP, 7)))
		case prevFP == "":
			parts = append(parts, fmt.Sprintf("pointer: (none) -> %s", shortDigest(newFP, 7)))
		case newFP == "":
			parts = append(parts, fmt.Sprintf("pointer: %s -> (none)", shortDigest(prevFP, 7)))
		default:
			parts = append(parts, fmt.Sprintf("pointer: %s -> %s", shortDigest(prevFP, 7), shortDigest(newFP, 7)))
		}
	}
	switch {
	case prevSHA != "" && newSHA != "":
		if strings.EqualFold(prevSHA, newSHA) {
			parts = append(parts, "tree sha256 unchanged")
		} else {
			parts = append(parts, fmt.Sprintf("tree sha256 changed (%s -> %s)", shortDigest(prevSHA, 7), shortDigest(newSHA, 7)))
		}
	case prevSHA == "" && newSHA != "":
		parts = append(parts, fmt.Sprintf("tree sha256 changed (%s)", shortDigest(newSHA, 7)))
	case prevSHA != "" && newSHA == "":
		parts = append(parts, "tree sha256 unchanged")
	}
	if !diff.Empty() {
		parts = append(parts, diff.Summary())
	}
	if len(parts) == 0 {
		return "external pointer"
	}
	return strings.Join(parts, ", ")
}

func shortDigest(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// HasActionableUpdates 报告在给定的 force 策略下是否存在可拉取更新的上游。
func (r *UpstreamCheckResult) HasActionableUpdates(force bool) bool {
	if r == nil {
		return false
	}
	for _, it := range r.Upstreams {
		if it.Status == UpstreamOutdated || (force && it.Status == UpstreamConflict) {
			return true
		}
	}
	return false
}

// HasConflicts 报告是否存在本地修改冲突的上游。
func (r *UpstreamCheckResult) HasConflicts() bool {
	if r == nil {
		return false
	}
	for _, it := range r.Upstreams {
		if it.Status == UpstreamConflict {
			return true
		}
	}
	return false
}

// PullOptions 控制 PullUpstream 的写入行为。
type PullOptions struct {
	Fetch     FetchOptions
	Upstreams []string // 可选：仅拉取指定名称的上游子集
	Force     bool     // 允许覆盖本地已修改（conflict）的挂载子树
	Version   string   // 可选：显式指定本次 pull 写入的父版本号
	Note      string   // 可选：本次 pull 版本说明
	Prepared  *UpstreamCheckResult
}

// UpstreamPullResult 描述一次上游拉取写入的结果。
type UpstreamPullResult struct {
	ID                  string              `json:"id"`
	Group               string              `json:"group"`
	StorageMode         string              `json:"storage_mode,omitempty"`
	Upstream            string              `json:"upstream,omitempty"`
	Updated             bool                `json:"updated"`
	PreviousVersion     string              `json:"previous_version,omitempty"`
	NewVersion          string              `json:"new_version,omitempty"`
	PreviousFingerprint string              `json:"previous_fingerprint,omitempty"`
	NewFingerprint      string              `json:"new_fingerprint,omitempty"`
	PreviousSHA256      string              `json:"previous_sha256,omitempty"`
	NewSHA256           string              `json:"new_sha256,omitempty"`
	Diff                ArchiveDiff         `json:"diff,omitempty"`
	UpdatedUpstreams    []string            `json:"updated_upstreams,omitempty"`
	SkippedConflicts    []string            `json:"skipped_conflicts,omitempty"`
	SkippedMissing      []string            `json:"skipped_missing,omitempty"`
	Entry               *storage.SkillEntry `json:"-"`
}

// IsExternal 报告该 pull 结果对应的 skill 是否处于 external 指针模式。
func (r *UpstreamPullResult) IsExternal() bool {
	return r != nil && r.StorageMode == storage.SkillStorageExternal
}

// ChangeSummary 返回 pull 结果的变更摘要（external 模式展示指针与树哈希变更，避免 "+0 ~0 -0"）。
func (r *UpstreamPullResult) ChangeSummary() string {
	if r == nil {
		return ""
	}
	if r.IsExternal() {
		return FormatExternalChangeSummary(r.PreviousFingerprint, r.NewFingerprint, r.PreviousSHA256, r.NewSHA256, r.Diff)
	}
	return r.Diff.Summary()
}

// ClassifyUpstream 判断已校验的 upstream 属于本地路径、HTTP(S) URL、SkillHub 还是 GitHub 上游。
func ClassifyUpstream(upstream string) UpstreamKind {
	p := strings.TrimSpace(upstream)
	if p == "" {
		return UpstreamKindNone
	}
	if isSkillHubURI(p) || isSkillHubResolveHTTPURL(p) {
		return UpstreamKindSkillHub
	}
	if isGitHubURI(p) || isGitHubTreeHTTPURL(p) {
		return UpstreamKindGitHub
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return UpstreamKindHTTP
	}
	return UpstreamKindPath
}

var upstreamInternalHostSuffixes = []string{".lan", ".local", ".internal", ".home.arpa"}
var upstreamCGNATPrefix = netip.MustParsePrefix("100.64.0.0/10")

func isInternalUpstreamHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
			addr.IsUnspecified() || upstreamCGNATPrefix.Contains(addr)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	for _, suffix := range upstreamInternalHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func validateUpstreamTransportPolicy(u *url.URL, display string) error {
	switch strings.ToLower(u.Scheme) {
	case "https", "skillhub", "skillhub+https":
		return nil
	case "http", "skillhub+http":
		if isInternalUpstreamHost(u.Hostname()) {
			return nil
		}
		if os.Getenv(allowInsecureUpstreamHTTPEnv) == "1" {
			fmt.Fprintf(os.Stderr, "⚠ skill upstream: %s 使用明文 http (%s=1 豁免)\n", display, allowInsecureUpstreamHTTPEnv)
			return nil
		}
		return fmt.Errorf("skill upstream %q uses plaintext http on a non-internal host; use https or set %s=1", display, allowInsecureUpstreamHTTPEnv)
	default:
		return fmt.Errorf("invalid skill upstream URL %q: unsupported scheme %q", display, u.Scheme)
	}
}

// validateUpstreamHTTPTarget 校验运行时 HTTP(S) 请求目标（SkillHub resolve/downloadUrl 及 HTTP 重定向跳点）：
//   - 与持久化到 skill_index.json 的 MaxSkillUpstreamLen 解耦，允许最长 maxUpstreamHTTPURLLen（16 KiB）
//     以容纳 S3/OSS/STS 预签名下载地址；
//   - 仅允许 http/https scheme，拒绝 userinfo、控制字符及未豁免的公网明文 http。
func validateUpstreamHTTPTarget(raw string) (*url.URL, error) {
	p := strings.Trim(raw, " \t")
	if p == "" {
		return nil, fmt.Errorf("upstream HTTP URL is empty")
	}
	if len(p) > maxUpstreamHTTPURLLen {
		return nil, fmt.Errorf("upstream HTTP URL is %d bytes, exceeds the %d byte limit", len(p), maxUpstreamHTTPURLLen)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return nil, fmt.Errorf("invalid upstream HTTP URL: contains control characters")
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid upstream HTTP URL: must be http(s)://host/path")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("invalid upstream HTTP URL: unsupported scheme %q", u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("invalid upstream HTTP URL: embedded credentials (userinfo) are not allowed")
	}
	display := u.Scheme + "://" + u.Host + u.Path
	if err := validateUpstreamTransportPolicy(u, display); err != nil {
		return nil, err
	}
	return u, nil
}

// ValidateUpstreamAccess 校验上游源的语法与传输安全策略：
//   - https://、skillhub://、skillhub+https:// 始终放行；
//   - http://、skillhub+http:// 仅放行内网/本机地址，公网明文须设 SENV_ALLOW_INSECURE_HTTP=1 豁免（并打 stderr 警告）；
//   - 本地路径遵循 storage.ValidateSkillUpstream 校验。
func ValidateUpstreamAccess(raw string) (string, error) {
	norm, err := storage.ValidateSkillUpstream(raw)
	if err != nil || norm == "" {
		return norm, err
	}
	kind := ClassifyUpstream(norm)
	if kind != UpstreamKindHTTP && kind != UpstreamKindSkillHub {
		return norm, nil
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", fmt.Errorf("invalid skill upstream URL %q: %w", raw, err)
	}
	if err := validateUpstreamTransportPolicy(u, norm); err != nil {
		return "", err
	}
	return norm, nil
}

func expandUpstreamPath(homeDir, raw string) (string, error) {
	if strings.HasPrefix(raw, "~/") {
		home := homeDir
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("resolve home directory for upstream %q: %w", raw, err)
			}
		}
		return filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(raw, "~/"))), nil
	}
	return filepath.FromSlash(raw), nil
}

// FetchUpstream 拉取单根模式上游源并校验 frontmatter name == id（兼容旧调用入口）。
func FetchUpstream(ctx context.Context, upstream, id string, opts FetchOptions) (*FetchedUpstream, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	spec := storage.SkillUpstream{
		Name:   id,
		Source: upstream,
		Mount:  storage.SkillUpstreamRootMount,
	}
	return FetchUpstreamSpec(ctx, id, spec, opts)
}

// FetchUpstreamSpec 拉取单条 (name, source, mount) 上游源：
//   - Mount == "."：强校验 Validate(archive, parentID)（frontmatter name == parentID）；
//   - Mount != "."（reference skill）：执行 Inspect 白名单安全校验并提取文件与可选 version，
//     不强求 frontmatter name 等于父 skill id 或 upstream.Name。
func FetchUpstreamSpec(ctx context.Context, parentID string, spec storage.SkillUpstream, opts FetchOptions) (*FetchedUpstream, error) {
	if err := storage.ValidateSkillID(parentID); err != nil {
		return nil, err
	}
	normSpec, err := storage.NormalizeSkillUpstream(spec)
	if err != nil {
		return nil, err
	}
	normSource, err := ValidateUpstreamAccess(normSpec.Source)
	if err != nil {
		return nil, err
	}

	var (
		archive     []byte
		headerVer   string
		fingerprint string
	)
	switch ClassifyUpstream(normSource) {
	case UpstreamKindPath:
		expanded, err := expandUpstreamPath(opts.HomeDir, normSource)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(expanded); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("%w: %s", ErrUpstreamMissing, expanded)
			}
			return nil, fmt.Errorf("stat upstream %q: %w", expanded, err)
		}
		archive, err = PackPath(expanded)
		if err != nil {
			return nil, fmt.Errorf("pack upstream %q: %w", normSource, err)
		}
	case UpstreamKindHTTP:
		body, ct, hdrVer, err := fetchUpstreamHTTP(ctx, normSource, normSpec, opts)
		if err != nil {
			return nil, err
		}
		headerVer = hdrVer
		archive, err = packDownloadedBytes(body, ct)
		if err != nil {
			return nil, fmt.Errorf("pack upstream %q: %w", normSource, err)
		}
	case UpstreamKindSkillHub:
		resolved, err := resolveSkillHub(ctx, normSource, normSpec, opts)
		if err != nil {
			return nil, err
		}
		archive, headerVer, err = downloadSkillHubArchive(ctx, resolved, normSpec, opts)
		if err != nil {
			return nil, err
		}
		fingerprint = resolved.Fingerprint
	case UpstreamKindGitHub:
		ghRef, err := parseGitHubUpstream(normSource)
		if err != nil {
			return nil, err
		}
		sha, err := resolveGitHubCommitSHA(ctx, ghRef, normSpec, opts)
		if err != nil {
			return nil, err
		}
		archive, err = fetchGitHubArchiveAtSHA(ctx, ghRef, sha, normSpec, opts)
		if err != nil {
			return nil, err
		}
		fingerprint = sha
	default:
		return nil, fmt.Errorf("unsupported upstream %q", spec.Source)
	}

	return finalizeFetchedUpstream(parentID, normSource, normSpec, archive, headerVer, fingerprint)
}

func finalizeFetchedUpstream(parentID, normSource string, normSpec storage.SkillUpstream, archive []byte, headerVer, fingerprint string) (*FetchedUpstream, error) {
	var (
		parsed *Archive
		err    error
	)
	if normSpec.IsRoot() {
		parsed, err = Validate(archive, parentID)
		if err != nil {
			return nil, fmt.Errorf("validate upstream %q: %w", normSource, err)
		}
	} else {
		parsed, err = Inspect(archive)
		if err != nil {
			return nil, fmt.Errorf("validate upstream %q: %w", normSource, err)
		}
	}

	_, files, execModes, err := ReadArchiveFilesWithModes(archive)
	if err != nil {
		return nil, fmt.Errorf("read upstream archive %q: %w", normSource, err)
	}

	ver := ParseVersion(parsed.SkillMD)
	if ver != "" {
		normVer, verr := storage.ValidateSkillVersion(ver)
		if verr != nil {
			if normSpec.IsRoot() {
				return nil, fmt.Errorf("upstream SKILL.md frontmatter version: %w", verr)
			}
			ver = ""
		} else if normSpec.IsRoot() && len(parentID)+1+len(normVer) > storage.MaxSkillStorageKeyLen {
			return nil, fmt.Errorf("upstream version storage key %q exceeds %d bytes", storage.SkillVersionStorageKey(parentID, normVer), storage.MaxSkillStorageKeyLen)
		} else {
			ver = normVer
		}
	}
	if ver == "" && headerVer != "" {
		if normVer, verr := storage.ValidateSkillVersion(headerVer); verr == nil &&
			(!normSpec.IsRoot() || len(parentID)+1+len(normVer) <= storage.MaxSkillStorageKeyLen) {
			ver = normVer
		}
	}

	return &FetchedUpstream{
		Archive:       archive,
		Parsed:        parsed,
		Files:         files,
		ExecModes:     execModes,
		SHA256:        sha256Hex(archive),
		SubtreeSHA256: SubtreeHash(files, execModes),
		Version:       ver,
		Fingerprint:   fingerprint,
	}, nil
}

func fetchUpstreamHTTP(ctx context.Context, rawURL string, spec storage.SkillUpstream, opts FetchOptions) ([]byte, string, string, error) {
	return fetchUpstreamHTTPWithLimit(ctx, rawURL, spec, opts, MaxUncompressedArchiveBytes)
}

func fetchUpstreamHTTPWithLimit(ctx context.Context, rawURL string, spec storage.SkillUpstream, opts FetchOptions, maxBytes int64) ([]byte, string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxBytes <= 0 {
		maxBytes = MaxUncompressedArchiveBytes
	}
	targetURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", "", fmt.Errorf("parse upstream URL %q: %w", rawURL, err)
	}
	authHdr, authVal, err := resolveUpstreamAuth(spec, opts)
	if err != nil {
		return nil, "", "", err
	}

	client := newUpstreamHTTPClient(opts.HTTPClient, targetURL, authHdr)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", "", fmt.Errorf("build upstream request: %w", err)
	}
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9, application/zip;q=0.8, application/octet-stream;q=0.5, */*;q=0.1")
	if authHdr != "" {
		req.Header.Set(authHdr, authVal)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "", fmt.Errorf("fetch upstream %q: %w", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", "", fmt.Errorf("fetch upstream %q: HTTP %d %s", rawURL, resp.StatusCode, resp.Status)
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return nil, "", "", fmt.Errorf("fetch upstream %q: unexpected Content-Type %q (expected Markdown/text or zip archive)", rawURL, resp.Header.Get("Content-Type"))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", "", fmt.Errorf("read upstream %q: %w", rawURL, err)
	}
	if int64(len(body)) > maxBytes {
		return nil, "", "", errLimitExceeded(maxBytes, int64(len(body)), "")
	}
	return body, ct, strings.TrimSpace(resp.Header.Get("X-Skill-Version")), nil
}

// FetchExternalTree 从远端单根上游拉取原始文件树（使用 ExternalFetchLimits，不经 ustar tar.gz 打包），
// 执行路径/symlink/SKILL.md frontmatter name==id 安全校验并返回计算好的 SubtreeSHA256 与远端指纹。
func FetchExternalTree(ctx context.Context, id string, spec storage.SkillUpstream, opts FetchOptions) (*FetchedTree, error) {
	return fetchExternalTree(ctx, id, spec, opts, false)
}

// FetchExternalTreePinned 按 spec 中已锁定的指纹/版本拉取远端文件树并强校验内容 SubtreeSHA256 一致（fail-closed）：
//   - GitHub：直接按 LastSyncedFingerprint（40 位 commit SHA）拉取，跳过 /commits/<ref> 查询；
//   - SkillHub：按 LastSyncedVersion 重新 resolve 并校验 Fingerprint 与 SubtreeSHA256；
//   - HTTP(S)：拉取并校验 SubtreeSHA256（若上游已原地变化则 fail-closed 报错）。
func FetchExternalTreePinned(ctx context.Context, id string, spec storage.SkillUpstream, opts FetchOptions) (*FetchedTree, error) {
	return fetchExternalTree(ctx, id, spec, opts, true)
}

func fetchExternalTree(ctx context.Context, id string, spec storage.SkillUpstream, opts FetchOptions, pinned bool) (*FetchedTree, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	normSpec, err := storage.NormalizeSkillUpstream(spec)
	if err != nil {
		return nil, err
	}
	if err := validateExternalEntryUpstream(id, normSpec); err != nil {
		return nil, err
	}
	normSource, err := ValidateUpstreamAccess(normSpec.Source)
	if err != nil {
		return nil, err
	}
	if pinned && normSpec.LastSyncedSHA256 == "" {
		return nil, fmt.Errorf("external skill %q is missing pinned last_synced_sha256", id)
	}

	var (
		files       map[string][]byte
		execModes   map[string]bool
		headerVer   string
		fingerprint string
	)
	switch ClassifyUpstream(normSource) {
	case UpstreamKindGitHub:
		ghRef, err := parseGitHubUpstream(normSource)
		if err != nil {
			return nil, err
		}
		var sha string
		if pinned {
			sha = strings.ToLower(strings.TrimSpace(normSpec.LastSyncedFingerprint))
			if !validGitHubSHARE.MatchString(sha) {
				return nil, fmt.Errorf("external GitHub skill %q has invalid pinned commit SHA %q", id, normSpec.LastSyncedFingerprint)
			}
		} else {
			sha, err = resolveGitHubCommitSHA(ctx, ghRef, normSpec, opts)
			if err != nil {
				return nil, err
			}
		}
		files, execModes, err = fetchGitHubFilesAtSHA(ctx, ghRef, sha, normSpec, opts, ExternalFetchLimits)
		if err != nil {
			return nil, err
		}
		fingerprint = sha
	case UpstreamKindSkillHub:
		resolveSource := normSource
		if pinned && normSpec.LastSyncedVersion != "" {
			resolveSource = withSkillHubPinnedVersion(normSource, normSpec.LastSyncedVersion)
		}
		resolved, err := resolveSkillHub(ctx, resolveSource, normSpec, opts)
		if err != nil {
			return nil, err
		}
		if pinned && normSpec.LastSyncedFingerprint != "" && resolved.Fingerprint != "" && resolved.Fingerprint != normSpec.LastSyncedFingerprint {
			return nil, fmt.Errorf("external SkillHub skill %q fingerprint mismatch (got %q, pinned %q); run 'senv skill pull %s' to review and update the pin",
				id, resolved.Fingerprint, normSpec.LastSyncedFingerprint, id)
		}
		files, execModes, headerVer, err = downloadSkillHubFilesWithLimits(ctx, resolved, normSpec, opts, ExternalFetchLimits)
		if err != nil {
			return nil, err
		}
		fingerprint = resolved.Fingerprint
	case UpstreamKindHTTP:
		body, ct, hdrVer, err := fetchUpstreamHTTPWithLimit(ctx, normSource, normSpec, opts, MaxExternalSkillBytes)
		if err != nil {
			return nil, err
		}
		headerVer = hdrVer
		files, execModes, err = extractDownloadedFilesWithLimits(body, ct, ExternalFetchLimits)
		if err != nil {
			return nil, fmt.Errorf("unpack upstream %q: %w", normSource, err)
		}
	default:
		return nil, fmt.Errorf("external skill %q upstream %q must be a remote source (github://, skillhub://, or http(s)://)", id, spec.Source)
	}

	fileCount, totalBytes, skillMD, err := ValidateFetchedTree(id, files, execModes, true)
	if err != nil {
		return nil, fmt.Errorf("validate upstream %q: %w", normSource, err)
	}

	subtreeSHA := SubtreeHash(files, execModes)
	if pinned && subtreeSHA != normSpec.LastSyncedSHA256 {
		return nil, fmt.Errorf("external skill %q content digest mismatch (got %s, pinned %s); upstream content changed — run 'senv skill pull %s' to update the pin",
			id, subtreeSHA, normSpec.LastSyncedSHA256, id)
	}

	ver := ParseVersion(skillMD)
	if ver != "" {
		if normVer, verr := storage.ValidateSkillVersion(ver); verr == nil {
			ver = normVer
		} else {
			ver = ""
		}
	}
	if ver == "" && headerVer != "" {
		if normVer, verr := storage.ValidateSkillVersion(headerVer); verr == nil {
			ver = normVer
		}
	}

	return &FetchedTree{
		Files:         files,
		ExecModes:     execModes,
		SubtreeSHA256: subtreeSHA,
		Version:       ver,
		Fingerprint:   fingerprint,
		FileCount:     fileCount,
		TotalBytes:    totalBytes,
	}, nil
}

type skillVaultRefGetter struct {
	env  *env.Manager
	text *text.Manager
}

func (g skillVaultRefGetter) GetEnvValue(group, key string) (string, error) {
	return g.env.Get(group, key)
}

func (g skillVaultRefGetter) GetTextValue(group, key string) (string, error) {
	return g.text.Get(group, key)
}

func (m *Manager) withDefaultFetchOptions(opts FetchOptions) FetchOptions {
	if opts.SecretResolver != nil || m == nil || m.storage == nil {
		return opts
	}
	opts.SecretResolver = func(refExpr string) (string, error) {
		key, err := m.cryptoKey()
		if err != nil {
			return "", fmt.Errorf("unlock vault for upstream auth: %w", err)
		}
		getter := skillVaultRefGetter{
			env:  env.NewManagerWithKey(m.storage, key),
			text: text.NewManagerWithKey(m.storage, key),
		}
		return ref.Resolve(refExpr, getter, ref.ResolveOptions{
			Loose:        false,
			CurrentGroup: storage.SkillDefaultGroup,
		})
	}
	return opts
}

// DiffArchives 比较两个归档的内容与文件可执行位差异。
// 透明兼容存量未压缩 tar 与新版 tar.gz，避免仅因压缩格式不同产生假阳性漂移。
func DiffArchives(currentArchive, upstreamArchive []byte) (bool, ArchiveDiff, error) {
	if isGzipArchive(currentArchive) && isGzipArchive(upstreamArchive) &&
		sha256Hex(currentArchive) == sha256Hex(upstreamArchive) {
		return false, ArchiveDiff{}, nil
	}
	_, curFiles, curExec, err := ReadArchiveFilesWithModes(currentArchive)
	if err != nil {
		return false, ArchiveDiff{}, fmt.Errorf("read current archive: %w", err)
	}
	_, upFiles, upExec, err := ReadArchiveFilesWithModes(upstreamArchive)
	if err != nil {
		return false, ArchiveDiff{}, fmt.Errorf("read upstream archive: %w", err)
	}
	changed, diff := DiffFileMaps(curFiles, upFiles, curExec, upExec, "")
	return changed, diff, nil
}

// resolvePullVersion 计算 pull 写入时使用的版本号，保证绝不静默覆盖既有历史快照：
//  1. 显式 --version 优先（若已存在则报错，避免误覆历史快照）；
//  2. 单根模式下，上游声明版本尚不存在于历史快照时直接采用，已存在则顺延为 <ver>-2 / <ver>-3...；
//  3. Reference 模式或上游未声明版本时采用 nextAutoVersion（v1 -> v2 -> ...）。
func resolvePullVersion(existing storage.SkillEntry, upstreamVer, explicitVer string) (string, error) {
	if explicitVer != "" {
		ver, err := storage.ValidateSkillVersion(explicitVer)
		if err != nil {
			return "", err
		}
		if len(existing.ID)+1+len(ver) > storage.MaxSkillStorageKeyLen {
			return "", fmt.Errorf("skill version storage key %q exceeds %d bytes", storage.SkillVersionStorageKey(existing.ID, ver), storage.MaxSkillStorageKeyLen)
		}
		if _, dup := existing.FindVersion(ver); dup {
			return "", fmt.Errorf("version %q already exists for skill %q; pick a new --version or omit it for auto-versioning", ver, existing.ID)
		}
		return ver, nil
	}
	if existing.IsRootUpstream() && upstreamVer != "" {
		if _, dup := existing.FindVersion(upstreamVer); !dup {
			return upstreamVer, nil
		}
		for n := 2; ; n++ {
			cand := upstreamVer + "-" + strconv.Itoa(n)
			if len(cand) > storage.MaxSkillVersionLen || len(existing.ID)+1+len(cand) > storage.MaxSkillStorageKeyLen {
				break
			}
			if _, dup := existing.FindVersion(cand); !dup {
				return cand, nil
			}
		}
	}
	return nextAutoVersion(existing.Versions, existing.CurrentVersion), nil
}

func filterSkillUpstreams(all []storage.SkillUpstream, names []string) ([]storage.SkillUpstream, error) {
	if len(names) == 0 {
		return all, nil
	}
	byName := make(map[string]storage.SkillUpstream, len(all))
	for _, u := range all {
		byName[u.Name] = u
	}
	seen := make(map[string]bool, len(names))
	out := make([]storage.SkillUpstream, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		u, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("upstream %q not found", name)
		}
		seen[name] = true
		out = append(out, u)
	}
	return out, nil
}

func aggregateUpstreamStatus(items []UpstreamItemCheckResult) (UpstreamStatus, string) {
	if len(items) == 0 {
		return UpstreamNoUpstream, ""
	}
	var hasErr, hasConflict, hasOutdated, hasMissing bool
	var firstErr, firstMissing string
	for _, it := range items {
		switch it.Status {
		case UpstreamError:
			hasErr = true
			if firstErr == "" {
				firstErr = fmt.Sprintf("%s: %s", it.Name, it.Error)
			}
		case UpstreamConflict:
			hasConflict = true
		case UpstreamOutdated:
			hasOutdated = true
		case UpstreamMissing:
			hasMissing = true
			if firstMissing == "" {
				firstMissing = fmt.Sprintf("%s: %s", it.Name, it.Error)
			}
		}
	}
	switch {
	case hasErr:
		return UpstreamError, firstErr
	case hasConflict:
		return UpstreamConflict, ""
	case hasOutdated:
		return UpstreamOutdated, ""
	case hasMissing:
		return UpstreamMissing, firstMissing
	default:
		return UpstreamUpToDate, ""
	}
}

// CheckUpstream 只读检查单条 skill 全部绑定上游与当前 vault 活跃版的差异。
func (m *Manager) CheckUpstream(ctx context.Context, id string, opts FetchOptions) (*UpstreamCheckResult, error) {
	return m.CheckUpstreamWithOptions(ctx, id, CheckOptions{Fetch: opts})
}

// CheckUpstreamWithOptions 只读检查单条 skill 的全部或指定上游与当前 vault 活跃版（或 external 锁定指纹）的差异。
func (m *Manager) CheckUpstreamWithOptions(ctx context.Context, id string, opts CheckOptions) (*UpstreamCheckResult, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	entry, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	if entry.IsExternal() {
		return m.checkExternalUpstream(ctx, entry, opts)
	}
	_, currentArchive, curVer, err := m.ArchiveVersion(id, "")
	if err != nil {
		return nil, err
	}
	allUpstreams := entry.EffectiveUpstreams()
	res := &UpstreamCheckResult{
		ID:             entry.ID,
		Group:          entry.NormalizedGroup(),
		StorageMode:    entry.NormalizedStorageMode(),
		CurrentVersion: curVer,
		CurrentSHA256:  sha256Hex(currentArchive),
	}
	if len(allUpstreams) == 0 {
		if len(opts.Upstreams) > 0 {
			return nil, fmt.Errorf("skill %q has no upstreams configured", id)
		}
		res.Status = UpstreamNoUpstream
		return res, nil
	}
	selected, err := filterSkillUpstreams(allUpstreams, opts.Upstreams)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", id, err)
	}
	if len(selected) == 1 {
		res.Upstream = selected[0].Source
	}

	fetchOpts := m.withDefaultFetchOptions(opts.Fetch)
	items := make([]UpstreamItemCheckResult, 0, len(selected))
	var combinedDiffs []ArchiveDiff
	for _, spec := range selected {
		item := UpstreamItemCheckResult{
			Name:                  spec.Name,
			Source:                spec.Source,
			Mount:                 spec.Mount,
			Auth:                  spec.Auth,
			LastSyncedSHA:         spec.LastSyncedSHA256,
			LastSyncedFingerprint: spec.LastSyncedFingerprint,
		}
		curSub, curExec, subErr := ExtractSubtree(currentArchive, spec.Mount)
		if subErr != nil {
			item.Status = UpstreamError
			item.Error = subErr.Error()
			items = append(items, item)
			continue
		}
		curHash := SubtreeHash(curSub, curExec)
		item.CurrentSHA256 = curHash

		var (
			fetched  *FetchedUpstream
			fetchErr error
		)
		switch ClassifyUpstream(spec.Source) {
		case UpstreamKindSkillHub:
			normSpec, normErr := storage.NormalizeSkillUpstream(spec)
			if normErr != nil {
				fetchErr = normErr
			} else if normSource, accErr := ValidateUpstreamAccess(normSpec.Source); accErr != nil {
				fetchErr = accErr
			} else if resolved, resErr := resolveSkillHub(ctx, normSource, normSpec, fetchOpts); resErr != nil {
				fetchErr = resErr
			} else if resolved.Fingerprint != "" && spec.LastSyncedFingerprint != "" &&
				resolved.Fingerprint == spec.LastSyncedFingerprint &&
				spec.LastSyncedSHA256 != "" && curHash == spec.LastSyncedSHA256 {
				// 远端 fingerprint 与本地挂载子树均未变化：跳过 zip 下载直接判 up-to-date。
				item.Status = UpstreamUpToDate
				item.UpstreamVersion = resolved.Version
				item.UpstreamFingerprint = resolved.Fingerprint
				item.UpstreamSHA256 = curHash
				items = append(items, item)
				continue
			} else {
				archiveBytes, hdrVer, dlErr := downloadSkillHubArchive(ctx, resolved, normSpec, fetchOpts)
				if dlErr != nil {
					fetchErr = dlErr
				} else {
					fetched, fetchErr = finalizeFetchedUpstream(entry.ID, normSource, normSpec, archiveBytes, hdrVer, resolved.Fingerprint)
				}
			}
		case UpstreamKindGitHub:
			normSpec, normErr := storage.NormalizeSkillUpstream(spec)
			if normErr != nil {
				fetchErr = normErr
			} else if normSource, accErr := ValidateUpstreamAccess(normSpec.Source); accErr != nil {
				fetchErr = accErr
			} else if ghRef, parseErr := parseGitHubUpstream(normSource); parseErr != nil {
				fetchErr = parseErr
			} else if remoteSHA, shaErr := resolveGitHubCommitSHA(ctx, ghRef, normSpec, fetchOpts); shaErr != nil {
				fetchErr = shaErr
			} else if remoteSHA != "" && spec.LastSyncedFingerprint != "" &&
				remoteSHA == spec.LastSyncedFingerprint &&
				spec.LastSyncedSHA256 != "" && curHash == spec.LastSyncedSHA256 {
				// 远端 commit SHA 与本地挂载子树均未变化：跳过 tarball 下载直接判 up-to-date。
				item.Status = UpstreamUpToDate
				item.UpstreamVersion = spec.LastSyncedVersion
				item.UpstreamFingerprint = remoteSHA
				item.UpstreamSHA256 = curHash
				items = append(items, item)
				continue
			} else {
				archiveBytes, dlErr := fetchGitHubArchiveAtSHA(ctx, ghRef, remoteSHA, normSpec, fetchOpts)
				if dlErr != nil {
					fetchErr = dlErr
				} else {
					fetched, fetchErr = finalizeFetchedUpstream(entry.ID, normSource, normSpec, archiveBytes, "", remoteSHA)
				}
			}
		default:
			fetched, fetchErr = FetchUpstreamSpec(ctx, entry.ID, spec, fetchOpts)
		}
		if fetchErr != nil {
			if errors.Is(fetchErr, ErrUpstreamMissing) {
				item.Status = UpstreamMissing
			} else {
				item.Status = UpstreamError
			}
			item.Error = fetchErr.Error()
			items = append(items, item)
			continue
		}
		item.UpstreamVersion = fetched.Version
		item.UpstreamFingerprint = fetched.Fingerprint
		item.UpstreamSHA256 = fetched.SubtreeSHA256
		item.fetchedFiles = fetched.Files
		item.fetchedExec = fetched.ExecModes

		changed, diff := DiffFileMaps(curSub, fetched.Files, curExec, fetched.ExecModes, spec.Mount)
		item.Diff = diff
		if !changed {
			item.Status = UpstreamUpToDate
		} else if !spec.IsRoot() && spec.LastSyncedSHA256 != "" && curHash != "" && curHash != spec.LastSyncedSHA256 {
			item.Status = UpstreamConflict
			item.LocalModified = true
			combinedDiffs = append(combinedDiffs, diff)
		} else {
			item.Status = UpstreamOutdated
			combinedDiffs = append(combinedDiffs, diff)
		}
		items = append(items, item)
	}

	res.Upstreams = items
	res.Diff = mergeArchiveDiffs(combinedDiffs...)
	res.Status, res.Error = aggregateUpstreamStatus(items)

	if len(items) == 1 {
		res.UpstreamVersion = items[0].UpstreamVersion
		res.UpstreamSHA256 = items[0].UpstreamSHA256
	}
	if res.HasActionableUpdates(true) {
		rootVer := ""
		if entry.IsRootUpstream() && len(items) == 1 {
			rootVer = items[0].UpstreamVersion
		}
		nextVer, verErr := resolvePullVersion(*entry, rootVer, "")
		if verErr != nil {
			res.Status = UpstreamError
			res.Error = verErr.Error()
			return res, nil
		}
		res.NextVersion = nextVer
	}
	return res, nil
}

func preparedMatchesPullOptions(prepared *UpstreamCheckResult, id string, filter []string) bool {
	if prepared == nil || prepared.ID != id || len(prepared.Upstreams) == 0 {
		return false
	}
	if len(filter) > 0 {
		want := make(map[string]bool, len(filter))
		for _, f := range filter {
			want[strings.TrimSpace(f)] = true
		}
		if len(prepared.Upstreams) != len(want) {
			return false
		}
		for _, it := range prepared.Upstreams {
			if !want[it.Name] {
				return false
			}
		}
	}
	for _, it := range prepared.Upstreams {
		if (it.Status == UpstreamOutdated || it.Status == UpstreamConflict) && len(it.fetchedFiles) == 0 {
			return false
		}
	}
	return true
}

// PullUpstream 从 skill 绑定的全部或指定上游拉取最新内容，合并到单个新版本快照并写入 vault：
//   - Reference 模式仅替换各自挂载子树，保留父根 SKILL.md、自有脚本与其他子树；
//   - 挂载子树若在本地被手工修改（conflict），默认跳过并报告，显式 Force=true 才覆盖；
//   - 缺失的本地上游单条跳过，不阻断同 skill 下其他可用上游；
//   - 完整保留原分组、描述、安装策略、extra_info 与全部历史版本快照。
func (m *Manager) PullUpstream(ctx context.Context, id string, opts PullOptions) (*UpstreamPullResult, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	note, err := storage.ValidateSkillVersionNote(opts.Note)
	if err != nil {
		return nil, err
	}

	check := opts.Prepared
	if !preparedMatchesPullOptions(check, id, opts.Upstreams) {
		check, err = m.CheckUpstreamWithOptions(ctx, id, CheckOptions{
			Fetch:     opts.Fetch,
			Upstreams: opts.Upstreams,
		})
		if err != nil {
			return nil, err
		}
	}

	if check.Status == UpstreamNoUpstream {
		return nil, fmt.Errorf("skill %q has no upstreams configured (use 'senv skill upstream add %s <name> <source>')", id, id)
	}

	var (
		actionable       []UpstreamItemCheckResult
		skippedConflicts []string
		skippedMissing   []string
		errMsgs          []string
	)
	for _, it := range check.Upstreams {
		switch it.Status {
		case UpstreamOutdated:
			actionable = append(actionable, it)
		case UpstreamConflict:
			if opts.Force {
				actionable = append(actionable, it)
			} else {
				skippedConflicts = append(skippedConflicts, it.Name)
			}
		case UpstreamMissing:
			skippedMissing = append(skippedMissing, it.Name)
		case UpstreamError:
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %s", it.Name, it.Error))
		}
	}
	if len(errMsgs) > 0 {
		return nil, fmt.Errorf("skill %q upstream error: %s", id, strings.Join(errMsgs, "; "))
	}
	if len(actionable) == 0 {
		if len(skippedConflicts) > 0 {
			return nil, fmt.Errorf("skill %q has local modifications in mounted upstream(s) [%s]; inspect diff or re-run with --force to overwrite",
				id, strings.Join(skippedConflicts, ", "))
		}
		if len(skippedMissing) > 0 && len(skippedMissing) == len(check.Upstreams) {
			return nil, fmt.Errorf("skill %q upstream not found: %s", id, check.Error)
		}
		return &UpstreamPullResult{
			ID:               check.ID,
			Group:            check.Group,
			Upstream:         check.Upstream,
			Updated:          false,
			PreviousVersion:  check.CurrentVersion,
			NewVersion:       check.CurrentVersion,
			SkippedConflicts: skippedConflicts,
			SkippedMissing:   skippedMissing,
		}, nil
	}

	var pullRes *UpstreamPullResult
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		existing, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		if existing.IsExternal() {
			res, perr := locked.pullExternalLocked(index, existing, check, actionable, opts)
			if perr != nil {
				return perr
			}
			pullRes = res
			return nil
		}
		updatedUpstreams := existing.EffectiveUpstreams()
		if len(updatedUpstreams) == 0 {
			return fmt.Errorf("skill %q has no upstreams configured", id)
		}
		curArchive, err := locked.storage.LoadSkillWithKey(existing.NormalizedGroup(), id, key)
		if err != nil {
			return fmt.Errorf("load current archive: %w", err)
		}

		idxByName := make(map[string]int, len(updatedUpstreams))
		for i, u := range updatedUpstreams {
			idxByName[u.Name] = i
		}

		mergedArchive := curArchive
		var (
			appliedNames []string
			noteLabels   []string
			rootUpVer    string
			reConflicts  []string
		)
		for _, item := range actionable {
			idx, exists := idxByName[item.Name]
			if !exists {
				continue
			}
			spec := updatedUpstreams[idx]
			curSub, curExec, err := ExtractSubtree(mergedArchive, spec.Mount)
			if err != nil {
				return err
			}
			curHash := SubtreeHash(curSub, curExec)
			if curHash == item.UpstreamSHA256 {
				continue
			}
			if !opts.Force && !spec.IsRoot() && spec.LastSyncedSHA256 != "" && curHash != "" && curHash != spec.LastSyncedSHA256 {
				reConflicts = append(reConflicts, spec.Name)
				continue
			}
			mergedArchive, err = ReplaceSubtree(mergedArchive, spec.Mount, item.fetchedFiles, item.fetchedExec)
			if err != nil {
				return fmt.Errorf("merge upstream %q at %q: %w", spec.Name, spec.Mount, err)
			}
			updatedUpstreams[idx].LastSyncedSHA256 = item.UpstreamSHA256
			updatedUpstreams[idx].LastSyncedVersion = item.UpstreamVersion
			updatedUpstreams[idx].LastSyncedFingerprint = item.UpstreamFingerprint
			appliedNames = append(appliedNames, spec.Name)
			if item.UpstreamVersion != "" {
				noteLabels = append(noteLabels, spec.Name+"@"+item.UpstreamVersion)
			} else {
				noteLabels = append(noteLabels, spec.Name)
			}
			if spec.IsRoot() {
				rootUpVer = item.UpstreamVersion
			}
		}

		allConflicts := append(append([]string(nil), skippedConflicts...), reConflicts...)
		if len(appliedNames) == 0 {
			if len(allConflicts) > 0 {
				return fmt.Errorf("skill %q has local modifications in mounted upstream(s) [%s]; inspect diff or re-run with --force to overwrite",
					id, strings.Join(allConflicts, ", "))
			}
			pullRes = &UpstreamPullResult{
				ID:               existing.ID,
				Group:            existing.NormalizedGroup(),
				Upstream:         check.Upstream,
				Updated:          false,
				PreviousVersion:  existing.CurrentVersion,
				NewVersion:       existing.CurrentVersion,
				SkippedConflicts: allConflicts,
				SkippedMissing:   skippedMissing,
				Entry:            &existing,
			}
			return nil
		}

		if _, err := Validate(mergedArchive, id); err != nil {
			return fmt.Errorf("merged archive validation failed: %w", err)
		}
		changed, totalDiff, err := DiffArchives(curArchive, mergedArchive)
		if err != nil {
			return err
		}
		if !changed {
			pullRes = &UpstreamPullResult{
				ID:               existing.ID,
				Group:            existing.NormalizedGroup(),
				StorageMode:      existing.NormalizedStorageMode(),
				Upstream:         check.Upstream,
				Updated:          false,
				PreviousVersion:  existing.CurrentVersion,
				NewVersion:       existing.CurrentVersion,
				SkippedConflicts: allConflicts,
				SkippedMissing:   skippedMissing,
				Entry:            &existing,
			}
			return nil
		}

		targetVer, err := resolvePullVersion(existing, rootUpVer, opts.Version)
		if err != nil {
			return err
		}
		finalNote := note
		if finalNote == "" {
			if existing.IsRootUpstream() {
				finalNote = "pulled from upstream"
			} else {
				finalNote = "pulled upstreams: " + strings.Join(noteLabels, ", ")
			}
		}

		entry, err := locked.addLocked(AddOptions{
			ID:           id,
			Version:      targetVer,
			Note:         finalNote,
			Force:        true,
			Upstreams:    updatedUpstreams,
			UpstreamsSet: true,
		}, mergedArchive, rootUpVer)
		if err != nil {
			return err
		}
		singleSrc := ""
		if len(entry.Upstreams) == 1 {
			singleSrc = entry.Upstreams[0].Source
		}
		pullRes = &UpstreamPullResult{
			ID:               entry.ID,
			Group:            entry.NormalizedGroup(),
			StorageMode:      entry.NormalizedStorageMode(),
			Upstream:         singleSrc,
			Updated:          true,
			PreviousVersion:  existing.CurrentVersion,
			NewVersion:       entry.CurrentVersion,
			Diff:             totalDiff,
			UpdatedUpstreams: appliedNames,
			SkippedConflicts: allConflicts,
			SkippedMissing:   skippedMissing,
			Entry:            entry,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return pullRes, nil
}

func (m *Manager) checkExternalUpstream(ctx context.Context, entry *storage.SkillEntry, opts CheckOptions) (*UpstreamCheckResult, error) {
	spec, ok := entry.ExternalUpstream()
	if !ok {
		return nil, fmt.Errorf("external skill %q is missing its root upstream", entry.ID)
	}
	if len(opts.Upstreams) > 0 {
		if _, err := filterSkillUpstreams([]storage.SkillUpstream{spec}, opts.Upstreams); err != nil {
			return nil, fmt.Errorf("skill %q: %w", entry.ID, err)
		}
	}
	curVer := spec.LastSyncedVersion
	if curVer == "" && len(spec.LastSyncedFingerprint) >= 7 {
		curVer = spec.LastSyncedFingerprint[:7]
	}
	res := &UpstreamCheckResult{
		ID:                 entry.ID,
		Group:              entry.NormalizedGroup(),
		StorageMode:        entry.NormalizedStorageMode(),
		Upstream:           spec.Source,
		CurrentVersion:     curVer,
		CurrentFingerprint: spec.LastSyncedFingerprint,
		CurrentSHA256:      spec.LastSyncedSHA256,
	}
	item := UpstreamItemCheckResult{
		Name:                  spec.Name,
		Source:                spec.Source,
		Mount:                 spec.Mount,
		Auth:                  spec.Auth,
		CurrentSHA256:         spec.LastSyncedSHA256,
		LastSyncedSHA:         spec.LastSyncedSHA256,
		LastSyncedFingerprint: spec.LastSyncedFingerprint,
	}

	fetchOpts := m.withDefaultFetchOptions(opts.Fetch)
	var (
		tree     *FetchedTree
		fetchErr error
	)
	switch ClassifyUpstream(spec.Source) {
	case UpstreamKindGitHub:
		normSpec, normErr := storage.NormalizeSkillUpstream(spec)
		if normErr != nil {
			fetchErr = normErr
		} else if normSource, accErr := ValidateUpstreamAccess(normSpec.Source); accErr != nil {
			fetchErr = accErr
		} else if ghRef, parseErr := parseGitHubUpstream(normSource); parseErr != nil {
			fetchErr = parseErr
		} else if remoteSHA, shaErr := resolveGitHubCommitSHA(ctx, ghRef, normSpec, fetchOpts); shaErr != nil {
			fetchErr = shaErr
		} else if remoteSHA != "" && spec.LastSyncedFingerprint != "" && strings.EqualFold(remoteSHA, spec.LastSyncedFingerprint) {
			item.Status = UpstreamUpToDate
			item.UpstreamVersion = spec.LastSyncedVersion
			item.UpstreamFingerprint = remoteSHA
			item.UpstreamSHA256 = spec.LastSyncedSHA256
			res.Upstreams = []UpstreamItemCheckResult{item}
			res.Status = UpstreamUpToDate
			res.UpstreamVersion = item.UpstreamVersion
			res.UpstreamFingerprint = item.UpstreamFingerprint
			res.UpstreamSHA256 = item.UpstreamSHA256
			return res, nil
		} else {
			files, execModes, dlErr := fetchGitHubFilesAtSHA(ctx, ghRef, remoteSHA, normSpec, fetchOpts, ExternalFetchLimits)
			if dlErr != nil {
				fetchErr = dlErr
			} else {
				fc, tb, skillMD, valErr := ValidateFetchedTree(entry.ID, files, execModes, true)
				if valErr != nil {
					fetchErr = fmt.Errorf("validate upstream %q: %w", normSource, valErr)
				} else {
					ver := ParseVersion(skillMD)
					if ver != "" {
						if nv, verr := storage.ValidateSkillVersion(ver); verr == nil {
							ver = nv
						} else {
							ver = ""
						}
					}
					tree = &FetchedTree{
						Files:         files,
						ExecModes:     execModes,
						SubtreeSHA256: SubtreeHash(files, execModes),
						Version:       ver,
						Fingerprint:   remoteSHA,
						FileCount:     fc,
						TotalBytes:    tb,
					}
				}
			}
		}
	case UpstreamKindSkillHub:
		normSpec, normErr := storage.NormalizeSkillUpstream(spec)
		if normErr != nil {
			fetchErr = normErr
		} else if normSource, accErr := ValidateUpstreamAccess(normSpec.Source); accErr != nil {
			fetchErr = accErr
		} else if resolved, resErr := resolveSkillHub(ctx, normSource, normSpec, fetchOpts); resErr != nil {
			fetchErr = resErr
		} else if resolved.Fingerprint != "" && spec.LastSyncedFingerprint != "" && resolved.Fingerprint == spec.LastSyncedFingerprint {
			item.Status = UpstreamUpToDate
			item.UpstreamVersion = resolved.Version
			item.UpstreamFingerprint = resolved.Fingerprint
			item.UpstreamSHA256 = spec.LastSyncedSHA256
			res.Upstreams = []UpstreamItemCheckResult{item}
			res.Status = UpstreamUpToDate
			res.UpstreamVersion = item.UpstreamVersion
			res.UpstreamFingerprint = item.UpstreamFingerprint
			res.UpstreamSHA256 = item.UpstreamSHA256
			return res, nil
		} else {
			files, execModes, hdrVer, dlErr := downloadSkillHubFilesWithLimits(ctx, resolved, normSpec, fetchOpts, ExternalFetchLimits)
			if dlErr != nil {
				fetchErr = dlErr
			} else {
				fc, tb, skillMD, valErr := ValidateFetchedTree(entry.ID, files, execModes, true)
				if valErr != nil {
					fetchErr = fmt.Errorf("validate upstream %q: %w", normSource, valErr)
				} else {
					ver := ParseVersion(skillMD)
					if ver != "" {
						if nv, verr := storage.ValidateSkillVersion(ver); verr == nil {
							ver = nv
						} else {
							ver = ""
						}
					}
					if ver == "" && hdrVer != "" {
						if nv, verr := storage.ValidateSkillVersion(hdrVer); verr == nil {
							ver = nv
						}
					}
					tree = &FetchedTree{
						Files:         files,
						ExecModes:     execModes,
						SubtreeSHA256: SubtreeHash(files, execModes),
						Version:       ver,
						Fingerprint:   resolved.Fingerprint,
						FileCount:     fc,
						TotalBytes:    tb,
					}
				}
			}
		}
	default:
		tree, fetchErr = FetchExternalTree(ctx, entry.ID, spec, fetchOpts)
	}

	if fetchErr != nil {
		if errors.Is(fetchErr, ErrUpstreamMissing) {
			item.Status = UpstreamMissing
		} else {
			item.Status = UpstreamError
		}
		item.Error = fetchErr.Error()
		res.Upstreams = []UpstreamItemCheckResult{item}
		res.Status, res.Error = aggregateUpstreamStatus(res.Upstreams)
		return res, nil
	}

	item.UpstreamVersion = tree.Version
	item.UpstreamFingerprint = tree.Fingerprint
	item.UpstreamSHA256 = tree.SubtreeSHA256
	item.fetchedFiles = tree.Files
	item.fetchedExec = tree.ExecModes
	item.fetchedFileCount = tree.FileCount
	item.fetchedTotalBytes = tree.TotalBytes

	if tree.SubtreeSHA256 == spec.LastSyncedSHA256 {
		item.Status = UpstreamUpToDate
	} else {
		item.Status = UpstreamOutdated
		// 若旧版本已在本机缓存，则计算精准文件变更摘要（不因无缓存而报错）。
		if cacheDir, cerr := ResolveExternalCacheDir(fetchOpts); cerr == nil {
			if oldDir, ok := LookupExternalCache(cacheDir, spec.LastSyncedSHA256); ok {
				if oldFiles, oldExec, _, _, rerr := ReadDirTree(oldDir, ExternalFetchLimits); rerr == nil {
					_, diff := DiffFileMaps(oldFiles, tree.Files, oldExec, tree.ExecModes, storage.SkillUpstreamRootMount)
					item.Diff = diff
					res.Diff = diff
				}
			}
		}
	}

	res.Upstreams = []UpstreamItemCheckResult{item}
	res.Status, res.Error = aggregateUpstreamStatus(res.Upstreams)
	res.UpstreamVersion = item.UpstreamVersion
	res.UpstreamFingerprint = item.UpstreamFingerprint
	res.UpstreamSHA256 = item.UpstreamSHA256
	if item.Status == UpstreamOutdated {
		if item.UpstreamVersion != "" {
			res.NextVersion = item.UpstreamVersion
		} else if len(item.UpstreamFingerprint) >= 7 {
			res.NextVersion = item.UpstreamFingerprint[:7]
		}
	}
	return res, nil
}

func (m *Manager) pullExternalLocked(index *storage.SkillIndex, existing storage.SkillEntry, check *UpstreamCheckResult, actionable []UpstreamItemCheckResult, opts PullOptions) (*UpstreamPullResult, error) {
	if len(actionable) == 0 {
		return &UpstreamPullResult{
			ID:                  existing.ID,
			Group:               existing.NormalizedGroup(),
			StorageMode:         existing.NormalizedStorageMode(),
			Upstream:            check.Upstream,
			Updated:             false,
			PreviousVersion:     check.CurrentVersion,
			NewVersion:          check.CurrentVersion,
			PreviousFingerprint: check.CurrentFingerprint,
			NewFingerprint:      check.CurrentFingerprint,
			PreviousSHA256:      check.CurrentSHA256,
			NewSHA256:           check.CurrentSHA256,
			Entry:               &existing,
		}, nil
	}
	item := actionable[0]
	ups := existing.EffectiveUpstreams()
	if len(ups) != 1 {
		return nil, fmt.Errorf("external skill %q is missing its root upstream", existing.ID)
	}
	if opts.Version != "" {
		return nil, fmt.Errorf("external skill %q does not support explicit --version snapshots (pin is tracked via upstream fingerprint)", existing.ID)
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}

	fetchOpts := m.withDefaultFetchOptions(opts.Fetch)
	if cacheDir, cerr := ResolveExternalCacheDir(fetchOpts); cerr == nil && len(item.fetchedFiles) > 0 {
		_, _ = WriteExternalCache(cacheDir, existing.ID, item.UpstreamSHA256, item.fetchedFiles, item.fetchedExec)
	}

	fileCount := item.fetchedFileCount
	totalBytes := item.fetchedTotalBytes
	if fileCount == 0 && len(item.fetchedFiles) > 0 {
		fileCount = len(item.fetchedFiles)
		for _, b := range item.fetchedFiles {
			totalBytes += int64(len(b))
		}
	}

	prevFP := ups[0].LastSyncedFingerprint
	prevSHA := ups[0].LastSyncedSHA256
	prevVer := ups[0].LastSyncedVersion
	if prevVer == "" && len(prevFP) >= 7 {
		prevVer = prevFP[:7]
	}
	newVer := item.UpstreamVersion
	if newVer == "" && len(item.UpstreamFingerprint) >= 7 {
		newVer = item.UpstreamFingerprint[:7]
	}

	ups[0].LastSyncedSHA256 = item.UpstreamSHA256
	ups[0].LastSyncedVersion = item.UpstreamVersion
	ups[0].LastSyncedFingerprint = item.UpstreamFingerprint

	updated := existing
	updated.Upstreams = ups
	updated.ExternalFiles = fileCount
	updated.ExternalSize = totalBytes
	updated.UpdatedAt = time.Now()
	index.Skills[existing.ID] = updated
	if err := m.storage.SaveSkillIndexWithKey(index, key); err != nil {
		return nil, fmt.Errorf("failed to save skill index: %w", err)
	}

	return &UpstreamPullResult{
		ID:                  updated.ID,
		Group:               updated.NormalizedGroup(),
		StorageMode:         updated.NormalizedStorageMode(),
		Upstream:            ups[0].Source,
		Updated:             true,
		PreviousVersion:     prevVer,
		NewVersion:          newVer,
		PreviousFingerprint: prevFP,
		NewFingerprint:      item.UpstreamFingerprint,
		PreviousSHA256:      prevSHA,
		NewSHA256:           item.UpstreamSHA256,
		Diff:                item.Diff,
		UpdatedUpstreams:    []string{ups[0].Name},
		Entry:               &updated,
	}, nil
}
