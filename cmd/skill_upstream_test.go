package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/wii/senv/internal/skill"
)

func TestSkillUpstreamCLIFlowCheckAndPull(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	// 准备本地目录上游与 HTTP 单文件上游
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

	// 1. 通过 --upstream 直接新增两个 skill（不传 --source）
	skillAddUpstream = upDir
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
	skillGroup = "svc"
	skillAddExtra = ""
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"vanta"}); err != nil {
			t.Fatalf("add vanta from HTTP upstream: %v", err)
		}
	})

	// show 与 list 展示 Upstream
	showOut := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"vanta"}); err != nil {
			t.Fatalf("show vanta: %v", err)
		}
	})
	if !strings.Contains(showOut, "Upstream: "+srv.URL+"/skill.md") {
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
	if !strings.Contains(buf.String(), "2 up-to-date, 0 outdated") {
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
	if err == nil || !strings.Contains(err.Error(), "2 skill(s) outdated") {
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
	if !strings.Contains(buf.String(), "2 up-to-date, 0 outdated") {
		t.Fatalf("expected all up-to-date after pull:\n%s", buf.String())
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

	// 绑定 upstream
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
	if !strings.Contains(showOut, "Upstream: "+filepath.ToSlash(filepath.Clean(src))) {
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
	if strings.Contains(showOut2, "Upstream:") {
		t.Fatalf("upstream should be cleared:\n%s", showOut2)
	}
}
