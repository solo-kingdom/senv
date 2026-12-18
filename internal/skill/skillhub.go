package skill

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/wii/senv/internal/storage"
)

const (
	// maxSkillHubResolveBytes 限制 SkillHub resolve JSON 响应体的最大读取字节数（1 MiB）。
	maxSkillHubResolveBytes = 1 << 20
)

var skillHubResolvePathRE = regexp.MustCompile(`(?i)^(?:/.*)?/api/(?:cli/)?v1/skills/[^/]+/[^/]+/resolve$`)

type skillHubResolved struct {
	ResolveURL  *url.URL
	DownloadURL *url.URL
	Version     string
	Fingerprint string
}

func isSkillHubURI(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "skillhub://") ||
		strings.HasPrefix(lower, "skillhub+https://") ||
		strings.HasPrefix(lower, "skillhub+http://")
}

func isSkillHubResolveHTTPURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return false
	}
	return skillHubResolvePathRE.MatchString(strings.TrimRight(u.Path, "/"))
}

// buildSkillHubResolveURL 将规范化后的 SkillHub 上游地址转换为实际的 HTTP(S) resolve 端点：
//   - skillhub://host/ns/slug[@ver]        -> https://host/api/cli/v1/skills/ns/slug/resolve[?version=ver]
//   - skillhub+https://host/ns/slug[@ver]  -> https://host/api/cli/v1/skills/ns/slug/resolve[?version=ver]
//   - skillhub+http://host/ns/slug[@ver]   -> http://host/api/cli/v1/skills/ns/slug/resolve[?version=ver]
//   - http(s)://.../api/[cli/]v1/skills/ns/slug/resolve -> 原样返回
func buildSkillHubResolveURL(normSource string) (*url.URL, error) {
	u, err := url.Parse(normSource)
	if err != nil {
		return nil, fmt.Errorf("invalid skillhub upstream %q: %w", normSource, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "http" || scheme == "https" {
		if !skillHubResolvePathRE.MatchString(strings.TrimRight(u.Path, "/")) {
			return nil, fmt.Errorf("URL %q is not a SkillHub resolve endpoint", normSource)
		}
		return u, nil
	}

	var targetScheme string
	switch scheme {
	case "skillhub", "skillhub+https":
		targetScheme = "https"
	case "skillhub+http":
		targetScheme = "http"
	default:
		return nil, fmt.Errorf("unsupported skillhub scheme %q", u.Scheme)
	}

	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid skillhub upstream %q: expected /<namespace>/<slug>[@version]", normSource)
	}
	ns := parts[0]
	slug, ver, hasAt := strings.Cut(parts[1], "@")
	out := &url.URL{
		Scheme: targetScheme,
		Host:   u.Host,
		Path:   "/api/cli/v1/skills/" + url.PathEscape(ns) + "/" + url.PathEscape(slug) + "/resolve",
	}
	if hasAt && ver != "" {
		q := url.Values{}
		q.Set("version", ver)
		out.RawQuery = q.Encode()
	}
	return out, nil
}

func defaultPortForScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

// sameOrigin 判断两个 HTTP(S) URL 是否严格同源（scheme、hostname 与归一化端口均一致）。
func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	if !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	pa := a.Port()
	if pa == "" {
		pa = defaultPortForScheme(a.Scheme)
	}
	pb := b.Port()
	if pb == "" {
		pb = defaultPortForScheme(b.Scheme)
	}
	return pa == pb
}

// resolveUpstreamAuth 解析上游配置的凭据引用为实际 HTTP 请求头键值。
// 绝不将解析后的明文凭据拼入错误信息。
func resolveUpstreamAuth(spec storage.SkillUpstream, opts FetchOptions) (headerName, headerValue string, err error) {
	authRef := strings.TrimSpace(spec.Auth)
	if authRef == "" {
		return "", "", nil
	}
	var secret string
	switch {
	case strings.HasPrefix(authRef, "env:"):
		varName := strings.TrimPrefix(authRef, "env:")
		val, ok := os.LookupEnv(varName)
		if !ok || strings.TrimSpace(val) == "" {
			return "", "", fmt.Errorf("upstream %q auth %s: environment variable %s is not set or empty", spec.Name, authRef, varName)
		}
		secret = strings.TrimSpace(val)
	case strings.HasPrefix(authRef, "{{"):
		if opts.SecretResolver == nil {
			return "", "", fmt.Errorf("upstream %q auth %s: vault secret resolver is unavailable", spec.Name, authRef)
		}
		val, rerr := opts.SecretResolver(authRef)
		if rerr != nil {
			return "", "", fmt.Errorf("upstream %q auth %s: %w", spec.Name, authRef, rerr)
		}
		secret = strings.TrimSpace(val)
		if secret == "" {
			return "", "", fmt.Errorf("upstream %q auth %s resolved to empty value", spec.Name, authRef)
		}
	default:
		return "", "", fmt.Errorf("upstream %q has unsupported auth reference %q", spec.Name, authRef)
	}

	if strings.ContainsAny(secret, "\r\n") {
		return "", "", fmt.Errorf("upstream %q auth %s resolved to value containing newline characters", spec.Name, authRef)
	}

	hdr := strings.TrimSpace(spec.AuthHeader)
	if hdr == "" || strings.EqualFold(hdr, "authorization") {
		if hasAuthSchemePrefix(secret) {
			return "Authorization", secret, nil
		}
		return "Authorization", "Bearer " + secret, nil
	}
	return hdr, secret, nil
}

func hasAuthSchemePrefix(v string) bool {
	lower := strings.ToLower(v)
	return strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "basic ")
}

// newUpstreamHTTPClient 克隆基础 client 并注入安全重定向校验：
//   - 每跳都须通过 validateUpstreamHTTPTarget（仅 http/https、禁 HTTPS 降级公网明文 HTTP、禁 userinfo、放行预签名长 URL）；
//   - 若携带认证且目标跨源（如 302 到对象存储 S3/OSS），显式剥离 Authorization 与自定义认证头。
func newUpstreamHTTPClient(baseClient *http.Client, authOrigin *url.URL, authHeader string) *http.Client {
	if baseClient == nil {
		baseClient = &http.Client{Timeout: defaultUpstreamHTTPTimeout}
	}
	client := *baseClient
	origCheckRedirect := baseClient.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxUpstreamRedirects {
			return fmt.Errorf("stopped after %d redirects", maxUpstreamRedirects)
		}
		if _, err := validateUpstreamHTTPTarget(req.URL.String()); err != nil {
			return fmt.Errorf("redirect target rejected: %w", err)
		}
		if authHeader != "" && (authOrigin == nil || !sameOrigin(authOrigin, req.URL)) {
			req.Header.Del("Authorization")
			req.Header.Del(authHeader)
		}
		if origCheckRedirect != nil {
			return origCheckRedirect(req, via)
		}
		return nil
	}
	return &client
}

type skillHubPayload struct {
	Version        string `json:"version"`
	Fingerprint    string `json:"fingerprint"`
	DownloadURL    string `json:"downloadUrl"`
	DownloadURLAlt string `json:"download_url"`
}

func (p skillHubPayload) effectiveDownloadURL() string {
	if s := strings.TrimSpace(p.DownloadURL); s != "" {
		return s
	}
	return strings.TrimSpace(p.DownloadURLAlt)
}

type skillHubEnvelope struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	Msg     string          `json:"msg"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
	skillHubPayload
}

func parseSkillHubResolveBody(body []byte) (version, fingerprint, downloadURL string, err error) {
	var env skillHubEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return "", "", "", fmt.Errorf("decode SkillHub resolve JSON: %w", err)
	}

	// 若外层带非成功 code（如 {"code": 401, "message": "..."}），优先报错。
	if len(env.Code) > 0 && string(env.Code) != "null" {
		codeStr := strings.Trim(strings.TrimSpace(string(env.Code)), `"`)
		if codeStr != "" && codeStr != "0" && codeStr != "200" && !strings.EqualFold(codeStr, "ok") {
			msg := strings.TrimSpace(env.Message)
			if msg == "" {
				msg = strings.TrimSpace(env.Msg)
			}
			if msg == "" {
				msg = strings.TrimSpace(env.Error)
			}
			if msg != "" {
				return "", "", "", fmt.Errorf("SkillHub resolve failed (code=%s): %s", codeStr, msg)
			}
			return "", "", "", fmt.Errorf("SkillHub resolve failed (code=%s)", codeStr)
		}
	}

	payload := env.skillHubPayload
	if len(env.Data) > 0 && string(env.Data) != "null" {
		var nested skillHubPayload
		if uerr := json.Unmarshal(env.Data, &nested); uerr == nil {
			if payload.Version == "" {
				payload.Version = nested.Version
			}
			if payload.Fingerprint == "" {
				payload.Fingerprint = nested.Fingerprint
			}
			if payload.effectiveDownloadURL() == "" {
				payload.DownloadURL = nested.effectiveDownloadURL()
			}
		}
	}

	ver := strings.TrimSpace(payload.Version)
	fp := strings.TrimSpace(payload.Fingerprint)
	dl := payload.effectiveDownloadURL()
	if ver == "" && fp == "" && dl == "" {
		return "", "", "", fmt.Errorf("SkillHub resolve JSON missing version/fingerprint/downloadUrl")
	}
	return ver, fp, dl, nil
}

func resolveSkillHub(ctx context.Context, normSource string, spec storage.SkillUpstream, opts FetchOptions) (*skillHubResolved, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resolveURL, err := buildSkillHubResolveURL(normSource)
	if err != nil {
		return nil, err
	}
	if _, err := validateUpstreamHTTPTarget(resolveURL.String()); err != nil {
		return nil, err
	}

	authHdr, authVal, err := resolveUpstreamAuth(spec, opts)
	if err != nil {
		return nil, err
	}

	client := newUpstreamHTTPClient(opts.HTTPClient, resolveURL, authHdr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resolveURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build SkillHub resolve request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if authHdr != "" {
		req.Header.Set(authHdr, authVal)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("resolve SkillHub upstream %q: %w", normSource, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && strings.TrimSpace(spec.Auth) == "" {
			return nil, fmt.Errorf("resolve SkillHub upstream %q: HTTP %d %s (hint: bind --auth {{env:group:key}} or env:VAR_NAME for private SkillHub)",
				normSource, resp.StatusCode, resp.Status)
		}
		return nil, fmt.Errorf("resolve SkillHub upstream %q: HTTP %d %s", normSource, resp.StatusCode, resp.Status)
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return nil, fmt.Errorf("resolve SkillHub upstream %q: unexpected Content-Type %q (expected JSON)", normSource, resp.Header.Get("Content-Type"))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSkillHubResolveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read SkillHub resolve %q: %w", normSource, err)
	}
	if len(body) > maxSkillHubResolveBytes {
		return nil, fmt.Errorf("SkillHub resolve response exceeds %d bytes", maxSkillHubResolveBytes)
	}

	ver, fp, dlRaw, err := parseSkillHubResolveBody(body)
	if err != nil {
		return nil, fmt.Errorf("resolve SkillHub upstream %q: %w", normSource, err)
	}

	var downloadURL *url.URL
	if dlRaw != "" {
		parsedDL, perr := url.Parse(dlRaw)
		if perr != nil {
			return nil, fmt.Errorf("SkillHub resolve returned invalid downloadUrl %q: %w", dlRaw, perr)
		}
		downloadURL = resolveURL.ResolveReference(parsedDL)
	} else {
		fallback := *resolveURL
		fallback.Path = strings.TrimSuffix(strings.TrimRight(fallback.Path, "/"), "/resolve") + "/download"
		downloadURL = &fallback
	}
	if _, err := validateUpstreamHTTPTarget(downloadURL.String()); err != nil {
		return nil, fmt.Errorf("SkillHub download URL rejected: %w", err)
	}

	return &skillHubResolved{
		ResolveURL:  resolveURL,
		DownloadURL: downloadURL,
		Version:     ver,
		Fingerprint: fp,
	}, nil
}

func downloadSkillHubArchive(ctx context.Context, resolved *skillHubResolved, spec storage.SkillUpstream, opts FetchOptions) ([]byte, string, error) {
	files, execModes, ver, err := downloadSkillHubFilesWithLimits(ctx, resolved, spec, opts, BundledFetchLimits)
	if err != nil {
		return nil, "", err
	}
	archive, err := PackFiles(files, execModes)
	if err != nil {
		return nil, "", fmt.Errorf("unpack SkillHub archive %q: %w", spec.Source, err)
	}
	return archive, ver, nil
}

func downloadSkillHubFilesWithLimits(ctx context.Context, resolved *skillHubResolved, spec storage.SkillUpstream, opts FetchOptions, limits FetchLimits) (map[string][]byte, map[string]bool, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if resolved == nil || resolved.DownloadURL == nil {
		return nil, nil, "", fmt.Errorf("SkillHub download URL is missing")
	}
	maxTotal := limits.MaxTotalBytes
	if maxTotal <= 0 {
		maxTotal = MaxUncompressedArchiveBytes
	}

	authHdr, authVal, err := resolveUpstreamAuth(spec, opts)
	if err != nil {
		return nil, nil, "", err
	}

	client := newUpstreamHTTPClient(opts.HTTPClient, resolved.ResolveURL, authHdr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resolved.DownloadURL.String(), nil)
	if err != nil {
		return nil, nil, "", fmt.Errorf("build SkillHub download request: %w", err)
	}
	req.Header.Set("Accept", "application/zip, application/octet-stream, */*;q=0.1")
	// 仅在下载目标与 SkillHub registry 严格同源时附带认证头；跨源预签名 URL（S3/OSS）绝不带头。
	if authHdr != "" && sameOrigin(resolved.ResolveURL, resolved.DownloadURL) {
		req.Header.Set(authHdr, authVal)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, "", fmt.Errorf("download SkillHub archive %q: %w", spec.Source, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, "", fmt.Errorf("download SkillHub archive %q: HTTP %d %s", spec.Source, resp.StatusCode, resp.Status)
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") || strings.Contains(ct, "application/json") {
		return nil, nil, "", fmt.Errorf("download SkillHub archive %q: unexpected Content-Type %q (expected zip archive)", spec.Source, resp.Header.Get("Content-Type"))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTotal+1))
	if err != nil {
		return nil, nil, "", fmt.Errorf("read SkillHub archive %q: %w", spec.Source, err)
	}
	if int64(len(body)) > maxTotal {
		return nil, nil, "", errLimitExceeded(maxTotal, int64(len(body)), "")
	}

	files, execModes, err := extractDownloadedFilesWithLimits(body, ct, limits)
	if err != nil {
		return nil, nil, "", fmt.Errorf("unpack SkillHub archive %q: %w", spec.Source, err)
	}

	ver := resolved.Version
	if ver == "" {
		ver = strings.TrimSpace(resp.Header.Get("X-Skill-Version"))
	}
	return files, execModes, ver, nil
}

// withSkillHubPinnedVersion 将不带 @version 的 SkillHub URI 绑定到指定版本（已显式带 @version 时保持原样）。
func withSkillHubPinnedVersion(rawSource, version string) string {
	ver := strings.TrimSpace(version)
	if ver == "" {
		return rawSource
	}
	u, err := url.Parse(rawSource)
	if err != nil {
		return rawSource
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "http" || scheme == "https" {
		q := u.Query()
		if q.Get("version") != "" {
			return rawSource
		}
		q.Set("version", ver)
		u.RawQuery = q.Encode()
		return u.String()
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 || strings.Contains(parts[1], "@") {
		return rawSource
	}
	return rawSource + "@" + ver
}

// packDownloadedBytes 按响应内容特征将下载字节归一化为确定性 ustar tar.gz：
//   - zip（application/zip 或 PK 魔数）走安全内存解包 PackZipBytes；
//   - gzip tar（1f 8b 魔数）走白名单校验后重打确定性 tar.gz；
//   - 其余按单文件 SKILL.md 打包。
func packDownloadedBytes(body []byte, lowerContentType string) ([]byte, error) {
	files, execModes, err := extractDownloadedFilesWithLimits(body, lowerContentType, BundledFetchLimits)
	if err != nil {
		return nil, err
	}
	return PackFiles(files, execModes)
}

func extractDownloadedFilesWithLimits(body []byte, lowerContentType string, limits FetchLimits) (map[string][]byte, map[string]bool, error) {
	if strings.Contains(lowerContentType, "application/zip") ||
		strings.Contains(lowerContentType, "application/x-zip") ||
		isZipArchive(body) {
		return extractZipFilesWithLimits(body, limits)
	}
	if isGzipArchive(body) {
		if limits.MaxTotalBytes <= MaxUncompressedArchiveBytes {
			if _, err := Inspect(body); err != nil {
				return nil, nil, err
			}
			_, files, execModes, err := ReadArchiveFilesWithModes(body)
			if err != nil {
				return nil, nil, err
			}
			return files, execModes, nil
		}
		return extractGzipTarFilesWithLimits(body, limits)
	}
	return map[string][]byte{SkillFileName: body}, map[string]bool{}, nil
}
