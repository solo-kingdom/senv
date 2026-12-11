# ADR-0040: Text 条目三方自动合并与推送冲突精准计数

`senv sync` 此前仅对 `skill_index` 实现基于精确共同祖先的三方自动合并（`MergeSkillIndex3Way`），而所有 `text` 条目均按整块密文 `BaseRevision` 乐观锁判冲突。多机对追加型文本（如 `profile:preferences`、`notes:*`）各自在末尾追加不同条目或修改不同段落时，仍会中止整次 `senv sync` 等待人工 `$EDITOR` 合并；同时 `autoPush` 的告警将整批 `dirty` 数打印成「N 条推送冲突」，掩盖了真实冲突数。

## 决策

1. **严格无冲突的 `text` 三方自动合并（`internal/conflict/text_merge.go`）**
   - 复用服务端条目历史（`History`），精确命中 `hv.Revision == local.Revision` 作为共同祖先 `base`；找不到精确 `base` 时 fail-closed，绝不做无祖先猜测合并。
   - 仅处理非删除、`text` kind、且跳过保留组 `llm-keys`（大小写不敏感，密钥类文本永不自动合并）；合并结果受 `storage.MaxTextSize`（512 KiB）和纯 UTF-8/无 NUL 约束。
   - 同时保护 `TextEntry.Description`（双端改为不同值视为冲突）与 `TextEntry.Value`：
     - **双端纯末尾追加快路径（O(N)）**：双端均以 `base` 全部行为前缀时，按「远端新增 + 本地新增」顺序拼接并对完全相同的追加去重（兼容末行无换行符的文本）。
     - **通用按行三方合并（LCS）**：仅当 `base→local` 与 `base→remote` 的编辑区间严格不重叠且不在同一点做不同插入（或对同一区间做完全相同修改）时自动合并；任意重叠、同点不同插入或超出 4096 行上限均 fail-closed 返回冲突。
   - 在 `cmd/sync.go` 的自动收敛链（等价假冲突收养 → `skill_index` 三方合并 → **`text` 三方合并**）中接入，受 `--no-heal-equivalent` 统一开关控制；全部冲突自动收敛后由 `finishSyncAfterResolution` 继续推完同批其他无冲突待推送条目。

2. **修复 `autoPush` 冲突计数失真（`cmd/autosync.go`）**
   - `printAutoPushWarning` 以实际冲突条目数 `len(conflict.Conflicts)`（含 `MetadataConflict` 时 +1）作为冲突计数；当总待推送 `dirty > conflictCount` 时输出 `⚠ <conflictCount> 条推送冲突（共 <dirty> 条待推送）：<items>；运行 senv sync 解决`，避免把无冲突待推送条目误报为冲突。

## Status

accepted（2026-12-11）
