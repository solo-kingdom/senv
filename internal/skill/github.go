package skill

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wii/senv/internal/storage"
)

const (
	// MaxGitHubTarballBytes 限制单次 GitHub 整仓 tarball 下载的最大字节数（64 MiB）。
	MaxGitHubTarballBytes = 64 << 20
	// maxGitHubTarballUncompressedBytes 限制整仓 tarball 解压流读取上限（512 MiB），防止恶意 gzip bomb。
	maxGitHubTarballUncompressedBytes = 512 << 20
	// maxGitHubSHABytes 限制 GitHub commit SHA API 响应体的最大读取字节数（64 KiB）。
	maxGitHubSHABytes = 64 << 10
	// maxGitHubTreeJSONBytes 限制单次 GitHub Git Trees API JSON 响应体读取上限（16 MiB）。
	maxGitHubTreeJSONBytes = 16 << 20
	// defaultGitHubTarballTimeout 是未注入 HTTPClient 时下载整仓 tarball 的默认超时。
	defaultGitHubTarballTimeout = 60 * time.Second
	// githubBlobConcurrency 是 Trees API 回退下载多个文件时的并发度。
	githubBlobConcurrency = 8
)

var (
	// defaultGitHubAPIBase 是 GitHub REST API 基础地址；测试可通过 FetchOptions.GitHubAPIBase 覆写。
	defaultGitHubAPIBase = "https://api.github.com"
	// defaultGitHubRawBase 是 GitHub 公开原始文件基础地址（不消耗 REST API 配额）。
	defaultGitHubRawBase     = "https://raw.githubusercontent.com"
	validGitHubSHARE         = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	errGitHubTarballTooLarge = errors.New("github tarball exceeds size limit")
)

type githubSHACacheKey struct {
	apiBase string
	owner   string
	repo    string
	ref     string
	authKey string
}

type githubTarballCacheKey struct {
	apiBase string
	owner   string
	repo    string
	sha     string
	authKey string
}

// UpstreamFetchCache 为单次批量 check-upstream / pull 提供线程安全的进程内缓存，
// 避免同仓库多个 skill 重复请求 GitHub commit SHA 与整仓 tarball。
type UpstreamFetchCache struct {
	mu                    sync.Mutex
	githubSHAs            map[githubSHACacheKey]string
	githubTarballs        map[githubTarballCacheKey][]byte
	githubTarballTooLarge map[githubTarballCacheKey]bool
}

// NewUpstreamFetchCache 创建批次级上游拉取缓存。
func NewUpstreamFetchCache() *UpstreamFetchCache {
	return &UpstreamFetchCache{
		githubSHAs:            make(map[githubSHACacheKey]string),
		githubTarballs:        make(map[githubTarballCacheKey][]byte),
		githubTarballTooLarge: make(map[githubTarballCacheKey]bool),
	}
}

func (c *UpstreamFetchCache) getGitHubSHA(k githubSHACacheKey) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.githubSHAs == nil {
		return "", false
	}
	v, ok := c.githubSHAs[k]
	return v, ok
}

func (c *UpstreamFetchCache) setGitHubSHA(k githubSHACacheKey, sha string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.githubSHAs == nil {
		c.githubSHAs = make(map[githubSHACacheKey]string)
	}
	c.githubSHAs[k] = sha
}

func (c *UpstreamFetchCache) getGitHubTarball(k githubTarballCacheKey) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.githubTarballs == nil {
		return nil, false
	}
	v, ok := c.githubTarballs[k]
	return v, ok
}

func (c *UpstreamFetchCache) isGitHubTarballTooLarge(k githubTarballCacheKey) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.githubTarballTooLarge[k]
}

func (c *UpstreamFetchCache) markGitHubTarballTooLarge(k githubTarballCacheKey) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.githubTarballTooLarge == nil {
		c.githubTarballTooLarge = make(map[githubTarballCacheKey]bool)
	}
	c.githubTarballTooLarge[k] = true
}

func (c *UpstreamFetchCache) setGitHubTarball(k githubTarballCacheKey, tarball []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.githubTarballs == nil {
		c.githubTarballs = make(map[githubTarballCacheKey][]byte)
	}
	c.githubTarballs[k] = tarball
}

type githubUpstreamRef struct {
	Owner   string
	Repo    string
	Subpath string
	Ref     string // 缺省为 "HEAD"
}

func isGitHubURI(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "github://")
}

func isGitHubTreeHTTPURL(raw string) bool {
	p := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(p), "https://") {
		return false
	}
	_, _, _, _, isGH, _ := storage.ParseGitHubSkillUpstream(p)
	return isGH
}

func parseGitHubUpstream(raw string) (githubUpstreamRef, error) {
	owner, repo, subpath, ref, isGH, err := storage.ParseGitHubSkillUpstream(raw)
	if err != nil {
		return githubUpstreamRef{}, err
	}
	if !isGH {
		return githubUpstreamRef{}, fmt.Errorf("upstream %q is not a GitHub source", raw)
	}
	if ref == "" {
		ref = "HEAD"
	}
	return githubUpstreamRef{
		Owner:   owner,
		Repo:    repo,
		Subpath: subpath,
		Ref:     ref,
	}, nil
}

func githubAPIBaseURL(opts FetchOptions) (*url.URL, error) {
	raw := strings.TrimSpace(opts.GitHubAPIBase)
	if raw == "" {
		raw = defaultGitHubAPIBase
	}
	raw = strings.TrimRight(raw, "/")
	return validateUpstreamHTTPTarget(raw)
}

func hashAuthCacheKey(hdr, val string) string {
	if hdr == "" && val == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(hdr + "\x00" + val))
	return hex.EncodeToString(sum[:])
}

// resolveGitHubAuth 解析 GitHub API 请求认证头：
//   - 显式配置了 spec.Auth 时严格走 resolveUpstreamAuth（fail-closed）；
//   - 未配置 spec.Auth 时，若环境变量 GITHUB_TOKEN 或 GH_TOKEN 非空，自动附加 Authorization: Bearer <token>。
func resolveGitHubAuth(spec storage.SkillUpstream, opts FetchOptions) (headerName, headerValue, authKey string, err error) {
	if strings.TrimSpace(spec.Auth) != "" {
		hdr, val, rerr := resolveUpstreamAuth(spec, opts)
		if rerr != nil {
			return "", "", "", rerr
		}
		return hdr, val, hashAuthCacheKey(hdr, val), nil
	}
	token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	tokenEnv := "GITHUB_TOKEN"
	if token == "" {
		token = strings.TrimSpace(os.Getenv("GH_TOKEN"))
		tokenEnv = "GH_TOKEN"
	}
	if token == "" {
		return "", "", "", nil
	}
	if strings.ContainsAny(token, "\r\n") {
		return "", "", "", fmt.Errorf("upstream %q: %s contains newline characters", spec.Name, tokenEnv)
	}
	val := token
	if !hasAuthSchemePrefix(val) {
		val = "Bearer " + val
	}
	return "Authorization", val, hashAuthCacheKey("Authorization", val), nil
}

func escapeGitHubRefPath(ref string) string {
	segs := strings.Split(ref, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func formatGitHubHTTPError(action, source string, resp *http.Response, hasAuth bool) error {
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s %q: HTTP %d %s (GitHub API rate limit exceeded; set GITHUB_TOKEN/GH_TOKEN or bind --auth {{env:group:key}} / env:VAR_NAME)",
			action, source, resp.StatusCode, resp.Status)
	case http.StatusForbidden:
		if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" || !hasAuth {
			return fmt.Errorf("%s %q: HTTP %d %s (GitHub API rate limit or access denied; set GITHUB_TOKEN/GH_TOKEN or bind --auth {{env:group:key}} / env:VAR_NAME)",
				action, source, resp.StatusCode, resp.Status)
		}
		return fmt.Errorf("%s %q: HTTP %d %s (GitHub API access denied; verify token permissions or --auth)",
			action, source, resp.StatusCode, resp.Status)
	case http.StatusUnauthorized:
		return fmt.Errorf("%s %q: HTTP %d %s (GitHub authentication failed; check GITHUB_TOKEN/GH_TOKEN or --auth)",
			action, source, resp.StatusCode, resp.Status)
	default:
		return fmt.Errorf("%s %q: HTTP %d %s", action, source, resp.StatusCode, resp.Status)
	}
}

func parseGitHubCommitSHA(body []byte) (string, error) {
	trimmed := strings.TrimSpace(string(body))
	if validGitHubSHARE.MatchString(trimmed) {
		return strings.ToLower(trimmed), nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var payload struct {
			SHA string `json:"sha"`
		}
		if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
			sha := strings.TrimSpace(payload.SHA)
			if validGitHubSHARE.MatchString(sha) {
				return strings.ToLower(sha), nil
			}
		}
	}
	return "", fmt.Errorf("unexpected GitHub commit SHA response (expected 40-char hex SHA)")
}

func resolveGitHubCommitSHA(ctx context.Context, ghRef githubUpstreamRef, spec storage.SkillUpstream, opts FetchOptions) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	apiBase, err := githubAPIBaseURL(opts)
	if err != nil {
		return "", fmt.Errorf("invalid GitHub API base URL: %w", err)
	}
	authHdr, authVal, authKey, err := resolveGitHubAuth(spec, opts)
	if err != nil {
		return "", err
	}

	cacheKey := githubSHACacheKey{
		apiBase: apiBase.String(),
		owner:   ghRef.Owner,
		repo:    ghRef.Repo,
		ref:     ghRef.Ref,
		authKey: authKey,
	}
	if sha, ok := opts.Cache.getGitHubSHA(cacheKey); ok {
		return sha, nil
	}

	reqURL := apiBase.String() + "/repos/" + url.PathEscape(ghRef.Owner) + "/" + url.PathEscape(ghRef.Repo) + "/commits/" + escapeGitHubRefPath(ghRef.Ref)
	client := newUpstreamHTTPClient(opts.HTTPClient, apiBase, authHdr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", fmt.Errorf("build GitHub commit request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.sha")
	req.Header.Set("User-Agent", "senv")
	if authHdr != "" {
		req.Header.Set(authHdr, authVal)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("resolve GitHub upstream %q: %w", spec.Source, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", formatGitHubHTTPError("resolve GitHub upstream", spec.Source, resp, authHdr != "")
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return "", fmt.Errorf("resolve GitHub upstream %q: unexpected Content-Type %q", spec.Source, resp.Header.Get("Content-Type"))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubSHABytes+1))
	if err != nil {
		return "", fmt.Errorf("read GitHub commit SHA %q: %w", spec.Source, err)
	}
	if len(body) > maxGitHubSHABytes {
		return "", fmt.Errorf("resolve GitHub upstream %q: commit response exceeds %d bytes", spec.Source, maxGitHubSHABytes)
	}

	sha, err := parseGitHubCommitSHA(body)
	if err != nil {
		return "", fmt.Errorf("resolve GitHub upstream %q: %w", spec.Source, err)
	}
	opts.Cache.setGitHubSHA(cacheKey, sha)
	return sha, nil
}

func downloadGitHubTarball(ctx context.Context, ghRef githubUpstreamRef, sha string, spec storage.SkillUpstream, opts FetchOptions) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	apiBase, err := githubAPIBaseURL(opts)
	if err != nil {
		return nil, fmt.Errorf("invalid GitHub API base URL: %w", err)
	}
	authHdr, authVal, authKey, err := resolveGitHubAuth(spec, opts)
	if err != nil {
		return nil, err
	}

	cacheKey := githubTarballCacheKey{
		apiBase: apiBase.String(),
		owner:   ghRef.Owner,
		repo:    ghRef.Repo,
		sha:     sha,
		authKey: authKey,
	}
	if opts.Cache.isGitHubTarballTooLarge(cacheKey) {
		return nil, fmt.Errorf("download GitHub tarball %q: %w (cached > %d bytes)", spec.Source, errGitHubTarballTooLarge, MaxGitHubTarballBytes)
	}
	if tarball, ok := opts.Cache.getGitHubTarball(cacheKey); ok {
		return tarball, nil
	}

	baseClient := opts.HTTPClient
	if baseClient == nil {
		baseClient = &http.Client{Timeout: defaultGitHubTarballTimeout}
	}
	client := newUpstreamHTTPClient(baseClient, apiBase, authHdr)

	reqURL := apiBase.String() + "/repos/" + url.PathEscape(ghRef.Owner) + "/" + url.PathEscape(ghRef.Repo) + "/tarball/" + url.PathEscape(sha)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build GitHub tarball request: %w", err)
	}
	req.Header.Set("Accept", "application/gzip, application/octet-stream, */*;q=0.1")
	req.Header.Set("User-Agent", "senv")
	if authHdr != "" {
		req.Header.Set(authHdr, authVal)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download GitHub tarball %q: %w", spec.Source, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, formatGitHubHTTPError("download GitHub tarball", spec.Source, resp, authHdr != "")
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return nil, fmt.Errorf("download GitHub tarball %q: unexpected Content-Type %q", spec.Source, resp.Header.Get("Content-Type"))
	}

	if resp.ContentLength > MaxGitHubTarballBytes {
		opts.Cache.markGitHubTarballTooLarge(cacheKey)
		return nil, fmt.Errorf("download GitHub tarball %q: %w (%d > %d bytes)", spec.Source, errGitHubTarballTooLarge, resp.ContentLength, MaxGitHubTarballBytes)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxGitHubTarballBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read GitHub tarball %q: %w", spec.Source, err)
	}
	if len(body) > MaxGitHubTarballBytes {
		opts.Cache.markGitHubTarballTooLarge(cacheKey)
		return nil, fmt.Errorf("download GitHub tarball %q: %w (exceeds %d bytes / 64 MiB limit)", spec.Source, errGitHubTarballTooLarge, MaxGitHubTarballBytes)
	}
	opts.Cache.setGitHubTarball(cacheKey, body)
	return body, nil
}

func fetchGitHubArchiveAtSHA(ctx context.Context, ghRef githubUpstreamRef, sha string, spec storage.SkillUpstream, opts FetchOptions) ([]byte, error) {
	files, execModes, err := fetchGitHubFilesAtSHA(ctx, ghRef, sha, spec, opts, BundledFetchLimits)
	if err != nil {
		return nil, err
	}
	return PackFiles(files, execModes)
}

func fetchGitHubFilesAtSHA(ctx context.Context, ghRef githubUpstreamRef, sha string, spec storage.SkillUpstream, opts FetchOptions, limits FetchLimits) (map[string][]byte, map[string]bool, error) {
	tarball, err := downloadGitHubTarball(ctx, ghRef, sha, spec, opts)
	if err != nil {
		if errors.Is(err, errGitHubTarballTooLarge) {
			return fetchGitHubSubpathViaTreesAPIWithLimits(ctx, ghRef, sha, spec, opts, limits)
		}
		return nil, nil, err
	}
	return extractGitHubSubpathFiles(tarball, ghRef, limits)
}

type githubTreeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int64  `json:"size"`
}

type githubTreeResponse struct {
	SHA       string            `json:"sha"`
	Tree      []githubTreeEntry `json:"tree"`
	Truncated bool              `json:"truncated"`
}

func fetchGitHubTree(ctx context.Context, client *http.Client, apiBase *url.URL, ghRef githubUpstreamRef, treeSHA string, recursive bool, spec storage.SkillUpstream, authHdr, authVal string) (*githubTreeResponse, error) {
	reqURL := apiBase.String() + "/repos/" + url.PathEscape(ghRef.Owner) + "/" + url.PathEscape(ghRef.Repo) + "/git/trees/" + url.PathEscape(treeSHA)
	if recursive {
		reqURL += "?recursive=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build GitHub tree request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "senv")
	if authHdr != "" {
		req.Header.Set(authHdr, authVal)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch GitHub tree %q: %w", spec.Source, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, formatGitHubHTTPError("fetch GitHub tree", spec.Source, resp, authHdr != "")
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return nil, fmt.Errorf("fetch GitHub tree %q: unexpected Content-Type %q", spec.Source, resp.Header.Get("Content-Type"))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubTreeJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read GitHub tree %q: %w", spec.Source, err)
	}
	if len(body) > maxGitHubTreeJSONBytes {
		return nil, fmt.Errorf("fetch GitHub tree %q: response exceeds %d bytes", spec.Source, maxGitHubTreeJSONBytes)
	}
	var out githubTreeResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode GitHub tree %q: %w", spec.Source, err)
	}
	return &out, nil
}

func fetchGitHubBlobRaw(ctx context.Context, client *http.Client, apiBase *url.URL, ghRef githubUpstreamRef, blobSHA, relPath string, limit int64, spec storage.SkillUpstream, authHdr, authVal string) ([]byte, error) {
	reqURL := apiBase.String() + "/repos/" + url.PathEscape(ghRef.Owner) + "/" + url.PathEscape(ghRef.Repo) + "/git/blobs/" + url.PathEscape(blobSHA)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build GitHub blob request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.raw")
	req.Header.Set("User-Agent", "senv")
	if authHdr != "" {
		req.Header.Set(authHdr, authVal)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download GitHub blob %q (%s): %w", spec.Source, relPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, formatGitHubHTTPError("download GitHub blob", spec.Source, resp, authHdr != "")
	}
	if resp.ContentLength > limit {
		return nil, errLimitExceeded(limit, resp.ContentLength, relPath)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read GitHub blob %q (%s): %w", spec.Source, relPath, err)
	}
	if int64(len(data)) > limit {
		return nil, errLimitExceeded(limit, int64(len(data)), relPath)
	}
	return data, nil
}

func errLimitExceeded(limit, actual int64, relPath string) error {
	if limit == MaxUncompressedArchiveBytes {
		return errUncompressedTooLarge(actual)
	}
	if relPath != "" {
		return fmt.Errorf("skill file %q exceeds size limit (%d > %d bytes)", relPath, actual, limit)
	}
	return fmt.Errorf("skill content exceeds size limit (%d > %d bytes)", actual, limit)
}

func escapeGitHubFilePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// fetchGitHubPublicRawFile 尝试直接从 raw.githubusercontent.com 拉取公开仓库原始文件（零 API 配额消耗）。
// 若返回 403/404（如私有仓库）返回 fallback=true 交由 Git Blobs API 回退处理。
func fetchGitHubPublicRawFile(ctx context.Context, client *http.Client, rawBase *url.URL, ghRef githubUpstreamRef, sha, relPath string, limit int64) (data []byte, fallback bool, err error) {
	fullPath := relPath
	if ghRef.Subpath != "" {
		fullPath = ghRef.Subpath + "/" + relPath
	}
	reqURL := rawBase.String() + "/" + url.PathEscape(ghRef.Owner) + "/" + url.PathEscape(ghRef.Repo) + "/" + url.PathEscape(sha) + "/" + escapeGitHubFilePath(fullPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, true, nil
	}
	req.Header.Set("User-Agent", "senv")
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		return nil, true, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, true, nil
	}
	if resp.ContentLength > limit {
		return nil, false, errLimitExceeded(limit, resp.ContentLength, relPath)
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if rerr != nil {
		return nil, false, fmt.Errorf("read GitHub raw file (%s): %w", relPath, rerr)
	}
	if int64(len(body)) > limit {
		return nil, false, errLimitExceeded(limit, int64(len(body)), relPath)
	}
	return body, false, nil
}

// fetchGitHubSubpathViaTreesAPI 在大型 monorepo 的整仓 tarball 超过 MaxGitHubTarballBytes（64 MiB）时，
// 改走 GitHub Git Trees + Raw Blobs API 仅按 subpath 精准拉取目标 skill 目录，避免下载 GB 级无关资产。
func fetchGitHubSubpathViaTreesAPI(ctx context.Context, ghRef githubUpstreamRef, sha string, spec storage.SkillUpstream, opts FetchOptions) ([]byte, error) {
	files, execModes, err := fetchGitHubSubpathViaTreesAPIWithLimits(ctx, ghRef, sha, spec, opts, BundledFetchLimits)
	if err != nil {
		return nil, err
	}
	return PackFiles(files, execModes)
}

func fetchGitHubSubpathViaTreesAPIWithLimits(ctx context.Context, ghRef githubUpstreamRef, sha string, spec storage.SkillUpstream, opts FetchOptions, limits FetchLimits) (map[string][]byte, map[string]bool, error) {
	if ctx == nil {
		ctx = context.Background()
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

	apiBase, err := githubAPIBaseURL(opts)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid GitHub API base URL: %w", err)
	}
	authHdr, authVal, _, err := resolveGitHubAuth(spec, opts)
	if err != nil {
		return nil, nil, err
	}
	baseClient := opts.HTTPClient
	if baseClient == nil {
		baseClient = &http.Client{Timeout: defaultGitHubTarballTimeout}
	}
	client := newUpstreamHTTPClient(baseClient, apiBase, authHdr)

	// 1. 逐段定位目标 subpath 的 tree SHA（非递归请求，不受大仓总文件数截断影响）
	targetTreeSHA := sha
	if ghRef.Subpath != "" {
		segs := strings.Split(ghRef.Subpath, "/")
		for i, seg := range segs {
			tree, err := fetchGitHubTree(ctx, client, apiBase, ghRef, targetTreeSHA, false, spec, authHdr, authVal)
			if err != nil {
				return nil, nil, err
			}
			var found *githubTreeEntry
			for idx := range tree.Tree {
				if tree.Tree[idx].Path == seg {
					found = &tree.Tree[idx]
					break
				}
			}
			if found == nil {
				return nil, nil, fmt.Errorf("github upstream subpath %q not found in %s/%s@%s: %w",
					ghRef.Subpath, ghRef.Owner, ghRef.Repo, ghRef.Ref, ErrUpstreamMissing)
			}
			if found.Mode == "120000" {
				ancestor := strings.Join(segs[:i+1], "/")
				return nil, nil, fmt.Errorf("github archive ancestor %q of subpath %q is a symlink: symlinks are not allowed", ancestor, ghRef.Subpath)
			}
			if found.Type != "tree" {
				return nil, nil, fmt.Errorf("github archive subpath %q is not a directory (type %q)", strings.Join(segs[:i+1], "/"), found.Type)
			}
			targetTreeSHA = found.SHA
		}
	}

	// 2. 递归列出目标 skill 子目录并做安全/体积校验
	subTree, err := fetchGitHubTree(ctx, client, apiBase, ghRef, targetTreeSHA, true, spec, authHdr, authVal)
	if err != nil {
		return nil, nil, err
	}
	if subTree.Truncated {
		return nil, nil, fmt.Errorf("github skill directory %q tree listing was truncated (exceeds GitHub API recursive limit)", ghRef.Subpath)
	}

	type blobItem struct {
		rel   string
		entry githubTreeEntry
	}
	var (
		entryCount   int
		plannedBytes int64
		blobsToFetch []blobItem
	)
	// 先做完整元数据预检（路径、symlink、数量与总大小），超限时零 blob 下载直接 fail-fast。
	seenRel := make(map[string]struct{}, len(subTree.Tree))
	for _, entry := range subTree.Tree {
		rel := strings.TrimPrefix(strings.TrimSuffix(entry.Path, "/"), "./")
		if isIgnoredZipPath(rel) {
			continue
		}
		if err := validateEntryPath(rel); err != nil {
			return nil, nil, err
		}
		if entry.Mode == "120000" {
			return nil, nil, fmt.Errorf("github archive entry %q is a symlink: only regular files and directories are allowed", rel)
		}
		switch entry.Type {
		case "tree":
			entryCount++
			if entryCount > maxEntries {
				return nil, nil, fmt.Errorf("github skill directory contains too many entries (%d > %d)", entryCount, maxEntries)
			}
			continue
		case "blob":
			entryCount++
			if entryCount > maxEntries {
				return nil, nil, fmt.Errorf("github skill directory contains too many entries (%d > %d)", entryCount, maxEntries)
			}
		default:
			return nil, nil, fmt.Errorf("github archive entry %q has unsupported type %q (mode %s): only regular files and directories are allowed", rel, entry.Type, entry.Mode)
		}
		if _, dup := seenRel[rel]; dup {
			return nil, nil, fmt.Errorf("duplicate archive path %q in GitHub tree", rel)
		}
		seenRel[rel] = struct{}{}
		if entry.Size > maxSingle {
			return nil, nil, errLimitExceeded(maxSingle, entry.Size, rel)
		}
		if entry.Size > 0 {
			plannedBytes += entry.Size
			if plannedBytes > maxTotal {
				return nil, nil, errLimitExceeded(maxTotal, plannedBytes, "")
			}
		}
		blobsToFetch = append(blobsToFetch, blobItem{rel: rel, entry: entry})
	}

	if len(blobsToFetch) == 0 {
		if ghRef.Subpath != "" {
			return nil, nil, fmt.Errorf("github upstream subpath %q not found or empty in %s/%s@%s: %w",
				ghRef.Subpath, ghRef.Owner, ghRef.Repo, ghRef.Ref, ErrUpstreamMissing)
		}
		return nil, nil, fmt.Errorf("github upstream repository %s/%s@%s contains no skill files: %w",
			ghRef.Owner, ghRef.Repo, ghRef.Ref, ErrUpstreamMissing)
	}

	// 公开默认 GitHub 仓库且未配置显式 spec.Auth 时优先走 raw.githubusercontent.com，零 REST API 配额消耗。
	var (
		rawBase      *url.URL
		rawClient    *http.Client
		usePublicRaw bool
	)
	if apiBase.String() == defaultGitHubAPIBase && strings.TrimSpace(spec.Auth) == "" && opts.HTTPClient == nil {
		if parsedRaw, perr := validateUpstreamHTTPTarget(defaultGitHubRawBase); perr == nil {
			rawBase = parsedRaw
			rawClient = newUpstreamHTTPClient(baseClient, rawBase, "")
			usePublicRaw = true
		}
	}

	files := make(map[string][]byte, len(blobsToFetch))
	execModes := make(map[string]bool)
	workers := githubBlobConcurrency
	if len(blobsToFetch) < workers {
		workers = len(blobsToFetch)
	}

	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan blobItem)
	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		totalBytes int64
		firstErr   error
		rawFailed  bool
	)
	recordErr := func(e error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = e
			cancel()
		}
		mu.Unlock()
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				if dlCtx.Err() != nil {
					return
				}
				var (
					data []byte
					derr error
				)
				mu.Lock()
				tryRaw := usePublicRaw && !rawFailed
				mu.Unlock()
				if tryRaw {
					rawData, fallback, rerr := fetchGitHubPublicRawFile(dlCtx, rawClient, rawBase, ghRef, sha, item.rel, maxSingle)
					if rerr != nil {
						recordErr(rerr)
						return
					}
					if !fallback {
						data = rawData
					} else {
						mu.Lock()
						rawFailed = true
						mu.Unlock()
					}
				}
				if data == nil {
					data, derr = fetchGitHubBlobRaw(dlCtx, client, apiBase, ghRef, item.entry.SHA, item.rel, maxSingle, spec, authHdr, authVal)
					if derr != nil {
						recordErr(derr)
						return
					}
				}
				mu.Lock()
				totalBytes += int64(len(data))
				if totalBytes > maxTotal {
					if firstErr == nil {
						firstErr = errLimitExceeded(maxTotal, totalBytes, "")
						cancel()
					}
					mu.Unlock()
					return
				}
				files[item.rel] = data
				if item.entry.Mode == "100755" {
					execModes[item.rel] = true
				}
				mu.Unlock()
			}
		}()
	}

	for _, item := range blobsToFetch {
		select {
		case <-dlCtx.Done():
		case jobs <- item:
		}
		if dlCtx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		return nil, nil, firstErr
	}
	return files, execModes, nil
}

// extractGitHubSubpathArchive 流式解压 GitHub 整仓 tarball 并打包为确定性 tar.gz（bundled 上限）。
func extractGitHubSubpathArchive(tarballBytes []byte, ghRef githubUpstreamRef) ([]byte, error) {
	files, execModes, err := extractGitHubSubpathFiles(tarballBytes, ghRef, BundledFetchLimits)
	if err != nil {
		return nil, err
	}
	return PackFiles(files, execModes)
}

// extractGitHubSubpathFiles 流式解压 GitHub 整仓 tarball，剥离唯一顶层目录 <topdir>/ 并按 subpath 过滤：
//   - 仅读取命中目标 subpath 子树的条目，monorepo 中无关目录的大文件或符号链接不会误伤目标 skill；
//   - 对目标 subpath 及其祖先目录和子树严格拒绝符号链接/特殊文件/路径穿越；
//   - 按 limits 强制体积与条目数上限，忽略 .senv-owned / .skillhub/ / __MACOSX/ 并保留可执行位。
func extractGitHubSubpathFiles(tarballBytes []byte, ghRef githubUpstreamRef, limits FetchLimits) (map[string][]byte, map[string]bool, error) {
	if len(tarballBytes) == 0 {
		return nil, nil, fmt.Errorf("empty GitHub tarball")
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
	gr, err := gzip.NewReader(bytes.NewReader(tarballBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid GitHub tarball gzip stream: %w", err)
	}
	defer func() { _ = gr.Close() }()

	lr := &io.LimitedReader{R: gr, N: maxGitHubTarballUncompressedBytes + 1}
	tr := tar.NewReader(lr)

	files := make(map[string][]byte)
	execModes := make(map[string]bool)
	var (
		topDir     string
		entryCount int
		totalBytes int64
	)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if lr.N <= 0 {
				return nil, nil, fmt.Errorf("GitHub tarball decompressed stream exceeds %d bytes safety limit", maxGitHubTarballUncompressedBytes)
			}
			return nil, nil, fmt.Errorf("invalid GitHub tarball: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}

		rawName := strings.TrimPrefix(hdr.Name, "./")
		if rawName == "" || rawName == "." {
			if hdr.Typeflag == tar.TypeDir {
				continue
			}
			return nil, nil, fmt.Errorf("empty archive path in GitHub tarball")
		}
		trimmed := strings.TrimSuffix(rawName, "/")
		top, repoRel, hasSlash := strings.Cut(trimmed, "/")
		if top == "" {
			return nil, nil, fmt.Errorf("invalid GitHub tarball entry %q: empty top-level directory", hdr.Name)
		}
		if topDir == "" {
			topDir = top
		} else if top != topDir {
			return nil, nil, fmt.Errorf("GitHub tarball has multiple top-level directories (%q and %q)", topDir, top)
		}
		if !hasSlash {
			if hdr.Typeflag == tar.TypeDir {
				continue
			}
			return nil, nil, fmt.Errorf("GitHub tarball root entry %q is not a directory", hdr.Name)
		}

		var rel string
		if ghRef.Subpath == "" {
			rel = repoRel
		} else {
			if repoRel == ghRef.Subpath {
				if hdr.Typeflag == tar.TypeDir {
					continue
				}
				return nil, nil, fmt.Errorf("github archive subpath %q is not a directory (type %q)", ghRef.Subpath, string(hdr.Typeflag))
			}
			if (hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink) && strings.HasPrefix(ghRef.Subpath, repoRel+"/") {
				return nil, nil, fmt.Errorf("github archive ancestor %q of subpath %q is a symlink: symlinks are not allowed", repoRel, ghRef.Subpath)
			}
			prefix := ghRef.Subpath + "/"
			if !strings.HasPrefix(repoRel, prefix) {
				continue
			}
			rel = strings.TrimPrefix(repoRel, prefix)
		}

		isDir := false
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
		case tar.TypeDir:
			isDir = true
		case tar.TypeSymlink, tar.TypeLink:
			return nil, nil, fmt.Errorf("github archive entry %q is a symlink: only regular files and directories are allowed", rel)
		default:
			return nil, nil, fmt.Errorf("github archive entry %q has unsupported type %q: only regular files and directories are allowed", rel, string(hdr.Typeflag))
		}

		if isIgnoredZipPath(rel) {
			continue
		}
		if err := validateEntryPath(rel); err != nil {
			return nil, nil, err
		}

		entryCount++
		if entryCount > maxEntries {
			return nil, nil, fmt.Errorf("github skill directory contains too many entries (%d > %d)", entryCount, maxEntries)
		}
		if isDir {
			continue
		}
		if _, dup := files[rel]; dup {
			return nil, nil, fmt.Errorf("duplicate archive path %q in GitHub tarball", rel)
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
			return nil, nil, fmt.Errorf("read GitHub archive entry %q: %w", rel, rerr)
		}
		if int64(len(data)) > maxSingle {
			return nil, nil, errLimitExceeded(maxSingle, int64(len(data)), rel)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxTotal {
			return nil, nil, errLimitExceeded(maxTotal, totalBytes, "")
		}
		files[rel] = data
		if fs.FileMode(hdr.Mode).Perm()&0o111 != 0 {
			execModes[rel] = true
		}
	}

	if lr.N <= 0 {
		return nil, nil, fmt.Errorf("GitHub tarball decompressed stream exceeds %d bytes safety limit", maxGitHubTarballUncompressedBytes)
	}
	if err := gr.Close(); err != nil {
		return nil, nil, fmt.Errorf("invalid GitHub tarball gzip stream: %w", err)
	}
	if len(files) == 0 {
		if ghRef.Subpath != "" {
			return nil, nil, fmt.Errorf("github upstream subpath %q not found or empty in %s/%s@%s: %w",
				ghRef.Subpath, ghRef.Owner, ghRef.Repo, ghRef.Ref, ErrUpstreamMissing)
		}
		return nil, nil, fmt.Errorf("github upstream repository %s/%s@%s contains no skill files: %w",
			ghRef.Owner, ghRef.Repo, ghRef.Ref, ErrUpstreamMissing)
	}
	return files, execModes, nil
}
