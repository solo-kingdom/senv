package cmd

import (
	"strings"
	"testing"

	"github.com/wii/senv/internal/provider"
)

func TestSyncSuccessReportHealed(t *testing.T) {
	var b strings.Builder
	writeSyncSuccessReport(&b, &provider.SyncResult{
		Pull:   &provider.PullResult{},
		Push:   &provider.PushResult{},
		Dirty:  1,
		Healed: 2,
	})
	out := b.String()
	if !strings.Contains(out, "已自动修复 2 条同步状态") {
		t.Errorf("output missing heal report: %q", out)
	}
	if !strings.Contains(out, "同步完成") || strings.Contains(out, "已是最新") {
		t.Errorf("healing sync must complete, not report no-op: %q", out)
	}
}

func TestSyncSuccessReportNoOpUnchanged(t *testing.T) {
	var b strings.Builder
	writeSyncSuccessReport(&b, &provider.SyncResult{Pull: &provider.PullResult{}, Push: &provider.PushResult{}})
	if out := b.String(); !strings.Contains(out, "已是最新，无需同步") || strings.Contains(out, "已自动修复") {
		t.Errorf("no-op output changed: %q", out)
	}
}

func TestSyncSuccessReportSkillApplyHint(t *testing.T) {
	var b strings.Builder
	writeSyncSuccessReport(&b, &provider.SyncResult{
		Pull: &provider.PullResult{
			Applied:           2,
			AppliedSkills:     []string{"feg-ml-ops", "taskrail"},
			SkillIndexUpdated: true,
		},
		Push: &provider.PushResult{},
	})
	out := b.String()
	if !strings.Contains(out, "拉取到 skill 更新（feg-ml-ops, taskrail）") {
		t.Errorf("missing applied skills hint: %q", out)
	}
	if !strings.Contains(out, "senv skill apply feg-ml-ops taskrail") {
		t.Errorf("missing apply command hint: %q", out)
	}

	b.Reset()
	writeSyncSuccessReport(&b, &provider.SyncResult{
		Pull: &provider.PullResult{
			Applied:           1,
			SkillIndexUpdated: true,
		},
		Push: &provider.PushResult{},
	})
	if out := b.String(); !strings.Contains(out, "skill_index") || !strings.Contains(out, "senv skill apply --default") {
		t.Errorf("missing skill_index hint: %q", out)
	}

	b.Reset()
	writeSyncSuccessReport(&b, &provider.SyncResult{
		Pull: &provider.PullResult{Applied: 1},
		Push: &provider.PushResult{},
	})
	if out := b.String(); strings.Contains(out, "skill apply") {
		t.Errorf("unexpected skill hint when no skill updated: %q", out)
	}
}
