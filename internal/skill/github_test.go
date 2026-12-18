package skill

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wii/senv/internal/env"
	"github.com/wii/senv/internal/storage"
)

type testTarEntry struct {
	name     string
	body     string
	mode     int64
	typeflag byte
	linkname string
}

func makeTestTarGz(t *testing.T, entries []testTarEntry) []byte {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			if strings.HasSuffix(e.name, "/") {
				tf = tar.TypeDir
			} else {
				tf = tar.TypeReg
			}
		}
		if tf == tar.TypeXGlobalHeader {
			hdr := &tar.Header{
				Typeflag:   tar.TypeXGlobalHeader,
				PAXRecords: map[string]string{"comment": "github-commit"},
			}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatalf("tar write global header: %v", err)
			}
			continue
		}
		mode := e.mode
		if mode == 0 {
			if tf == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: tf,
			Mode:     mode,
			Linkname: e.linkname,
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %q: %v", e.name, err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("tar write body %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(tarBuf.Bytes()); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return gzBuf.Bytes()
}

func TestClassifyAndParseGitHubUpstream(t *testing.T) {
	if got := ClassifyUpstream("github://solo-kingdom/senv/.agents/skills/senv-cli"); got != UpstreamKindGitHub {
		t.Fatalf("ClassifyUpstream(github://) = %q, want github", got)
	}
	if got := ClassifyUpstream("https://github.com/sunzhenkai/solo-skills/tree/main/skills/taskrail"); got != UpstreamKindGitHub {
		t.Fatalf("ClassifyUpstream(tree URL) = %q, want github", got)
	}
	if got := ClassifyUpstream("https://github.com/sunzhenkai/solo-skills/blob/main/skills/taskrail/SKILL.md"); got != UpstreamKindHTTP {
		t.Fatalf("ClassifyUpstream(blob URL) = %q, want http", got)
	}

	ref, err := parseGitHubUpstream("github://solo-kingdom/senv/.agents/skills/senv-cli")
	if err != nil {
		t.Fatalf("parseGitHubUpstream: %v", err)
	}
	if ref.Owner != "solo-kingdom" || ref.Repo != "senv" || ref.Subpath != ".agents/skills/senv-cli" || ref.Ref != "HEAD" {
		t.Fatalf("unexpected ref: %+v", ref)
	}

	ref2, err := parseGitHubUpstream("https://github.com/mattpocock/skills/tree/main/skills/engineering/codebase-design")
	if err != nil {
		t.Fatalf("parseGitHubUpstream tree URL: %v", err)
	}
	if ref2.Owner != "mattpocock" || ref2.Repo != "skills" || ref2.Subpath != "skills/engineering/codebase-design" || ref2.Ref != "main" {
		t.Fatalf("unexpected ref2: %+v", ref2)
	}
}

func TestGitHubUpstreamFetchFastPathRedirectAuthStrippingAndPull(t *testing.T) {
	mgr, store := newTestManager(t)
	key, err := mgr.cryptoKey()
	if err != nil {
		t.Fatalf("cryptoKey: %v", err)
	}
	envMgr := env.NewManagerWithKey(store, key)
	if err := envMgr.AddGroup("dev", "dev secrets"); err != nil {
		t.Fatalf("envMgr.AddGroup: %v", err)
	}

	const envToken = "dummy-env-token-for-test"
	t.Setenv("GITHUB_TOKEN", envToken)
	t.Setenv("GH_TOKEN", "")

	sha1 := strings.Repeat("a", 40)
	sha2 := strings.Repeat("b", 40)
	curSHA := sha1
	curTarball := makeTestTarGz(t, []testTarEntry{
		{name: "pax_global_header", typeflag: tar.TypeXGlobalHeader},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/", typeflag: tar.TypeDir},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/.agents/skills/senv-cli/", typeflag: tar.TypeDir},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/.agents/skills/senv-cli/SKILL.md", body: "---\nname: senv-cli\nmetadata:\n  version: \"1.0\"\n---\n# senv v1\n"},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/.agents/skills/senv-cli/scripts/run.sh", body: "#!/bin/sh\necho v1\n", mode: 0o755},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/.agents/skills/senv-cli/.senv-owned", body: "ignored"},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/.agents/skills/senv-cli/.skillhub/meta.json", body: "{}"},
		{name: "solo-kingdom-senv-" + sha1[:7] + "/.agents/skills/senv-cli/__MACOSX/._SKILL.md", body: "junk"},
	})

	var (
		shaCalls      atomic.Int32
		tarballCalls  atomic.Int32
		codeloadCalls atomic.Int32
		wantAuthHdr   = "Bearer " + envToken
	)

	// 独立端口模拟 codeload.github.com：跨源重定向绝不能携带 Authorization 头
	codeloadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		codeloadCalls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Custom-Token") != "" {
			http.Error(w, "auth header leaked across origin", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(curTarball)
	}))
	defer codeloadSrv.Close()

	// 模拟 api.github.com：要求同源携带 GITHUB_TOKEN，tarball 302 跳转至 codeloadSrv
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "senv" {
			http.Error(w, "missing User-Agent", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != wantAuthHdr {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/solo-kingdom/senv/commits/HEAD":
			shaCalls.Add(1)
			if r.Header.Get("Accept") != "application/vnd.github.sha" {
				http.Error(w, "unexpected Accept", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			_, _ = w.Write([]byte(curSHA + "\n"))
		case "/repos/solo-kingdom/senv/tarball/" + sha1, "/repos/solo-kingdom/senv/tarball/" + sha2:
			tarballCalls.Add(1)
			http.Redirect(w, r, codeloadSrv.URL+"/archive/"+curSHA+".tar.gz", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	fetchOpts := FetchOptions{
		HTTPClient:    apiSrv.Client(),
		GitHubAPIBase: apiSrv.URL,
	}

	// 1. 直接从 github:// 上游（含 .agents 点目录段）入库
	entry, err := mgr.Add(AddOptions{
		ID:            "senv-cli",
		Group:         "public",
		Upstream:      "github://solo-kingdom/senv/.agents/skills/senv-cli",
		UpstreamMount: storage.SkillUpstreamRootMount,
		UpstreamSet:   true,
		Fetch:         fetchOpts,
	})
	if err != nil {
		t.Fatalf("mgr.Add github upstream: %v", err)
	}
	if entry.CurrentVersion != "1.0" {
		t.Fatalf("CurrentVersion = %q, want 1.0", entry.CurrentVersion)
	}
	if len(entry.Upstreams) != 1 || entry.Upstreams[0].LastSyncedFingerprint != sha1 {
		t.Fatalf("LastSyncedFingerprint = %+v, want %s", entry.Upstreams, sha1)
	}
	if shaCalls.Load() != 1 || tarballCalls.Load() != 1 || codeloadCalls.Load() != 1 {
		t.Fatalf("calls after add = sha:%d tarball:%d codeload:%d", shaCalls.Load(), tarballCalls.Load(), codeloadCalls.Load())
	}

	// 验证可执行位保留且忽略文件未入包
	_, arc, _, err := mgr.ArchiveVersion("senv-cli", "")
	if err != nil {
		t.Fatalf("ArchiveVersion: %v", err)
	}
	_, files, execModes, err := ReadArchiveFilesWithModes(arc)
	if err != nil {
		t.Fatalf("ReadArchiveFilesWithModes: %v", err)
	}
	if !execModes["scripts/run.sh"] {
		t.Fatalf("scripts/run.sh lost executable bit")
	}
	if _, hasIgnored := files[".senv-owned"]; hasIgnored {
		t.Fatalf(".senv-owned should be ignored")
	}
	if _, hasMeta := files[".skillhub/meta.json"]; hasMeta {
		t.Fatalf(".skillhub/meta.json should be ignored")
	}

	// 2. 零下载快判：SHA 与本地子树未变，check-upstream 仅发 1 次 SHA 请求，0 次 tarball 下载
	res, err := mgr.CheckUpstreamWithOptions(context.Background(), "senv-cli", CheckOptions{Fetch: fetchOpts})
	if err != nil {
		t.Fatalf("CheckUpstream fast-path: %v", err)
	}
	if res.Status != UpstreamUpToDate {
		t.Fatalf("fast-path status = %s, want up-to-date (err=%s)", res.Status, res.Error)
	}
	if shaCalls.Load() != 2 || tarballCalls.Load() != 1 || codeloadCalls.Load() != 1 {
		t.Fatalf("fast-path should not download tarball: sha:%d tarball:%d codeload:%d", shaCalls.Load(), tarballCalls.Load(), codeloadCalls.Load())
	}

	// 3. 上游有新 commit：check 发现 outdated，pull 写入新版本并更新 LastSyncedFingerprint
	curSHA = sha2
	curTarball = makeTestTarGz(t, []testTarEntry{
		{name: "solo-kingdom-senv-" + sha2[:7] + "/.agents/skills/senv-cli/SKILL.md", body: "---\nname: senv-cli\nmetadata:\n  version: \"1.1\"\n---\n# senv v2\n"},
		{name: "solo-kingdom-senv-" + sha2[:7] + "/.agents/skills/senv-cli/scripts/run.sh", body: "#!/bin/sh\necho v2\n", mode: 0o755},
	})
	pulled, err := mgr.PullUpstream(context.Background(), "senv-cli", PullOptions{Fetch: fetchOpts})
	if err != nil {
		t.Fatalf("PullUpstream: %v", err)
	}
	if !pulled.Updated || pulled.NewVersion != "1.1" {
		t.Fatalf("pulled = %+v", pulled)
	}
	if pulled.Entry.Upstreams[0].LastSyncedFingerprint != sha2 {
		t.Fatalf("updated fingerprint = %q, want %s", pulled.Entry.Upstreams[0].LastSyncedFingerprint, sha2)
	}
	if tarballCalls.Load() != 2 || codeloadCalls.Load() != 2 {
		t.Fatalf("calls after pull = tarball:%d codeload:%d", tarballCalls.Load(), codeloadCalls.Load())
	}

	// 4. 显式 --auth 优先于 GITHUB_TOKEN 且缺失时 fail-closed
	if _, err := FetchUpstreamSpec(context.Background(), "senv-cli", storage.SkillUpstream{
		Name:   "senv-cli",
		Source: "github://solo-kingdom/senv/.agents/skills/senv-cli",
		Mount:  ".",
		Auth:   "env:MISSING_GH_PAT_FOR_TEST",
	}, fetchOpts); err == nil || !strings.Contains(err.Error(), "MISSING_GH_PAT_FOR_TEST") {
		t.Fatalf("explicit missing --auth must fail-closed, got: %v", err)
	}

	// 显式 vault 引用认证覆盖环境变量
	const vaultToken = "dummy-vault-token-for-test"
	if err := envMgr.Set("dev", "GH_PAT", vaultToken); err != nil {
		t.Fatalf("envMgr.Set: %v", err)
	}
	wantAuthHdr = "Bearer " + vaultToken
	vaultOpts := mgr.withDefaultFetchOptions(fetchOpts)
	if _, err := FetchUpstreamSpec(context.Background(), "senv-cli", storage.SkillUpstream{
		Name:   "senv-cli",
		Source: "github://solo-kingdom/senv/.agents/skills/senv-cli",
		Mount:  ".",
		Auth:   "{{env:dev:GH_PAT}}",
	}, vaultOpts); err != nil {
		t.Fatalf("explicit vault auth failed: %v", err)
	}
}

func TestGitHubUpstreamBatchCacheAndConcurrency(t *testing.T) {
	mgr, _ := newTestManager(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	const skillCount = 26
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)

	buildTarball := func(sha, ver string) []byte {
		entries := []testTarEntry{
			{name: "pax_global_header", typeflag: tar.TypeXGlobalHeader},
			{name: "org-mono-" + sha[:7] + "/", typeflag: tar.TypeDir},
		}
		for i := 0; i < skillCount; i++ {
			id := fmt.Sprintf("skill-%02d", i)
			entries = append(entries, testTarEntry{
				name: fmt.Sprintf("org-mono-%s/skills/%s/SKILL.md", sha[:7], id),
				body: fmt.Sprintf("---\nname: %s\nversion: %q\n---\n# %s %s\n", id, ver, id, ver),
			})
		}
		return makeTestTarGz(t, entries)
	}

	curSHA := sha1
	curTarball := buildTarball(sha1, "1.0.0")
	var shaCalls, tarballCalls atomic.Int32

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/mono/commits/main":
			shaCalls.Add(1)
			// 测试 JSON 响应兼容性
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": curSHA})
		case "/repos/org/mono/tarball/" + sha1, "/repos/org/mono/tarball/" + sha2:
			tarballCalls.Add(1)
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(curTarball)
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	// 1. 同一批次共享缓存批量入库 26 个同仓 skill：仅 1 次 SHA + 1 次 tarball
	addCache := NewUpstreamFetchCache()
	addOpts := FetchOptions{
		HTTPClient:    apiSrv.Client(),
		GitHubAPIBase: apiSrv.URL,
		Cache:         addCache,
	}
	for i := 0; i < skillCount; i++ {
		id := fmt.Sprintf("skill-%02d", i)
		src := fmt.Sprintf("github://org/mono/skills/%s@main", id)
		if i == 0 {
			// 同时验证浏览器 tree URL 与 github:// 共享同一个仓库缓存键
			src = fmt.Sprintf("https://github.com/org/mono/tree/main/skills/%s", id)
		}
		if _, err := mgr.Add(AddOptions{
			ID:            id,
			Group:         "public",
			Upstream:      src,
			UpstreamMount: storage.SkillUpstreamRootMount,
			UpstreamSet:   true,
			Fetch:         addOpts,
		}); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	if shaCalls.Load() != 1 || tarballCalls.Load() != 1 {
		t.Fatalf("26 skills in same repo should issue 1 SHA + 1 tarball, got sha:%d tarball:%d", shaCalls.Load(), tarballCalls.Load())
	}

	// 2. 全量 check-upstream（新批次缓存，上游未变）：仅 1 次 SHA + 0 次 tarball
	checkCache := NewUpstreamFetchCache()
	checkOpts := FetchOptions{
		HTTPClient:    apiSrv.Client(),
		GitHubAPIBase: apiSrv.URL,
		Cache:         checkCache,
	}
	for i := 0; i < skillCount; i++ {
		id := fmt.Sprintf("skill-%02d", i)
		res, err := mgr.CheckUpstreamWithOptions(context.Background(), id, CheckOptions{Fetch: checkOpts})
		if err != nil {
			t.Fatalf("check %s: %v", id, err)
		}
		if res.Status != UpstreamUpToDate {
			t.Fatalf("check %s status = %s, want up-to-date", id, res.Status)
		}
	}
	if shaCalls.Load() != 2 || tarballCalls.Load() != 1 {
		t.Fatalf("fast-path batch check should issue 1 SHA + 0 tarball, total sha:%d tarball:%d", shaCalls.Load(), tarballCalls.Load())
	}

	// 3. 上游发新 commit，并发检查 26 个 skill（验证缓存线程安全）：总共仅新增 1 次 SHA + 1 次 tarball（或因并发首波最多几个，串行验证精确 1 次）
	curSHA = sha2
	curTarball = buildTarball(sha2, "2.0.0")
	updateCache := NewUpstreamFetchCache()
	updateOpts := FetchOptions{
		HTTPClient:    apiSrv.Client(),
		GitHubAPIBase: apiSrv.URL,
		Cache:         updateCache,
	}
	for i := 0; i < skillCount; i++ {
		id := fmt.Sprintf("skill-%02d", i)
		res, err := mgr.CheckUpstreamWithOptions(context.Background(), id, CheckOptions{Fetch: updateOpts})
		if err != nil {
			t.Fatalf("check updated %s: %v", id, err)
		}
		if res.Status != UpstreamOutdated {
			t.Fatalf("check updated %s status = %s, want outdated", id, res.Status)
		}
	}
	if shaCalls.Load() != 3 || tarballCalls.Load() != 2 {
		t.Fatalf("updated batch check should issue +1 SHA +1 tarball, total sha:%d tarball:%d", shaCalls.Load(), tarballCalls.Load())
	}

	// 并发命中已热缓存无数据竞争
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := fmt.Sprintf("skill-%02d", idx)
			_, _ = mgr.CheckUpstreamWithOptions(context.Background(), id, CheckOptions{Fetch: updateOpts})
		}(i)
	}
	wg.Wait()
	if shaCalls.Load() != 3 || tarballCalls.Load() != 2 {
		t.Fatalf("warm cache concurrent hits should not trigger extra HTTP calls: sha:%d tarball:%d", shaCalls.Load(), tarballCalls.Load())
	}
}

func TestGitHubTarballMonorepoIsolationAndSecurity(t *testing.T) {
	// 1. monorepo 中无关目录含 symlink 与超大文件（>8 MiB），不误伤目标 subpath
	bigPayload := strings.Repeat("X", MaxUncompressedArchiveBytes+1024)
	monoTar := makeTestTarGz(t, []testTarEntry{
		{name: "repo-head/", typeflag: tar.TypeDir},
		{name: "repo-head/unrelated/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		{name: "repo-head/unrelated/huge.bin", body: bigPayload},
		{name: "repo-head/skills/good/SKILL.md", body: "---\nname: good\n---\n# Good\n"},
	})
	arc, err := extractGitHubSubpathArchive(monoTar, githubUpstreamRef{
		Owner: "o", Repo: "r", Subpath: "skills/good", Ref: "HEAD",
	})
	if err != nil {
		t.Fatalf("unrelated symlink/huge file should not affect target subpath: %v", err)
	}
	if _, err := Validate(arc, "good"); err != nil {
		t.Fatalf("Validate(good): %v", err)
	}

	// 2. 目标 subpath 含 symlink 必须拒绝
	symlinkInSub := makeTestTarGz(t, []testTarEntry{
		{name: "repo-head/skills/bad/SKILL.md", body: "---\nname: bad\n---\n# Bad\n"},
		{name: "repo-head/skills/bad/evil", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
	})
	if _, err := extractGitHubSubpathArchive(symlinkInSub, githubUpstreamRef{
		Owner: "o", Repo: "r", Subpath: "skills/bad", Ref: "HEAD",
	}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error in target subpath, got: %v", err)
	}

	// 3. 目标 subpath 的祖先目录是 symlink 必须拒绝
	ancestorSymlink := makeTestTarGz(t, []testTarEntry{
		{name: "repo-head/skills", typeflag: tar.TypeSymlink, linkname: "/etc"},
		{name: "repo-head/skills/bad/SKILL.md", body: "---\nname: bad\n---\n# Bad\n"},
	})
	if _, err := extractGitHubSubpathArchive(ancestorSymlink, githubUpstreamRef{
		Owner: "o", Repo: "r", Subpath: "skills/bad", Ref: "HEAD",
	}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected ancestor symlink error, got: %v", err)
	}

	// 4. 目标 subpath 不存在返回 ErrUpstreamMissing
	if _, err := extractGitHubSubpathArchive(monoTar, githubUpstreamRef{
		Owner: "o", Repo: "r", Subpath: "skills/nonexistent", Ref: "HEAD",
	}); !errors.Is(err, ErrUpstreamMissing) {
		t.Fatalf("missing subpath expected ErrUpstreamMissing, got: %v", err)
	}

	// 5. 目标 subpath 超过单 skill 8 MiB 上限被拒绝
	oversizeSub := makeTestTarGz(t, []testTarEntry{
		{name: "repo-head/skills/huge/SKILL.md", body: "---\nname: huge\n---\n# Huge\n"},
		{name: "repo-head/skills/huge/big.txt", body: bigPayload},
	})
	if _, err := extractGitHubSubpathArchive(oversizeSub, githubUpstreamRef{
		Owner: "o", Repo: "r", Subpath: "skills/huge", Ref: "HEAD",
	}); !errors.Is(err, ErrUncompressedArchiveTooLarge) {
		t.Fatalf("oversize subpath expected ErrUncompressedArchiveTooLarge, got: %v", err)
	}

	// 6. 目标 subpath 超过 MaxZipFiles (1024) 被拒绝
	manyEntries := []testTarEntry{
		{name: "repo-head/skills/many/SKILL.md", body: "---\nname: many\n---\n# Many\n"},
	}
	for i := 0; i < MaxZipFiles+5; i++ {
		manyEntries = append(manyEntries, testTarEntry{
			name: fmt.Sprintf("repo-head/skills/many/f%04d.txt", i),
			body: "x",
		})
	}
	if _, err := extractGitHubSubpathArchive(makeTestTarGz(t, manyEntries), githubUpstreamRef{
		Owner: "o", Repo: "r", Subpath: "skills/many", Ref: "HEAD",
	}); err == nil || !strings.Contains(err.Error(), "too many entries") {
		t.Fatalf("too many entries expected error, got: %v", err)
	}
}

func TestGitHubRateLimitHints(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, "API rate limit exceeded", status)
		}))
		_, err := FetchUpstreamSpec(context.Background(), "demo", storage.SkillUpstream{
			Name:   "demo",
			Source: "github://owner/repo/skills/demo",
			Mount:  ".",
		}, FetchOptions{
			HTTPClient:    srv.Client(),
			GitHubAPIBase: srv.URL,
		})
		srv.Close()
		if err == nil {
			t.Fatalf("HTTP %d should fail", status)
		}
		if !strings.Contains(err.Error(), "GITHUB_TOKEN") || !strings.Contains(err.Error(), "--auth") {
			t.Fatalf("HTTP %d error missing token/auth hint: %v", status, err)
		}
	}
}

func TestGitHubUpstreamLargeTarballFallbackToTreesAPI(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	sha := strings.Repeat("c", 40)
	var tarballHits int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/huge/commits/HEAD":
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			_, _ = w.Write([]byte(sha + "\n"))
		case "/repos/org/huge/tarball/" + sha:
			atomic.AddInt32(&tarballHits, 1)
			// 通过 Content-Length 声明 >64 MiB，触发零正文下载直接回退 Trees API
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", MaxGitHubTarballBytes+1024))
			w.WriteHeader(http.StatusOK)
		case "/repos/org/huge/git/trees/" + sha:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"` + sha + `","tree":[
				{"path":"archify","mode":"040000","type":"tree","sha":"tree-archify"},
				{"path":"archify-pr","mode":"040000","type":"tree","sha":"tree-archify-pr"},
				{"path":"sym-dir","mode":"120000","type":"blob","sha":"blob-sym"}
			],"truncated":false}`))
		case "/repos/org/huge/git/trees/tree-archify":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"tree-archify","tree":[
				{"path":"SKILL.md","mode":"100644","type":"blob","sha":"blob-skill-1","size":48},
				{"path":"scripts","mode":"040000","type":"tree","sha":"tree-scripts"},
				{"path":"scripts/run.sh","mode":"100755","type":"blob","sha":"blob-run","size":22}
			],"truncated":false}`))
		case "/repos/org/huge/git/trees/tree-archify-pr":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"tree-archify-pr","tree":[
				{"path":"SKILL.md","mode":"100644","type":"blob","sha":"blob-skill-2","size":51}
			],"truncated":false}`))
		case "/repos/org/huge/git/blobs/blob-skill-1":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("---\nname: archify\nversion: 1.0.0\n---\n# archify\n"))
		case "/repos/org/huge/git/blobs/blob-run":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("#!/bin/sh\necho archify\n"))
		case "/repos/org/huge/git/blobs/blob-skill-2":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("---\nname: archify-pr\nversion: 1.0.0\n---\n# archify-pr\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cache := NewUpstreamFetchCache()
	opts := FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		Cache:         cache,
	}

	// 1. 首个 skill 触发 tarball > 64 MiB 自动回退 Trees+Blobs API
	got1, err := FetchUpstreamSpec(context.Background(), "archify", storage.SkillUpstream{
		Name:   "archify",
		Source: "github://org/huge/archify",
		Mount:  ".",
	}, opts)
	if err != nil {
		t.Fatalf("FetchUpstreamSpec archify fallback failed: %v", err)
	}
	if got1.Fingerprint != sha {
		t.Fatalf("fingerprint = %q, want %q", got1.Fingerprint, sha)
	}
	_, files1, execs1, err := ReadArchiveFilesWithModes(got1.Archive)
	if err != nil {
		t.Fatalf("ReadArchiveFilesWithModes: %v", err)
	}
	if _, ok := files1["SKILL.md"]; !ok {
		t.Fatalf("missing SKILL.md in fallback archive")
	}
	if !execs1["scripts/run.sh"] {
		t.Fatalf("expected scripts/run.sh to preserve 0755 executable bit")
	}

	// 2. 同仓第二个 skill 命中 tooLarge 缓存，不再重复请求 tarball
	if _, err := FetchUpstreamSpec(context.Background(), "archify-pr", storage.SkillUpstream{
		Name:   "archify-pr",
		Source: "github://org/huge/archify-pr",
		Mount:  ".",
	}, opts); err != nil {
		t.Fatalf("FetchUpstreamSpec archify-pr fallback failed: %v", err)
	}
	if hits := atomic.LoadInt32(&tarballHits); hits != 1 {
		t.Fatalf("expected tarball endpoint hit once (cached tooLarge), got %d", hits)
	}

	// 3. symlink 祖先被拒绝
	if _, err := FetchUpstreamSpec(context.Background(), "sym", storage.SkillUpstream{
		Name:   "sym",
		Source: "github://org/huge/sym-dir/sub",
		Mount:  ".",
	}, opts); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink ancestor rejection, got: %v", err)
	}

	// 4. 缺失 subpath 返回 ErrUpstreamMissing
	if _, err := FetchUpstreamSpec(context.Background(), "missing", storage.SkillUpstream{
		Name:   "missing",
		Source: "github://org/huge/no-such-dir",
		Mount:  ".",
	}, opts); !errors.Is(err, ErrUpstreamMissing) {
		t.Fatalf("expected ErrUpstreamMissing, got: %v", err)
	}
}
