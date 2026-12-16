package skill

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wii/senv/internal/env"
	"github.com/wii/senv/internal/storage"
)

type testZipEntry struct {
	name string
	body string
	mode os.FileMode
}

func makeTestZip(t *testing.T, entries []testZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0o644)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create %q: %v", e.name, err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatalf("zip write %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestSkillHubPrivateVaultAuthCrossOriginS3AndFingerprintFastPath(t *testing.T) {
	mgr, store := newTestManager(t)
	key, err := mgr.cryptoKey()
	if err != nil {
		t.Fatalf("cryptoKey: %v", err)
	}
	// 在 senv vault 中写入私有 SkillHub token（不落地到 skill_index.json）
	envMgr := env.NewManagerWithKey(store, key)
	if err := envMgr.AddGroup("work", "work secrets"); err != nil {
		t.Fatalf("envMgr.AddGroup: %v", err)
	}
	const secretToken = "sh_private_token_xyz987"
	if err := envMgr.Set("work", "SKILLHUB_TOKEN", secretToken); err != nil {
		t.Fatalf("envMgr.Set: %v", err)
	}

	var (
		curVersion     = "1.0.0"
		curFingerprint = "sha256:fp-v1"
		curZip         = makeTestZip(t, []testZipEntry{
			{name: "SKILL.md", body: "---\nname: priv-skill\n---\n\n# Private Skill v1\n", mode: 0o644},
			{name: "scripts/run.sh", body: "#!/bin/sh\necho v1\n", mode: 0o755},
			{name: ".skillhub/meta.json", body: `{"ignored":true}`, mode: 0o644},
			{name: ".senv-owned", body: "ignored", mode: 0o644},
		})
		resolveCalls  atomic.Int32
		downloadCalls atomic.Int32
		s3Calls       atomic.Int32
	)

	// 独立端口模拟对象存储（跨源 S3）：一旦收到 Authorization 或 X-API-Key 就返回 400（真实 S3 行为）
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s3Calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
			http.Error(w, "Only one auth mechanism allowed", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("X-Amz-Signature") != "sig-ok" {
			http.Error(w, "missing signature", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(curZip)
	}))
	defer s3Srv.Close()

	// 私有 SkillHub 服务：要求 Bearer token，resolve 返回封装 JSON，download 302 到跨源 S3
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/cli/v1/skills/acme/priv-skill/resolve":
			resolveCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "ok",
				"data": map[string]any{
					"version":     curVersion,
					"fingerprint": curFingerprint,
					"downloadUrl": "/api/cli/v1/skills/acme/priv-skill/versions/" + curVersion + "/download",
				},
			})
		case "/api/cli/v1/skills/acme/priv-skill/versions/" + curVersion + "/download":
			downloadCalls.Add(1)
			http.Redirect(w, r, s3Srv.URL+"/bucket/priv-skill.zip?X-Amz-Signature=sig-ok", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer hubSrv.Close()

	hubURL, _ := url.Parse(hubSrv.URL)
	src := "skillhub+http://" + hubURL.Host + "/acme/priv-skill"

	// 1. 直接从私有 SkillHub 上游 add（无本地 source）
	entry, err := mgr.Add(AddOptions{
		ID:            "priv-skill",
		Group:         "work",
		Upstream:      src,
		UpstreamMount: storage.SkillUpstreamRootMount,
		UpstreamAuth:  "{{env:work:SKILLHUB_TOKEN}}",
	})
	if err != nil {
		t.Fatalf("Add from private skillhub: %v", err)
	}
	if entry.CurrentVersion != "1.0.0" {
		t.Fatalf("CurrentVersion = %q, want 1.0.0", entry.CurrentVersion)
	}
	if len(entry.Upstreams) != 1 || entry.Upstreams[0].LastSyncedFingerprint != "sha256:fp-v1" || entry.Upstreams[0].Auth != "{{env:work:SKILLHUB_TOKEN}}" {
		t.Fatalf("upstreams = %+v", entry.Upstreams)
	}
	if s3Calls.Load() != 1 {
		t.Fatalf("expected 1 s3 download, got %d", s3Calls.Load())
	}

	// 验证 .skillhub/ 与 .senv-owned 被剔除，scripts/run.sh 保留可执行位
	_, archive, _, err := mgr.ArchiveVersion("priv-skill", "")
	if err != nil {
		t.Fatalf("ArchiveVersion: %v", err)
	}
	_, files, execModes, err := ReadArchiveFilesWithModes(archive)
	if err != nil {
		t.Fatalf("ReadArchiveFilesWithModes: %v", err)
	}
	if _, leaked := files[".skillhub/meta.json"]; leaked {
		t.Fatal(".skillhub/meta.json must be stripped from archive")
	}
	if !execModes["scripts/run.sh"] {
		t.Fatal("scripts/run.sh executable bit should be preserved")
	}

	// 2. 再次 check-upstream：fingerprint 一致且本地未改 -> 零下载快判 up-to-date！
	prevDownloads := downloadCalls.Load()
	prevS3 := s3Calls.Load()
	chk1, err := mgr.CheckUpstream(context.Background(), "priv-skill", FetchOptions{})
	if err != nil {
		t.Fatalf("CheckUpstream(fast): %v", err)
	}
	if chk1.Status != UpstreamUpToDate || chk1.Upstreams[0].UpstreamFingerprint != "sha256:fp-v1" {
		t.Fatalf("want up-to-date fast path, got %+v", chk1)
	}
	if downloadCalls.Load() != prevDownloads || s3Calls.Load() != prevS3 {
		t.Fatalf("fingerprint fast path should skip download: dl %d->%d, s3 %d->%d",
			prevDownloads, downloadCalls.Load(), prevS3, s3Calls.Load())
	}

	// 3. 远端发布新版本 1.1.0（fingerprint 变化）-> check-upstream 应下载并返回 outdated + 准确 diff
	curVersion = "1.1.0"
	curFingerprint = "sha256:fp-v2"
	curZip = makeTestZip(t, []testZipEntry{
		{name: "priv-skill-1.1.0/SKILL.md", body: "---\nname: priv-skill\n---\n\n# Private Skill v2\n", mode: 0o644},
		{name: "priv-skill-1.1.0/scripts/run.sh", body: "#!/bin/sh\necho v2\n", mode: 0o755},
		{name: "priv-skill-1.1.0/guide.md", body: "new guide\n", mode: 0o644},
		{name: "priv-skill-1.1.0/.skillhub/ignored.txt", body: "skip me", mode: 0o644},
	})
	chk2, err := mgr.CheckUpstream(context.Background(), "priv-skill", FetchOptions{})
	if err != nil {
		t.Fatalf("CheckUpstream(v2): %v", err)
	}
	if chk2.Status != UpstreamOutdated || chk2.NextVersion != "1.1.0" {
		t.Fatalf("want outdated->1.1.0, got %+v", chk2)
	}
	if len(chk2.Diff.Added) != 1 || chk2.Diff.Added[0] != "guide.md" || len(chk2.Diff.Modified) != 2 {
		t.Fatalf("unexpected diff: %+v", chk2.Diff)
	}

	// 4. PullUpstream 复用 Prepared 结果，落盘 1.1.0 与新 fingerprint
	pulled, err := mgr.PullUpstream(context.Background(), "priv-skill", PullOptions{Prepared: chk2})
	if err != nil {
		t.Fatalf("PullUpstream: %v", err)
	}
	if !pulled.Updated || pulled.NewVersion != "1.1.0" {
		t.Fatalf("pull result = %+v", pulled)
	}
	if pulled.Entry.Upstreams[0].LastSyncedFingerprint != "sha256:fp-v2" {
		t.Fatalf("LastSyncedFingerprint not updated: %+v", pulled.Entry.Upstreams[0])
	}
}

func TestSkillHubCustomSubpathResolveURLCustomHeaderAndEnvAuth(t *testing.T) {
	mgr, _ := newTestManager(t)
	t.Setenv("TEST_PRIVATE_SKILLHUB_KEY", "api-key-secret-42")

	zipBytes := makeTestZip(t, []testZipEntry{
		{name: "SKILL.md", body: "---\nname: sub-ref\n---\n\n# Subpath Reference\n"},
	})

	// 跨源对象存储：拒绝自定义 X-API-Key 泄漏
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
			http.Error(w, "leaked auth header", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer s3Srv.Close()

	// 带反向代理子路径前缀 /hub 的私有实例，且 resolve 直接返回跨源预签名 downloadUrl
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "api-key-secret-42" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/hub/api/v1/skills/internal/doc/resolve" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":      "2.0.0",
				"fingerprint":  "sha256:subpath-v2",
				"download_url": s3Srv.URL + "/presigned/doc.zip",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer hubSrv.Close()

	resolveURL := hubSrv.URL + "/hub/api/v1/skills/internal/doc/resolve"
	if ClassifyUpstream(resolveURL) != UpstreamKindSkillHub {
		t.Fatalf("ClassifyUpstream(%q) = %q, want skillhub", resolveURL, ClassifyUpstream(resolveURL))
	}

	// Reference 模式挂载在 references/doc 下，不要求 frontmatter name == parentID
	entry, err := mgr.Add(AddOptions{
		ID:                 "parent-skill",
		Upstream:           resolveURL,
		UpstreamName:       "doc",
		UpstreamAuth:       "env:TEST_PRIVATE_SKILLHUB_KEY",
		UpstreamAuthHeader: "X-API-Key",
	})
	if err != nil {
		t.Fatalf("Add reference from subpath SkillHub: %v", err)
	}
	if len(entry.Upstreams) != 1 || entry.Upstreams[0].Mount != "references/doc" || entry.Upstreams[0].AuthHeader != "X-API-Key" {
		t.Fatalf("entry upstreams = %+v", entry.Upstreams)
	}

	// 本地手工修改挂载子树 references/doc/SKILL.md，即使远端 fingerprint 未变也必须检出 conflict
	_, curArchive, _, err := mgr.ArchiveVersion("parent-skill", "")
	if err != nil {
		t.Fatalf("ArchiveVersion: %v", err)
	}
	modArchive, err := ReplaceSubtree(curArchive, "references/doc", map[string][]byte{
		"SKILL.md": []byte("---\nname: sub-ref\n---\n\n# Locally edited\n"),
	}, nil)
	if err != nil {
		t.Fatalf("ReplaceSubtree: %v", err)
	}
	if err := mgr.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		return locked.storage.SaveSkillWithKey(entry.NormalizedGroup(), "parent-skill", modArchive, key)
	}); err != nil {
		t.Fatalf("save modified archive: %v", err)
	}
	chk, err := mgr.CheckUpstream(context.Background(), "parent-skill", FetchOptions{})
	if err != nil {
		t.Fatalf("CheckUpstream(conflict): %v", err)
	}
	if chk.Status != UpstreamConflict || !chk.Upstreams[0].LocalModified {
		t.Fatalf("expected conflict after local subtree edit, got %+v", chk)
	}
}

func TestSkillHubAuthFailureDoesNotLeakSecretAndMissingEnvFailsClosed(t *testing.T) {
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer hubSrv.Close()
	hubURL, _ := url.Parse(hubSrv.URL)
	src := "skillhub+http://" + hubURL.Host + "/team/secret-skill"

	// 未配置 auth 时收到 401，报错包含 --auth 提示
	_, err := FetchUpstreamSpec(context.Background(), "secret-skill", storage.SkillUpstream{
		Name:   "hub",
		Source: src,
		Mount:  ".",
	}, FetchOptions{})
	if err == nil || !strings.Contains(err.Error(), "--auth") {
		t.Fatalf("expected 401 hint error, got %v", err)
	}

	// 环境变量未设置：fail-closed，不发匿名请求
	_, err = FetchUpstreamSpec(context.Background(), "secret-skill", storage.SkillUpstream{
		Name:   "hub",
		Source: src,
		Mount:  ".",
		Auth:   "env:DEFINITELY_UNSET_SKILLHUB_TOKEN_XYZ",
	}, FetchOptions{})
	if err == nil || !strings.Contains(err.Error(), "DEFINITELY_UNSET_SKILLHUB_TOKEN_XYZ") {
		t.Fatalf("expected missing env error, got %v", err)
	}

	// 凭据错误时，报错严禁包含 token 明文
	const rawSecret = "super_sensitive_token_do_not_print_999"
	t.Setenv("TEST_FAIL_TOKEN", rawSecret)
	_, err = FetchUpstreamSpec(context.Background(), "secret-skill", storage.SkillUpstream{
		Name:   "hub",
		Source: src,
		Mount:  ".",
		Auth:   "env:TEST_FAIL_TOKEN",
	}, FetchOptions{})
	if err == nil {
		t.Fatal("expected 401 error")
	}
	if strings.Contains(err.Error(), rawSecret) {
		t.Fatalf("error message leaked secret token: %s", err.Error())
	}
}

func TestHTTPUpstreamWithAuthAndZipArchive(t *testing.T) {
	t.Setenv("TEST_HTTP_ZIP_TOKEN", "tok-http-zip")
	zipBytes := makeTestZip(t, []testZipEntry{
		{name: "SKILL.md", body: "---\nname: zip-demo\nversion: 0.3.0\n---\n\n# Zip Demo\n"},
		{name: "ref.md", body: "reference content\n"},
	})
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "auth leaked to CDN", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer cdnSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-http-zip" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, cdnSrv.URL+"/bundle.zip", http.StatusFound)
	}))
	defer apiSrv.Close()

	fetched, err := FetchUpstreamSpec(context.Background(), "zip-demo", storage.SkillUpstream{
		Name:   "zip-demo",
		Source: apiSrv.URL + "/download",
		Mount:  ".",
		Auth:   "env:TEST_HTTP_ZIP_TOKEN",
	}, FetchOptions{})
	if err != nil {
		t.Fatalf("FetchUpstreamSpec HTTP zip: %v", err)
	}
	if fetched.Version != "0.3.0" || len(fetched.Files) != 2 {
		t.Fatalf("fetched = version=%q files=%d", fetched.Version, len(fetched.Files))
	}
}

func TestPackZipBytesSecurityGuards(t *testing.T) {
	// 1. 拒绝 symlink
	symlinkZip := makeTestZip(t, []testZipEntry{
		{name: "SKILL.md", body: "---\nname: demo\n---\n"},
		{name: "link", body: "/etc/passwd", mode: os.ModeSymlink | 0o777},
	})
	if _, err := PackZipBytes(symlinkZip); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink rejection, got %v", err)
	}

	// 2. 拒绝路径穿越 ..
	travZip := makeTestZip(t, []testZipEntry{
		{name: "../escape.txt", body: "evil"},
	})
	if _, err := PackZipBytes(travZip); err == nil {
		t.Fatal("expected traversal rejection")
	}

	// 3. 拒绝超大解压载荷（zip bomb 防护）
	bigBody := strings.Repeat("A", MaxUncompressedArchiveBytes+1024)
	bombZip := makeTestZip(t, []testZipEntry{
		{name: "SKILL.md", body: "---\nname: demo\n---\n"},
		{name: "huge.txt", body: bigBody},
	})
	if _, err := PackZipBytes(bombZip); err == nil {
		t.Fatal("expected zip bomb rejection")
	}

	// 4. 公网明文 skillhub+http 默认拒绝，内网放行
	t.Setenv(allowInsecureUpstreamHTTPEnv, "")
	if _, err := ValidateUpstreamAccess("skillhub+http://public.example.com/ns/slug"); err == nil {
		t.Fatal("public plaintext skillhub+http should be rejected by default")
	}
	if _, err := ValidateUpstreamAccess("skillhub+http://skillhub.lan:8080/ns/slug"); err != nil {
		t.Fatalf("internal skillhub+http should be allowed: %v", err)
	}
	if _, err := ValidateUpstreamAccess("skillhub://public.example.com/ns/slug"); err != nil {
		t.Fatalf("https skillhub:// should be allowed: %v", err)
	}
}

func TestSkillHubAndHTTPRedirectLongPresignedDownloadURL(t *testing.T) {
	t.Setenv("TEST_LONG_PRESIGNED_TOKEN", "tok-long-presigned")
	zipBytes := makeTestZip(t, []testZipEntry{
		{name: "SKILL.md", body: "---\nname: long-url-skill\nversion: 1.0.0\n---\n\n# Long URL Skill\n"},
	})

	// 构造 ~2000 字节的跨源 S3 预签名查询参数（超过旧 1024 字节上限，复现真实 STS/S3 预签名地址）
	longSecurityToken := strings.Repeat("AQoDYXdzEJr", 170) // 1870 bytes
	presignedSuffix := "/bucket/long-url-skill.zip?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Security-Token=" + longSecurityToken + "&X-Amz-Signature=sig-long-ok"

	var s3Hits atomic.Int32
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s3Hits.Add(1)
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "auth leaked to S3", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("X-Amz-Signature") != "sig-long-ok" {
			http.Error(w, "missing signature", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer s3Srv.Close()

	longS3URL := s3Srv.URL + presignedSuffix
	if len(longS3URL) < 1963 {
		t.Fatalf("test presigned URL too short: %d bytes", len(longS3URL))
	}

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-long-presigned" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/cli/v1/skills/acme/direct-s3/resolve":
			// 路径 1：resolve JSON 直接返回超长 S3 预签名 downloadUrl
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":     "1.0.0",
				"fingerprint": "sha256:long-direct",
				"downloadUrl": longS3URL,
			})
		case "/api/cli/v1/skills/acme/redirect-s3/resolve":
			// 路径 2：resolve 返回同源 /download，再 302 跳转至超长 S3 预签名 URL
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":     "1.0.0",
				"fingerprint": "sha256:long-redirect",
				"downloadUrl": "/api/cli/v1/skills/acme/redirect-s3/download",
			})
		case "/api/cli/v1/skills/acme/redirect-s3/download", "/http-redirect-s3":
			http.Redirect(w, r, longS3URL, http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer hubSrv.Close()

	hubURL, _ := url.Parse(hubSrv.URL)

	// 1. SkillHub resolve 直接返回 2000+ 字节 S3 预签名 downloadUrl
	fetched1, err := FetchUpstreamSpec(context.Background(), "long-url-skill", storage.SkillUpstream{
		Name:   "direct",
		Source: "skillhub+http://" + hubURL.Host + "/acme/direct-s3",
		Mount:  ".",
		Auth:   "env:TEST_LONG_PRESIGNED_TOKEN",
	}, FetchOptions{})
	if err != nil {
		t.Fatalf("SkillHub direct long S3 downloadUrl failed: %v", err)
	}
	if fetched1.Version != "1.0.0" || fetched1.Fingerprint != "sha256:long-direct" {
		t.Fatalf("fetched1 = version=%q fp=%q", fetched1.Version, fetched1.Fingerprint)
	}

	// 2. SkillHub download 302 跳转到 2000+ 字节 S3 预签名 URL
	fetched2, err := FetchUpstreamSpec(context.Background(), "long-url-skill", storage.SkillUpstream{
		Name:   "redir",
		Source: "skillhub+http://" + hubURL.Host + "/acme/redirect-s3",
		Mount:  ".",
		Auth:   "env:TEST_LONG_PRESIGNED_TOKEN",
	}, FetchOptions{})
	if err != nil {
		t.Fatalf("SkillHub redirect long S3 URL failed: %v", err)
	}
	if fetched2.Version != "1.0.0" || fetched2.Fingerprint != "sha256:long-redirect" {
		t.Fatalf("fetched2 = version=%q fp=%q", fetched2.Version, fetched2.Fingerprint)
	}

	// 3. 普通 HTTP 上游 302 跳转到 2000+ 字节 S3 预签名 URL
	fetched3, err := FetchUpstreamSpec(context.Background(), "long-url-skill", storage.SkillUpstream{
		Name:   "http-redir",
		Source: hubSrv.URL + "/http-redirect-s3",
		Mount:  ".",
		Auth:   "env:TEST_LONG_PRESIGNED_TOKEN",
	}, FetchOptions{})
	if err != nil {
		t.Fatalf("HTTP upstream redirect long S3 URL failed: %v", err)
	}
	if fetched3.Version != "1.0.0" {
		t.Fatalf("fetched3 = version=%q", fetched3.Version)
	}

	if s3Hits.Load() != 3 {
		t.Fatalf("expected 3 S3 downloads, got %d", s3Hits.Load())
	}
}

func TestValidateUpstreamHTTPTargetSecurityGuards(t *testing.T) {
	t.Setenv(allowInsecureUpstreamHTTPEnv, "")

	// 允许长达 maxUpstreamHTTPURLLen（16 KiB）的 HTTPS 预签名 URL
	prefix := "https://s3.ap-east-1.amazonaws.com/bucket/skill.zip?X-Amz-Security-Token="
	atLimit := prefix + strings.Repeat("a", maxUpstreamHTTPURLLen-len(prefix))
	if len(atLimit) != maxUpstreamHTTPURLLen {
		t.Fatalf("len(atLimit) = %d, want %d", len(atLimit), maxUpstreamHTTPURLLen)
	}
	if _, err := validateUpstreamHTTPTarget(atLimit); err != nil {
		t.Fatalf("URL at %d bytes should pass: %v", maxUpstreamHTTPURLLen, err)
	}
	if _, err := validateUpstreamHTTPTarget(atLimit + "x"); err == nil {
		t.Fatalf("URL exceeding %d bytes should fail", maxUpstreamHTTPURLLen)
	}

	// 内网明文 HTTP 放行，公网明文 HTTP 默认拒绝
	if _, err := validateUpstreamHTTPTarget("http://127.0.0.1:9000/bucket/a.zip?" + strings.Repeat("k=v&", 500)); err != nil {
		t.Fatalf("internal long http URL should pass: %v", err)
	}
	if _, err := validateUpstreamHTTPTarget("http://s3.example.com/bucket/a.zip?X-Amz-Security-Token=secret_tok"); err == nil {
		t.Fatal("public plaintext http URL should be rejected by default")
	} else if strings.Contains(err.Error(), "secret_tok") {
		t.Fatalf("error should not leak query token: %v", err)
	}

	// 拒绝非 http(s) scheme、userinfo、控制字符、空值
	invalidTargets := []string{
		"",
		"skillhub://hub.example.com/ns/slug",
		"file:///etc/passwd",
		"ftp://example.com/a.zip",
		"/etc/passwd",
		"https://user:pass@s3.example.com/a.zip",
		"https://s3.example.com/a.zip\r\nX-Inject: 1",
		"https:///no-host",
	}
	for _, raw := range invalidTargets {
		if _, err := validateUpstreamHTTPTarget(raw); err == nil {
			t.Errorf("validateUpstreamHTTPTarget(%q) should fail", raw)
		}
	}
}
