package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/wii/senv/internal/ledger"
	"github.com/wii/senv/internal/session"
)

var (
	ledgerGroup       string
	ledgerLimit       int
	ledgerType        string
	ledgerSummary     string
	ledgerBody        string
	ledgerBodyF       string
	ledgerKind        string
	ledgerAgent       string
	ledgerAt          string
	ledgerSupersedes  []string
	ledgerText        string
	ledgerLevel       string
	ledgerDesc        string
	ledgerForce       bool
	ledgerCreateTags  []string
	ledgerCreateFlds  []string
	ledgerCreateLinks []string
	ledgerEditDesc    string
	ledgerEditFields  []string
	ledgerEditTags    string
	ledgerEditAddTags []string
	ledgerEditRmTags  []string
	ledgerEditAddLnks []string
	ledgerEditRmLnks  []string
	ledgerListAll     bool
	ledgerLogGrep     string
	ledgerLogSince    string
	ledgerLogBy       string
	ledgerTimelineBy  string
	ledgerYes         bool
	ledgerWithRecords bool
	ledgerJSON        bool
)

// ledgerHeadJSON 在 --json 输出中附带运行时 Group 字段（不写入加密载荷）。
type ledgerHeadJSON struct {
	Group string `json:"group,omitempty"`
	ledger.Head
}

type ledgerGetJSON struct {
	Head    ledgerHeadJSON         `json:"head"`
	Records []ledger.RecordWithKey `json:"records"`
}

func toLedgerHeadJSON(h ledger.Head) ledgerHeadJSON {
	return ledgerHeadJSON{Group: h.Group, Head: h}
}

func writeLedgerJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func parseFieldSpecs(specs []string) ([]ledger.Field, error) {
	out := make([]ledger.Field, 0, len(specs))
	for _, spec := range specs {
		name, value, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("--field 需为 名称=值（收到 %q；值为空表示删除）", spec)
		}
		out = append(out, ledger.Field{Name: strings.TrimSpace(name), Value: value})
	}
	return out, nil
}

func parseLinkSpecs(specs []string) ([]ledger.Link, error) {
	out := make([]ledger.Link, 0, len(specs))
	for _, spec := range specs {
		rel, ref, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(rel) == "" || strings.TrimSpace(ref) == "" {
			return nil, fmt.Errorf("关联参数需为 rel=ref（收到 %q）", spec)
		}
		out = append(out, ledger.Link{Rel: strings.TrimSpace(rel), Ref: strings.TrimSpace(ref)})
	}
	return out, nil
}

func splitCSVTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

var ledgerCmd = &cobra.Command{
	Use:   "ledger",
	Short: "台账：实体头 + 不可变操作记录（server / git 模式均可）",
	Long: `台账保存「实体（设备 / 服务 / 基础设施 / agent 端点）+ 只追加操作记录」。

  senv ledger create device.lnv --group personal --description "自托管节点" --tag self-host
  senv ledger list [--group personal | --all] [--type device] [--json]
  senv ledger get personal:device.lnv [--json]
  senv ledger append personal:device.lnv --summary "升级到 t0.1.26" --body-file note.md [--supersedes <key>]
  senv ledger log personal:device.lnv --limit 10 [--grep 关键词] [--since YYYY-MM-DD] [--by agent] [--json]
  senv ledger timeline --limit 20 [--group personal] [--type device] [--by agent] [--json]
  senv ledger edit personal:device.lnv --description "新说明" --field "位置=家里" --add-tag prod --add-link repo=~/code
  senv ledger set-status personal:device.lnv --text "在线，磁盘 53%" --level warn
  senv ledger delete-record personal:device.lnv@20261123T091500Z-3f9a
  senv ledger delete personal:device.lnv [--with-records] [--yes]

记录写入只新增条目（不可变），多机并发追加不会冲突；写错了用 --kind correction 追加更正。`,
}

var ledgerCreateCmd = &cobra.Command{
	Use:   "create [<group>:]<type>.<id>",
	Short: "登记实体头（默认防覆盖，覆盖需 --force）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, err := getLedgerManager()
		if err != nil {
			return err
		}
		grp, key := ledgerGroup, args[0]
		if g, k, ok := strings.Cut(args[0], ":"); ok {
			grp, key = g, k
		}
		typ, id, err := ledger.SplitHeadKey(key)
		if err != nil {
			return err
		}
		fields, err := parseFieldSpecs(ledgerCreateFlds)
		if err != nil {
			return err
		}
		links, err := parseLinkSpecs(ledgerCreateLinks)
		if err != nil {
			return err
		}
		h, err := ledger.NewHead(typ, id, ledgerDesc, ledgerCreateTags)
		if err != nil {
			return err
		}
		h.Fields = fields
		h.Links = links
		if err := m.CreateHead(grp, h, ledgerForce); err != nil {
			return err
		}
		fmt.Printf("✓ 已登记实体 %s.%s（group=%s）\n", typ, id, grp)
		auditOp(session.AuditOpLedger, "ledger:"+grp+":"+typ+"."+id, true, "create")
		return nil
	},
}

var ledgerListCmd = &cobra.Command{
	Use:   "list",
	Short: "列出实体（默认当前 --group，--all 跨全部分组）",
	RunE: func(cmd *cobra.Command, args []string) error {
		if ledgerListAll && cmd.Flags().Changed("group") {
			return fmt.Errorf("--all 与 --group 不能同时指定")
		}
		m, err := getLedgerManager()
		if err != nil {
			return err
		}
		targetGroup := ledgerGroup
		if ledgerListAll {
			targetGroup = ""
		}
		heads, err := m.ListHeads(targetGroup)
		if err != nil {
			return err
		}
		filtered := heads[:0]
		for _, h := range heads {
			if ledgerType == "" || h.Type == ledgerType {
				filtered = append(filtered, h)
			}
		}
		if ledgerJSON {
			out := make([]ledgerHeadJSON, 0, len(filtered))
			for _, h := range filtered {
				out = append(out, toLedgerHeadJSON(h))
			}
			return writeLedgerJSON(out)
		}
		if ledgerListAll {
			fmt.Printf("%-12s %-10s %-28s %-24s %s\n", "分组", "类型", "实体", "说明", "更新时间")
			for _, h := range filtered {
				fmt.Printf("%-12s %-10s %-28s %-24s %s\n", truncateCell(h.Group, 12), h.Type, h.ID,
					truncateCell(h.Description, 24), h.UpdatedAt.Local().Format("2006-01-02 15:04"))
			}
			return nil
		}
		fmt.Printf("%-10s %-28s %-24s %s\n", "类型", "实体", "说明", "更新时间")
		for _, h := range filtered {
			fmt.Printf("%-10s %-28s %-24s %s\n", h.Type, h.ID, truncateCell(h.Description, 24),
				h.UpdatedAt.Local().Format("2006-01-02 15:04"))
		}
		return nil
	},
}

var ledgerGetCmd = &cobra.Command{
	Use:   "get <group>:<type>.<id>",
	Short: "查看实体头与最近记录",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		h, err := m.GetHead(grp, key)
		if err != nil {
			return err
		}
		recs, err := m.Log(grp, key, ledgerLimit)
		if err != nil {
			return err
		}
		if ledgerJSON {
			if recs == nil {
				recs = []ledger.RecordWithKey{}
			}
			return writeLedgerJSON(ledgerGetJSON{
				Head:    toLedgerHeadJSON(*h),
				Records: recs,
			})
		}
		fmt.Printf("# %s.%s  (%s)\n", h.Type, h.ID, h.Description)
		if len(h.Tags) > 0 {
			fmt.Printf("标签: %s\n", strings.Join(h.Tags, ", "))
		}
		if len(h.Fields) > 0 {
			fmt.Println("\n## 基本信息")
			for _, f := range h.Fields {
				fmt.Printf("- %s: %s\n", f.Name, f.Value)
			}
		}
		if len(h.Links) > 0 {
			fmt.Println("\n## 关联")
			for _, l := range h.Links {
				fmt.Printf("- %s: %s\n", l.Rel, l.Ref)
			}
		}
		if len(h.Status) > 0 {
			fmt.Println("\n## 最近状态")
			for _, s := range h.Status {
				fmt.Printf("- %s —— %s\n", s.At.Local().Format("2006-01-02 15:04"), s.Text)
			}
		}
		if len(recs) > 0 {
			fmt.Println("\n## 操作记录（新到旧）")
			for _, r := range recs {
				fmt.Printf("\n### %s · %s\n", r.At.Local().Format("2006-01-02"), r.Summary)
				if r.By.Agent != "" || r.By.Host != "" {
					fmt.Printf("- 操作人 / Agent: %s%s\n", r.By.Agent, hostSuffix(r.By.Host))
				}
				if r.Body != "" {
					fmt.Println(r.Body)
				}
			}
		}
		return nil
	},
}

var ledgerLogCmd = &cobra.Command{
	Use:   "log <group>:<type>.<id>",
	Short: "列出某实体的记录（支持 --grep / --since / --by / --json）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		var since time.Time
		if ledgerLogSince != "" {
			parsed, err := time.ParseInLocation("2006-01-02", ledgerLogSince, time.Local)
			if err != nil {
				return fmt.Errorf("--since 需为 YYYY-MM-DD: %w", err)
			}
			since = parsed
		}
		recs, err := m.LogWithOptions(grp, key, ledger.LogOptions{
			Limit: ledgerLimit,
			Grep:  ledgerLogGrep,
			Since: since,
			By:    ledgerLogBy,
		})
		if err != nil {
			return err
		}
		if ledgerJSON {
			if recs == nil {
				recs = []ledger.RecordWithKey{}
			}
			return writeLedgerJSON(recs)
		}
		for _, r := range recs {
			fmt.Printf("%s  %-10s  %-12s  %s  [%s]\n", r.At.Format(time.RFC3339), r.Kind,
				truncateCell(actorLabel(r.By), 12), r.Summary, r.Key)
		}
		return nil
	},
}

var ledgerTimelineCmd = &cobra.Command{
	Use:   "timeline",
	Short: "跨实体时间线（支持 --group / --type / --by / --json）",
	RunE: func(cmd *cobra.Command, args []string) error {
		m, err := getLedgerManager()
		if err != nil {
			return err
		}
		groupFilter := ""
		if cmd.Flags().Changed("group") {
			groupFilter = ledgerGroup
		}
		recs, err := m.TimelineWithOptions(ledger.TimelineOptions{
			Limit: ledgerLimit,
			Type:  ledgerType,
			Group: groupFilter,
			By:    ledgerTimelineBy,
		})
		if err != nil {
			return err
		}
		if ledgerJSON {
			if recs == nil {
				recs = []ledger.RecordWithKey{}
			}
			return writeLedgerJSON(recs)
		}
		for _, r := range recs {
			fmt.Printf("%s  %s.%-16s  %-10s  %s\n", r.At.Format("2006-01-02 15:04"),
				r.Entity.Type, r.Entity.ID, r.Kind, r.Summary)
		}
		return nil
	},
}

var ledgerAppendCmd = &cobra.Command{
	Use:   "append <group>:<type>.<id>",
	Short: "追加一条记录（不可变）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		body := ledgerBody
		if ledgerBodyF != "" {
			data, err := os.ReadFile(ledgerBodyF)
			if err != nil {
				return err
			}
			body = string(data)
		}
		at := time.Time{}
		if ledgerAt != "" {
			parsed, err := time.ParseInLocation("2006-01-02", ledgerAt, time.Local)
			if err != nil {
				return fmt.Errorf("--at 需为 YYYY-MM-DD: %w", err)
			}
			at = parsed
		}
		host, _ := os.Hostname()
		rec, recKey, err := m.Append(grp, key, ledger.RecordInput{
			Kind: ledgerKind, Summary: ledgerSummary, Body: body, At: at,
			By:         ledger.By{Host: host, User: os.Getenv("USER"), Agent: ledgerAgent},
			Supersedes: ledgerSupersedes,
		})
		if err != nil {
			return err
		}
		fmt.Printf("✓ 已追加 %s（%s）\n", recKey, rec.Summary)
		auditOp(session.AuditOpLedger, "ledger:"+grp+":"+recKey, true, "append")
		return nil
	},
}

var ledgerEditCmd = &cobra.Command{
	Use:   "edit <group>:<type>.<id>",
	Short: "局部修改实体头（摘要 / 标签 / 多字段 / 关联）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		var patch ledger.HeadPatch
		var changed []string
		if cmd.Flags().Changed("description") {
			desc := ledgerEditDesc
			patch.Description = &desc
			changed = append(changed, "description")
		}
		if cmd.Flags().Changed("tags") {
			tags := splitCSVTags(ledgerEditTags)
			patch.Tags = &tags
			changed = append(changed, "tags")
		}
		if len(ledgerEditAddTags) > 0 {
			patch.AddTags = ledgerEditAddTags
			changed = append(changed, "add-tag")
		}
		if len(ledgerEditRmTags) > 0 {
			patch.RemoveTags = ledgerEditRmTags
			changed = append(changed, "remove-tag")
		}
		if len(ledgerEditFields) > 0 {
			fields, err := parseFieldSpecs(ledgerEditFields)
			if err != nil {
				return err
			}
			patch.Fields = fields
			changed = append(changed, "fields")
		}
		if len(ledgerEditAddLnks) > 0 {
			links, err := parseLinkSpecs(ledgerEditAddLnks)
			if err != nil {
				return err
			}
			patch.AddLinks = links
			changed = append(changed, "add-link")
		}
		if len(ledgerEditRmLnks) > 0 {
			links, err := parseLinkSpecs(ledgerEditRmLnks)
			if err != nil {
				return err
			}
			patch.RemoveLinks = links
			changed = append(changed, "remove-link")
		}
		if patch.IsEmpty() {
			return fmt.Errorf("至少需要指定一项修改：--description / --field / --tags / --add-tag / --remove-tag / --add-link / --remove-link")
		}
		if _, err := m.UpdateHead(grp, key, patch); err != nil {
			return err
		}
		summary := strings.Join(changed, ",")
		fmt.Printf("✓ 已更新实体头 %s:%s（%s）\n", grp, key, summary)
		auditOp(session.AuditOpLedger, "ledger:"+grp+":"+key, true, "edit "+summary)
		return nil
	},
}

var ledgerStatusCmd = &cobra.Command{
	Use:   "set-status <group>:<type>.<id>",
	Short: "写入最近状态（保留最近 2 条）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		host, _ := os.Hostname()
		if err := m.SetStatus(grp, key, ledger.StatusEntry{
			Text: ledgerText, Level: ledgerLevel,
			By: ledger.By{Host: host, User: os.Getenv("USER"), Agent: ledgerAgent},
		}); err != nil {
			return err
		}
		fmt.Println("✓ 已写入状态")
		auditOp(session.AuditOpLedger, "ledger:"+grp+":"+key, true, "status")
		return nil
	},
}

var ledgerDeleteCmd = &cobra.Command{
	Use:   "delete-record <group>:<type>.<id>@<ts>-<hex>",
	Short: "删除一条记录（同步为 tombstone；最后版本留在条目历史）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		name, rec, ok := strings.Cut(key, "@")
		if !ok {
			return fmt.Errorf("参数需为 <group>:<type>.<id>@<时间戳>-<hex>")
		}
		if !ledgerYes {
			fmt.Printf("将删除记录 %s（%s）。同步为 tombstone，最后版本留在历史。确认？[y/N] ", rec, name)
			var answer string
			fmt.Scanln(&answer)
			if strings.ToLower(strings.TrimSpace(answer)) != "y" {
				fmt.Println("已取消")
				return nil
			}
		}
		if err := m.DeleteRecord(grp, name+"@"+rec); err != nil {
			return err
		}
		fmt.Println("✓ 已删除（同步后生效）")
		auditOp(session.AuditOpLedger, "ledger:"+grp+":"+name+"@"+rec, true, "delete-record")
		return nil
	},
}

var ledgerDeleteHeadCmd = &cobra.Command{
	Use:   "delete <group>:<type>.<id>",
	Short: "删除实体头（存在记录时默认拒绝，需 --with-records）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		m, grp, key, err := ledgerTarget(args[0])
		if err != nil {
			return err
		}
		if strings.Contains(key, "@") {
			return fmt.Errorf("删除单条记录请用 senv ledger delete-record")
		}
		if _, err := m.GetHead(grp, key); err != nil {
			return err
		}
		if !ledgerYes {
			extra := ""
			if ledgerWithRecords {
				extra = "（含全部关联记录）"
			}
			fmt.Printf("将删除实体 %s:%s%s。同步为 tombstone，最后版本留在历史。确认？[y/N] ", grp, key, extra)
			var answer string
			fmt.Scanln(&answer)
			if strings.ToLower(strings.TrimSpace(answer)) != "y" {
				fmt.Println("已取消")
				return nil
			}
		}
		deletedRecs, err := m.DeleteHead(grp, key, ledgerWithRecords)
		if err != nil {
			return err
		}
		if deletedRecs > 0 {
			fmt.Printf("✓ 已删除实体 %s:%s 及 %d 条关联记录（同步后生效）\n", grp, key, deletedRecs)
		} else {
			fmt.Printf("✓ 已删除实体 %s:%s（同步后生效）\n", grp, key)
		}
		auditOp(session.AuditOpLedger, "ledger:"+grp+":"+key, true, "delete-head")
		return nil
	},
}

func init() {
	ledgerCmd.PersistentFlags().StringVarP(&ledgerGroup, "group", "g", "default", "台账分组（归属桶，如 personal / feg / mv）")
	ledgerCmd.PersistentFlags().BoolVar(&ledgerJSON, "json", false, "JSON 输出")

	ledgerListCmd.Flags().StringVar(&ledgerType, "type", "", "按实体类型过滤")
	ledgerListCmd.Flags().BoolVarP(&ledgerListAll, "all", "a", false, "列出全部分组的实体")

	ledgerGetCmd.Flags().IntVar(&ledgerLimit, "limit", 5, "附带展示的记录条数")

	ledgerLogCmd.Flags().IntVar(&ledgerLimit, "limit", 20, "记录条数")
	ledgerLogCmd.Flags().StringVar(&ledgerLogGrep, "grep", "", "按关键词过滤 summary/body（大小写不敏感）")
	ledgerLogCmd.Flags().StringVar(&ledgerLogSince, "since", "", "仅展示该日期及之后记录（YYYY-MM-DD）")
	ledgerLogCmd.Flags().StringVar(&ledgerLogBy, "by", "", "按操作人/Agent/主机过滤")

	ledgerTimelineCmd.Flags().IntVar(&ledgerLimit, "limit", 20, "条数")
	ledgerTimelineCmd.Flags().StringVar(&ledgerType, "type", "", "按实体类型过滤")
	ledgerTimelineCmd.Flags().StringVar(&ledgerTimelineBy, "by", "", "按操作人/Agent/主机过滤")

	ledgerAppendCmd.Flags().StringVar(&ledgerSummary, "summary", "", "一行标题（必填）")
	ledgerAppendCmd.Flags().StringVar(&ledgerBody, "body", "", "正文（Markdown）")
	ledgerAppendCmd.Flags().StringVar(&ledgerBodyF, "body-file", "", "正文文件（优先于 --body）")
	ledgerAppendCmd.Flags().StringVar(&ledgerKind, "kind", "op", "记录类型：op / note / correction")
	ledgerAppendCmd.Flags().StringVar(&ledgerAgent, "agent", "", "操作 agent 名称（如 Claude Code）")
	ledgerAppendCmd.Flags().StringVar(&ledgerAt, "at", "", "事件日期 YYYY-MM-DD（默认现在）")
	ledgerAppendCmd.Flags().StringArrayVar(&ledgerSupersedes, "supersedes", nil, "更正指向的记录键（可重复）")
	ledgerAppendCmd.MarkFlagRequired("summary")

	ledgerEditCmd.Flags().StringVar(&ledgerEditDesc, "description", "", "修改一句话说明（传空串清空）")
	ledgerEditCmd.Flags().StringArrayVar(&ledgerEditFields, "field", nil, "字段赋值（名称=值，可重复；值为空删除字段）")
	ledgerEditCmd.Flags().StringVar(&ledgerEditTags, "tags", "", "整体替换标签（逗号分隔；传空串清空）")
	ledgerEditCmd.Flags().StringArrayVar(&ledgerEditAddTags, "add-tag", nil, "追加标签（可重复）")
	ledgerEditCmd.Flags().StringArrayVar(&ledgerEditRmTags, "remove-tag", nil, "移除标签（可重复）")
	ledgerEditCmd.Flags().StringArrayVar(&ledgerEditAddLnks, "add-link", nil, "追加关联（rel=ref，可重复）")
	ledgerEditCmd.Flags().StringArrayVar(&ledgerEditRmLnks, "remove-link", nil, "移除关联（rel=ref，可重复）")

	ledgerStatusCmd.Flags().StringVar(&ledgerText, "text", "", "状态文本")
	ledgerStatusCmd.Flags().StringVar(&ledgerLevel, "level", "", "级别（如 ok / warn）")
	ledgerStatusCmd.Flags().StringVar(&ledgerAgent, "agent", "", "操作 agent 名称")
	ledgerStatusCmd.MarkFlagRequired("text")

	ledgerDeleteCmd.Flags().BoolVar(&ledgerYes, "yes", false, "跳过确认")

	ledgerDeleteHeadCmd.Flags().BoolVar(&ledgerYes, "yes", false, "跳过确认")
	ledgerDeleteHeadCmd.Flags().BoolVar(&ledgerWithRecords, "with-records", false, "连带删除关联记录")

	ledgerCreateCmd.Flags().StringVar(&ledgerDesc, "description", "", "一句话用途")
	ledgerCreateCmd.Flags().BoolVar(&ledgerForce, "force", false, "覆盖已存在实体头")
	ledgerCreateCmd.Flags().StringArrayVar(&ledgerCreateTags, "tag", nil, "标签（可重复）")
	ledgerCreateCmd.Flags().StringArrayVar(&ledgerCreateFlds, "field", nil, "初始字段（名称=值，可重复）")
	ledgerCreateCmd.Flags().StringArrayVar(&ledgerCreateLinks, "link", nil, "初始关联（rel=ref，可重复）")

	ledgerCmd.AddCommand(ledgerCreateCmd, ledgerListCmd, ledgerGetCmd, ledgerLogCmd,
		ledgerTimelineCmd, ledgerAppendCmd, ledgerEditCmd, ledgerStatusCmd, ledgerDeleteCmd, ledgerDeleteHeadCmd)
	rootCmd.AddCommand(ledgerCmd)
}

// getLedgerManager 构造台账管理器（session key 优先，否则由口令派生）
func getLedgerManager() (*ledger.Manager, error) {
	auth, err := resolveAuth(getConfigPath(), getDataPath(), authPrompt)
	if err != nil {
		return nil, err
	}
	key := auth.key
	if len(key) == 0 {
		key, err = auth.storage.DeriveKeyFromPassword(auth.password)
		if err != nil {
			return nil, err
		}
	}
	return ledger.NewManager(auth.storage, key), nil
}

// ledgerTarget 解析 <group>:<key>（group 省略时用 --group）
func ledgerTarget(arg string) (*ledger.Manager, string, string, error) {
	m, err := getLedgerManager()
	if err != nil {
		return nil, "", "", err
	}
	grp, key := ledgerGroup, arg
	if g, k, ok := strings.Cut(arg, ":"); ok {
		grp, key = g, k
	}
	if _, _, err := ledger.SplitHeadKey(strings.SplitN(key, "@", 2)[0]); err != nil {
		return nil, "", "", err
	}
	return m, grp, key, nil
}

func hostSuffix(host string) string {
	if host == "" {
		return ""
	}
	return "（" + host + "）"
}

func actorLabel(b ledger.By) string {
	switch {
	case b.Agent != "":
		return b.Agent
	case b.User != "":
		return b.User
	case b.Host != "":
		return b.Host
	}
	return "-"
}
