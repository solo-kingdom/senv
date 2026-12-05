// Package ledger 实现台账：实体头（静态信息 / 状态）与不可变操作记录。
//
// 实体头一个条目（kind=ledger），记录一个条目（kind=ledger_log）；记录追加只
// 新增条目、永不改写已有文件，因此多台设备并发追加不会产生同步冲突。键格式：
//
//	头  ：<type>.<id>
//	记录：<头键>@<YYYYMMDDTHHMMSSZ>-<4hex>
package ledger

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wii/senv/internal/storage"
)

const (
	// SchemaVersion 是台账载荷的结构版本
	SchemaVersion = 1
	// MaxBodyBytes 是单条记录正文上限（远低于服务器单条密文上限）
	MaxBodyBytes = 64 << 10
	// MaxFields 是实体头字段数上限
	MaxFields = 200
	// StatusKeep 是实体头保留的最近状态条数
	StatusKeep = 2
)

var (
	typeRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	idRE   = regexp.MustCompile(`^[^@\s]{1,120}$`)
	tsRE   = regexp.MustCompile(`^(\d{8}T\d{6}Z)-[0-9a-f]{4}$`)
)

// By 记录/状态的客户端自报来源（可伪造，仅作怀疑范围；服务端归因另见 history）
type By struct {
	Host   string `json:"host,omitempty"`
	User   string `json:"user,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Client string `json:"client,omitempty"`
}

// Field 是实体头的有序键值字段
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Link 关联其他实体或仓库路径
type Link struct {
	Rel string `json:"rel"`
	Ref string `json:"ref"`
}

// StatusEntry 是实体头的一条状态观测（覆盖式，只留最近 StatusKeep 条）
type StatusEntry struct {
	At    time.Time `json:"at"`
	By    By        `json:"by,omitempty"`
	Text  string    `json:"text"`
	Level string    `json:"level,omitempty"`
}

// Head 是实体头（kind=ledger）
type Head struct {
	Schema      int           `json:"schema"`
	Type        string        `json:"type"`
	ID          string        `json:"id"`
	Description string        `json:"description,omitempty"`
	Tags        []string      `json:"tags,omitempty"`
	Fields      []Field       `json:"fields,omitempty"`
	Status      []StatusEntry `json:"status,omitempty"`
	Links       []Link        `json:"links,omitempty"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	// Group 运行时填充（列表/搜索结果用），不写入载荷。
	Group string `json:"-"`
}

// Entity 是记录引用的实体
type Entity struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Record 是不可变操作记录（kind=ledger_log）
type Record struct {
	Schema     int       `json:"schema"`
	Entity     Entity    `json:"entity"`
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"` // op | note | correction
	Summary    string    `json:"summary"`
	Body       string    `json:"body,omitempty"`
	By         By        `json:"by,omitempty"`
	Supersedes []string  `json:"supersedes,omitempty"`
}

// Manager 提供台账读写；key 为 vault 派生密钥
type Manager struct {
	storage *storage.Manager
	key     []byte
}

// NewManager 创建台账管理器
func NewManager(st *storage.Manager, vaultKey []byte) *Manager {
	return &Manager{storage: st, key: vaultKey}
}

// HeadKey 返回实体头键：<type>.<id>
func HeadKey(typ, id string) (string, error) {
	if !typeRE.MatchString(typ) {
		return "", fmt.Errorf("实体类型需为小写字母开头的 kebab-case（收到 %q）", typ)
	}
	if !idRE.MatchString(id) || strings.Contains(id, "@") {
		return "", fmt.Errorf("实体 id 非法（禁 @ 与空白，收到 %q）", id)
	}
	return typ + "." + id, nil
}

// SplitHeadKey 解析实体头键
func SplitHeadKey(key string) (typ, id string, err error) {
	typ, id, ok := strings.Cut(key, ".")
	if !ok || typ == "" || id == "" {
		return "", "", fmt.Errorf("实体键必须是 <type>.<id>（收到 %q）", key)
	}
	if _, err := HeadKey(typ, id); err != nil {
		return "", "", err
	}
	return typ, id, nil
}

// RecordKey 生成记录键：<头键>@<UTC 时间戳>-<4hex>
func RecordKey(headKey string, at time.Time, suffix string) (string, error) {
	if _, _, err := SplitHeadKey(headKey); err != nil {
		return "", err
	}
	if !tsRE.MatchString(at.UTC().Format("20060102T150405Z") + "-" + suffix) {
		return "", fmt.Errorf("记录后缀非法（需 4 位十六进制，收到 %q）", suffix)
	}
	return headKey + "@" + at.UTC().Format("20060102T150405Z") + "-" + suffix, nil
}

func randomSuffix() (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// RecordInput 是追加记录的输入
type RecordInput struct {
	Kind       string
	Summary    string
	Body       string
	At         time.Time
	By         By
	Supersedes []string
}

// NewHead 构造一个新的实体头（未落盘）
func NewHead(typ, id, description string, tags []string) (*Head, error) {
	if _, err := HeadKey(typ, id); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	return &Head{Schema: SchemaVersion, Type: typ, ID: id, Description: description, Tags: tags,
		CreatedAt: now, UpdatedAt: now}, nil
}

// HeadPatch 描述对实体头的局部更新；nil 字段表示保持不变。
type HeadPatch struct {
	Description *string
	Tags        *[]string // 非 nil 时整体替换（自动去空去重，保序）
	AddTags     []string
	RemoveTags  []string
	Fields      []Field // 按 Name 覆盖或追加；Value == "" 删除该字段
	AddLinks    []Link  // 按 Rel+Ref 去重追加
	RemoveLinks []Link  // 按 Rel+Ref 精确删除
}

// IsEmpty 返回 patch 是否未包含任何修改指令。
func (p HeadPatch) IsEmpty() bool {
	return p.Description == nil &&
		p.Tags == nil &&
		len(p.AddTags) == 0 &&
		len(p.RemoveTags) == 0 &&
		len(p.Fields) == 0 &&
		len(p.AddLinks) == 0 &&
		len(p.RemoveLinks) == 0
}

// CreateHead 新建实体头；force=false 时若实体已存在则返回错误，防止静默覆盖。
func (m *Manager) CreateHead(group string, h *Head, force bool) error {
	if h == nil {
		return fmt.Errorf("实体头为空")
	}
	key, err := HeadKey(h.Type, h.ID)
	if err != nil {
		return err
	}
	if !force {
		if _, err := m.GetHead(group, key); err == nil {
			return fmt.Errorf("实体 %s:%s 已存在（修改请用 ledger edit，覆盖请加 --force）", group, key)
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	h.Tags = normalizeTags(h.Tags)
	for _, f := range h.Fields {
		if strings.TrimSpace(f.Name) == "" {
			return fmt.Errorf("字段名不能为空")
		}
	}
	for _, l := range h.Links {
		if strings.TrimSpace(l.Rel) == "" || strings.TrimSpace(l.Ref) == "" {
			return fmt.Errorf("关联 rel 与 ref 均不能为空")
		}
	}
	h.Links = dedupeLinks(h.Links)
	return m.SaveHead(group, h)
}

// SaveHead 写入实体头（新建或覆盖静态信息；并发修改由同步层冲突检测兜底）
func (m *Manager) SaveHead(group string, h *Head) error {
	if h == nil {
		return fmt.Errorf("实体头为空")
	}
	key, err := HeadKey(h.Type, h.ID)
	if err != nil {
		return err
	}
	if len(h.Fields) > MaxFields {
		return fmt.Errorf("字段数超过上限 %d", MaxFields)
	}
	h.Schema = SchemaVersion
	h.UpdatedAt = time.Now().UTC()
	return m.storage.SaveLedgerJSON(storage.LedgerDirName, group, key, h, m.key)
}

// GetHead 读取实体头
func (m *Manager) GetHead(group, headKey string) (*Head, error) {
	var h Head
	if err := m.storage.LoadLedgerJSON(storage.LedgerDirName, group, headKey, &h, m.key); err != nil {
		return nil, err
	}
	h.Group = group
	return &h, nil
}

// ListHeads 列出分组（group 为空 = 全部分组）下的实体头
func (m *Manager) ListHeads(group string) ([]Head, error) {
	items, err := m.storage.LoadLedgerBatch(storage.LedgerDirName, group, "", m.key)
	if err != nil {
		return nil, err
	}
	out := make([]Head, 0, len(items))
	for _, item := range items {
		var h Head
		if err := storage.FromJSON(item.Data, &h); err != nil {
			return nil, fmt.Errorf("failed to parse ledger payload: %w", err)
		}
		h.Group = item.Group
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Append 追加一条不可变记录（只新增条目，不修改实体头，避免并发写冲突）
func (m *Manager) Append(group, headKey string, in RecordInput) (*Record, string, error) {
	typ, id, err := SplitHeadKey(headKey)
	if err != nil {
		return nil, "", err
	}
	if _, err := m.GetHead(group, headKey); err != nil {
		return nil, "", fmt.Errorf("实体 %s 不存在（先登记实体头）: %w", headKey, err)
	}
	if strings.TrimSpace(in.Summary) == "" {
		return nil, "", fmt.Errorf("记录 summary 不能为空")
	}
	if len(in.Body) > MaxBodyBytes {
		return nil, "", fmt.Errorf("记录正文超过上限 %d 字节", MaxBodyBytes)
	}
	kind := in.Kind
	if kind == "" {
		kind = "op"
	}
	switch kind {
	case "op", "note", "correction":
	default:
		return nil, "", fmt.Errorf("记录类型只支持 op / note / correction（收到 %q）", kind)
	}
	at := in.At
	if at.IsZero() {
		at = time.Now()
	}
	suffix, err := randomSuffix()
	if err != nil {
		return nil, "", err
	}
	key, err := RecordKey(headKey, at, suffix)
	if err != nil {
		return nil, "", err
	}
	rec := &Record{
		Schema: SchemaVersion, Entity: Entity{Type: typ, ID: id}, At: at.UTC(),
		Kind: kind, Summary: in.Summary, Body: in.Body, By: in.By, Supersedes: in.Supersedes,
	}
	if err := m.storage.SaveLedgerJSON(storage.LedgerLogDirName, group, key, rec, m.key); err != nil {
		return nil, "", err
	}
	return rec, key, nil
}

// UpdateHead 按 patch 局部更新实体头（保留未提及字段与 CreatedAt）。
func (m *Manager) UpdateHead(group, headKey string, patch HeadPatch) (*Head, error) {
	if patch.IsEmpty() {
		return nil, fmt.Errorf("未指定要修改的实体头内容")
	}
	h, err := m.GetHead(group, headKey)
	if err != nil {
		return nil, err
	}
	if patch.Description != nil {
		h.Description = *patch.Description
	}
	if patch.Tags != nil {
		h.Tags = normalizeTags(*patch.Tags)
	}
	if len(patch.AddTags) > 0 {
		h.Tags = normalizeTags(append(h.Tags, patch.AddTags...))
	}
	if len(patch.RemoveTags) > 0 {
		removeSet := make(map[string]struct{}, len(patch.RemoveTags))
		for _, t := range patch.RemoveTags {
			if s := strings.TrimSpace(t); s != "" {
				removeSet[s] = struct{}{}
			}
		}
		kept := h.Tags[:0]
		for _, t := range h.Tags {
			if _, drop := removeSet[t]; !drop {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			h.Tags = nil
		} else {
			h.Tags = kept
		}
	}
	for _, f := range patch.Fields {
		name := strings.TrimSpace(f.Name)
		if name == "" {
			return nil, fmt.Errorf("字段名不能为空")
		}
		found := false
		for i := range h.Fields {
			if h.Fields[i].Name == name {
				found = true
				if f.Value == "" {
					h.Fields = append(h.Fields[:i], h.Fields[i+1:]...)
				} else {
					h.Fields[i].Value = f.Value
				}
				break
			}
		}
		if !found && f.Value != "" {
			h.Fields = append(h.Fields, Field{Name: name, Value: f.Value})
		}
	}
	if len(patch.AddLinks) > 0 {
		for _, l := range patch.AddLinks {
			rel, ref := strings.TrimSpace(l.Rel), strings.TrimSpace(l.Ref)
			if rel == "" || ref == "" {
				return nil, fmt.Errorf("关联 rel 与 ref 均不能为空")
			}
			h.Links = append(h.Links, Link{Rel: rel, Ref: ref})
		}
		h.Links = dedupeLinks(h.Links)
	}
	if len(patch.RemoveLinks) > 0 {
		drop := make(map[Link]struct{}, len(patch.RemoveLinks))
		for _, l := range patch.RemoveLinks {
			rel, ref := strings.TrimSpace(l.Rel), strings.TrimSpace(l.Ref)
			if rel == "" || ref == "" {
				return nil, fmt.Errorf("关联 rel 与 ref 均不能为空")
			}
			drop[Link{Rel: rel, Ref: ref}] = struct{}{}
		}
		kept := h.Links[:0]
		for _, l := range h.Links {
			if _, ok := drop[l]; !ok {
				kept = append(kept, l)
			}
		}
		if len(kept) == 0 {
			h.Links = nil
		} else {
			h.Links = kept
		}
	}
	if err := m.SaveHead(group, h); err != nil {
		return nil, err
	}
	return h, nil
}

// EditField 修改实体头的一个字段（不存在则追加）；空值表示删除该字段
func (m *Manager) EditField(group, headKey, name, value string) error {
	_, err := m.UpdateHead(group, headKey, HeadPatch{
		Fields: []Field{{Name: name, Value: value}},
	})
	return err
}

// DeleteHead 删除实体头；若存在关联记录且 withRecords=false 则拒绝删除。
func (m *Manager) DeleteHead(group, headKey string, withRecords bool) (int, error) {
	if _, _, err := SplitHeadKey(headKey); err != nil {
		return 0, err
	}
	if _, err := m.GetHead(group, headKey); err != nil {
		return 0, err
	}
	allLogKeys, err := m.storage.ListLedgerKeys(storage.LedgerLogDirName, group)
	if err != nil {
		return 0, err
	}
	prefix := headKey + "@"
	var recKeys []string
	for _, k := range allLogKeys {
		if strings.HasPrefix(k, prefix) {
			recKeys = append(recKeys, k)
		}
	}
	if len(recKeys) > 0 && !withRecords {
		return 0, fmt.Errorf("实体 %s:%s 仍有 %d 条记录，默认拒绝删除（连带删除请加 --with-records）", group, headKey, len(recKeys))
	}
	for _, rk := range recKeys {
		if err := m.storage.DeleteLedgerFile(storage.LedgerLogDirName, group, rk); err != nil {
			return 0, err
		}
	}
	if err := m.storage.DeleteLedgerFile(storage.LedgerDirName, group, headKey); err != nil {
		return len(recKeys), err
	}
	return len(recKeys), nil
}

func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		s := strings.TrimSpace(t)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func dedupeLinks(links []Link) []Link {
	if len(links) == 0 {
		return nil
	}
	seen := make(map[Link]struct{}, len(links))
	out := make([]Link, 0, len(links))
	for _, l := range links {
		norm := Link{Rel: strings.TrimSpace(l.Rel), Ref: strings.TrimSpace(l.Ref)}
		if norm.Rel == "" || norm.Ref == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SetStatus 覆盖式写入状态（只保留最近 StatusKeep 条）
func (m *Manager) SetStatus(group, headKey string, status StatusEntry) error {
	h, err := m.GetHead(group, headKey)
	if err != nil {
		return err
	}
	if status.At.IsZero() {
		status.At = time.Now()
	}
	h.Status = append([]StatusEntry{status}, h.Status...)
	if len(h.Status) > StatusKeep {
		h.Status = h.Status[:StatusKeep]
	}
	return m.SaveHead(group, h)
}

// RecordWithKey 是带存储键的记录（删除与展示需要）
type RecordWithKey struct {
	Key   string `json:"key"`
	Group string `json:"group,omitempty"`
	Record
}

// LogOptions 控制 LogWithOptions 的过滤条件。
type LogOptions struct {
	Limit int
	Grep  string
	Since time.Time
	By    string
}

// TimelineOptions 控制 TimelineWithOptions 的过滤条件。
type TimelineOptions struct {
	Limit int
	Type  string
	Group string
	By    string
}

// Log 返回某实体的记录（新到旧，最多 limit 条）
func (m *Manager) Log(group, headKey string, limit int) ([]RecordWithKey, error) {
	return m.LogWithOptions(group, headKey, LogOptions{Limit: limit})
}

// LogWithOptions 返回某实体满足过滤条件的记录（新到旧）。
func (m *Manager) LogWithOptions(group, headKey string, opt LogOptions) ([]RecordWithKey, error) {
	if _, _, err := SplitHeadKey(headKey); err != nil {
		return nil, err
	}
	items, err := m.storage.LoadLedgerBatch(storage.LedgerLogDirName, group, headKey+"@", m.key)
	if err != nil {
		return nil, err
	}
	grepNeedle := strings.ToLower(strings.TrimSpace(opt.Grep))
	byNeedle := strings.ToLower(strings.TrimSpace(opt.By))
	var out []RecordWithKey
	for i := len(items) - 1; i >= 0 && (opt.Limit <= 0 || len(out) < opt.Limit); i-- {
		var rec Record
		if err := storage.FromJSON(items[i].Data, &rec); err != nil {
			return nil, fmt.Errorf("failed to parse ledger payload: %w", err)
		}
		if !opt.Since.IsZero() && rec.At.Before(opt.Since) {
			continue
		}
		if grepNeedle != "" &&
			!strings.Contains(strings.ToLower(rec.Summary), grepNeedle) &&
			!strings.Contains(strings.ToLower(rec.Body), grepNeedle) {
			continue
		}
		if byNeedle != "" && !matchesBy(rec.By, byNeedle) {
			continue
		}
		out = append(out, RecordWithKey{Key: items[i].Key, Group: items[i].Group, Record: rec})
	}
	return out, nil
}

// Timeline 汇总全部分组的最近记录（按键内时间戳倒序，最多 limit 条）
func (m *Manager) Timeline(limit int, typ string) ([]RecordWithKey, error) {
	return m.TimelineWithOptions(TimelineOptions{Limit: limit, Type: typ})
}

// TimelineWithOptions 汇总满足过滤条件的跨实体最近记录（按记录时间戳倒序）。
func (m *Manager) TimelineWithOptions(opt TimelineOptions) ([]RecordWithKey, error) {
	var groups []string
	if opt.Group != "" {
		groups = []string{opt.Group}
	} else {
		var err error
		groups, err = m.storage.ListLedgerGroups(storage.LedgerLogDirName)
		if err != nil {
			return nil, err
		}
	}
	type kv struct {
		group string
		key   string
		ts    string
	}
	all := []kv{}
	for _, g := range groups {
		keys, err := m.storage.ListLedgerKeys(storage.LedgerLogDirName, g)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			_, ts, _ := strings.Cut(k, "@")
			all = append(all, kv{group: g, key: k, ts: ts})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].ts != all[j].ts {
			return all[i].ts > all[j].ts
		}
		return all[i].key > all[j].key
	})
	byNeedle := strings.ToLower(strings.TrimSpace(opt.By))
	out := []RecordWithKey{}
	for _, item := range all {
		if opt.Limit > 0 && len(out) >= opt.Limit {
			break
		}
		var rec Record
		if err := m.storage.LoadLedgerJSON(storage.LedgerLogDirName, item.group, item.key, &rec, m.key); err != nil {
			return nil, err
		}
		if opt.Type != "" && rec.Entity.Type != opt.Type {
			continue
		}
		if byNeedle != "" && !matchesBy(rec.By, byNeedle) {
			continue
		}
		out = append(out, RecordWithKey{Key: item.key, Group: item.group, Record: rec})
	}
	return out, nil
}

func matchesBy(b By, lowerNeedle string) bool {
	for _, candidate := range []string{b.Agent, b.User, b.Host, b.Client} {
		if strings.Contains(strings.ToLower(candidate), lowerNeedle) {
			return true
		}
	}
	return false
}

// DeleteRecord 删除一条记录（显式动作；同步为 tombstone，最后版本留在条目历史）
func (m *Manager) DeleteRecord(group, recordKey string) error {
	if _, _, ok := strings.Cut(recordKey, "@"); !ok {
		return fmt.Errorf("记录键需为 <实体键>@<时间戳>-<hex>（收到 %q）", recordKey)
	}
	headKey, rest, _ := strings.Cut(recordKey, "@")
	if _, _, err := SplitHeadKey(headKey); err != nil {
		return err
	}
	if !tsRE.MatchString(rest) {
		return fmt.Errorf("记录键时间戳非法（收到 %q）", rest)
	}
	return m.storage.DeleteLedgerFile(storage.LedgerLogDirName, group, recordKey)
}
