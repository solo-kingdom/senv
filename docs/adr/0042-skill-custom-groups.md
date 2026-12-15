# ADR-0042: Skill 多对多自定义场景分组与按分组安装（Custom Skill Groups）

`senv skill` 此前每个 skill 仅能归属单一存储分组（`SkillEntry.Group`，密文位于 `skills/<group>/<id>.enc`），无法把同一 skill 同时编入多个使用场景分组（如 `work`、`ops`、`mobile`）并按单组或多组并集安装；TUI Skill Tab 侧栏也仅支持只读浏览。本 ADR 决定在不破坏既有存储物理布局与同步协议的前提下，引入多对多自定义场景分组模型。

## 决策

1. **存储模型：主存储分组不变 + `SkillGroup.Skills` 维护额外成员**
   - 保留 `SkillEntry.Group` 作为唯一存储主组与物理密文目录（`skills/<group>/<id>.enc`），**不搬迁密文，零改动 `senv-server` 与同步协议**。
   - 在 `storage.SkillGroup` 新增 `skills []string`（`json:"skills,omitempty"`），记录额外归入该分组的 skill ID 列表（按字典序去重存储，且不含主组已为本组的冗余自引用）。
   - 放弃另建平行的 `sets/bundles` 实体（统一使用 `skill group` 心智），也放弃把额外组切片写入 `SkillEntry`（编组只改动 `Groups[g]`，与并发修改 skill 版本/上游在 `MergeSkillIndex3Way` 下天然无冲突）。
   - `normalizeSkillIndex` 对 `grp.Skills` 执行 fail-closed 校验：成员 ID 必须合法且存在于 `index.Skills`，缺失即拒绝加载/保存。

2. **策略继承与删组保护边界**
   - `EffectivePolicy(entry)` 继续严格继承主分组 `entry.NormalizedGroup()`，不从额外场景分组做多路策略合并，避免同一 skill 跨多个场景组时出现 `default_install` / `install_scope` 策略菱形冲突；多组 `apply` 如需统一覆写落点，沿用 `--scope` / `--dir` / `--target`。
   - `default` 组与含主归属 skill 的分组始终禁止删除；仅含额外成员引用的自定义场景组默认拒绝删除，显式 `--force`（TUI 确认弹层）放行删除且保留所有 skill 本体；`skill remove` 时自动清理所有分组中的额外成员引用。

3. **三方合并引用完整性**
   - `MergeSkillIndex3Way` 合并 `Groups` 与 `Skills` 后校验引用完整性：若一侧删除 skill 而另一侧将其加入分组 `Skills`，标记 `"group:<g>"` 冲突并 fail-closed 退回人工/规则裁决；若一侧迁移主组到 `g` 同时另一侧将其加入 `g.Skills`，自动剔除冗余自引用。
   - `RenderSkillIndexDiff` 补充输出分组成员增删差异。

4. **CLI 与 TUI 同步对齐**
   - CLI：新增 `senv skill group show <name>`、`senv skill group member <add|remove|set>`、`group add --skill`、`group delete --force`、`skill add --extra-group`、`skill edit --add-group/--remove-group`；并将 `apply`、`unapply`、`list`、`check-upstream`、`pull` 的 `--group` 升级为可重复/逗号分隔多组并集。
   - TUI Skill Tab：侧栏选中真实分组时支持 `+` 新建、`e` 编辑、`d` 删除、`enter` 详情、`m` 组成员多选、`x/X/u/U` 整组计划安装/卸载；条目侧支持 `t` 勾选所属自定义场景组、`All` 计数按唯一 skill 去重、`/(过滤)` 匹配额外组名；选中 `All` 时保留既有单条操作键位兼容。

## Status

accepted（2026-12-15）
