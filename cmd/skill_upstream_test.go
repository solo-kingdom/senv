package cmd

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
)

func TestSkillUpstreamCLIFlowCheckAndPull(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	// 准备本地目录上游与 HTTP 单文件上游（单根模式 --mount .）
	upDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(upDir, "SKILL.md"), []byte("---\nname: transit\nversion: \"1.0.0\"\n---\n# v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	httpBody := "---\nname: vanta\n---\n# Vanta v1\n"
	httpVer := "hash1111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		w.Header().Set("X-Skill-Version", httpVer)
		_, _ = w.Write([]byte(httpBody))
	}))
	defer srv.Close()
	skillUpstreamFetchOpts = skill.FetchOptions{HTTPClient: srv.Client()}

	// 1. 通过 --upstream --mount . 直接新增两个单根镜像 skill（不传 --source）
	skillAddUpstream = upDir
	skillAddUpstreamMount = storage.SkillUpstreamRootMount
	skillGroup = "tools"
	skillAddExtra = "Local extra notes"
	out := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"transit"}); err != nil {
			t.Fatalf("add transit from upstream: %v", err)
		}
	})
	if !strings.Contains(out, "Added skill transit@1.0.0 [tools]") {
		t.Fatalf("unexpected add output: %q", out)
	}

	skillSource = ""
	skillAddUpstream = srv.URL + "/skill.md"
	skillAddUpstreamMount = storage.SkillUpstreamRootMount
	skillGroup = "svc"
	skillAddExtra = ""
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"vanta"}); err != nil {
			t.Fatalf("add vanta from HTTP upstream: %v", err)
		}
	})

	// show 与 list 展示 Upstreams
	showOut := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"vanta"}); err != nil {
			t.Fatalf("show vanta: %v", err)
		}
	})
	if !strings.Contains(showOut, "Upstreams (1):") || !strings.Contains(showOut, srv.URL+"/skill.md") {
		t.Fatalf("show output missing upstream:\n%s", showOut)
	}

	// 2. check-upstream 无参数默认检查全部带 upstream 的条目 -> 全 up-to-date
	var buf, errBuf bytes.Buffer
	checkCmd := &cobra.Command{}
	checkCmd.SetOut(&buf)
	checkCmd.SetErr(&errBuf)
	skillCheckUpExitCode = true
	if err := runSkillCheckUpstream(checkCmd, nil); err != nil {
		t.Fatalf("check-upstream when up-to-date: %v (out=%s err=%s)", err, buf.String(), errBuf.String())
	}
	if !strings.Contains(buf.String(), "2 up-to-date, 0 outdated, 0 conflict") {
		t.Fatalf("unexpected check output:\n%s", buf.String())
	}

	// 3. 两个上游都更新内容
	if err := os.WriteFile(filepath.Join(upDir, "SKILL.md"), []byte("---\nname: transit\nversion: \"1.1.0\"\n---\n# v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	httpBody = "---\nname: vanta\n---\n# Vanta v2\n"
	httpVer = "hash2222"

	// --json + --exit-code 应返回非零退出码并输出结构化 JSON
	buf.Reset()
	errBuf.Reset()
	skillCheckUpJSON = true
	skillCheckUpExitCode = true
	err := runSkillCheckUpstream(checkCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "2 skill(s) outdated or conflicted") {
		t.Fatalf("expected outdated exit error, got %v", err)
	}
	var parsed []skill.UpstreamCheckResult
	if jerr := json.Unmarshal(buf.Bytes(), &parsed); jerr != nil {
		t.Fatalf("json output invalid: %v\n%s", jerr, buf.String())
	}
	if len(parsed) != 2 || parsed[0].Status != skill.UpstreamOutdated || parsed[1].Status != skill.UpstreamOutdated {
		t.Fatalf("parsed check results = %+v", parsed)
	}
	skillCheckUpJSON = false
	skillCheckUpExitCode = false

	// 4. pull --all --dry-run 不落盘
	buf.Reset()
	errBuf.Reset()
	pullCmd := &cobra.Command{}
	pullCmd.SetOut(&buf)
	pullCmd.SetErr(&errBuf)
	skillPullAll = true
	skillPullDryRun = true
	if err := runSkillPull(pullCmd, nil); err != nil {
		t.Fatalf("pull --dry-run: %v", err)
	}
	if !strings.Contains(buf.String(), "Dry run: nothing was written") || !strings.Contains(buf.String(), "extra_info preserved") {
		t.Fatalf("unexpected dry-run output:\n%s", buf.String())
	}

	// 5. pull --all 非交互不带 --yes 拒绝写入
	origTerm := stdinIsTerminal
	t.Cleanup(func() { stdinIsTerminal = origTerm })
	stdinIsTerminal = func() bool { return false }
	skillPullDryRun = false
	skillPullYes = false
	buf.Reset()
	errBuf.Reset()
	if err := runSkillPull(pullCmd, nil); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("non-interactive pull without --yes must fail, got %v", err)
	}

	// 6. pull --all --yes 真实写入并记审计日志
	skillPullYes = true
	buf.Reset()
	errBuf.Reset()
	if err := runSkillPull(pullCmd, nil); err != nil {
		t.Fatalf("pull --all --yes: %v (err=%s)", err, errBuf.String())
	}
	if !strings.Contains(buf.String(), "pulled transit [tools]: 1.0.0 -> 1.1.0") ||
		!strings.Contains(buf.String(), "pulled vanta [svc]: hash1111 -> hash2222") {
		t.Fatalf("unexpected pull output:\n%s", buf.String())
	}

	audit := readAuditLogForTest(t)
	if !strings.Contains(audit, "skill:tools:transit@1.1.0") || !strings.Contains(audit, "pull") {
		t.Fatalf("audit log missing pull record:\n%s", audit)
	}

	// 7. 再次 check-upstream 回到全 up-to-date
	buf.Reset()
	errBuf.Reset()
	if err := runSkillCheckUpstream(checkCmd, nil); err != nil {
		t.Fatalf("check-upstream after pull: %v", err)
	}
	if !strings.Contains(buf.String(), "2 up-to-date, 0 outdated, 0 conflict") {
		t.Fatalf("expected all up-to-date after pull:\n%s", buf.String())
	}
}

func TestSkillMultiUpstreamSubcommandsAndConflictCLI(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	// 创建聚合型父 skill（publish 形态）
	pubSrc := writeSkillFixture(t, "publish")
	skillSource = pubSrc
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"publish"}); err != nil {
			t.Fatalf("add publish: %v", err)
		}
	})

	blogDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(blogDir, "SKILL.md"), []byte("---\nname: solo-blog\nversion: 1.0.0\n---\n# Blog v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	transitBody := "# Transit Reference v1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = w.Write([]byte(transitBody))
	}))
	defer srv.Close()
	skillUpstreamFetchOpts = skill.FetchOptions{HTTPClient: srv.Client()}

	// 1. skill upstream add（带 --pull 和不带 --pull）
	var buf, errBuf bytes.Buffer
	addUpCmd := &cobra.Command{}
	addUpCmd.SetOut(&buf)
	addUpCmd.SetErr(&errBuf)
	skillUpAddMount = ""
	skillUpAddPull = true
	if err := runSkillUpstreamAdd(addUpCmd, []string{"publish", "solo-blog", blogDir}); err != nil {
		t.Fatalf("upstream add solo-blog --pull: %v", err)
	}
	if !strings.Contains(buf.String(), "Bound upstream solo-blog [references/solo-blog]") ||
		!strings.Contains(buf.String(), "Pulled solo-blog into publish: v1 -> v2") {
		t.Fatalf("unexpected upstream add --pull output:\n%s", buf.String())
	}

	buf.Reset()
	skillUpAddPull = false
	if err := runSkillUpstreamAdd(addUpCmd, []string{"publish", "transit", srv.URL + "/skill.md"}); err != nil {
		t.Fatalf("upstream add transit: %v", err)
	}

	// 2. skill upstream list --json
	buf.Reset()
	listCmd := &cobra.Command{}
	listCmd.SetOut(&buf)
	skillUpListJSON = true
	if err := runSkillUpstreamList(listCmd, []string{"publish"}); err != nil {
		t.Fatalf("upstream list: %v", err)
	}
	var ups []storage.SkillUpstream
	if err := json.Unmarshal(buf.Bytes(), &ups); err != nil || len(ups) != 2 {
		t.Fatalf("upstream list json = %s, err=%v", buf.String(), err)
	}
	skillUpListJSON = false

	// 3. pull --upstream transit --yes 仅拉取 transit
	buf.Reset()
	errBuf.Reset()
	pullCmd := &cobra.Command{}
	pullCmd.SetOut(&buf)
	pullCmd.SetErr(&errBuf)
	skillPullNames = []string{"transit"}
	skillPullYes = true
	if err := runSkillPull(pullCmd, []string{"publish"}); err != nil {
		t.Fatalf("pull --upstream transit: %v", err)
	}
	if !strings.Contains(buf.String(), "pulled publish [default]: v2 -> v3") || !strings.Contains(buf.String(), "[transit]") {
		t.Fatalf("unexpected single-upstream pull output:\n%s", buf.String())
	}

	// 4. 本地手工修改 references/transit/SKILL.md 后 add --force → 上游更新 → pull 拦截 conflict，--force 覆盖
	if err := os.MkdirAll(filepath.Join(pubSrc, "references", "transit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubSrc, "references", "transit", "SKILL.md"), []byte("# Hand edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillSource = pubSrc
	skillForce = true
	skillAddUpstream = ""
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"publish"}); err != nil {
			t.Fatalf("add --force local edit: %v", err)
		}
	})
	transitBody = "# Transit Reference v2\n"

	buf.Reset()
	errBuf.Reset()
	skillPullForce = false
	if err := runSkillPull(pullCmd, []string{"publish"}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected conflict error without --force, got err=%v out=%s", err, buf.String())
	}
	buf.Reset()
	errBuf.Reset()
	skillPullForce = true
	if err := runSkillPull(pullCmd, []string{"publish"}); err != nil {
		t.Fatalf("pull --force should succeed: %v (err=%s)", err, errBuf.String())
	}

	// 5. upstream edit & remove
	buf.Reset()
	editUpCmd := &cobra.Command{}
	editUpCmd.SetOut(&buf)
	skillUpEditMount = "references/custom-blog"
	if err := runSkillUpstreamEdit(editUpCmd, []string{"publish", "solo-blog"}); err != nil {
		t.Fatalf("upstream edit: %v", err)
	}
	if !strings.Contains(buf.String(), "[references/custom-blog]") {
		t.Fatalf("unexpected upstream edit output: %s", buf.String())
	}

	buf.Reset()
	rmCmd := &cobra.Command{}
	rmCmd.SetOut(&buf)
	if err := runSkillUpstreamRemove(rmCmd, []string{"publish", "solo-blog"}); err != nil {
		t.Fatalf("upstream remove: %v", err)
	}
	if !strings.Contains(buf.String(), "Unbound upstream solo-blog from publish") {
		t.Fatalf("unexpected upstream remove output: %s", buf.String())
	}
}

func TestSkillEditUpstreamBindAndClear(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	src := writeSkillFixture(t, "local-only")
	skillSource = src
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"local-only"}); err != nil {
			t.Fatalf("add local-only: %v", err)
		}
	})

	// 绑定 upstream（默认挂载 references/local-only）
	editCmd := &cobra.Command{}
	editCmd.Flags().StringVar(&skillEditUpstream, "upstream", "", "")
	_ = editCmd.Flags().Set("upstream", src)
	_ = captureStdout(t, func() {
		if err := skillEditCmd.RunE(editCmd, []string{"local-only"}); err != nil {
			t.Fatalf("edit --upstream bind: %v", err)
		}
	})
	showOut := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"local-only"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(showOut, filepath.ToSlash(filepath.Clean(src))) || !strings.Contains(showOut, "[references/local-only]") {
		t.Fatalf("expected upstream in show:\n%s", showOut)
	}

	// 清除 upstream
	clearCmd := &cobra.Command{}
	clearCmd.Flags().StringVar(&skillEditUpstream, "upstream", "", "")
	_ = clearCmd.Flags().Set("upstream", "clear")
	_ = captureStdout(t, func() {
		if err := skillEditCmd.RunE(clearCmd, []string{"local-only"}); err != nil {
			t.Fatalf("edit --upstream clear: %v", err)
		}
	})
	showOut2 := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"local-only"}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(showOut2, "Upstreams (") {
		t.Fatalf("upstreams should be cleared:\n%s", showOut2)
	}
}

func TestSkillMultiUpstreamEndToEndApplyAndRollback(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	projDir := t.TempDir()
	pubDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pubDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubDir, "SKILL.md"), []byte("---\nname: publish\ndescription: router\n---\n# Publish Router\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubDir, "scripts", "preflight.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	blogDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(blogDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blogDir, "SKILL.md"), []byte("---\nname: solo-blog\nversion: 1.0.0\n---\n# Blog v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blogDir, "scripts", "mcp.sh"), []byte("#!/bin/sh\necho mcp\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	learnFile := filepath.Join(t.TempDir(), "learn.md")
	if err := os.WriteFile(learnFile, []byte("# Learn Reference (no frontmatter name)\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. publish: add -> bind 3 upstreams (dir + file + missing) -> pull -> apply -> verify applied tree
	skillSource = pubDir
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"publish"}); err != nil {
			t.Fatal(err)
		}
	})
	var buf, errBuf bytes.Buffer
	addUpCmd := &cobra.Command{}
	addUpCmd.SetOut(&buf)
	addUpCmd.SetErr(&errBuf)
	for _, spec := range [][2]string{
		{"solo-blog", blogDir},
		{"learn-publish", learnFile},
		{"missing-sub", "~/definitely-not-existing-repo"},
	} {
		skillUpAddMount = ""
		skillUpAddPull = false
		if err := runSkillUpstreamAdd(addUpCmd, []string{"publish", spec[0], spec[1]}); err != nil {
			t.Fatalf("bind %s: %v", spec[0], err)
		}
	}
	pullCmd := &cobra.Command{}
	pullCmd.SetOut(&buf)
	pullCmd.SetErr(&errBuf)
	skillPullYes = true
	if err := runSkillPull(pullCmd, []string{"publish"}); err != nil {
		t.Fatalf("pull publish: %v", err)
	}

	applyCmd := &cobra.Command{}
	applyCmd.SetOut(&buf)
	applyCmd.SetErr(&errBuf)
	skillApplyScope = storage.SkillScopeProject
	skillApplyDir = projDir
	skillApplyTargets = []string{storage.SkillTargetAgents}
	skillApplyYes = true
	if err := runSkillApply(applyCmd, []string{"publish"}); err != nil {
		t.Fatalf("apply publish: %v", err)
	}
	pubRoot := filepath.Join(projDir, ".agents", "skills", "publish")
	for _, rel := range []string{
		"SKILL.md",
		"scripts/preflight.sh",
		"references/solo-blog/SKILL.md",
		"references/solo-blog/scripts/mcp.sh",
		"references/learn-publish/SKILL.md",
	} {
		if _, err := os.Stat(filepath.Join(pubRoot, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("applied publish missing %s: %v", rel, err)
		}
	}
	if fi, err := os.Stat(filepath.Join(pubRoot, "references", "solo-blog", "scripts", "mcp.sh")); err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("mounted script executable bit lost: mode=%v err=%v", fi, err)
	}

	// 2. lwiki: add without --source (default reference stub root) -> apply -> verify stub + reference
	skillSource = ""
	skillAddUpstream = learnFile
	skillAddUpstreamName = "llmwiki"
	skillAddUpstreamMount = ""
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"lwiki"}); err != nil {
			t.Fatalf("add lwiki stub: %v", err)
		}
	})
	if err := runSkillApply(applyCmd, []string{"lwiki"}); err != nil {
		t.Fatalf("apply lwiki: %v", err)
	}
	stubBytes, err := os.ReadFile(filepath.Join(projDir, ".agents", "skills", "lwiki", "SKILL.md"))
	if err != nil || !strings.Contains(string(stubBytes), "references/llmwiki/SKILL.md") {
		t.Fatalf("lwiki stub SKILL.md invalid: %s err=%v", string(stubBytes), err)
	}

	// 3. transit: single root mount "." + extra_info -> pull update -> apply -> verify extra_info preserved
	transitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(transitDir, "SKILL.md"), []byte("---\nname: transit\nversion: 1.0.0\n---\n# Transit v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillAddUpstream = transitDir
	skillAddUpstreamName = ""
	skillAddUpstreamMount = storage.SkillUpstreamRootMount
	skillAddExtra = "## Instances\n- https://transit.lan"
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"transit"}); err != nil {
			t.Fatalf("add transit root: %v", err)
		}
	})
	if err := os.WriteFile(filepath.Join(transitDir, "SKILL.md"), []byte("---\nname: transit\nversion: 1.1.0\n---\n# Transit v1.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runSkillPull(pullCmd, []string{"transit"}); err != nil {
		t.Fatalf("pull transit: %v", err)
	}
	if err := runSkillApply(applyCmd, []string{"transit"}); err != nil {
		t.Fatalf("apply transit: %v", err)
	}
	transitApplied, err := os.ReadFile(filepath.Join(projDir, ".agents", "skills", "transit", "SKILL.md"))
	if err != nil || !strings.Contains(string(transitApplied), "# Transit v1.1") || !strings.Contains(string(transitApplied), "https://transit.lan") {
		t.Fatalf("transit applied SKILL.md missing update or extra_info:\n%s", string(transitApplied))
	}

	// 4. version rollback: switch publish back to v1 and verify references/solo-blog removed on re-apply
	verCmd := &cobra.Command{}
	verCmd.SetOut(&buf)
	if err := skillVersionUseCmd.RunE(verCmd, []string{"publish@v1"}); err != nil {
		t.Fatalf("rollback publish@v1: %v", err)
	}
	if err := runSkillApply(applyCmd, []string{"publish"}); err != nil {
		t.Fatalf("re-apply publish@v1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pubRoot, "references", "solo-blog", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("expected rolled-back publish@v1 to not have references/solo-blog/SKILL.md, err=%v", err)
	}
}

func makeCLITestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSkillUpstreamPrivateSkillHubCLIFlow(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	// 在 vault default env 组写入私有 SkillHub token
	const rawSecret = "cli_private_hub_secret_001"
	envMgr, err := getEnvManager()
	if err != nil {
		t.Fatalf("getEnvManager: %v", err)
	}
	if err := envMgr.Set("default", "SKILLHUB_TOKEN", rawSecret); err != nil {
		t.Fatalf("envMgr.Set: %v", err)
	}

	curVer := "1.0.0"
	curFP := "sha256:cli-v1"
	curZip := makeCLITestZip(t, map[string]string{
		"SKILL.md":            "---\nname: corp-skill\n---\n# Corp v1\n",
		".skillhub/meta.json": `{"internal":true}`,
	})

	// 模拟跨源 S3：收到 Authorization 即 400
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only one auth mechanism allowed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(curZip)
	}))
	defer s3Srv.Close()

	// 模拟私有 SkillHub
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+rawSecret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/cli/v1/skills/corp/corp-skill/resolve":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":     curVer,
				"fingerprint": curFP,
				"downloadUrl": "/api/cli/v1/skills/corp/corp-skill/download",
			})
		case "/api/cli/v1/skills/corp/corp-skill/download":
			http.Redirect(w, r, s3Srv.URL+"/corp-skill.zip", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer hubSrv.Close()

	hubURL, _ := url.Parse(hubSrv.URL)
	hubSrc := "skillhub+http://" + hubURL.Host + "/corp/corp-skill"

	// 1. 拒绝裸明文 token
	skillAddUpstream = hubSrc
	skillAddUpstreamMount = storage.SkillUpstreamRootMount
	skillAddUpstreamAuth = rawSecret
	if err := skillAddCmd.RunE(&cobra.Command{}, []string{"corp-skill"}); err == nil {
		t.Fatal("skill add --upstream-auth must reject plaintext secret")
	}

	// 2. 用 vault 引用 {{env:default:SKILLHUB_TOKEN}} 一步拉取入库
	skillAddUpstreamAuth = "{{env:default:SKILLHUB_TOKEN}}"
	addOut := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"corp-skill"}); err != nil {
			t.Fatalf("add corp-skill from private skillhub: %v", err)
		}
	})
	if !strings.Contains(addOut, "Added skill corp-skill@1.0.0") {
		t.Fatalf("unexpected add output: %s", addOut)
	}

	// 3. upstream list 与 show 展示引用表达式，绝不泄露明文
	var listBuf bytes.Buffer
	lsCmd := &cobra.Command{}
	lsCmd.SetOut(&listBuf)
	if err := runSkillUpstreamList(lsCmd, []string{"corp-skill"}); err != nil {
		t.Fatalf("upstream list: %v", err)
	}
	if !strings.Contains(listBuf.String(), "[auth: {{env:default:SKILLHUB_TOKEN}}]") || strings.Contains(listBuf.String(), rawSecret) {
		t.Fatalf("unexpected upstream list output:\n%s", listBuf.String())
	}

	// 4. 远端更新 v1.1.0 -> check-upstream --exit-code 报非 0 -> pull --yes 升级
	curVer = "1.1.0"
	curFP = "sha256:cli-v2"
	curZip = makeCLITestZip(t, map[string]string{
		"SKILL.md": "---\nname: corp-skill\n---\n# Corp v2\n",
	})

	var chkBuf, chkErr bytes.Buffer
	chkCmd := &cobra.Command{}
	chkCmd.SetOut(&chkBuf)
	chkCmd.SetErr(&chkErr)
	skillCheckUpExitCode = true
	if err := runSkillCheckUpstream(chkCmd, []string{"corp-skill"}); err == nil {
		t.Fatal("expected non-zero error from check-upstream --exit-code when outdated")
	}
	if !strings.Contains(chkBuf.String(), "[outdated]") || !strings.Contains(chkBuf.String(), "1.0.0 -> 1.1.0") {
		t.Fatalf("unexpected check-upstream output:\n%s", chkBuf.String())
	}

	var pullBuf, pullErr bytes.Buffer
	pullCmd := &cobra.Command{}
	pullCmd.SetOut(&pullBuf)
	pullCmd.SetErr(&pullErr)
	skillPullYes = true
	if err := runSkillPull(pullCmd, []string{"corp-skill"}); err != nil {
		t.Fatalf("pull corp-skill: %v", err)
	}
	if !strings.Contains(pullBuf.String(), "1.0.0 -> 1.1.0") {
		t.Fatalf("unexpected pull output:\n%s", pullBuf.String())
	}

	// 5. upstream edit 修改 auth 为 env:VAR 和 auth-header，再 clear
	var editBuf bytes.Buffer
	editUpCmd := &cobra.Command{}
	editUpCmd.SetOut(&editBuf)
	skillUpEditAuth = "env:CUSTOM_HUB_TOKEN"
	skillUpEditAuthHeader = "X-API-Key"
	if err := runSkillUpstreamEdit(editUpCmd, []string{"corp-skill", "corp-skill"}); err != nil {
		t.Fatalf("upstream edit auth: %v", err)
	}
	if !strings.Contains(editBuf.String(), "[auth: X-API-Key=env:CUSTOM_HUB_TOKEN]") {
		t.Fatalf("unexpected edit output:\n%s", editBuf.String())
	}
	skillUpEditAuth = "clear"
	skillUpEditAuthHeader = ""
	if err := runSkillUpstreamEdit(editUpCmd, []string{"corp-skill", "corp-skill"}); err != nil {
		t.Fatalf("upstream edit clear auth: %v", err)
	}
	mgr, _ := getSkillManager()
	entry, _ := mgr.Get("corp-skill")
	if entry.Upstreams[0].Auth != "" || entry.Upstreams[0].AuthHeader != "" {
		t.Fatalf("expected auth & auth_header cleared, got %+v", entry.Upstreams[0])
	}
}

func makeCLITestTarGz(t *testing.T, topDir string, files map[string]string) []byte {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := tw.WriteHeader(&tar.Header{
		Name:     topDir + "/",
		Typeflag: tar.TypeDir,
		Mode:     0o755,
	}); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     topDir + "/" + name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return gzBuf.Bytes()
}

func TestSkillUpstreamGitHubCLIBatchCacheAndPull(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	sha1 := strings.Repeat("c", 40)
	sha2 := strings.Repeat("d", 40)
	curSHA := sha1
	buildFiles := func(ver string) map[string]string {
		return map[string]string{
			"skills/gh-a/SKILL.md": fmt.Sprintf("---\nname: gh-a\nversion: %q\n---\n# a %s\n", ver, ver),
			"skills/gh-b/SKILL.md": fmt.Sprintf("---\nname: gh-b\nversion: %q\n---\n# b %s\n", ver, ver),
			"skills/gh-c/SKILL.md": fmt.Sprintf("---\nname: gh-c\nversion: %q\n---\n# c %s\n", ver, ver),
		}
	}
	curTarball := makeCLITestTarGz(t, "acme-skills-"+sha1[:7], buildFiles("1.0.0"))

	var shaCalls, tarballCalls atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/skills/commits/HEAD":
			shaCalls.Add(1)
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			_, _ = w.Write([]byte(curSHA))
		case "/repos/acme/skills/tarball/" + sha1, "/repos/acme/skills/tarball/" + sha2:
			tarballCalls.Add(1)
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(curTarball)
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	skillUpstreamFetchOpts = skill.FetchOptions{
		HTTPClient:    apiSrv.Client(),
		GitHubAPIBase: apiSrv.URL,
	}

	// 新建 public 组并入库 3 个同仓 GitHub skill
	skillGrpDescription = "public skills"
	_ = captureStdout(t, func() {
		if err := skillGroupAddCmd.RunE(skillGroupAddCmd, []string{"public"}); err != nil {
			t.Fatalf("group add public: %v", err)
		}
	})
	for _, id := range []string{"gh-a", "gh-b", "gh-c"} {
		skillSource = ""
		skillGroup = "public"
		skillAddUpstream = "github://acme/skills/skills/" + id
		skillAddUpstreamMount = storage.SkillUpstreamRootMount
		_ = captureStdout(t, func() {
			if err := skillAddCmd.RunE(&cobra.Command{}, []string{id}); err != nil {
				t.Fatalf("add %s: %v", id, err)
			}
		})
	}
	shaCalls.Store(0)
	tarballCalls.Store(0)

	// 1. 批量 check-upstream --group public（SHA 未变）：仅 1 次 SHA + 0 次 tarball
	var chkBuf, chkErr bytes.Buffer
	chkCmd := &cobra.Command{}
	chkCmd.SetOut(&chkBuf)
	chkCmd.SetErr(&chkErr)
	skillCheckUpGroup = []string{"public"}
	skillCheckUpExitCode = true
	if err := runSkillCheckUpstream(chkCmd, nil); err != nil {
		t.Fatalf("check-upstream fast-path: %v\nout=%s\nerr=%s", err, chkBuf.String(), chkErr.String())
	}
	if !strings.Contains(chkBuf.String(), "3 up-to-date, 0 outdated") {
		t.Fatalf("unexpected check-upstream output:\n%s", chkBuf.String())
	}
	if shaCalls.Load() != 1 || tarballCalls.Load() != 0 {
		t.Fatalf("batch check fast-path calls = sha:%d tarball:%d, want 1/0", shaCalls.Load(), tarballCalls.Load())
	}

	// 2. 上游更新后批量 pull --group public --yes：整个批次仅 1 次 SHA + 1 次 tarball
	curSHA = sha2
	curTarball = makeCLITestTarGz(t, "acme-skills-"+sha2[:7], buildFiles("1.1.0"))
	shaCalls.Store(0)
	tarballCalls.Store(0)

	var pullBuf, pullErr bytes.Buffer
	pullCmd := &cobra.Command{}
	pullCmd.SetOut(&pullBuf)
	pullCmd.SetErr(&pullErr)
	skillPullGroup = []string{"public"}
	skillPullYes = true
	if err := runSkillPull(pullCmd, nil); err != nil {
		t.Fatalf("pull --group public: %v\nout=%s\nerr=%s", err, pullBuf.String(), pullErr.String())
	}
	if shaCalls.Load() != 1 || tarballCalls.Load() != 1 {
		t.Fatalf("batch pull calls = sha:%d tarball:%d, want 1/1", shaCalls.Load(), tarballCalls.Load())
	}
	if strings.Count(pullBuf.String(), "1.0.0 -> 1.1.0") < 3 {
		t.Fatalf("expected 3 updated skills in pull output:\n%s", pullBuf.String())
	}
}

func TestSkillAddUpstreamMountDisplayAndHint(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	upDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(upDir, "SKILL.md"), []byte("---\nname: root-mirror\nversion: \"1.0.0\"\n---\n# upstream\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte("---\nname: with-src\nversion: \"1.0.0\"\n---\n# custom root\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. bundled --upstream without --source/--mount: shows references/<id> mount and stub hint
	skillSource = ""
	skillAddUpstream = upDir
	skillAddUpstreamMount = ""
	skillAddMode = ""
	outDefault := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"implicit-ref"}); err != nil {
			t.Fatalf("add implicit-ref: %v", err)
		}
	})
	if !strings.Contains(outDefault, "[mount=references/implicit-ref]") {
		t.Fatalf("expected [mount=references/implicit-ref] in output, got: %q", outDefault)
	}
	if !strings.Contains(outDefault, "pass --mount . for a root-mirror skill") {
		t.Fatalf("expected root-mirror hint in output, got: %q", outDefault)
	}

	// 2. bundled --upstream --mount .: shows [mount=.] and suppresses stub hint
	skillSource = ""
	skillAddUpstream = upDir
	skillAddUpstreamMount = storage.SkillUpstreamRootMount
	outRoot := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"root-mirror"}); err != nil {
			t.Fatalf("add root-mirror: %v", err)
		}
	})
	if !strings.Contains(outRoot, "[mount=.]") {
		t.Fatalf("expected [mount=.] in output, got: %q", outRoot)
	}
	if strings.Contains(outRoot, "stub root SKILL.md") {
		t.Fatalf("unexpected stub hint for --mount .: %q", outRoot)
	}

	// 3. bundled --source + --upstream without --mount: shows mount without stub hint
	skillSource = srcDir
	skillAddUpstream = upDir
	skillAddUpstreamMount = ""
	outWithSrc := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"with-src"}); err != nil {
			t.Fatalf("add with-src: %v", err)
		}
	})
	if !strings.Contains(outWithSrc, "[mount=references/with-src]") {
		t.Fatalf("expected [mount=references/with-src] in output, got: %q", outWithSrc)
	}
	if strings.Contains(outWithSrc, "stub root SKILL.md") {
		t.Fatalf("unexpected stub hint when --source is provided: %q", outWithSrc)
	}

	// 4. external mode: shows [mount=.] and never emits bundled stub hint
	sha := "abcdef1234567890abcdef1234567890abcdef12"
	tb := makeCLITestTarGz(t, "acme-ext-"+sha[:7], map[string]string{
		"pkg/SKILL.md": "---\nname: ext-demo\nversion: \"1.0.0\"\n---\n# ext\n",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/ext/commits/HEAD":
			_, _ = w.Write([]byte(sha))
		case "/repos/acme/ext/tarball/" + sha:
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	skillUpstreamFetchOpts = skill.FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      t.TempDir(),
	}
	skillSource = ""
	skillAddMode = storage.SkillStorageExternal
	skillAddUpstream = "github://acme/ext/pkg"
	skillAddUpstreamMount = ""
	outExt := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"ext-demo"}); err != nil {
			t.Fatalf("add ext-demo: %v", err)
		}
	})
	if !strings.Contains(outExt, "Added external skill ext-demo [default] [mount=.]") {
		t.Fatalf("expected external mount output, got: %q", outExt)
	}
	if strings.Contains(outExt, "stub root SKILL.md") {
		t.Fatalf("unexpected stub hint for external skill: %q", outExt)
	}
}
