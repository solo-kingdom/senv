package store

import (
	"context"
	"testing"
	"time"

	"github.com/wii/senv/internal/server/testdb"
)

// pushEntry 是测试辅助：以指定 base_revision 推送单条
func pushEntry(t *testing.T, s *pgStore, userID int64, vault string, kind, grp, key string, rev int64, ciphertext []byte) {
	t.Helper()
	_, _, err := s.PushEntries(context.Background(), userID, 0, vault, []Entry{
		{Kind: kind, Grp: grp, Key: key, Ciphertext: ciphertext, BaseRevision: rev},
	})
	if err != nil {
		t.Fatalf("push %s/%s/%s rev %d: %v", kind, grp, key, rev, err)
	}
}

func TestEntryHistoryRetention(t *testing.T) {
	s := NewSQL(testdb.New(t))
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	for i := 1; i <= 5; i++ {
		pushEntry(t, s, userID, "main", "env", "deploy", "KEY", int64(i-1), []byte{byte(i)})
	}
	// 当前值 = 第 5 版；历史保留最近 3 版（第 4、3、2 版的修改前值 = 4、3、2）
	history, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "deploy", Key: "KEY"})
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("history len = %d, want 3 (retain)", len(history))
	}
	// revision 新到旧：第 4 版修改前的值是 revision 4 的行
	for i, h := range history {
		wantRev := int64(4 - i)
		if h.Revision != wantRev || len(h.Ciphertext) != 1 || h.Ciphertext[0] != byte(wantRev) {
			t.Errorf("history[%d] = rev %d value %v, want rev %d value [%d]", i, h.Revision, h.Ciphertext, wantRev, wantRev)
		}
		if h.Deleted {
			t.Errorf("history[%d] should not be deleted", i)
		}
	}
}

func TestEntryHistoryDisabled(t *testing.T) {
	s := NewSQL(testdb.New(t))
	s.SetHistoryRetain(0)
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	pushEntry(t, s, userID, "main", "env", "g", "K", 0, []byte("v1"))
	pushEntry(t, s, userID, "main", "env", "g", "K", 1, []byte("v2"))
	history, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"})
	if err != nil || len(history) != 0 {
		t.Fatalf("history with retain=0 = %d, %v; want 0", len(history), err)
	}
}

func TestEntryHistoryDeleteRecoverable(t *testing.T) {
	s := NewSQL(testdb.New(t))
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	pushEntry(t, s, userID, "main", "env", "g", "K", 0, []byte("v1"))
	// 推送删除：删除前像（v1）必须进入历史
	_, _, err := s.PushEntries(ctx, userID, 0, "main", []Entry{
		{Kind: "env", Grp: "g", Key: "K", BaseRevision: 1, Deleted: true},
	})
	if err != nil {
		t.Fatalf("push delete: %v", err)
	}
	history, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"})
	if err != nil || len(history) != 1 {
		t.Fatalf("history after delete = %d, %v; want 1", len(history), err)
	}
	if history[0].Deleted || string(history[0].Ciphertext) != "v1" {
		t.Errorf("pre-delete history = %+v, want alive v1", history[0])
	}

	// 从历史恢复（重新创建）：base_revision = 墓碑 revision 2
	_, _, err = s.PushEntries(ctx, userID, 0, "main", []Entry{
		{Kind: "env", Grp: "g", Key: "K", BaseRevision: 2, Ciphertext: []byte("v1")},
	})
	if err != nil {
		t.Fatalf("restore deleted entry: %v", err)
	}
	history, _ = s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"})
	// 恢复推送又产生一条前像（墓碑行 deleted=true），随后新值版本也在
	if len(history) < 1 {
		t.Fatalf("history after restore should not be empty")
	}
}

func TestListHistoryVaultRecent(t *testing.T) {
	s := NewSQL(testdb.New(t))
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	// 首次创建无前像（没有旧值可留）；两次修改各产生一条历史
	pushEntry(t, s, userID, "main", "env", "g1", "K", 0, []byte("v1"))
	pushEntry(t, s, userID, "main", "env", "g1", "K", 1, []byte("v2"))
	pushEntry(t, s, userID, "main", "text", "notes", "README", 0, []byte("t1"))
	pushEntry(t, s, userID, "main", "env", "g1", "K", 2, []byte("v3"))

	all, err := s.ListHistory(ctx, userID, "main", HistoryFilter{})
	if err != nil || len(all) != 2 {
		t.Fatalf("vault recent history = %d, %v; want 2 (creations have no pre-image)", len(all), err)
	}
	// vault 级按 created_at DESC：最近修改（v3 的前像 rev2）在最前
	if all[0].Revision != 2 || string(all[0].Ciphertext) != "v2" {
		t.Errorf("top recent = rev %d %q, want rev 2 v2", all[0].Revision, all[0].Ciphertext)
	}

	// 跨用户隔离：bob 的 main vault 不存在 → ErrNotFound（HTTP 层映射 404）
	otherID, _ := newTestUser(t, s, "bob")
	if _, err := s.ListHistory(ctx, otherID, "main", HistoryFilter{}); err == nil {
		t.Errorf("cross-user vault query should return ErrNotFound")
	}
}

// 相同密文重推、tombstone 重推不消耗历史版本（否则只持 token 即可清历史）。
func TestEntryHistorySkipsUnchangedRepush(t *testing.T) {
	s := NewSQL(testdb.New(t))
	s.SetHistoryRetain(3)
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	pushEntry(t, s, userID, "main", "env", "g", "K", 0, []byte("v1"))
	pushEntry(t, s, userID, "main", "env", "g", "K", 1, []byte("v2")) // 前像 v1
	pushEntry(t, s, userID, "main", "env", "g", "K", 2, []byte("v2")) // 相同密文重推：不应新增
	pushEntry(t, s, userID, "main", "env", "g", "K", 3, []byte("v2")) // 仍不应新增

	history, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || string(history[0].Ciphertext) != "v1" {
		t.Fatalf("history = %+v, want only the v1 pre-image", history)
	}

	// 删除后重复推 tombstone：只留一条墓碑前像，真实最后一版不被挤掉。
	_, _, err = s.PushEntries(ctx, userID, 0, "main", []Entry{{Kind: "env", Grp: "g", Key: "K", BaseRevision: 4, Deleted: true}})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.PushEntries(ctx, userID, 0, "main", []Entry{{Kind: "env", Grp: "g", Key: "K", BaseRevision: 5, Deleted: true}})
	if err != nil {
		t.Fatal(err)
	}
	history, _ = s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"})
	// 期望：v1 前像 + 首次删除留下的 v2 前像（rev4）；重复删除不再新增
	// （第二次删除的前像是墓碑行，与新值一致，不写）。
	if len(history) != 2 {
		t.Fatalf("history after repeated tombstones = %d rows (%+v), want 2", len(history), history)
	}
	foundV2 := false
	for _, h := range history {
		if !h.Deleted && string(h.Ciphertext) == "v2" {
			foundV2 = true
		}
	}
	if !foundV2 {
		t.Fatalf("last real version v2 evicted from history: %+v", history)
	}
}

// 历史行记录服务端认定的操作者（client/user）与变更时刻。
func TestEntryHistoryActor(t *testing.T) {
	s := NewSQL(testdb.New(t))
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	code, err := s.CreateRegistrationCode(ctx, userID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, client, err := s.RegisterClient(ctx, code, "dev-a")
	if err != nil {
		t.Fatal(err)
	}

	pushEntry(t, s, userID, "main", "env", "g", "K", 0, []byte("v1"))
	if _, _, err := s.PushEntries(ctx, userID, client.ID, "main", []Entry{
		{Kind: "env", Grp: "g", Key: "K", BaseRevision: 1, Ciphertext: []byte("v2")},
	}); err != nil {
		t.Fatal(err)
	}

	history, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"})
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %d, %v; want 1", len(history), err)
	}
	h := history[0]
	if h.ActorClientID != client.ID || h.ActorUserID != userID {
		t.Errorf("actor = client %d user %d, want %d/%d", h.ActorClientID, h.ActorUserID, client.ID, userID)
	}
	if h.ActorClientName != "dev-a" {
		t.Errorf("actor client name = %q, want dev-a", h.ActorClientName)
	}
	if h.ReplacedAt.IsZero() {
		t.Error("replaced_at should be set")
	}
}

// admin 侧裁剪：把所有 vault 的历史裁到指定版本数。
func TestPruneAllHistory(t *testing.T) {
	s := NewSQL(testdb.New(t))
	s.SetHistoryRetain(10)
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	for i := 1; i <= 6; i++ {
		pushEntry(t, s, userID, "main", "env", "g", "K", int64(i-1), []byte{byte(i)})
	}
	if h, _ := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"}); len(h) != 5 {
		t.Fatalf("history before prune = %d, want 5", len(h))
	}
	n, err := s.PruneAllHistory(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("pruned rows = %d, want 3", n)
	}
	if h, _ := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "env", Grp: "g", Key: "K"}); len(h) != 2 {
		t.Fatalf("history after prune = %d, want 2", len(h))
	}
}

// 不可变 skill@* 版本快照更新与删除不应写入 entries_history，而活跃主条目仍正常留存前像。
func TestEntryHistorySkipsSkillVersionSnapshots(t *testing.T) {
	s := NewSQL(testdb.New(t))
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	// 活跃主条目 skill/base/butler：写入 -> 更新 -> 删除，均应留存前像
	pushEntry(t, s, userID, "main", "skill", "base", "butler", 0, []byte("active-v1"))
	pushEntry(t, s, userID, "main", "skill", "base", "butler", 1, []byte("active-v2"))

	// 版本快照 skill/base/butler@v1：写入 -> 覆写 -> tombstone 删除，均不应留存前像
	pushEntry(t, s, userID, "main", "skill", "base", "butler@v1", 0, []byte("snap-v1"))
	pushEntry(t, s, userID, "main", "skill", "base", "butler@v1", 3, []byte("snap-v1-force"))
	if _, _, err := s.PushEntries(ctx, userID, 0, "main", []Entry{
		{Kind: "skill", Grp: "base", Key: "butler@v1", BaseRevision: 4, Deleted: true},
	}); err != nil {
		t.Fatalf("delete butler@v1: %v", err)
	}

	activeHist, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "skill", Grp: "base", Key: "butler"})
	if err != nil || len(activeHist) != 1 {
		t.Fatalf("active skill history len = %d (err=%v), want 1", len(activeHist), err)
	}
	snapHist, err := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "skill", Grp: "base", Key: "butler@v1"})
	if err != nil || len(snapHist) != 0 {
		t.Fatalf("skill@v1 history len = %d (err=%v), want 0", len(snapHist), err)
	}
}

// PruneHistory 支持 purge-skill-versions、before 与 retain 组合清理。
func TestPruneHistoryOptions(t *testing.T) {
	s := NewSQL(testdb.New(t))
	s.SetHistoryRetain(10)
	ctx := context.Background()
	userID, _ := newTestUser(t, s, "alice")

	// 造常规历史：env/g/K 有 4 条历史，skill/base/butler 有 2 条历史
	for i := 1; i <= 5; i++ {
		pushEntry(t, s, userID, "main", "env", "g", "K", int64(i-1), []byte{byte(i)})
	}
	pushEntry(t, s, userID, "main", "skill", "base", "butler", 0, []byte("s1"))
	pushEntry(t, s, userID, "main", "skill", "base", "butler", 6, []byte("s2"))
	pushEntry(t, s, userID, "main", "skill", "base", "butler", 7, []byte("s3"))

	// 直接插入 2 条存量 skill@* 历史行（模拟升级前已落库的数据）
	var vaultID int64
	if err := s.pool.QueryRow(ctx, `SELECT id FROM vaults WHERE user_id = $1 AND name = 'main'`, userID).Scan(&vaultID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO entries_history (vault_id, kind, grp, key, ciphertext, revision, created_at, deleted, replaced_at)
		 VALUES ($1, 'skill', 'base', 'butler@v1', $2, 100, now(), false, now()),
		        ($1, 'skill', 'base', 'butler@v2', $3, 101, now(), false, now())`,
		vaultID, []byte("old-v1"), []byte("old-v2")); err != nil {
		t.Fatal(err)
	}

	// 把 env/g/K 最老的 2 条历史时间拨回 45 天前
	oldTime := time.Now().Add(-45 * 24 * time.Hour)
	if _, err := s.pool.Exec(ctx,
		`UPDATE entries_history SET replaced_at = $1, created_at = $1
		 WHERE vault_id = $2 AND kind = 'env' AND key = 'K' AND revision IN (1, 2)`,
		oldTime, vaultID); err != nil {
		t.Fatal(err)
	}

	// 空选项报错
	if _, err := s.PruneHistory(ctx, HistoryPruneOptions{}); err == nil {
		t.Fatal("empty HistoryPruneOptions should fail")
	}

	// 1. 仅清理存量 skill@* 历史
	n, err := s.PruneHistory(ctx, HistoryPruneOptions{PurgeSkillVersions: true})
	if err != nil || n != 2 {
		t.Fatalf("PurgeSkillVersions = (%d, %v), want (2, nil)", n, err)
	}
	if h, _ := s.ListHistory(ctx, userID, "main", HistoryFilter{Kind: "skill", Grp: "base", Key: "butler"}); len(h) != 2 {
		t.Fatalf("active skill history should remain untouched, got %d", len(h))
	}

	// 2. 按时间清理 30 天前的历史（命中 env/g/K 的 rev 1、2）
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	n, err = s.PruneHistory(ctx, HistoryPruneOptions{Before: &cutoff})
	if err != nil || n != 2 {
		t.Fatalf("PruneHistory(Before) = (%d, %v), want (2, nil)", n, err)
	}

	// 3. 按 retain=1 裁剪剩余（env/g/K 剩 2 -> 1，skill/base/butler 剩 2 -> 1，共删 2 行）
	n, err = s.PruneHistory(ctx, HistoryPruneOptions{Retain: 1})
	if err != nil || n != 2 {
		t.Fatalf("PruneHistory(Retain=1) = (%d, %v), want (2, nil)", n, err)
	}
}
