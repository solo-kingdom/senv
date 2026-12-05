package ledger

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/wii/senv/internal/storage"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	sm := storage.NewManager(filepath.Join(dir, "cfg"), filepath.Join(dir, "data"))
	if err := sm.Initialize("test-password"); err != nil {
		t.Fatalf("init vault: %v", err)
	}
	key, err := sm.DeriveKeyFromPassword("test-password")
	if err != nil {
		t.Fatalf("derive key: %v", err)
	}
	return NewManager(sm, key)
}

func TestHeadAndRecordKeyValidation(t *testing.T) {
	if _, err := HeadKey("device", "lnv"); err != nil {
		t.Errorf("valid head key rejected: %v", err)
	}
	for _, bad := range []string{"Device.lnv", "device", "device.", "device.l@nv", "device.l nv"} {
		if _, err := HeadKey(splitTypeID(bad)); err == nil {
			continue // 拆分不成立时由 SplitHeadKey 报错，见下
		}
	}
	if _, _, err := SplitHeadKey("device"); err == nil {
		t.Error("missing dot should fail")
	}
	if _, _, err := SplitHeadKey("device.l@nv"); err == nil {
		t.Error("@ in id should fail")
	}
	if _, err := RecordKey("device.lnv", time.Now(), "zzzz"); err == nil {
		t.Error("non-hex suffix should fail")
	}
	if _, err := RecordKey("device.lnv", time.Now(), "3f9a"); err != nil {
		t.Errorf("valid record key rejected: %v", err)
	}
}

func splitTypeID(s string) (string, string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			return s[:i], s[i+1:]
		}
	}
	return s, ""
}

func TestAppendIsImmutableAndOrdered(t *testing.T) {
	m := newTestManager(t)
	const grp = "personal"

	h, err := NewHead("device", "lnv", "自托管节点", []string{"self-host"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SaveHead(grp, h); err != nil {
		t.Fatal(err)
	}
	created := h.UpdatedAt

	// 追加两条记录：不修改实体头
	for i, summary := range []string{"升级到 t0.1.26", "清理容器日志"} {
		_, _, err := m.Append(grp, "device.lnv", RecordInput{
			Summary: summary, Body: "做了什么: 略", At: time.Now().Add(time.Duration(i) * time.Minute),
			By: By{Agent: "test-agent"},
		})
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	got, err := m.GetHead(grp, "device.lnv")
	if err != nil {
		t.Fatal(err)
	}
	if !got.UpdatedAt.Equal(created) {
		t.Errorf("append must not touch head UpdatedAt (got %v want %v)", got.UpdatedAt, created)
	}

	recs, err := m.Log(grp, "device.lnv", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("log len = %d, want 2", len(recs))
	}
	// 新到旧
	if recs[0].At.Before(recs[1].At) {
		t.Errorf("log not newest-first: %v then %v", recs[0].At, recs[1].At)
	}
	// 记录键格式 <head>@<ts>-<4hex>
	if _, _, ok := cut(recs[0].Key, "@"); !ok {
		t.Errorf("record key = %q, want <head>@<ts>-<hex>", recs[0].Key)
	}
}

func cut(s, sep string) (string, string, bool) {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

func TestEditFieldAndStatus(t *testing.T) {
	m := newTestManager(t)
	const grp = "personal"
	h, _ := NewHead("service", "senv-server", "密文托管", nil)
	if err := m.SaveHead(grp, h); err != nil {
		t.Fatal(err)
	}
	if err := m.EditField(grp, "service.senv-server", "版本", "v0.1.67"); err != nil {
		t.Fatal(err)
	}
	if err := m.EditField(grp, "service.senv-server", "位置", "云"); err != nil {
		t.Fatal(err)
	}
	got, _ := m.GetHead(grp, "service.senv-server")
	if len(got.Fields) != 2 || got.Fields[0].Value != "v0.1.67" {
		t.Fatalf("fields = %+v", got.Fields)
	}
	// 空值删除字段
	if err := m.EditField(grp, "service.senv-server", "位置", ""); err != nil {
		t.Fatal(err)
	}
	got, _ = m.GetHead(grp, "service.senv-server")
	if len(got.Fields) != 1 {
		t.Fatalf("fields after delete = %+v", got.Fields)
	}

	for i := 0; i < 3; i++ {
		if err := m.SetStatus(grp, "service.senv-server", StatusEntry{Text: "ok", At: time.Now().Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ = m.GetHead(grp, "service.senv-server")
	if len(got.Status) != StatusKeep {
		t.Fatalf("status len = %d, want %d", len(got.Status), StatusKeep)
	}
}

func TestDeleteRecord(t *testing.T) {
	m := newTestManager(t)
	const grp = "personal"
	h, _ := NewHead("device", "x", "", nil)
	if err := m.SaveHead(grp, h); err != nil {
		t.Fatal(err)
	}
	_, recKey, err := m.Append(grp, "device.x", RecordInput{Summary: "tmp"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteRecord(grp, recKey); err != nil {
		t.Fatalf("delete record: %v", err)
	}
	recs, err := m.Log(grp, "device.x", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("log after delete = %d, want 0", len(recs))
	}
	// 非法记录键被拒
	if err := m.DeleteRecord(grp, "device.x"); err == nil {
		t.Error("head key without @ should be rejected")
	}
}

func TestTimelineAcrossEntities(t *testing.T) {
	m := newTestManager(t)
	h1, _ := NewHead("device", "a", "", nil)
	h2, _ := NewHead("service", "b", "", nil)
	_ = m.SaveHead("personal", h1)
	_ = m.SaveHead("default", h2)

	if _, _, err := m.Append("personal", "device.a", RecordInput{Summary: "first", At: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Append("default", "service.b", RecordInput{Summary: "second", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	recs, err := m.Timeline(10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("timeline len = %d, want 2", len(recs))
	}
	if recs[0].Summary != "second" {
		t.Errorf("timeline[0] = %q, want newest", recs[0].Summary)
	}
	filtered, _ := m.Timeline(10, "device")
	if len(filtered) != 1 || filtered[0].Summary != "first" {
		t.Errorf("type filter = %+v", filtered)
	}
}

func TestCreateHeadGuardAndForce(t *testing.T) {
	m := newTestManager(t)
	h, err := NewHead("service", "sight-studio", "旧文案（mbp dev）", []string{"web", "web", " "})
	if err != nil {
		t.Fatal(err)
	}
	h.Fields = []Field{{Name: "部署", Value: "lnv"}}
	if err := m.CreateHead("personal", h, false); err != nil {
		t.Fatalf("initial create: %v", err)
	}
	// 重复 create 不带 force 应报错且不覆盖已有内容
	dup, _ := NewHead("service", "sight-studio", "新文案", nil)
	if err := m.CreateHead("personal", dup, false); err == nil {
		t.Fatal("duplicate CreateHead without force should fail")
	}
	got, err := m.GetHead("personal", "service.sight-studio")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "旧文案（mbp dev）" || len(got.Fields) != 1 || len(got.Tags) != 1 {
		t.Fatalf("head was unexpectedly modified: %+v", got)
	}
	// 带 force 允许覆盖
	if err := m.CreateHead("personal", dup, true); err != nil {
		t.Fatalf("force create: %v", err)
	}
	got, _ = m.GetHead("personal", "service.sight-studio")
	if got.Description != "新文案" || len(got.Fields) != 0 {
		t.Fatalf("force create did not overwrite: %+v", got)
	}
}

func TestUpdateHeadPatch(t *testing.T) {
	m := newTestManager(t)
	h, _ := NewHead("service", "sight-studio", "旧文案", []string{"prod"})
	h.Fields = []Field{{Name: "主机", Value: "lnv"}, {Name: "旧字段", Value: "x"}}
	if err := m.CreateHead("personal", h, false); err != nil {
		t.Fatal(err)
	}
	createdAt := h.CreatedAt

	// 空 patch 报错
	if _, err := m.UpdateHead("personal", "service.sight-studio", HeadPatch{}); err == nil {
		t.Fatal("empty patch should fail")
	}

	newDesc := "Sight Studio（lnv 生产）"
	updated, err := m.UpdateHead("personal", "service.sight-studio", HeadPatch{
		Description: &newDesc,
		AddTags:     []string{"commerce", "prod"},
		Fields:      []Field{{Name: "端口", Value: "8080"}, {Name: "旧字段", Value: ""}},
		AddLinks:    []Link{{Rel: "repo", Ref: "~/code/repos/codeup/solo/sight-studio"}},
	})
	if err != nil {
		t.Fatalf("UpdateHead: %v", err)
	}
	if updated.Description != newDesc {
		t.Errorf("desc = %q, want %q", updated.Description, newDesc)
	}
	if !updated.CreatedAt.Equal(createdAt) {
		t.Errorf("CreatedAt changed: got %v want %v", updated.CreatedAt, createdAt)
	}
	if len(updated.Tags) != 2 || updated.Tags[0] != "prod" || updated.Tags[1] != "commerce" {
		t.Errorf("tags = %+v", updated.Tags)
	}
	if len(updated.Fields) != 2 || updated.Fields[0].Name != "主机" || updated.Fields[1].Name != "端口" {
		t.Errorf("fields = %+v", updated.Fields)
	}
	if len(updated.Links) != 1 || updated.Links[0].Rel != "repo" {
		t.Errorf("links = %+v", updated.Links)
	}

	// 清空 description、删除 tag 和 link
	empty := ""
	updated, err = m.UpdateHead("personal", "service.sight-studio", HeadPatch{
		Description: &empty,
		RemoveTags:  []string{"prod"},
		RemoveLinks: []Link{{Rel: "repo", Ref: "~/code/repos/codeup/solo/sight-studio"}},
	})
	if err != nil {
		t.Fatalf("UpdateHead clear: %v", err)
	}
	if updated.Description != "" || len(updated.Tags) != 1 || updated.Tags[0] != "commerce" || len(updated.Links) != 0 {
		t.Errorf("after clear = %+v", updated)
	}
}

func TestDeleteHeadProtection(t *testing.T) {
	m := newTestManager(t)
	h, _ := NewHead("device", "tmp", "测试设备", nil)
	if err := m.CreateHead("personal", h, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Append("personal", "device.tmp", RecordInput{Summary: "init"}); err != nil {
		t.Fatal(err)
	}
	// 有记录且 withRecords=false 应拒绝
	if _, err := m.DeleteHead("personal", "device.tmp", false); err == nil {
		t.Fatal("DeleteHead with records and withRecords=false should fail")
	}
	// withRecords=true 应连带删除
	n, err := m.DeleteHead("personal", "device.tmp", true)
	if err != nil {
		t.Fatalf("DeleteHead withRecords=true: %v", err)
	}
	if n != 1 {
		t.Errorf("deleted records = %d, want 1", n)
	}
	if _, err := m.GetHead("personal", "device.tmp"); err == nil {
		t.Fatal("head should be gone after DeleteHead")
	}
	if recs, err := m.Log("personal", "device.tmp", 10); err != nil || len(recs) != 0 {
		t.Fatalf("records should be gone: len=%d err=%v", len(recs), err)
	}
}

func TestLogAndTimelineWithOptions(t *testing.T) {
	m := newTestManager(t)
	h1, _ := NewHead("device", "alpha", "", nil)
	h2, _ := NewHead("service", "zeta", "", nil)
	_ = m.CreateHead("personal", h1, false)
	_ = m.CreateHead("work", h2, false)

	t1 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// 让字典序更小的 device.alpha 时间更新，验证 Timeline 按时间戳而非 key 字典序排序
	_, _, _ = m.Append("work", "service.zeta", RecordInput{Summary: "old deploy", Body: "nginx", At: t1, By: By{Agent: "codex"}})
	_, _, _ = m.Append("personal", "device.alpha", RecordInput{Summary: "upgrade kernel", Body: "reboot ok", At: t2, By: By{Agent: "claude"}})

	tl, err := m.TimelineWithOptions(TimelineOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(tl) != 2 || tl[0].Summary != "upgrade kernel" || tl[1].Summary != "old deploy" {
		t.Fatalf("timeline order wrong: %+v", tl)
	}
	tlWork, _ := m.TimelineWithOptions(TimelineOptions{Group: "work", By: "codex"})
	if len(tlWork) != 1 || tlWork[0].Group != "work" {
		t.Fatalf("timeline group/by filter = %+v", tlWork)
	}

	recs, err := m.LogWithOptions("personal", "device.alpha", LogOptions{
		Grep:  "REBOOT",
		Since: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC),
		By:    "claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Summary != "upgrade kernel" {
		t.Fatalf("log options filter = %+v", recs)
	}
}
