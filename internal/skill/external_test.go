package skill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wii/senv/internal/storage"
)

func setupExternalSkillManager(t *testing.T) (*Manager, *storage.Manager, string) {
	t.Helper()
	mgr, store := newTestManager(t)
	return mgr, store, t.TempDir()
}

// TestExternalMode_GitHubLargeTreesConcurrentAndPinnedApply 验证：
//   - 大于 8 MiB 单文件的 GitHub skill 在 bundled 模式被拒且提示 --mode external；
//   - external 模式通过 Trees API 并发拉取成功入库，vault 零 .enc；
//   - 清缓存后 EnsureExternalCached 按锁定 40 位 SHA 拉取（跳过 /commits 请求）；
//   - PlanDirWithOptions / ApplyDirWithOptions 落盘（含 extra_info / .senv-owned / 二次 skip / --adopt）。
func TestExternalMode_GitHubLargeTreesConcurrentAndPinnedApply(t *testing.T) {
	mgr, store, cacheDir := setupExternalSkillManager(t)

	const sha1 = "1111111111111111111111111111111111111111"
	const treeRoot = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const blobSkillMD = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const blobBigVendor = "cccccccccccccccccccccccccccccccccccccccc"
	const blobHelper = "dddddddddddddddddddddddddddddddddddddddd"

	skillMD := []byte("---\nname: archify\nversion: 1.2.0\ndescription: big skill\n---\n# Archify\n")
	// 9.5 MiB 单文件（超 bundled 8 MiB 上限，在 external 32 MiB 单文件上限内）
	bigVendor := bytes.Repeat([]byte("A"), 9*1024*1024+512*1024)
	helperSH := []byte("#!/bin/sh\necho hi\n")

	var commitCalls atomic.Int32
	var blobCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tt-a1i/archify/commits/HEAD":
			commitCalls.Add(1)
			_, _ = w.Write([]byte(sha1))
		case "/repos/tt-a1i/archify/tarball/" + sha1:
			// 模拟 1.7 GB 整仓超限，触发 Trees API 回退
			w.Header().Set("Content-Length", "1800000000")
			w.WriteHeader(http.StatusOK)
		case "/repos/tt-a1i/archify/git/trees/" + sha1:
			_ = json.NewEncoder(w).Encode(githubTreeResponse{
				SHA: sha1,
				Tree: []githubTreeEntry{
					{Path: "archify", Mode: "040000", Type: "tree", SHA: treeRoot},
				},
			})
		case "/repos/tt-a1i/archify/git/trees/" + treeRoot:
			_ = json.NewEncoder(w).Encode(githubTreeResponse{
				SHA: treeRoot,
				Tree: []githubTreeEntry{
					{Path: "SKILL.md", Mode: "100644", Type: "blob", SHA: blobSkillMD, Size: int64(len(skillMD))},
					{Path: "vendor", Mode: "040000", Type: "tree", SHA: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},
					{Path: "vendor/typescript.cjs", Mode: "100644", Type: "blob", SHA: blobBigVendor, Size: int64(len(bigVendor))},
					{Path: "scripts/run.sh", Mode: "100755", Type: "blob", SHA: blobHelper, Size: int64(len(helperSH))},
				},
			})
		case "/repos/tt-a1i/archify/git/blobs/" + blobSkillMD:
			blobCalls.Add(1)
			_, _ = w.Write(skillMD)
		case "/repos/tt-a1i/archify/git/blobs/" + blobBigVendor:
			blobCalls.Add(1)
			_, _ = w.Write(bigVendor)
		case "/repos/tt-a1i/archify/git/blobs/" + blobHelper:
			blobCalls.Add(1)
			_, _ = w.Write(helperSH)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetchOpts := FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
		Cache:         NewUpstreamFetchCache(),
	}

	// 1. bundled 模式必须拒绝 9.5 MiB 大包，并提示 --mode external
	_, err := mgr.Add(AddOptions{
		ID:            "archify",
		Group:         "public",
		Upstream:      "github://tt-a1i/archify/archify",
		UpstreamMount: storage.SkillUpstreamRootMount,
		Fetch:         fetchOpts,
	})
	if err == nil || !strings.Contains(err.Error(), "--mode external") {
		t.Fatalf("expected bundled add to reject oversized skill with --mode external hint, got: %v", err)
	}

	// 2. external 模式默认 mount="."，成功入库且不写 .enc
	entry, err := mgr.Add(AddOptions{
		ID:          "archify",
		Group:       "public",
		StorageMode: storage.SkillStorageExternal,
		Upstream:    "github://tt-a1i/archify/archify",
		ExtraInfo:   "custom extra note",
		Fetch:       fetchOpts,
	})
	if err != nil {
		t.Fatalf("external add failed: %v", err)
	}
	if !entry.IsExternal() {
		t.Fatalf("expected external storage mode")
	}
	if entry.EncryptedFile != "" {
		t.Fatalf("expected empty encrypted_file, got %q", entry.EncryptedFile)
	}
	if entry.ExternalFiles != 3 || entry.ExternalSize != int64(len(skillMD)+len(bigVendor)+len(helperSH)) {
		t.Fatalf("unexpected external stats: files=%d size=%d", entry.ExternalFiles, entry.ExternalSize)
	}
	filesInVault, err := store.ListSkillFiles()
	if err != nil {
		t.Fatalf("ListSkillFiles: %v", err)
	}
	if len(filesInVault) != 0 {
		t.Fatalf("expected 0 .enc files in vault for external skill, got %v", filesInVault)
	}

	// ArchiveVersion 必须明确拒绝 external
	if _, _, _, err := mgr.ArchiveVersion("archify", ""); !errors.Is(err, ErrExternalSkillNoArchive) {
		t.Fatalf("expected ErrExternalSkillNoArchive, got: %v", err)
	}

	// Show 命中本机缓存，返回 3 个文件且不触网
	detail, err := mgr.ShowVersionWithFetchOptions("archify", "", fetchOpts)
	if err != nil {
		t.Fatalf("Show external failed: %v", err)
	}
	if !detail.Cached || len(detail.Entries) == 0 {
		t.Fatalf("expected cached detail with entries, got cached=%v entries=%d", detail.Cached, len(detail.Entries))
	}

	// 3. 破坏缓存，验证 EnsureExternalCached 自动按锁定 SHA 重拉且不请求 /commits/HEAD
	up, _ := entry.ExternalUpstream()
	cachedDir := ExternalCacheTreeDir(cacheDir, up.LastSyncedSHA256)
	if err := os.WriteFile(filepath.Join(cachedDir, "SKILL.md"), []byte("corrupted"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeCommits := commitCalls.Load()
	beforeBlobs := blobCalls.Load()
	_, recoveredDir, err := mgr.EnsureExternalCached(context.Background(), "archify", FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
		Cache:         NewUpstreamFetchCache(),
	})
	if err != nil {
		t.Fatalf("EnsureExternalCached recovery failed: %v", err)
	}
	if commitCalls.Load() != beforeCommits {
		t.Fatalf("expected pinned refetch to skip /commits/HEAD (before=%d after=%d)", beforeCommits, commitCalls.Load())
	}
	if blobCalls.Load() <= beforeBlobs {
		t.Fatalf("expected blob downloads during cache recovery")
	}

	// 4. Applier 目录流式落盘 + extra_info + .senv-owned + 二次 skip + --adopt
	homeDir := t.TempDir()
	applier := NewApplier(homeDir)
	applier.Roots = []string{".agents/skills"}

	// 先在目标目录放一个非托管旧目录，验证默认 skip-conflict 与 --adopt 接管
	unmanaged := filepath.Join(homeDir, ".agents", "skills", "archify")
	if err := os.MkdirAll(unmanaged, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmanaged, "old.txt"), []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	planConflict, err := applier.PlanDirWithOptions("archify", recoveredDir, up.LastSyncedSHA256, ApplyOptions{ExtraInfo: entry.ExtraInfo})
	if err != nil {
		t.Fatal(err)
	}
	if planConflict[0].Action != ActionSkipConflict {
		t.Fatalf("expected skip-conflict without --adopt, got %s", planConflict[0].Action)
	}

	results, err := applier.ApplyDirWithOptions("archify", recoveredDir, up.LastSyncedSHA256, ApplyOptions{
		ExtraInfo: entry.ExtraInfo,
		Mode:      "external",
		Upstream:  up.Source,
		Adopt:     true,
	})
	if err != nil {
		t.Fatalf("ApplyDirWithOptions --adopt failed: %v", err)
	}
	if results[0].Err != nil || results[0].Action != ActionBackupOverwrite || results[0].Backup == "" {
		t.Fatalf("unexpected adopt result: %+v", results[0])
	}
	gotSkillMD, err := os.ReadFile(filepath.Join(unmanaged, "SKILL.md"))
	if err != nil || !strings.Contains(string(gotSkillMD), "custom extra note") {
		t.Fatalf("expected extra_info appended to SKILL.md, err=%v", err)
	}
	gotBig, err := os.ReadFile(filepath.Join(unmanaged, "vendor", "typescript.cjs"))
	if err != nil || len(gotBig) != len(bigVendor) {
		t.Fatalf("expected 9.5 MiB vendor file materialized, len=%d err=%v", len(gotBig), err)
	}
	fiExec, err := os.Stat(filepath.Join(unmanaged, "scripts", "run.sh"))
	if err != nil || fiExec.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit preserved on scripts/run.sh")
	}
	owned, ok, err := ReadOwnedMeta(unmanaged)
	if err != nil || !ok || owned.SHA256 != up.LastSyncedSHA256 || owned.Mode != "external" || owned.Upstream != up.Source {
		t.Fatalf("expected OwnedMeta with SHA256=%s mode=external upstream=%s, got ok=%v meta=%+v err=%v", up.LastSyncedSHA256, up.Source, ok, owned, err)
	}

	// 二次 Plan 必须为 skip
	planSkip, err := applier.PlanDirWithOptions("archify", recoveredDir, up.LastSyncedSHA256, ApplyOptions{ExtraInfo: entry.ExtraInfo})
	if err != nil {
		t.Fatal(err)
	}
	if planSkip[0].Action != ActionSkip {
		t.Fatalf("expected ActionSkip on second plan, got %s (%s)", planSkip[0].Action, planSkip[0].Reason)
	}
}

// TestExternalMode_BundledToExternalZeroNetworkAndBack 验证：
//   - bundled -> external 零网络快路径（删除 .enc 与 @version.enc，写入本机缓存）；
//   - 存在本地修改时 fail-closed 拒绝，--force 可按远端重锁；
//   - external -> bundled 还原 .enc 与版本历史。
func TestExternalMode_BundledToExternalZeroNetworkAndBack(t *testing.T) {
	mgr, store, cacheDir := setupExternalSkillManager(t)

	const sha1 = "2222222222222222222222222222222222222222"
	skillMD := []byte("---\nname: demo\nversion: 1.0.0\n---\n# Demo\n")
	tb := makeTestTarGz(t, []testTarEntry{
		{name: "repo-main/"},
		{name: "repo-main/skills/"},
		{name: "repo-main/skills/demo/"},
		{name: "repo-main/skills/demo/SKILL.md", body: string(skillMD)},
	})

	var srvHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvHits.Add(1)
		switch r.URL.Path {
		case "/repos/owner/repo/commits/HEAD":
			_, _ = w.Write([]byte(sha1))
		case "/repos/owner/repo/tarball/" + sha1:
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetchOpts := FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
		Cache:         NewUpstreamFetchCache(),
	}

	// 1. 先以 bundled 入库
	if _, err := mgr.Add(AddOptions{
		ID:            "demo",
		Group:         "public",
		Upstream:      "github://owner/repo/skills/demo",
		UpstreamMount: storage.SkillUpstreamRootMount,
		Fetch:         fetchOpts,
	}); err != nil {
		t.Fatalf("bundled add failed: %v", err)
	}
	beforeFiles, _ := store.ListSkillFiles()
	if len(beforeFiles) < 2 {
		t.Fatalf("expected bundled .enc + @version.enc, got %v", beforeFiles)
	}

	// 2. 零网络快路径转 external（不给 HTTPClient / 断言 0 请求）
	hitsBefore := srvHits.Load()
	extEntry, err := mgr.Edit(EditOptions{
		ID:             "demo",
		StorageModeSet: true,
		StorageMode:    storage.SkillStorageExternal,
		Fetch:          FetchOptions{CacheDir: cacheDir},
	})
	if err != nil {
		t.Fatalf("bundled -> external zero-network failed: %v", err)
	}
	if srvHits.Load() != hitsBefore {
		t.Fatalf("expected 0 network calls on fast path, got %d", srvHits.Load()-hitsBefore)
	}
	if !extEntry.IsExternal() || extEntry.EncryptedFile != "" || len(extEntry.Versions) != 0 {
		t.Fatalf("unexpected external entry after convert: %+v", extEntry)
	}
	afterFiles, _ := store.ListSkillFiles()
	if len(afterFiles) != 0 {
		t.Fatalf("expected all .enc deleted after bundled -> external, got %v", afterFiles)
	}
	if _, ok := mgr.LookupExternalCacheDir(*extEntry, FetchOptions{CacheDir: cacheDir}); !ok {
		t.Fatalf("expected local cache populated during zero-network conversion")
	}

	// 3. external 改组纯改索引不报错
	newGrp := "base"
	moved, err := mgr.Edit(EditOptions{ID: "demo", Group: &newGrp})
	if err != nil || moved.NormalizedGroup() != "base" || moved.EncryptedFile != "" {
		t.Fatalf("expected external group move without .enc, got entry=%+v err=%v", moved, err)
	}

	// 4. external -> bundled 零网络利用缓存转回
	bundledEntry, err := mgr.Edit(EditOptions{
		ID:             "demo",
		StorageModeSet: true,
		StorageMode:    storage.SkillStorageBundled,
		Fetch:          FetchOptions{CacheDir: cacheDir},
	})
	if err != nil {
		t.Fatalf("external -> bundled failed: %v", err)
	}
	if bundledEntry.IsExternal() || bundledEntry.EncryptedFile != "skills/base/demo.enc" || bundledEntry.CurrentVersion != "1.0.0" {
		t.Fatalf("unexpected bundled entry after round-trip: %+v", bundledEntry)
	}
	roundFiles, _ := store.ListSkillFiles()
	if len(roundFiles) < 2 {
		t.Fatalf("expected .enc restored after external -> bundled, got %v", roundFiles)
	}

	// 5. 本地修改后 bundled -> external 必须 fail-closed，--force 才放行按远端重锁
	modDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modDir, "SKILL.md"), []byte("---\nname: demo\nversion: 1.0.1\n---\n# Modified locally\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Add(AddOptions{ID: "demo", SourceDir: modDir, Force: true}); err != nil {
		t.Fatalf("local override add failed: %v", err)
	}
	if _, err := mgr.Edit(EditOptions{
		ID:             "demo",
		StorageModeSet: true,
		StorageMode:    storage.SkillStorageExternal,
		Fetch:          fetchOpts,
	}); err == nil || !strings.Contains(err.Error(), "local modifications") {
		t.Fatalf("expected fail-closed on local modifications, got: %v", err)
	}
	forced, err := mgr.Edit(EditOptions{
		ID:             "demo",
		StorageModeSet: true,
		StorageMode:    storage.SkillStorageExternal,
		Force:          true,
		Fetch:          fetchOpts,
	})
	if err != nil || !forced.IsExternal() {
		t.Fatalf("expected --force conversion to succeed, got entry=%+v err=%v", forced, err)
	}
}

// TestExternalMode_CheckAndPullUpstreamAndConstraints 验证：
//   - check-upstream SHA 快判、无关提交内容不变判 up-to-date、内容变更判 outdated + diff；
//   - pull 只改索引不写 .enc 并更新缓存；
//   - HTTP 上游原地变动时 EnsureExternalCached fail-closed；
//   - external 约束保护（禁止 clear upstream / add upstream / remove upstream / use version / local path）。
func TestExternalMode_CheckAndPullUpstreamAndConstraints(t *testing.T) {
	mgr, store, cacheDir := setupExternalSkillManager(t)

	sha := "3333333333333333333333333333333333333333"
	content := "---\nname: flow\nversion: 1.0.0\n---\n# v1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/skills/commits/HEAD":
			_, _ = w.Write([]byte(sha))
		case "/repos/org/skills/tarball/" + sha:
			tb := makeTestTarGz(t, []testTarEntry{
				{name: "skills-main/"},
				{name: "skills-main/flow/"},
				{name: "skills-main/flow/SKILL.md", body: content},
			})
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		case "/http-skill.md":
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = w.Write([]byte(content))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newFetch := func() FetchOptions {
		return FetchOptions{
			HTTPClient:    srv.Client(),
			GitHubAPIBase: srv.URL,
			CacheDir:      cacheDir,
			Cache:         NewUpstreamFetchCache(),
		}
	}

	if _, err := mgr.Add(AddOptions{
		ID:          "flow",
		Group:       "public",
		StorageMode: storage.SkillStorageExternal,
		Upstream:    "github://org/skills/flow",
		Fetch:       newFetch(),
	}); err != nil {
		t.Fatalf("add external flow: %v", err)
	}

	// 同 SHA 快判 up-to-date
	chk1, err := mgr.CheckUpstream(context.Background(), "flow", newFetch())
	if err != nil || chk1.Status != UpstreamUpToDate {
		t.Fatalf("expected up-to-date, got status=%s err=%v", chk1.Status, err)
	}

	// SHA 变但子树内容未变（monorepo 无关提交）仍判 up-to-date
	sha = "4444444444444444444444444444444444444444"
	chk2, err := mgr.CheckUpstream(context.Background(), "flow", newFetch())
	if err != nil || chk2.Status != UpstreamUpToDate {
		t.Fatalf("expected up-to-date when subtree unchanged, got status=%s err=%v", chk2.Status, err)
	}

	// 上游内容更新 → outdated + diff → pull 只改索引不写 .enc
	sha = "5555555555555555555555555555555555555555"
	content = "---\nname: flow\nversion: 1.1.0\n---\n# v2\n"
	chk3, err := mgr.CheckUpstream(context.Background(), "flow", newFetch())
	if err != nil || chk3.Status != UpstreamOutdated || len(chk3.Diff.Modified) != 1 {
		t.Fatalf("expected outdated with modified SKILL.md diff, got %+v err=%v", chk3, err)
	}
	pullRes, err := mgr.PullUpstream(context.Background(), "flow", PullOptions{Fetch: newFetch(), Prepared: chk3})
	if err != nil || !pullRes.Updated || pullRes.NewVersion != "1.1.0" {
		t.Fatalf("expected external pull updated to 1.1.0, got %+v err=%v", pullRes, err)
	}
	if files, _ := store.ListSkillFiles(); len(files) != 0 {
		t.Fatalf("expected 0 .enc files after external pull, got %v", files)
	}

	// 约束保护
	if _, err := mgr.AddUpstream("flow", storage.SkillUpstream{Name: "extra", Source: "github://org/skills/other", Mount: "references/extra"}); err == nil {
		t.Fatalf("expected AddUpstream rejected for external skill")
	}
	if _, err := mgr.RemoveUpstream("flow", "flow"); err == nil {
		t.Fatalf("expected RemoveUpstream rejected for external skill")
	}
	if _, err := mgr.Edit(EditOptions{ID: "flow", UpstreamSet: true, Upstream: ""}); err == nil {
		t.Fatalf("expected clearing upstream rejected for external skill")
	}
	if _, err := mgr.UseVersion("flow", "v1"); err == nil {
		t.Fatalf("expected UseVersion rejected for external skill")
	}
	if _, err := mgr.Add(AddOptions{ID: "localext", StorageMode: storage.SkillStorageExternal, Upstream: "/tmp/some-dir"}); err == nil {
		t.Fatalf("expected local path upstream rejected for external mode")
	}

	// HTTP external 上游原地变更后，删缓存回填必须 fail-closed
	content = "---\nname: httpskill\nversion: 1.0.0\n---\n# v1\n"
	if _, err := mgr.Add(AddOptions{
		ID:          "httpskill",
		Group:       "public",
		StorageMode: storage.SkillStorageExternal,
		Upstream:    srv.URL + "/http-skill.md",
		Fetch:       newFetch(),
	}); err != nil {
		t.Fatalf("add http external skill: %v", err)
	}
	httpEntry, _ := mgr.Get("httpskill")
	httpUp, _ := httpEntry.ExternalUpstream()
	_ = os.RemoveAll(ExternalCacheTreeDir(cacheDir, httpUp.LastSyncedSHA256))
	content = "---\nname: httpskill\nversion: 1.0.0\n---\n# TAMPERED\n"
	if _, _, err := mgr.EnsureExternalCached(context.Background(), "httpskill", newFetch()); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("expected digest mismatch fail-closed for mutated HTTP upstream, got: %v", err)
	}
	_ = fmt.Sprintf("verified")
}

func TestFormatExternalChangeSummary(t *testing.T) {
	cases := []struct {
		name      string
		prevFP    string
		newFP     string
		prevSHA   string
		newSHA    string
		diff      ArchiveDiff
		wantParts []string
		forbid    []string
	}{
		{
			name:    "github pointer and tree changed without cached diff",
			prevFP:  "7d0e1a6111111111111111111111111111111111",
			newFP:   "c278f33222222222222222222222222222222222",
			prevSHA: "aaaaaaa000000000000000000000000000000000000000000000000000000000",
			newSHA:  "bbbbbbb000000000000000000000000000000000000000000000000000000000",
			wantParts: []string{
				"pointer: 7d0e1a6 -> c278f33",
				"tree sha256 changed (aaaaaaa -> bbbbbbb)",
			},
			forbid: []string{"+0 ~0 -0"},
		},
		{
			name:    "github pointer and tree changed with cached diff",
			prevFP:  "7d0e1a6111111111111111111111111111111111",
			newFP:   "c278f33222222222222222222222222222222222",
			prevSHA: "aaaaaaa000000000000000000000000000000000000000000000000000000000",
			newSHA:  "bbbbbbb000000000000000000000000000000000000000000000000000000000",
			diff:    ArchiveDiff{Modified: []string{"SKILL.md"}},
			wantParts: []string{
				"pointer: 7d0e1a6 -> c278f33",
				"tree sha256 changed (aaaaaaa -> bbbbbbb)",
				"+0 ~1 -0",
			},
		},
		{
			name:    "pointer changed but tree unchanged",
			prevFP:  "7d0e1a6111111111111111111111111111111111",
			newFP:   "c278f33222222222222222222222222222222222",
			prevSHA: "aaaaaaa000000000000000000000000000000000000000000000000000000000",
			newSHA:  "aaaaaaa000000000000000000000000000000000000000000000000000000000",
			wantParts: []string{
				"pointer: 7d0e1a6 -> c278f33",
				"tree sha256 unchanged",
			},
			forbid: []string{"+0 ~0 -0"},
		},
		{
			name:    "http upstream without fingerprint",
			prevSHA: "1111111000000000000000000000000000000000000000000000000000000000",
			newSHA:  "2222222000000000000000000000000000000000000000000000000000000000",
			wantParts: []string{
				"tree sha256 changed (1111111 -> 2222222)",
			},
			forbid: []string{"pointer:", "+0 ~0 -0"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatExternalChangeSummary(tc.prevFP, tc.newFP, tc.prevSHA, tc.newSHA, tc.diff)
			for _, want := range tc.wantParts {
				if !strings.Contains(got, want) {
					t.Errorf("summary %q missing %q", got, want)
				}
			}
			for _, bad := range tc.forbid {
				if strings.Contains(got, bad) {
					t.Errorf("summary %q must not contain %q", got, bad)
				}
			}
		})
	}

	// bundled 模式仍保持标准文件计数格式
	bundledChk := &UpstreamCheckResult{StorageMode: storage.SkillStorageBundled, Diff: ArchiveDiff{Added: []string{"a.md"}}}
	if got := bundledChk.ChangeSummary(); got != "+1 ~0 -0" {
		t.Fatalf("bundled ChangeSummary() = %q, want +1 ~0 -0", got)
	}
}

func TestExternalMode_CheckAndPullSummaryWithoutAndWithCache(t *testing.T) {
	mgr, _, cacheDir := setupExternalSkillManager(t)

	sha := "7d0e1a6000000000000000000000000000000000"
	content := "---\nname: session-wrap\n---\n# v1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/skills/commits/HEAD":
			_, _ = w.Write([]byte(sha))
		case "/repos/org/skills/tarball/" + sha:
			tb := makeTestTarGz(t, []testTarEntry{
				{name: "skills-main/"},
				{name: "skills-main/session-wrap/"},
				{name: "skills-main/session-wrap/SKILL.md", body: content},
			})
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newFetch := func() FetchOptions {
		return FetchOptions{
			HTTPClient:    srv.Client(),
			GitHubAPIBase: srv.URL,
			CacheDir:      cacheDir,
			Cache:         NewUpstreamFetchCache(),
		}
	}

	entry, err := mgr.Add(AddOptions{
		ID:          "session-wrap",
		Group:       "public",
		StorageMode: storage.SkillStorageExternal,
		Upstream:    "github://org/skills/session-wrap",
		Fetch:       newFetch(),
	})
	if err != nil {
		t.Fatalf("add external: %v", err)
	}
	up, _ := entry.ExternalUpstream()

	// 清空旧版本缓存，模拟跨机拉取场景
	_ = os.RemoveAll(ExternalCacheTreeDir(cacheDir, up.LastSyncedSHA256))

	sha = "c278f33000000000000000000000000000000000"
	content = "---\nname: session-wrap\n---\n# v2\n"

	chk, err := mgr.CheckUpstream(context.Background(), "session-wrap", newFetch())
	if err != nil {
		t.Fatalf("CheckUpstream: %v", err)
	}
	if !chk.IsExternal() {
		t.Fatalf("expected external check result, got StorageMode=%q", chk.StorageMode)
	}
	if chk.CurrentVersion != "7d0e1a6" || chk.NextVersion != "c278f33" {
		t.Fatalf("unexpected version transition: %q -> %q", chk.CurrentVersion, chk.NextVersion)
	}
	if !chk.Diff.Empty() {
		t.Fatalf("expected empty file diff when old cache is absent, got %+v", chk.Diff)
	}
	chkSummary := chk.ChangeSummary()
	if !strings.Contains(chkSummary, "pointer: 7d0e1a6 -> c278f33") ||
		!strings.Contains(chkSummary, "tree sha256 changed") ||
		strings.Contains(chkSummary, "+0 ~0 -0") {
		t.Fatalf("unexpected uncached check summary: %q", chkSummary)
	}

	pullRes, err := mgr.PullUpstream(context.Background(), "session-wrap", PullOptions{Fetch: newFetch(), Prepared: chk})
	if err != nil || !pullRes.Updated {
		t.Fatalf("PullUpstream: res=%+v err=%v", pullRes, err)
	}
	if !pullRes.IsExternal() {
		t.Fatalf("expected external pull result")
	}
	pullSummary := pullRes.ChangeSummary()
	if !strings.Contains(pullSummary, "pointer: 7d0e1a6 -> c278f33") ||
		!strings.Contains(pullSummary, "tree sha256 changed") ||
		strings.Contains(pullSummary, "+0 ~0 -0") {
		t.Fatalf("unexpected uncached pull summary: %q", pullSummary)
	}

	// 上次 pull 已写入新缓存；再推进一个 commit，此时应带精准文件 diff (+0 ~1 -0)
	sha = "9f8e7d6000000000000000000000000000000000"
	content = "---\nname: session-wrap\n---\n# v3\n"
	chk2, err := mgr.CheckUpstream(context.Background(), "session-wrap", newFetch())
	if err != nil {
		t.Fatalf("second CheckUpstream: %v", err)
	}
	chk2Summary := chk2.ChangeSummary()
	if !strings.Contains(chk2Summary, "pointer: c278f33 -> 9f8e7d6") ||
		!strings.Contains(chk2Summary, "tree sha256 changed") ||
		!strings.Contains(chk2Summary, "+0 ~1 -0") {
		t.Fatalf("unexpected cached check summary: %q", chk2Summary)
	}
}
