package skill

import (
	"bytes"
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

	"github.com/wii/senv/internal/storage"
)

const (
	// allowInsecureUpstreamHTTPEnv 显式豁免公网明文 http upstream URL（与 provider 共用约定）。
	allowInsecureUpstreamHTTPEnv = "SENV_ALLOW_INSECURE_HTTP"
	// defaultUpstreamHTTPTimeout 是 HTTP 拉取上游 SKILL.md 的默认超时。
	defaultUpstreamHTTPTimeout = 15 * time.Second
	// maxUpstreamRedirects 是跟随 HTTP 重定向的最大跳数。
	maxUpstreamRedirects = 5
)

// ErrUpstreamMissing 表示本地上游路径在本机不存在（例如未克隆仓库的机器）。
var ErrUpstreamMissing = errors.New("skill upstream path does not exist on this machine")

// UpstreamKind 表示上游源的形态。
type UpstreamKind string

const (
	UpstreamKindNone UpstreamKind = ""
	UpstreamKindPath UpstreamKind = "path"
	UpstreamKindHTTP UpstreamKind = "http"
)

// UpstreamStatus 表示 check-upstream 对单条 skill 的检查结论。
type UpstreamStatus string

const (
	UpstreamUpToDate   UpstreamStatus = "up-to-date"
	UpstreamOutdated   UpstreamStatus = "outdated"
	UpstreamNoUpstream UpstreamStatus = "no-upstream"
	UpstreamMissing    UpstreamStatus = "missing"
	UpstreamError      UpstreamStatus = "error"
)

// ArchiveDiff 描述两个归档之间的文件差异（路径均为相对 skill 根的正斜杠路径）。
type ArchiveDiff struct {
	Added    []string `json:"added,omitempty"`
	Modified []string `json:"modified,omitempty"`
	Removed  []string `json:"removed,omitempty"`
}

// Empty 报告两个归档内容是否完全一致。
func (d ArchiveDiff) Empty() bool {
	return len(d.Added) == 0 && len(d.Modified) == 0 && len(d.Removed) == 0
}

// Summary 返回紧凑的文件变动统计（如 "+1 ~2 -0"）。
func (d ArchiveDiff) Summary() string {
	return fmt.Sprintf("+%d ~%d -%d", len(d.Added), len(d.Modified), len(d.Removed))
}

// FetchOptions 控制上游拉取的运行时覆盖（测试或自定义环境使用）。
type FetchOptions struct {
	HTTPClient *http.Client
	HomeDir    string
}

// FetchedUpstream 是从上游拉取、打包并通过 Validate 校验的归档。
type FetchedUpstream struct {
	Archive []byte
	Parsed  *Archive
	SHA256  string
	// Version 是上游声明的版本（优先 SKILL.md frontmatter，次选 HTTP X-Skill-Version 头）。
	Version string
}

// UpstreamCheckResult 描述对一条 skill 的上游对账结果。
type UpstreamCheckResult struct {
	ID              string         `json:"id"`
	Group           string         `json:"group"`
	Upstream        string         `json:"upstream,omitempty"`
	Status          UpstreamStatus `json:"status"`
	CurrentVersion  string         `json:"current_version,omitempty"`
	UpstreamVersion string         `json:"upstream_version,omitempty"`
	NextVersion     string         `json:"next_version,omitempty"`
	CurrentSHA256   string         `json:"current_sha256,omitempty"`
	UpstreamSHA256  string         `json:"upstream_sha256,omitempty"`
	Diff            ArchiveDiff    `json:"diff,omitempty"`
	Error           string         `json:"error,omitempty"`

	checkedArchive []byte
}

// PullOptions 控制 PullUpstream 的写入行为。
type PullOptions struct {
	Fetch    FetchOptions
	Version  string // 可选：显式指定本次 pull 写入的版本号
	Note     string // 可选：本次 pull 版本说明
	Prepared *UpstreamCheckResult
}

// UpstreamPullResult 描述一次上游拉取写入的结果。
type UpstreamPullResult struct {
	ID              string              `json:"id"`
	Group           string              `json:"group"`
	Upstream        string              `json:"upstream"`
	Updated         bool                `json:"updated"`
	PreviousVersion string              `json:"previous_version,omitempty"`
	NewVersion      string              `json:"new_version,omitempty"`
	Diff            ArchiveDiff         `json:"diff,omitempty"`
	Entry           *storage.SkillEntry `json:"-"`
}

// ClassifyUpstream 判断已校验的 upstream 属于本地路径还是 HTTP(S) URL。
func ClassifyUpstream(upstream string) UpstreamKind {
	p := strings.TrimSpace(upstream)
	if p == "" {
		return UpstreamKindNone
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

// ValidateUpstreamAccess 校验上游源的语法与传输安全策略：
//   - https:// 始终放行；
//   - http:// 仅放行内网/本机地址，公网明文 http 须设 SENV_ALLOW_INSECURE_HTTP=1 豁免（并打 stderr 警告）；
//   - 本地路径遵循 storage.ValidateSkillUpstream 校验。
func ValidateUpstreamAccess(raw string) (string, error) {
	norm, err := storage.ValidateSkillUpstream(raw)
	if err != nil || norm == "" {
		return norm, err
	}
	if ClassifyUpstream(norm) != UpstreamKindHTTP {
		return norm, nil
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", fmt.Errorf("invalid skill upstream URL %q: %w", raw, err)
	}
	if u.Scheme == "https" {
		return norm, nil
	}
	if isInternalUpstreamHost(u.Hostname()) {
		return norm, nil
	}
	if os.Getenv(allowInsecureUpstreamHTTPEnv) == "1" {
		fmt.Fprintf(os.Stderr, "⚠ skill upstream: %s 使用明文 http (%s=1 豁免)\n", norm, allowInsecureUpstreamHTTPEnv)
		return norm, nil
	}
	return "", fmt.Errorf("skill upstream %q uses plaintext http on a non-internal host; use https or set %s=1", norm, allowInsecureUpstreamHTTPEnv)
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

// FetchUpstream 拉取指定上游源（本地目录/单文件或 HTTP(S) SKILL.md），打包为确定性 tar.gz 并校验 name == id。
func FetchUpstream(ctx context.Context, upstream, id string, opts FetchOptions) (*FetchedUpstream, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	norm, err := ValidateUpstreamAccess(upstream)
	if err != nil {
		return nil, err
	}
	if norm == "" {
		return nil, fmt.Errorf("skill %q has no upstream configured", id)
	}

	var (
		archive     []byte
		headerVer   string
	)
	switch ClassifyUpstream(norm) {
	case UpstreamKindPath:
		expanded, err := expandUpstreamPath(opts.HomeDir, norm)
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
			return nil, fmt.Errorf("pack upstream %q: %w", norm, err)
		}
	case UpstreamKindHTTP:
		body, hdrVer, err := fetchUpstreamHTTP(ctx, norm, opts.HTTPClient)
		if err != nil {
			return nil, err
		}
		headerVer = hdrVer
		archive, err = PackSingleSkillMD(body)
		if err != nil {
			return nil, fmt.Errorf("pack upstream %q: %w", norm, err)
		}
	default:
		return nil, fmt.Errorf("unsupported upstream %q", upstream)
	}

	parsed, err := Validate(archive, id)
	if err != nil {
		return nil, fmt.Errorf("validate upstream %q: %w", norm, err)
	}

	ver := ParseVersion(parsed.SkillMD)
	if ver != "" {
		normVer, verr := storage.ValidateSkillVersion(ver)
		if verr != nil {
			return nil, fmt.Errorf("upstream SKILL.md frontmatter version: %w", verr)
		}
		if len(id)+1+len(normVer) > storage.MaxSkillStorageKeyLen {
			return nil, fmt.Errorf("upstream version storage key %q exceeds %d bytes", storage.SkillVersionStorageKey(id, normVer), storage.MaxSkillStorageKeyLen)
		}
		ver = normVer
	} else if headerVer != "" {
		if normVer, verr := storage.ValidateSkillVersion(headerVer); verr == nil && len(id)+1+len(normVer) <= storage.MaxSkillStorageKeyLen {
			ver = normVer
		}
	}

	return &FetchedUpstream{
		Archive: archive,
		Parsed:  parsed,
		SHA256:  sha256Hex(archive),
		Version: ver,
	}, nil
}

func fetchUpstreamHTTP(ctx context.Context, rawURL string, customClient *http.Client) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	baseClient := customClient
	if baseClient == nil {
		baseClient = &http.Client{Timeout: defaultUpstreamHTTPTimeout}
	}
	// 克隆 client 并注入 CheckRedirect，确保重定向目标不降级为公网明文 HTTP 或携带 userinfo。
	client := *baseClient
	origCheckRedirect := baseClient.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxUpstreamRedirects {
			return fmt.Errorf("stopped after %d redirects", maxUpstreamRedirects)
		}
		if _, err := ValidateUpstreamAccess(req.URL.String()); err != nil {
			return fmt.Errorf("redirect target rejected: %w", err)
		}
		if origCheckRedirect != nil {
			return origCheckRedirect(req, via)
		}
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("build upstream request: %w", err)
	}
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9, */*;q=0.1")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetch upstream %q: %w", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("fetch upstream %q: HTTP %d %s", rawURL, resp.StatusCode, resp.Status)
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return nil, "", fmt.Errorf("fetch upstream %q: unexpected Content-Type %q (expected Markdown/text)", rawURL, resp.Header.Get("Content-Type"))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxUncompressedArchiveBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read upstream %q: %w", rawURL, err)
	}
	if len(body) > MaxUncompressedArchiveBytes {
		return nil, "", errUncompressedTooLarge(int64(len(body)))
	}
	return body, strings.TrimSpace(resp.Header.Get("X-Skill-Version")), nil
}

// DiffArchives 比较两个归档的内容与文件可执行位差异。
// 透明兼容存量未压缩 tar 与新版 tar.gz，避免仅因压缩格式不同产生假阳性漂移。
func DiffArchives(currentArchive, upstreamArchive []byte) (bool, ArchiveDiff, error) {
	if isGzipArchive(currentArchive) && isGzipArchive(upstreamArchive) &&
		sha256Hex(currentArchive) == sha256Hex(upstreamArchive) {
		return false, ArchiveDiff{}, nil
	}
	curInfo, curFiles, err := ReadArchiveFiles(currentArchive)
	if err != nil {
		return false, ArchiveDiff{}, fmt.Errorf("read current archive: %w", err)
	}
	upInfo, upFiles, err := ReadArchiveFiles(upstreamArchive)
	if err != nil {
		return false, ArchiveDiff{}, fmt.Errorf("read upstream archive: %w", err)
	}

	curExec := map[string]bool{}
	for _, e := range curInfo.Entries {
		if !e.Dir {
			curExec[e.Path] = e.Mode&0o111 != 0
		}
	}
	upExec := map[string]bool{}
	for _, e := range upInfo.Entries {
		if !e.Dir {
			upExec[e.Path] = e.Mode&0o111 != 0
		}
	}

	var diff ArchiveDiff
	for path, upData := range upFiles {
		curData, ok := curFiles[path]
		if !ok {
			diff.Added = append(diff.Added, path)
			continue
		}
		if !bytes.Equal(curData, upData) || curExec[path] != upExec[path] {
			diff.Modified = append(diff.Modified, path)
		}
	}
	for path := range curFiles {
		if _, ok := upFiles[path]; !ok {
			diff.Removed = append(diff.Removed, path)
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Modified)
	sort.Strings(diff.Removed)
	return !diff.Empty(), diff, nil
}

// resolvePullVersion 计算 pull 写入时使用的版本号，保证绝不静默覆盖既有历史快照：
//  1. 显式 --version 优先（若已存在则报错，避免误覆历史快照）；
//  2. 上游声明版本尚不存在于历史快照时直接采用；
//  3. 上游声明版本已存在（上游改内容未 bump 版本号）时顺延为 <ver>-2 / <ver>-3...；
//  4. 上游未声明版本时采用 nextAutoVersion（v1 -> v2 -> ...）。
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
	if upstreamVer != "" {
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
	return nextAutoVersion(existing.Versions), nil
}

// CheckUpstream 只读检查单条 skill 的上游与当前 vault 活跃版的差异。
func (m *Manager) CheckUpstream(ctx context.Context, id string, opts FetchOptions) (*UpstreamCheckResult, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	entry, currentArchive, curVer, err := m.ArchiveVersion(id, "")
	if err != nil {
		return nil, err
	}
	res := &UpstreamCheckResult{
		ID:             entry.ID,
		Group:          entry.NormalizedGroup(),
		Upstream:       entry.Upstream,
		CurrentVersion: curVer,
		CurrentSHA256:  sha256Hex(currentArchive),
	}
	if entry.Upstream == "" {
		res.Status = UpstreamNoUpstream
		return res, nil
	}

	fetched, err := FetchUpstream(ctx, entry.Upstream, entry.ID, opts)
	if err != nil {
		if errors.Is(err, ErrUpstreamMissing) {
			res.Status = UpstreamMissing
			res.Error = err.Error()
			return res, nil
		}
		res.Status = UpstreamError
		res.Error = err.Error()
		return res, nil
	}
	res.UpstreamVersion = fetched.Version
	res.UpstreamSHA256 = fetched.SHA256
	res.checkedArchive = fetched.Archive

	changed, diff, err := DiffArchives(currentArchive, fetched.Archive)
	if err != nil {
		res.Status = UpstreamError
		res.Error = err.Error()
		return res, nil
	}
	res.Diff = diff
	if !changed {
		res.Status = UpstreamUpToDate
		return res, nil
	}
	nextVer, err := resolvePullVersion(*entry, fetched.Version, "")
	if err != nil {
		res.Status = UpstreamError
		res.Error = err.Error()
		return res, nil
	}
	res.NextVersion = nextVer
	res.Status = UpstreamOutdated
	return res, nil
}

// PullUpstream 从 skill 绑定的上游拉取最新归档并在有变更时写入 vault 新版本，
// 完整保留原分组、描述、安装策略、extra_info 与 upstream，不覆盖历史快照。
func (m *Manager) PullUpstream(ctx context.Context, id string, opts PullOptions) (*UpstreamPullResult, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	note, err := storage.ValidateSkillVersionNote(opts.Note)
	if err != nil {
		return nil, err
	}

	check := opts.Prepared
	if check == nil || check.ID != id || len(check.checkedArchive) == 0 {
		check, err = m.CheckUpstream(ctx, id, opts.Fetch)
		if err != nil {
			return nil, err
		}
	}

	switch check.Status {
	case UpstreamNoUpstream:
		return nil, fmt.Errorf("skill %q has no upstream configured (use 'senv skill edit %s --upstream <path|url>')", id, id)
	case UpstreamMissing:
		return nil, fmt.Errorf("skill %q upstream not found: %s", id, check.Error)
	case UpstreamError:
		return nil, fmt.Errorf("skill %q upstream error: %s", id, check.Error)
	case UpstreamUpToDate:
		return &UpstreamPullResult{
			ID:              check.ID,
			Group:           check.Group,
			Upstream:        check.Upstream,
			Updated:         false,
			PreviousVersion: check.CurrentVersion,
			NewVersion:      check.CurrentVersion,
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
		if existing.Upstream == "" {
			return fmt.Errorf("skill %q has no upstream configured", id)
		}
		curArchive, err := locked.storage.LoadSkillWithKey(existing.NormalizedGroup(), id, key)
		if err != nil {
			return fmt.Errorf("load current archive: %w", err)
		}
		changed, diff, err := DiffArchives(curArchive, check.checkedArchive)
		if err != nil {
			return err
		}
		if !changed {
			pullRes = &UpstreamPullResult{
				ID:              existing.ID,
				Group:           existing.NormalizedGroup(),
				Upstream:        existing.Upstream,
				Updated:         false,
				PreviousVersion: existing.CurrentVersion,
				NewVersion:      existing.CurrentVersion,
				Entry:           &existing,
			}
			return nil
		}
		targetVer, err := resolvePullVersion(existing, check.UpstreamVersion, opts.Version)
		if err != nil {
			return err
		}
		if note == "" {
			note = "pulled from upstream"
		}
		entry, err := locked.addLocked(AddOptions{
			ID:      id,
			Version: targetVer,
			Note:    note,
			Force:   true,
		}, check.checkedArchive, check.UpstreamVersion)
		if err != nil {
			return err
		}
		pullRes = &UpstreamPullResult{
			ID:              entry.ID,
			Group:           entry.NormalizedGroup(),
			Upstream:        entry.Upstream,
			Updated:         true,
			PreviousVersion: existing.CurrentVersion,
			NewVersion:      entry.CurrentVersion,
			Diff:            diff,
			Entry:           entry,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return pullRes, nil
}
