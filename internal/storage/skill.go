package storage

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wii/senv/internal/crypto"
	"github.com/wii/senv/internal/securefs"
	"github.com/wii/senv/internal/syncschema"
)

const (
	// SkillDirName 是 skill 密文在数据目录下的根目录：skills/<group>/<id>.enc。
	SkillDirName    = "skills"
	SkillFileSuffix = ".enc"
	// SkillIndexFile 是 skill 索引文件名。与 config_index.json 不同，它放在
	// 数据目录（随 data/git 同步走）而不是配置目录。
	SkillIndexFile = "skill_index.json"
	// SkillDefaultGroup 是未指定分组时使用的分组。
	SkillDefaultGroup = "default"
	// MaxSkillPlaintext 是加密前 skill 归档载荷（tar.gz 或存量裸 tar）的大小上限（1 MiB）。
	MaxSkillPlaintext = 1 << 20
	// MaxSkillExtraBytes 是 skill 扩展信息（extra_info）的字节上限（32 KiB）。
	MaxSkillExtraBytes = 32 * 1024

	// SkillVersionSep 是存储键中 skill id 与版本号的分隔符：<id>@<version>。
	SkillVersionSep = "@"
	// MaxSkillVersionLen 是版本号最大长度。
	MaxSkillVersionLen = 64
	// MaxSkillStorageKeyLen 是 <id>@<version> 存储键最大长度（低于服务端 MaxKeyLen=256）。
	MaxSkillStorageKeyLen = 200
	// MaxSkillVersionNoteBytes 是版本说明的最大字节数。
	MaxSkillVersionNoteBytes = 1024
	// MaxSkillUpstreamLen 是持久化上游源地址的最大字节数（4 KiB）。
	MaxSkillUpstreamLen = 4096
	// MaxSkillUpstreams 是单个 skill 允许绑定的上游源数量上限。
	MaxSkillUpstreams = 32
	// MaxSkillUpstreamMountLen 是上游挂载子路径的最大字节数。
	MaxSkillUpstreamMountLen = 240
	// MaxSkillUpstreamAuthLen 是上游认证引用表达式的最大字节数。
	MaxSkillUpstreamAuthLen = 256
	// MaxSkillUpstreamAuthHeaderLen 是上游自定义认证请求头名称的最大字节数。
	MaxSkillUpstreamAuthHeaderLen = 64
	// MaxSkillUpstreamFingerprintLen 是上游内容指纹（如 SkillHub fingerprint）的最大字节数。
	MaxSkillUpstreamFingerprintLen = 256
	// SkillUpstreamRootMount 表示整包根模式挂载（与多上游互斥，可配合 extra_info 使用）。
	SkillUpstreamRootMount = "."
	// SkillUpstreamDefaultMountPrefix 是 reference skill 上游的默认挂载前缀。
	SkillUpstreamDefaultMountPrefix = "references/"

	// SkillScopeGlobal / SkillScopeProject 是 skill 安装作用域枚举。
	SkillScopeGlobal  = "global"
	SkillScopeProject = "project"

	// SkillTargetAgents / SkillTargetClaude 是 skill 安装目标根简称。
	SkillTargetAgents = "agents"
	SkillTargetClaude = "claude"

	// SkillStorageBundled / SkillStorageExternal 是 skill 内容承载模式枚举。
	// 空值向后兼容等价于 SkillStorageBundled。
	SkillStorageBundled  = "bundled"
	SkillStorageExternal = "external"
)

var (
	validSkillVersionRE       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	validSkillHubSegmentRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	validGitHubOwnerRepoRE    = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	validUpstreamEnvAuthRE    = regexp.MustCompile(`^env:[A-Za-z_][A-Za-z0-9_]*$`)
	validUpstreamVaultAuthRE  = regexp.MustCompile(`^\{\{(env|text):([^:{}]+)(?::([^:{}]+))?\}\}$`)
	validUpstreamAuthHeaderRE = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+\\-.^_`|~]+$")
)

// SkillGroup 是 skill 分组的元数据与组级默认安装策略。
// 条目未显式设置的字段会继承所属分组的策略。
type SkillGroup struct {
	Name           string   `json:"name"`
	Description    string   `json:"description,omitempty"`
	DefaultInstall *bool    `json:"default_install,omitempty"`
	InstallScope   string   `json:"install_scope,omitempty"` // "" | "global" | "project"
	InstallPath    string   `json:"install_path,omitempty"`  // scope=project 时的推荐根目录（支持 ~ 前缀）
	Targets        []string `json:"targets,omitempty"`       // 可选：agents / claude
	Skills         []string `json:"skills,omitempty"`        // 额外归入本组的 skill id 列表（不含主组已为本组的条目）
}

// SkillVersion 描述一个 skill 的不可变历史版本快照。
type SkillVersion struct {
	Version   string    `json:"version"`
	SHA256    string    `json:"sha256"`
	Size      int       `json:"size"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SkillUpstream 描述 skill 绑定的一个上游源。
//   - Mount == "."：单根模式（整包替换归档，可配合 ExtraInfo 轻量补充，与多上游及子目录挂载互斥）；
//   - Mount == "<rel/dir>"（默认 "references/<name>"）：reference skill 挂载模式（pull 仅替换该子树，保留父根内容）。
//   - Auth 仅存凭据引用（{{env:group:key}} / {{text:group:key}} / env:VAR_NAME），严禁存明文令牌。
type SkillUpstream struct {
	Name                  string `json:"name"`
	Source                string `json:"source"`
	Mount                 string `json:"mount"`
	Auth                  string `json:"auth,omitempty"`
	AuthHeader            string `json:"auth_header,omitempty"`
	LastSyncedSHA256      string `json:"last_synced_sha256,omitempty"`
	LastSyncedVersion     string `json:"last_synced_version,omitempty"`
	LastSyncedFingerprint string `json:"last_synced_fingerprint,omitempty"`
}

// IsRoot 报告该上游是否为单根整包模式。
func (u SkillUpstream) IsRoot() bool {
	return u.Mount == SkillUpstreamRootMount
}

// DefaultSkillUpstreamMount 返回给定上游名称对应的默认 reference skill 挂载目录。
func DefaultSkillUpstreamMount(name string) string {
	return SkillUpstreamDefaultMountPrefix + name
}

// SkillEntry 是 skill 索引中的一条元数据。正文（ustar tar.gz 或存量裸 tar）单独加密存放在
// EncryptedFile 指向的密文里；索引本身在 v2 下加密存储。
type SkillEntry struct {
	ID             string          `json:"id"`
	Group          string          `json:"group,omitempty"` // 空值等价于 default
	Description    string          `json:"description,omitempty"`
	DefaultInstall *bool           `json:"default_install,omitempty"` // nil = 继承组，最终兜底 false
	InstallScope   string          `json:"install_scope,omitempty"`   // "" = 继承组，最终兜底 global
	InstallPath    string          `json:"install_path,omitempty"`    // "" = 继承组（仅 project 生效）
	Targets        []string        `json:"targets,omitempty"`         // 空 = 继承组，最终兜底全部
	ExtraInfo      string          `json:"extra_info,omitempty"`      // apply 时追加到 SKILL.md 末尾的实例扩展信息（Markdown，勿放明文密钥）
	Upstream       string          `json:"upstream,omitempty"`        // 历史单值字段（只读兼容反序列化；normalizeSkillIndex 会迁移至 Upstreams 并清空）
	Upstreams      []SkillUpstream `json:"upstreams,omitempty"`       // 统一 (name, source, mount) 上游列表（按 Name 字典序规范存储）
	CurrentVersion string          `json:"current_version,omitempty"` // 当前活跃版本号（存量未版本化条目为空；external 必须为空）
	Versions       []SkillVersion  `json:"versions,omitempty"`        // 按创建时间升序记录的版本快照（external 必须为空）
	StorageMode    string          `json:"storage_mode,omitempty"`    // "" / "bundled"（默认密文托管）或 "external"（远端指针，不写 .enc）
	ExternalFiles  int             `json:"external_files,omitempty"`  // external 模式下的普通文件数（用于无缓存列表/详情展示）
	ExternalSize   int64           `json:"external_size,omitempty"`   // external 模式下的内容总字节数（用于无缓存列表/详情展示）
	EncryptedFile  string          `json:"encrypted_file,omitempty"`  // 相对数据目录：skills/<group>/<id>.enc（external 必须为空）
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// NormalizedStorageMode 返回规范化的存储模式（空值回落 bundled）。
func (e SkillEntry) NormalizedStorageMode() string {
	if strings.EqualFold(strings.TrimSpace(e.StorageMode), SkillStorageExternal) {
		return SkillStorageExternal
	}
	return SkillStorageBundled
}

// IsExternal 报告该条目是否为 external 指针模式（不写 .enc 到 vault）。
func (e SkillEntry) IsExternal() bool {
	return e.NormalizedStorageMode() == SkillStorageExternal
}

// ExternalUpstream 返回 external 条目的唯一上游；非 external 或缺失时返回 false。
func (e SkillEntry) ExternalUpstream() (SkillUpstream, bool) {
	if !e.IsExternal() {
		return SkillUpstream{}, false
	}
	ups := e.EffectiveUpstreams()
	if len(ups) != 1 {
		return SkillUpstream{}, false
	}
	return ups[0], true
}

// EffectiveUpstreams 返回该条目的规范上游列表（兼容内存中仍只填了旧 Upstream 字段的场景）。
func (e SkillEntry) EffectiveUpstreams() []SkillUpstream {
	if len(e.Upstreams) > 0 {
		out := make([]SkillUpstream, len(e.Upstreams))
		copy(out, e.Upstreams)
		return out
	}
	if strings.TrimSpace(e.Upstream) != "" {
		return []SkillUpstream{{
			Name:   e.ID,
			Source: e.Upstream,
			Mount:  SkillUpstreamRootMount,
		}}
	}
	return nil
}

// HasUpstreams 报告该 skill 是否绑定了至少一个上游源。
func (e SkillEntry) HasUpstreams() bool {
	return len(e.Upstreams) > 0 || strings.TrimSpace(e.Upstream) != ""
}

// FindUpstream 按名称查找绑定的上游源。
func (e SkillEntry) FindUpstream(name string) (SkillUpstream, bool) {
	for _, u := range e.EffectiveUpstreams() {
		if u.Name == name {
			return u, true
		}
	}
	return SkillUpstream{}, false
}

// IsRootUpstream 报告该 skill 是否处于单根整包上游模式。
func (e SkillEntry) IsRootUpstream() bool {
	ups := e.EffectiveUpstreams()
	return len(ups) == 1 && ups[0].IsRoot()
}

// FindVersion 按版本号查找快照元数据。
func (e SkillEntry) FindVersion(version string) (SkillVersion, bool) {
	for _, v := range e.Versions {
		if v.Version == version {
			return v, true
		}
	}
	return SkillVersion{}, false
}

// SkillEffectivePolicy 是条目继承分组后的生效安装策略。
type SkillEffectivePolicy struct {
	DefaultInstall          bool     `json:"default_install"`
	DefaultInstallInherited bool     `json:"default_install_inherited,omitempty"`
	InstallScope            string   `json:"install_scope"` // 恒为 global 或 project
	InstallScopeInherited   bool     `json:"install_scope_inherited,omitempty"`
	InstallPath             string   `json:"install_path,omitempty"` // 仅 project 时有效
	InstallPathInherited    bool     `json:"install_path_inherited,omitempty"`
	Targets                 []string `json:"targets"` // 恒非空
	TargetsInherited        bool     `json:"targets_inherited,omitempty"`
}

// NormalizedGroup 返回生效的分组名（空值回落 default）。
func (e SkillEntry) NormalizedGroup() string {
	if e.Group == "" {
		return SkillDefaultGroup
	}
	return e.Group
}

// SkillIndex 是 skill 索引。键为 skill id，id 在整个 vault 内全局唯一（跨分组
// 不可重名），避免 apply 时撞到同一目标路径。
type SkillIndex struct {
	Groups map[string]SkillGroup `json:"groups,omitempty"`
	Skills map[string]SkillEntry `json:"skills"`
}

// NewSkillIndex 创建空索引。
func NewSkillIndex() *SkillIndex {
	return &SkillIndex{
		Groups: make(map[string]SkillGroup),
		Skills: make(map[string]SkillEntry),
	}
}

// EffectivePolicy 解析条目继承分组后的生效安装策略。
func (idx *SkillIndex) EffectivePolicy(entry SkillEntry) SkillEffectivePolicy {
	var grp SkillGroup
	var hasGrp bool
	if idx != nil && idx.Groups != nil {
		grp, hasGrp = idx.Groups[entry.NormalizedGroup()]
	}

	var p SkillEffectivePolicy
	switch {
	case entry.DefaultInstall != nil:
		p.DefaultInstall = *entry.DefaultInstall
	case hasGrp && grp.DefaultInstall != nil:
		p.DefaultInstall = *grp.DefaultInstall
		p.DefaultInstallInherited = true
	default:
		p.DefaultInstall = false
		p.DefaultInstallInherited = true
	}

	switch {
	case entry.InstallScope != "":
		p.InstallScope = entry.InstallScope
	case hasGrp && grp.InstallScope != "":
		p.InstallScope = grp.InstallScope
		p.InstallScopeInherited = true
	default:
		p.InstallScope = SkillScopeGlobal
		p.InstallScopeInherited = true
	}

	if p.InstallScope == SkillScopeProject {
		switch {
		case entry.InstallPath != "":
			p.InstallPath = entry.InstallPath
		case hasGrp && grp.InstallPath != "":
			p.InstallPath = grp.InstallPath
			p.InstallPathInherited = true
		}
	}

	switch {
	case len(entry.Targets) > 0:
		p.Targets = append([]string(nil), entry.Targets...)
	case hasGrp && len(grp.Targets) > 0:
		p.Targets = append([]string(nil), grp.Targets...)
		p.TargetsInherited = true
	default:
		p.Targets = []string{SkillTargetAgents, SkillTargetClaude}
		p.TargetsInherited = true
	}
	return p
}

// HasGroup 报告分组是否已存在（default、Groups 中显式登记或被任一条目主归属引用）。
func (idx *SkillIndex) HasGroup(group string) bool {
	if group == "" {
		group = SkillDefaultGroup
	}
	if group == SkillDefaultGroup {
		return true
	}
	if idx == nil {
		return false
	}
	if _, ok := idx.Groups[group]; ok {
		return true
	}
	for _, entry := range idx.Skills {
		if entry.NormalizedGroup() == group {
			return true
		}
	}
	return false
}

// GroupExtraMemberIDs 返回额外归入指定分组的 skill id 列表（去重、字典序、不含主归属为该组的条目）。
func (idx *SkillIndex) GroupExtraMemberIDs(group string) []string {
	if idx == nil || idx.Groups == nil {
		return nil
	}
	if group == "" {
		group = SkillDefaultGroup
	}
	grp, ok := idx.Groups[group]
	if !ok || len(grp.Skills) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(grp.Skills))
	var out []string
	for _, id := range grp.Skills {
		if seen[id] {
			continue
		}
		entry, exists := idx.Skills[id]
		if !exists || entry.NormalizedGroup() == group {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// GroupMemberIDs 返回指定分组的全部成员 skill id（主归属 ∪ 额外成员，去重、字典序）。
func (idx *SkillIndex) GroupMemberIDs(group string) []string {
	if idx == nil {
		return nil
	}
	if group == "" {
		group = SkillDefaultGroup
	}
	seen := map[string]bool{}
	var out []string
	for _, entry := range idx.Skills {
		if entry.NormalizedGroup() == group {
			seen[entry.ID] = true
			out = append(out, entry.ID)
		}
	}
	for _, id := range idx.GroupExtraMemberIDs(group) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SkillExtraGroups 返回将 id 纳入额外成员的分组名列表（default 优先，其余按字典序）。
func (idx *SkillIndex) SkillExtraGroups(id string) []string {
	if idx == nil || idx.Groups == nil {
		return nil
	}
	entry, ok := idx.Skills[id]
	if !ok {
		return nil
	}
	primary := entry.NormalizedGroup()
	var out []string
	for name, grp := range idx.Groups {
		if name == primary || len(grp.Skills) == 0 {
			continue
		}
		for _, memberID := range grp.Skills {
			if memberID == id {
				out = append(out, name)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i] == SkillDefaultGroup {
			return true
		}
		if out[j] == SkillDefaultGroup {
			return false
		}
		return out[i] < out[j]
	})
	return out
}

// SkillAllGroups 返回 skill 所属全部分组（主分组置首，后接去重排序的额外分组）。
func (idx *SkillIndex) SkillAllGroups(id string) []string {
	if idx == nil {
		return nil
	}
	entry, ok := idx.Skills[id]
	if !ok {
		return nil
	}
	extra := idx.SkillExtraGroups(id)
	out := make([]string, 0, 1+len(extra))
	out = append(out, entry.NormalizedGroup())
	out = append(out, extra...)
	return out
}

// SkillInGroup 报告 skill 是否属于指定分组（主归属或额外成员）。
func (idx *SkillIndex) SkillInGroup(id, group string) bool {
	if idx == nil {
		return false
	}
	if group == "" {
		group = SkillDefaultGroup
	}
	entry, ok := idx.Skills[id]
	if !ok {
		return false
	}
	if entry.NormalizedGroup() == group {
		return true
	}
	grp, ok := idx.Groups[group]
	if !ok {
		return false
	}
	for _, memberID := range grp.Skills {
		if memberID == id {
			return true
		}
	}
	return false
}

// SkillEncryptedFile 返回 (group,id) 对应的规范密文相对路径。
func SkillEncryptedFile(group, id string) string {
	if group == "" {
		group = SkillDefaultGroup
	}
	return SkillDirName + "/" + group + "/" + id + SkillFileSuffix
}

// SkillVersionStorageKey 返回版本快照在存储层与 syncschema 中的 key（<id>@<version>）。
func SkillVersionStorageKey(id, version string) string {
	return id + SkillVersionSep + version
}

// SkillVersionEncryptedFile 返回 (group,id,version) 对应的规范版本快照密文相对路径。
func SkillVersionEncryptedFile(group, id, version string) string {
	return SkillEncryptedFile(group, SkillVersionStorageKey(id, version))
}

func validateSkillIdentity(group, id string) error {
	if err := ValidateName(group); err != nil {
		return fmt.Errorf("invalid skill group %q: %w", group, err)
	}
	if err := ValidateSkillID(id); err != nil {
		return err
	}
	return nil
}

// ValidateSkillGroup 校验 skill 分组名（空值视为 default）。
func ValidateSkillGroup(group string) (string, error) {
	if group == "" {
		group = SkillDefaultGroup
	}
	if err := ValidateName(group); err != nil {
		return "", fmt.Errorf("invalid skill group %q: %w", group, err)
	}
	return group, nil
}

// ValidateSkillID 校验 skill id（禁止包含版本分隔符 '@'）。
func ValidateSkillID(id string) error {
	if err := ValidateName(id); err != nil {
		return fmt.Errorf("invalid skill id %q: %w", id, err)
	}
	if strings.Contains(id, SkillVersionSep) {
		return fmt.Errorf("invalid skill id %q: %q is reserved for version separator", id, SkillVersionSep)
	}
	return nil
}

// ValidateSkillVersion 校验并归一 skill 版本号（1–64 字符，匹配 ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$）。
func ValidateSkillVersion(version string) (string, error) {
	v := strings.TrimSpace(version)
	if !validSkillVersionRE.MatchString(v) || ValidateName(v) != nil {
		return "", fmt.Errorf("invalid skill version %q (must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$)", version)
	}
	return v, nil
}

// ValidateSkillVersionIdentity 校验 (group, id, version) 三元组与存储键长度。
func ValidateSkillVersionIdentity(group, id, version string) error {
	if err := validateSkillIdentity(group, id); err != nil {
		return err
	}
	ver, err := ValidateSkillVersion(version)
	if err != nil {
		return err
	}
	if ver != version {
		return fmt.Errorf("invalid skill version %q: leading/trailing whitespace not allowed", version)
	}
	if len(id)+1+len(ver) > MaxSkillStorageKeyLen {
		return fmt.Errorf("skill version storage key %q exceeds %d bytes", SkillVersionStorageKey(id, ver), MaxSkillStorageKeyLen)
	}
	return nil
}

// ValidateSkillStorageKey 校验磁盘或 sync 上的 skill 存储键（<id> 或 <id>@<version>）。
func ValidateSkillStorageKey(key string) error {
	if !strings.Contains(key, SkillVersionSep) {
		return ValidateSkillID(key)
	}
	id, ver, _ := strings.Cut(key, SkillVersionSep)
	if err := ValidateSkillID(id); err != nil {
		return err
	}
	normVer, err := ValidateSkillVersion(ver)
	if err != nil {
		return err
	}
	if normVer != ver {
		return fmt.Errorf("invalid skill version %q", ver)
	}
	if len(key) > MaxSkillStorageKeyLen {
		return fmt.Errorf("skill storage key %q exceeds %d bytes", key, MaxSkillStorageKeyLen)
	}
	return nil
}

// ValidateSkillVersionNote 校验并归一版本说明（单行，≤1024 字节，拒绝控制字符）。
func ValidateSkillVersionNote(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid skill version note: contains control characters")
		}
	}
	if len(trimmed) > MaxSkillVersionNoteBytes {
		return "", fmt.Errorf("skill version note is %d bytes, exceeds the %d byte limit", len(trimmed), MaxSkillVersionNoteBytes)
	}
	return trimmed, nil
}

// ValidateSkillExtraInfo 校验并归一 skill 扩展信息（去除首尾空白，限制最大 32 KiB，拒绝 NUL 字节）。
func ValidateSkillExtraInfo(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("invalid skill extra_info: contains NUL byte")
	}
	if len(trimmed) > MaxSkillExtraBytes {
		return "", fmt.Errorf("skill extra_info is %d bytes, exceeds the %d byte (32 KiB) limit", len(trimmed), MaxSkillExtraBytes)
	}
	return trimmed, nil
}

// ValidateSkillStorageMode 校验 skill 存储模式。
// 空串与 "bundled" 统一归一化为 ""（与存量 JSON 序列化零差异）；"external" 返回 "external"。
func ValidateSkillStorageMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", SkillStorageBundled:
		return "", nil
	case SkillStorageExternal:
		return SkillStorageExternal, nil
	default:
		return "", fmt.Errorf("invalid skill storage_mode %q: must be bundled or external", raw)
	}
}

// IsRemoteSkillUpstream 报告已校验的上游地址是否为跨机可达的远端源
// （github://、skillhub(+http/+https)://、http(s)://），排除本机路径。
func IsRemoteSkillUpstream(source string) bool {
	lower := strings.ToLower(strings.TrimSpace(source))
	return strings.HasPrefix(lower, "github://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "skillhub://") ||
		strings.HasPrefix(lower, "skillhub+https://") ||
		strings.HasPrefix(lower, "skillhub+http://")
}

// ValidateSkillUpstream 校验并归一 skill 上游源地址（空值表示未绑定）。
// 仅做静态语法与安全校验（不依赖本机环境变量），保证跨机同步后索引始终可读：
//   - HTTP(S) URL：须包含 host，拒绝 userinfo（防凭据落入可同步索引）；
//     其中 https://github.com/<owner>/<repo>/tree/<ref>[/<subpath>] 按 GitHub 仓库/子目录上游校验；
//   - GitHub URI（github://<owner>/<repo>[/<subpath>][@<ref>]）：
//     owner/repo 匹配 [A-Za-z0-9._-]+（非 . / ..），subpath 允许合法点目录段如 .agents，
//     严禁 . / .. / 空段 / \ / : / query / fragment / userinfo；
//   - SkillHub URI（skillhub:// / skillhub+https:// / skillhub+http://）：
//     须为 <scheme>://<host[:port]>/<namespace>/<slug>[@<version>]，拒绝 userinfo/query/fragment；
//   - 本地路径：须为 ~/... 或绝对路径（目录或单文件），拒绝 '..' 穿越段、裸 '~' 或 '/'。
func ValidateSkillUpstream(raw string) (string, error) {
	p := strings.Trim(raw, " \t")
	if p == "" {
		return "", nil
	}
	if len(p) > MaxSkillUpstreamLen {
		return "", fmt.Errorf("skill upstream is %d bytes, exceeds the %d byte limit", len(p), MaxSkillUpstreamLen)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid skill upstream %q: contains control characters", raw)
		}
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if owner, repo, subpath, ref, isGH, err := ParseGitHubSkillUpstream(p); isGH {
			if err != nil {
				return "", err
			}
			norm := "https://github.com/" + owner + "/" + repo + "/tree/" + ref
			if subpath != "" {
				norm += "/" + subpath
			}
			return norm, nil
		}
		u, err := url.Parse(p)
		if err != nil || u.Host == "" || u.Hostname() == "" {
			return "", fmt.Errorf("invalid skill upstream URL %q: must be http(s)://host/path", raw)
		}
		if u.User != nil {
			return "", fmt.Errorf("invalid skill upstream URL %q: embedded credentials (userinfo) are not allowed", raw)
		}
		u.Scheme = strings.ToLower(u.Scheme)
		return u.String(), nil
	}
	if strings.HasPrefix(lower, "github://") {
		owner, repo, subpath, ref, _, err := ParseGitHubSkillUpstream(p)
		if err != nil {
			return "", err
		}
		norm := "github://" + owner + "/" + repo
		if subpath != "" {
			norm += "/" + subpath
		}
		if ref != "" {
			norm += "@" + ref
		}
		return norm, nil
	}
	if strings.HasPrefix(lower, "skillhub://") || strings.HasPrefix(lower, "skillhub+https://") || strings.HasPrefix(lower, "skillhub+http://") {
		return validateSkillHubUpstreamURI(raw, p)
	}
	if strings.Contains(p, "://") {
		return "", fmt.Errorf("invalid skill upstream %q: only http(s), github, skillhub(+http/+https), or local paths (~/... or /...) are supported", raw)
	}
	norm, err := ValidateSkillInstallPath(p)
	if err != nil {
		return "", fmt.Errorf("invalid skill upstream %q: must be an http(s)/github/skillhub URL, absolute path, or start with ~/", raw)
	}
	if norm == "~" || norm == "/" {
		return "", fmt.Errorf("invalid skill upstream %q: cannot point to root or home directory", raw)
	}
	return norm, nil
}

func isValidGitHubOwnerRepo(part string) bool {
	return validGitHubOwnerRepoRE.MatchString(part) && part != "." && part != ".."
}

func validateGitHubSubpath(raw string, segs []string) error {
	for _, seg := range segs {
		switch seg {
		case "":
			return fmt.Errorf("invalid github upstream %q: empty path segment in subpath", raw)
		case ".", "..":
			return fmt.Errorf("invalid github upstream %q: %q segment is not allowed in subpath", raw, seg)
		}
		if strings.ContainsAny(seg, "\\:?#") {
			return fmt.Errorf("invalid github upstream %q: forbidden character in subpath segment %q", raw, seg)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("invalid github upstream %q: control character in subpath", raw)
			}
		}
	}
	return nil
}

func validateGitHubRef(raw, ref string) error {
	if ref == "" {
		return fmt.Errorf("invalid github upstream %q: empty ref", raw)
	}
	if strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("invalid github upstream %q: ref %q cannot start or end with '/'", raw, ref)
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return fmt.Errorf("invalid github upstream %q: invalid ref %q", raw, ref)
	}
	if strings.ContainsAny(ref, "\\:?#*~^[ \t") {
		return fmt.Errorf("invalid github upstream %q: forbidden character in ref %q", raw, ref)
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid github upstream %q: control character in ref", raw)
		}
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return fmt.Errorf("invalid github upstream %q: invalid ref segment %q", raw, seg)
		}
	}
	return nil
}

// ParseGitHubSkillUpstream 识别并解析 GitHub 上游源地址：
//   - github://<owner>/<repo>[/<subpath>][@<ref>]（ref 可为空，运行时回落 HEAD）
//   - https://github.com/<owner>/<repo>/tree/<ref>[/<subpath>]
//
// 返回 isGitHub=true 表示地址属于 GitHub 上游形态（即便语法非法也会返回 err）；
// 返回 isGitHub=false 表示非 GitHub 形态（如普通 HTTP URL 或本地路径）。
func ParseGitHubSkillUpstream(raw string) (owner, repo, subpath, ref string, isGitHub bool, err error) {
	p := strings.Trim(raw, " \t")
	if p == "" {
		return "", "", "", "", false, nil
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "github://") {
		rest := p[len("github://"):]
		if strings.ContainsAny(rest, "?#") {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: query and fragment are not allowed", raw)
		}
		if strings.ContainsAny(rest, "\\:") {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: forbidden character ('\\' or ':') is not allowed", raw)
		}
		for _, r := range rest {
			if r < 0x20 || r == 0x7f {
				return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: contains control characters", raw)
			}
		}
		ownerPart, afterOwner, ok := strings.Cut(rest, "/")
		if !ok || ownerPart == "" {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: must be github://<owner>/<repo>[/<subpath>][@<ref>]", raw)
		}
		if strings.Contains(ownerPart, "@") {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: embedded credentials (userinfo) are not allowed", raw)
		}
		if !isValidGitHubOwnerRepo(ownerPart) {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: invalid owner %q", raw, ownerPart)
		}
		pathPart, refPart, hasAt := strings.Cut(afterOwner, "@")
		if hasAt {
			if strings.Contains(refPart, "@") {
				return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: multiple '@' in ref specifier", raw)
			}
			if verr := validateGitHubRef(raw, refPart); verr != nil {
				return "", "", "", "", true, verr
			}
			if strings.HasSuffix(pathPart, "/") {
				return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: empty path segment before '@'", raw)
			}
		} else if strings.HasSuffix(pathPart, "/") && !strings.HasSuffix(pathPart, "//") {
			pathPart = strings.TrimSuffix(pathPart, "/")
		}
		segs := strings.Split(pathPart, "/")
		if len(segs) < 1 || !isValidGitHubOwnerRepo(segs[0]) {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: invalid repo %q", raw, segs[0])
		}
		if len(segs) > 1 {
			if serr := validateGitHubSubpath(raw, segs[1:]); serr != nil {
				return "", "", "", "", true, serr
			}
			subpath = strings.Join(segs[1:], "/")
		}
		return ownerPart, segs[0], subpath, refPart, true, nil
	}

	if strings.HasPrefix(lower, "https://") {
		u, perr := url.Parse(p)
		if perr != nil || !strings.EqualFold(u.Hostname(), "github.com") {
			return "", "", "", "", false, nil
		}
		if port := u.Port(); port != "" && port != "443" {
			return "", "", "", "", false, nil
		}
		rawPath := strings.TrimPrefix(u.Path, "/")
		segs := strings.Split(rawPath, "/")
		if len(segs) < 3 || segs[2] != "tree" {
			return "", "", "", "", false, nil
		}
		if u.User != nil {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: embedded credentials (userinfo) are not allowed", raw)
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: query and fragment are not allowed", raw)
		}
		if strings.ContainsAny(u.Path, "\\:") || strings.Contains(p, "\\") {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: forbidden character ('\\' or ':') is not allowed", raw)
		}
		lowerRawPath := strings.ToLower(u.RawPath)
		if strings.Contains(lowerRawPath, "%2f") || strings.Contains(lowerRawPath, "%5c") {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: encoded path separator is not allowed", raw)
		}
		if !isValidGitHubOwnerRepo(segs[0]) {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: invalid owner %q", raw, segs[0])
		}
		if !isValidGitHubOwnerRepo(segs[1]) {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: invalid repo %q", raw, segs[1])
		}
		if len(segs) > 4 && segs[len(segs)-1] == "" && segs[len(segs)-2] != "" {
			segs = segs[:len(segs)-1]
		}
		if len(segs) < 4 || segs[3] == "" {
			return "", "", "", "", true, fmt.Errorf("invalid github upstream %q: missing ref after /tree/", raw)
		}
		if verr := validateGitHubRef(raw, segs[3]); verr != nil {
			return "", "", "", "", true, verr
		}
		if len(segs) > 4 {
			if serr := validateGitHubSubpath(raw, segs[4:]); serr != nil {
				return "", "", "", "", true, serr
			}
			subpath = strings.Join(segs[4:], "/")
		}
		return segs[0], segs[1], subpath, segs[3], true, nil
	}

	return "", "", "", "", false, nil
}

func validateSkillHubUpstreamURI(raw, trimmed string) (string, error) {
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("invalid skillhub upstream %q: must be skillhub[+http|+https]://host/<namespace>/<slug>[@version]", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid skillhub upstream %q: embedded credentials (userinfo) are not allowed", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid skillhub upstream %q: query and fragment are not allowed (use @version suffix)", raw)
	}
	cleanPath := strings.Trim(u.Path, "/")
	parts := strings.Split(cleanPath, "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid skillhub upstream %q: path must be /<namespace>/<slug>[@version]", raw)
	}
	ns := parts[0]
	slugPart := parts[1]
	if !validSkillHubSegmentRE.MatchString(ns) || ns == "." || ns == ".." {
		return "", fmt.Errorf("invalid skillhub upstream %q: invalid namespace %q", raw, ns)
	}
	slug, ver, hasAt := strings.Cut(slugPart, "@")
	if !validSkillHubSegmentRE.MatchString(slug) || slug == "." || slug == ".." {
		return "", fmt.Errorf("invalid skillhub upstream %q: invalid slug %q", raw, slug)
	}
	if hasAt {
		if strings.Contains(ver, "@") {
			return "", fmt.Errorf("invalid skillhub upstream %q: multiple '@' in version specifier", raw)
		}
		normVer, verr := ValidateSkillVersion(ver)
		if verr != nil || normVer != ver {
			return "", fmt.Errorf("invalid skillhub upstream %q: invalid version %q", raw, ver)
		}
		slugPart = slug + "@" + normVer
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = "/" + ns + "/" + slugPart
	u.RawPath = ""
	return u.String(), nil
}

// ValidateSkillUpstreamAuth 校验并归一上游认证凭据引用。
// 为防止明文密钥进入 skill_index.json，只接受以下引用格式：
//   - senv vault 引用：{{env:<group>:<key>}}、{{env:<key>}}、{{text:<group>:<key>}}、{{text:<key>}}
//   - 进程环境变量引用：env:<VAR_NAME>
func ValidateSkillUpstreamAuth(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > MaxSkillUpstreamAuthLen {
		return "", fmt.Errorf("skill upstream auth is %d bytes, exceeds the %d byte limit", len(v), MaxSkillUpstreamAuthLen)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid skill upstream auth: contains control characters")
		}
	}
	if validUpstreamEnvAuthRE.MatchString(v) {
		return v, nil
	}
	if m := validUpstreamVaultAuthRE.FindStringSubmatch(v); m != nil {
		// m[1]=env|text, m[2]=group-or-key, m[3]=optional key
		if m[3] == "" {
			if err := ValidateName(m[2]); err != nil {
				return "", fmt.Errorf("invalid skill upstream auth reference %q: %w", v, err)
			}
		} else {
			if err := ValidateName(m[2]); err != nil {
				return "", fmt.Errorf("invalid skill upstream auth group in %q: %w", v, err)
			}
			if err := ValidateName(m[3]); err != nil {
				return "", fmt.Errorf("invalid skill upstream auth key in %q: %w", v, err)
			}
		}
		return v, nil
	}
	return "", fmt.Errorf("invalid skill upstream auth: plaintext secrets are not allowed; use a vault reference ({{env:group:key}} / {{text:group:key}}) or env:VAR_NAME")
}

// ValidateSkillUpstreamAuthHeader 校验并归一自定义 HTTP 认证头名称。
// 空值或 "Authorization"（大小写不敏感）归一为空，表示默认发送 Authorization: Bearer <token>。
func ValidateSkillUpstreamAuthHeader(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > MaxSkillUpstreamAuthHeaderLen {
		return "", fmt.Errorf("skill upstream auth_header is %d bytes, exceeds the %d byte limit", len(v), MaxSkillUpstreamAuthHeaderLen)
	}
	if !validUpstreamAuthHeaderRE.MatchString(v) {
		return "", fmt.Errorf("invalid skill upstream auth_header %q: must be a valid HTTP header name", raw)
	}
	if strings.EqualFold(v, "authorization") {
		return "", nil
	}
	return v, nil
}

// ValidateSkillUpstreamFingerprint 校验并归一上游内容指纹（单行非空白，≤256 字节）。
func ValidateSkillUpstreamFingerprint(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > MaxSkillUpstreamFingerprintLen {
		return "", fmt.Errorf("skill upstream last_synced_fingerprint is %d bytes, exceeds the %d byte limit", len(v), MaxSkillUpstreamFingerprintLen)
	}
	for _, r := range v {
		if r <= 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid skill upstream last_synced_fingerprint: contains whitespace or control characters")
		}
	}
	return v, nil
}

// ValidateSkillUpstreamName 校验并归一上游名称（同 skill id 字符规则，禁止空白/路径分隔符/'@'）。
func ValidateSkillUpstreamName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("skill upstream name is required")
	}
	if err := ValidateSkillID(name); err != nil {
		return "", fmt.Errorf("invalid skill upstream name %q: %w", raw, err)
	}
	return name, nil
}

// ValidateSkillUpstreamMount 校验并归一上游挂载路径：
//   - "."：单根模式（整包替换）；
//   - 相对子目录路径（正斜杠、无首尾斜杠、无 '.'/'..'/'\'/':'/控制字符、不能覆盖根 SKILL.md 或 .senv-owned）。
func ValidateSkillUpstreamMount(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("skill upstream mount is required")
	}
	if p == SkillUpstreamRootMount {
		return SkillUpstreamRootMount, nil
	}
	if strings.ContainsAny(p, "\\:") {
		return "", fmt.Errorf("invalid skill upstream mount %q: forbidden character", raw)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid skill upstream mount %q: contains control characters", raw)
		}
	}
	if strings.HasPrefix(p, "/") || filepath.IsAbs(p) {
		return "", fmt.Errorf("invalid skill upstream mount %q: must be '.' or a relative directory path", raw)
	}
	trimmed := strings.TrimRight(p, "/")
	if trimmed == "" {
		return "", fmt.Errorf("invalid skill upstream mount %q: must be '.' or a relative directory path", raw)
	}
	if len(trimmed) > MaxSkillUpstreamMountLen {
		return "", fmt.Errorf("skill upstream mount %q is %d bytes, exceeds the %d byte limit", raw, len(trimmed), MaxSkillUpstreamMountLen)
	}
	segs := strings.Split(trimmed, "/")
	for _, seg := range segs {
		switch seg {
		case "":
			return "", fmt.Errorf("invalid skill upstream mount %q: empty path segment", raw)
		case ".", "..":
			return "", fmt.Errorf("invalid skill upstream mount %q: %q segment is not allowed", raw, seg)
		}
	}
	if strings.EqualFold(segs[0], "SKILL.md") || segs[0] == ".senv-owned" {
		return "", fmt.Errorf("invalid skill upstream mount %q: cannot mount on reserved root file %q", raw, segs[0])
	}
	return strings.Join(segs, "/"), nil
}

// NormalizeSkillUpstream 校验并归一单条 SkillUpstream（空 Mount 默认回落 references/<name>）。
func NormalizeSkillUpstream(u SkillUpstream) (SkillUpstream, error) {
	name, err := ValidateSkillUpstreamName(u.Name)
	if err != nil {
		return SkillUpstream{}, err
	}
	src, err := ValidateSkillUpstream(u.Source)
	if err != nil {
		return SkillUpstream{}, err
	}
	if src == "" {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: source is required", name)
	}
	mountRaw := strings.TrimSpace(u.Mount)
	if mountRaw == "" {
		mountRaw = DefaultSkillUpstreamMount(name)
	}
	mount, err := ValidateSkillUpstreamMount(mountRaw)
	if err != nil {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: %w", name, err)
	}
	auth, err := ValidateSkillUpstreamAuth(u.Auth)
	if err != nil {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: %w", name, err)
	}
	authHeader, err := ValidateSkillUpstreamAuthHeader(u.AuthHeader)
	if err != nil {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: %w", name, err)
	}
	if authHeader != "" && auth == "" {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: auth_header requires auth to be set", name)
	}
	sha := strings.TrimSpace(u.LastSyncedSHA256)
	if sha != "" && !isLowerHex64(sha) {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: invalid last_synced_sha256 %q", name, u.LastSyncedSHA256)
	}
	ver := strings.TrimSpace(u.LastSyncedVersion)
	if ver != "" {
		normVer, err := ValidateSkillVersion(ver)
		if err != nil {
			return SkillUpstream{}, fmt.Errorf("skill upstream %q: invalid last_synced_version: %w", name, err)
		}
		ver = normVer
	}
	fp, err := ValidateSkillUpstreamFingerprint(u.LastSyncedFingerprint)
	if err != nil {
		return SkillUpstream{}, fmt.Errorf("skill upstream %q: %w", name, err)
	}
	return SkillUpstream{
		Name:                  name,
		Source:                src,
		Mount:                 mount,
		Auth:                  auth,
		AuthHeader:            authHeader,
		LastSyncedSHA256:      sha,
		LastSyncedVersion:     ver,
		LastSyncedFingerprint: fp,
	}, nil
}

// ValidateSkillUpstreams 校验并归一单个 skill 的上游列表：
// 名称唯一（大小写不敏感）、数量上限、mount="." 与多上游互斥、挂载目录不重叠/互不为父子，并按 Name 字典序排序。
func ValidateSkillUpstreams(upstreams []SkillUpstream) ([]SkillUpstream, error) {
	if len(upstreams) == 0 {
		return nil, nil
	}
	if len(upstreams) > MaxSkillUpstreams {
		return nil, fmt.Errorf("too many skill upstreams (%d > %d)", len(upstreams), MaxSkillUpstreams)
	}
	out := make([]SkillUpstream, 0, len(upstreams))
	seenNames := make(map[string]string, len(upstreams))
	hasRoot := false
	for _, raw := range upstreams {
		u, err := NormalizeSkillUpstream(raw)
		if err != nil {
			return nil, err
		}
		lowerName := strings.ToLower(u.Name)
		if prev, dup := seenNames[lowerName]; dup {
			return nil, fmt.Errorf("duplicate skill upstream name %q (conflicts with %q)", u.Name, prev)
		}
		seenNames[lowerName] = u.Name
		if u.IsRoot() {
			hasRoot = true
		}
		out = append(out, u)
	}
	if hasRoot && len(out) > 1 {
		return nil, fmt.Errorf("upstream with mount %q cannot be combined with other upstreams", SkillUpstreamRootMount)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	for i := 0; i < len(out); i++ {
		if out[i].IsRoot() {
			continue
		}
		mi := strings.ToLower(out[i].Mount)
		for j := i + 1; j < len(out); j++ {
			mj := strings.ToLower(out[j].Mount)
			if mi == mj || strings.HasPrefix(mi, mj+"/") || strings.HasPrefix(mj, mi+"/") {
				return nil, fmt.Errorf("skill upstreams %q (%s) and %q (%s) have overlapping mount paths",
					out[i].Name, out[i].Mount, out[j].Name, out[j].Mount)
			}
		}
	}
	return out, nil
}

// ValidateSkillInstallScope 校验并归一安装作用域（空值表示继承）。
func ValidateSkillInstallScope(scope string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(scope))
	switch s {
	case "", SkillScopeGlobal, SkillScopeProject:
		return s, nil
	default:
		return "", fmt.Errorf("invalid skill install scope %q (want global or project)", scope)
	}
}

// ValidateSkillInstallPath 校验并归一推荐安装路径（空值表示未设置）。
// 仅接受 ~ / ~/... 或绝对路径，拒绝控制字符与 .. 穿越段。
func ValidateSkillInstallPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid skill install path %q: contains control characters", raw)
		}
	}
	slashed := filepath.ToSlash(p)
	if slashed != "~" && !strings.HasPrefix(slashed, "~/") && !strings.HasPrefix(slashed, "/") {
		return "", fmt.Errorf("invalid skill install path %q: must be an absolute path or start with ~/", raw)
	}
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid skill install path %q: '..' segments are not allowed", raw)
		}
	}
	if slashed == "~" {
		return "~", nil
	}
	if strings.HasPrefix(slashed, "~/") {
		rest := strings.TrimPrefix(slashed, "~/")
		cleaned := filepath.ToSlash(filepath.Clean(rest))
		if cleaned == "." || cleaned == "" {
			return "~", nil
		}
		return "~/" + cleaned, nil
	}
	return filepath.ToSlash(filepath.Clean(slashed)), nil
}

// ValidateSkillTargets 校验并归一目标根简称列表（空列表表示继承）。
func ValidateSkillTargets(targets []string) ([]string, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range targets {
		for _, part := range strings.Split(raw, ",") {
			p := strings.ToLower(strings.TrimSpace(part))
			if p == "" {
				continue
			}
			switch p {
			case "all":
				return []string{SkillTargetAgents, SkillTargetClaude}, nil
			case SkillTargetAgents, "agent":
				if !seen[SkillTargetAgents] {
					seen[SkillTargetAgents] = true
					out = append(out, SkillTargetAgents)
				}
			case SkillTargetClaude, "claude-code":
				if !seen[SkillTargetClaude] {
					seen[SkillTargetClaude] = true
					out = append(out, SkillTargetClaude)
				}
			default:
				return nil, fmt.Errorf("invalid skill target %q (want agents, claude, or all)", part)
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// normalizeSkillIndex 对索引做失败关闭的校验：任何身份异常都使整个索引不可用，
// 不静默丢条目。返回的是规范化副本（空 group → default，空 encrypted_file → 规范路径）。
func normalizeSkillIndex(index *SkillIndex) (*SkillIndex, error) {
	if index == nil {
		return nil, fmt.Errorf("skill index is nil")
	}
	normalized := NewSkillIndex()
	for mapName, grp := range index.Groups {
		if grp.Name != "" && grp.Name != mapName {
			return nil, fmt.Errorf("skill group identity mismatch: map key %q does not match name %q", mapName, grp.Name)
		}
		name, err := ValidateSkillGroup(mapName)
		if err != nil {
			return nil, err
		}
		desc, err := ValidateDescription(grp.Description, true)
		if err != nil {
			return nil, fmt.Errorf("skill group %q: %w", name, err)
		}
		scope, err := ValidateSkillInstallScope(grp.InstallScope)
		if err != nil {
			return nil, fmt.Errorf("skill group %q: %w", name, err)
		}
		installPath, err := ValidateSkillInstallPath(grp.InstallPath)
		if err != nil {
			return nil, fmt.Errorf("skill group %q: %w", name, err)
		}
		if scope == SkillScopeGlobal && installPath != "" {
			return nil, fmt.Errorf("skill group %q: install_path cannot be set when install_scope is global", name)
		}
		targets, err := ValidateSkillTargets(grp.Targets)
		if err != nil {
			return nil, fmt.Errorf("skill group %q: %w", name, err)
		}
		grp.Name = name
		grp.Description = desc
		grp.InstallScope = scope
		grp.InstallPath = installPath
		grp.Targets = targets
		normalized.Groups[name] = grp
	}
	for mapID, entry := range index.Skills {
		if entry.ID != mapID {
			return nil, fmt.Errorf("skill index identity mismatch: map key %q does not match id %q", mapID, entry.ID)
		}
		group, err := ValidateSkillGroup(entry.Group)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		if err := ValidateSkillID(mapID); err != nil {
			return nil, err
		}
		scope, err := ValidateSkillInstallScope(entry.InstallScope)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		installPath, err := ValidateSkillInstallPath(entry.InstallPath)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		if scope == SkillScopeGlobal && installPath != "" {
			return nil, fmt.Errorf("skill %q: install_path cannot be set when install_scope is global", mapID)
		}
		targets, err := ValidateSkillTargets(entry.Targets)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		extraInfo, err := ValidateSkillExtraInfo(entry.ExtraInfo)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		legacyUpstream, err := ValidateSkillUpstream(entry.Upstream)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		if legacyUpstream != "" && len(entry.Upstreams) > 0 {
			return nil, fmt.Errorf("skill %q: legacy upstream and upstreams cannot both be set", mapID)
		}
		rawUpstreams := entry.Upstreams
		if legacyUpstream != "" {
			rawUpstreams = []SkillUpstream{{
				Name:   mapID,
				Source: legacyUpstream,
				Mount:  SkillUpstreamRootMount,
			}}
		}
		upstreams, err := ValidateSkillUpstreams(rawUpstreams)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		storageMode, err := ValidateSkillStorageMode(entry.StorageMode)
		if err != nil {
			return nil, fmt.Errorf("skill %q: %w", mapID, err)
		}
		if storageMode == SkillStorageExternal {
			if entry.EncryptedFile != "" {
				return nil, fmt.Errorf("skill %q: external skill must not set encrypted_file (%q)", mapID, entry.EncryptedFile)
			}
			if entry.CurrentVersion != "" || len(entry.Versions) > 0 {
				return nil, fmt.Errorf("skill %q: external skill must not have archive versions", mapID)
			}
			if len(upstreams) != 1 || !upstreams[0].IsRoot() {
				return nil, fmt.Errorf("skill %q: external skill requires exactly one root upstream (mount %q)", mapID, SkillUpstreamRootMount)
			}
			if !IsRemoteSkillUpstream(upstreams[0].Source) {
				return nil, fmt.Errorf("skill %q: external skill upstream %q must be a remote source (github://, skillhub://, or http(s)://)", mapID, upstreams[0].Source)
			}
			if !isLowerHex64(upstreams[0].LastSyncedSHA256) {
				return nil, fmt.Errorf("skill %q: external skill requires a pinned 64-char hex last_synced_sha256", mapID)
			}
			if _, _, _, _, isGH, ghErr := ParseGitHubSkillUpstream(upstreams[0].Source); isGH && ghErr == nil {
				if !isHex40(upstreams[0].LastSyncedFingerprint) {
					return nil, fmt.Errorf("skill %q: external GitHub skill requires a 40-char hex commit SHA in last_synced_fingerprint", mapID)
				}
			}
			if entry.ExternalFiles < 1 {
				return nil, fmt.Errorf("skill %q: external skill requires external_files >= 1 (got %d)", mapID, entry.ExternalFiles)
			}
			if entry.ExternalSize < 0 {
				return nil, fmt.Errorf("skill %q: external skill external_size must be >= 0 (got %d)", mapID, entry.ExternalSize)
			}
		} else {
			if entry.ExternalFiles != 0 || entry.ExternalSize != 0 {
				return nil, fmt.Errorf("skill %q: bundled skill must not set external_files or external_size", mapID)
			}
			if err := normalizeSkillVersions(mapID, &entry); err != nil {
				return nil, err
			}
			canonical := SkillEncryptedFile(group, mapID)
			if entry.EncryptedFile == "" {
				entry.EncryptedFile = canonical
			} else if entry.EncryptedFile != canonical {
				return nil, fmt.Errorf("skill index encrypted file mismatch for %q: got %q, want %q", mapID, entry.EncryptedFile, canonical)
			}
		}
		entry.StorageMode = storageMode
		entry.Group = group
		entry.InstallScope = scope
		entry.InstallPath = installPath
		entry.Targets = targets
		entry.ExtraInfo = extraInfo
		entry.Upstream = ""
		entry.Upstreams = upstreams
		normalized.Skills[mapID] = entry
	}

	groupNames := make([]string, 0, len(normalized.Groups))
	for name := range normalized.Groups {
		groupNames = append(groupNames, name)
	}
	sort.Strings(groupNames)
	for _, name := range groupNames {
		grp := normalized.Groups[name]
		if len(grp.Skills) == 0 {
			grp.Skills = nil
			normalized.Groups[name] = grp
			continue
		}
		seen := make(map[string]bool, len(grp.Skills))
		var clean []string
		for _, rawID := range grp.Skills {
			if err := ValidateSkillID(rawID); err != nil {
				return nil, fmt.Errorf("skill group %q: %w", name, err)
			}
			entry, ok := normalized.Skills[rawID]
			if !ok {
				return nil, fmt.Errorf("skill group %q references unknown skill %q", name, rawID)
			}
			if entry.NormalizedGroup() == name || seen[rawID] {
				continue
			}
			seen[rawID] = true
			clean = append(clean, rawID)
		}
		sort.Strings(clean)
		if len(clean) == 0 {
			clean = nil
		}
		grp.Skills = clean
		normalized.Groups[name] = grp
	}
	return normalized, nil
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isHex40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func normalizeSkillVersions(id string, entry *SkillEntry) error {
	if len(entry.Versions) == 0 {
		if entry.CurrentVersion != "" {
			return fmt.Errorf("skill %q: current_version %q set without versions", id, entry.CurrentVersion)
		}
		return nil
	}
	if entry.CurrentVersion == "" {
		return fmt.Errorf("skill %q: current_version is required when versions exist", id)
	}
	seen := make(map[string]bool, len(entry.Versions))
	foundCurrent := false
	versions := make([]SkillVersion, len(entry.Versions))
	for i, v := range entry.Versions {
		normVer, err := ValidateSkillVersion(v.Version)
		if err != nil {
			return fmt.Errorf("skill %q: %w", id, err)
		}
		if normVer != v.Version {
			return fmt.Errorf("skill %q: version %q contains surrounding whitespace", id, v.Version)
		}
		if len(id)+1+len(normVer) > MaxSkillStorageKeyLen {
			return fmt.Errorf("skill %q: version %q exceeds storage key limit", id, normVer)
		}
		if seen[normVer] {
			return fmt.Errorf("skill %q: duplicate version %q", id, normVer)
		}
		seen[normVer] = true
		if v.Size <= 0 || v.Size > MaxSkillPlaintext {
			return fmt.Errorf("skill %q version %q: invalid size %d", id, normVer, v.Size)
		}
		if v.SHA256 != "" && !isLowerHex64(v.SHA256) {
			return fmt.Errorf("skill %q version %q: invalid sha256 %q", id, normVer, v.SHA256)
		}
		note, err := ValidateSkillVersionNote(v.Note)
		if err != nil {
			return fmt.Errorf("skill %q version %q: %w", id, normVer, err)
		}
		v.Version = normVer
		v.Note = note
		versions[i] = v
		if normVer == entry.CurrentVersion {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		return fmt.Errorf("skill %q: current_version %q not found in versions", id, entry.CurrentVersion)
	}
	entry.Versions = versions
	return nil
}

// ParseSkillIndexData decodes a skill index from either legacy plaintext JSON
// or a v2 AAD-encrypted envelope.
func ParseSkillIndexData(data, key []byte, keyEpoch int) (*SkillIndex, error) {
	return ParseSkillIndexDataStrict(data, key, keyEpoch, false)
}

// ParseSkillIndexDataStrict decodes a skill index and, when requireV2 is true,
// rejects legacy plaintext JSON with ErrPlaintextIndexRejected.
func ParseSkillIndexDataStrict(data, key []byte, keyEpoch int, requireV2 bool) (*SkillIndex, error) {
	payload := data
	if crypto.IsV2Ciphertext(string(data)) {
		if len(key) == 0 {
			return nil, ErrEncryptedIndexRequiresKey
		}
		aad := crypto.BuildEntryAAD(syncschema.KindSkillIndex, "", "", keyEpoch)
		plain, err := crypto.DecryptWithAADStrict(key, string(data), aad, requireV2)
		if err != nil {
			return nil, fmt.Errorf("decrypt skill index: %w", err)
		}
		payload = plain
	} else if requireV2 {
		return nil, ErrPlaintextIndexRejected
	}
	var index SkillIndex
	if err := FromJSON(payload, &index); err != nil {
		return nil, fmt.Errorf("parse skill index: %w", err)
	}
	return normalizeSkillIndex(&index)
}

// LoadSkillIndex 读取 skill 索引（无密钥兼容入口）；文件不存在视为空索引。
func (m *Manager) LoadSkillIndex() (*SkillIndex, error) {
	return m.LoadSkillIndexWithKey(nil)
}

// LoadSkillIndexWithKey 读取 skill 索引，并在索引为 v2 密文时使用 key 解密。
func (m *Manager) LoadSkillIndexWithKey(key []byte) (*SkillIndex, error) {
	return withVaultRead(m, func(locked *Manager) (*SkillIndex, error) {
		policy, err := locked.readCryptoPolicyLocked()
		if err != nil {
			return nil, err
		}
		root, err := locked.openDataRoot()
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		data, err := root.Read(SkillIndexFile)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return NewSkillIndex(), nil
			}
			return nil, err
		}
		return ParseSkillIndexDataStrict(data, key, policy.KeyEpoch, policy.RequireV2)
	})
}

// SaveSkillIndex 校验并原子写入明文 skill 索引（require_v2 开启时拒绝明文）。
func (m *Manager) SaveSkillIndex(index *SkillIndex) error {
	normalized, err := normalizeSkillIndex(index)
	if err != nil {
		return err
	}
	if !m.mutationLocked {
		return m.mutate(func(locked *Manager) error { return locked.SaveSkillIndex(normalized) })
	}
	policy, err := m.readCryptoPolicyLocked()
	if err != nil {
		return err
	}
	if policy.RequireV2 {
		return ErrPlaintextIndexRejected
	}
	data, err := ToJSON(normalized)
	if err != nil {
		return err
	}
	root, err := m.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.AtomicWrite([]string{SkillIndexFile}, data, 0o600)
}

// SaveSkillIndexWithKey 校验并使用 v2 AAD 信封加密写入 skill 索引。
func (m *Manager) SaveSkillIndexWithKey(index *SkillIndex, key []byte) error {
	normalized, err := normalizeSkillIndex(index)
	if err != nil {
		return err
	}
	if !m.mutationLocked {
		return m.mutate(func(locked *Manager) error { return locked.SaveSkillIndexWithKey(normalized, key) })
	}
	if err := m.requireCurrentKey(key); err != nil {
		return err
	}
	data, err := ToJSON(normalized)
	if err != nil {
		return err
	}
	encrypted, err := m.encryptEntryLocked(key, syncschema.KindSkillIndex, "", "", data)
	if err != nil {
		return err
	}
	root, err := m.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.AtomicWrite([]string{SkillIndexFile}, []byte(encrypted), 0o600)
}

// SaveSkillWithKey 加密并写入 skills/<group>/<id>.enc。archive 是 tar.gz 或存量 tar 明文，
// 上限 MaxSkillPlaintext。
func (m *Manager) SaveSkillWithKey(group, id string, archive []byte, cryptoKey []byte) error {
	if err := validateSkillIdentity(group, id); err != nil {
		return err
	}
	return m.saveSkillStorageKeyWithKey(group, id, archive, cryptoKey)
}

// SaveSkillVersionWithKey 加密并写入不可变版本快照 skills/<group>/<id>@<version>.enc。
func (m *Manager) SaveSkillVersionWithKey(group, id, version string, archive []byte, cryptoKey []byte) error {
	if err := ValidateSkillVersionIdentity(group, id, version); err != nil {
		return err
	}
	return m.saveSkillStorageKeyWithKey(group, SkillVersionStorageKey(id, version), archive, cryptoKey)
}

func (m *Manager) saveSkillStorageKeyWithKey(group, storageKey string, archive []byte, cryptoKey []byte) error {
	if len(archive) > MaxSkillPlaintext {
		return fmt.Errorf("skill archive is %d bytes, exceeds the %d byte (1 MiB) plaintext limit", len(archive), MaxSkillPlaintext)
	}
	if !m.mutationLocked {
		return m.mutate(func(locked *Manager) error {
			return locked.saveSkillStorageKeyWithKey(group, storageKey, archive, cryptoKey)
		})
	}
	if err := m.requireCurrentKey(cryptoKey); err != nil {
		return err
	}
	encrypted, err := m.encryptEntryLocked(cryptoKey, syncschema.KindSkill, group, storageKey, archive)
	if err != nil {
		return fmt.Errorf("failed to encrypt skill: %w", err)
	}
	root, err := m.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.EnsureDir([]string{SkillDirName, group}, 0o700); err != nil {
		return fmt.Errorf("failed to create skill group directory: %w", err)
	}
	return root.AtomicWrite([]string{SkillDirName, group, storageKey + SkillFileSuffix}, []byte(encrypted), 0o600)
}

// LoadSkillWithKey 读取并解密 skill 归档明文。
func (m *Manager) LoadSkillWithKey(group, id string, cryptoKey []byte) ([]byte, error) {
	if err := validateSkillIdentity(group, id); err != nil {
		return nil, err
	}
	return m.loadSkillStorageKeyWithKey(group, id, cryptoKey)
}

// LoadSkillVersionWithKey 读取并解密指定版本快照 tar 明文。
func (m *Manager) LoadSkillVersionWithKey(group, id, version string, cryptoKey []byte) ([]byte, error) {
	if err := ValidateSkillVersionIdentity(group, id, version); err != nil {
		return nil, err
	}
	return m.loadSkillStorageKeyWithKey(group, SkillVersionStorageKey(id, version), cryptoKey)
}

func (m *Manager) loadSkillStorageKeyWithKey(group, storageKey string, cryptoKey []byte) ([]byte, error) {
	return withVaultRead(m, func(locked *Manager) ([]byte, error) {
		root, err := locked.openDataRoot()
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		ciphertext, err := root.Read(SkillDirName, group, storageKey+SkillFileSuffix)
		if err != nil {
			return nil, fmt.Errorf("skill %q not found in group %q: %w", storageKey, group, err)
		}
		plaintext, err := locked.decryptEntryLocked(cryptoKey, syncschema.KindSkill, group, storageKey, string(ciphertext))
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt skill %q: %w", storageKey, err)
		}
		if len(plaintext) > MaxSkillPlaintext {
			return nil, fmt.Errorf("skill %q archive exceeds the %d byte plaintext limit", storageKey, MaxSkillPlaintext)
		}
		return plaintext, nil
	})
}

// DeleteSkill 删除一条 skill 密文（不动索引，由调用方维护）。
func (m *Manager) DeleteSkill(group, id string) error {
	if err := validateSkillIdentity(group, id); err != nil {
		return err
	}
	return m.deleteSkillStorageKey(group, id)
}

// DeleteSkillVersion 删除指定版本快照密文（不动索引，由调用方维护）。
func (m *Manager) DeleteSkillVersion(group, id, version string) error {
	if err := ValidateSkillVersionIdentity(group, id, version); err != nil {
		return err
	}
	return m.deleteSkillStorageKey(group, SkillVersionStorageKey(id, version))
}

func (m *Manager) deleteSkillStorageKey(group, storageKey string) error {
	if !m.mutationLocked {
		return m.mutate(func(locked *Manager) error { return locked.deleteSkillStorageKey(group, storageKey) })
	}
	root, err := m.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := removeManagedFile(root, SkillDirName, group, storageKey+SkillFileSuffix); err != nil {
		return fmt.Errorf("failed to delete skill %q: %w", storageKey, err)
	}
	return nil
}

// SkillFileRef 标识磁盘上的一份 skill 密文。
type SkillFileRef struct {
	Group string
	ID    string
}

// ListSkillFiles 枚举 skills/ 下的全部密文（不依赖索引，供 doctor/一致性检查用）。
// 身份非法的历史条目失败关闭；分组目录里的非 .enc 普通文件（如 rekey 旁路文件）忽略。
func (m *Manager) ListSkillFiles() ([]SkillFileRef, error) {
	return withVaultRead(m, func(locked *Manager) ([]SkillFileRef, error) {
		root, err := locked.openDataRoot()
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		return listSkillFilesFromRoot(root)
	})
}

func listSkillFilesFromRoot(root securefs.TrustedRoot) ([]SkillFileRef, error) {
	groups, err := root.ReadDir(SkillDirName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to list skill groups: %w", err)
	}
	var refs []SkillFileRef
	for _, group := range groups {
		if !group.IsDir {
			return nil, fmt.Errorf("invalid skill group entry %q: expected directory", group.Name)
		}
		if err := ValidateName(group.Name); err != nil {
			return nil, fmt.Errorf("invalid historical skill group %q: %w", group.Name, err)
		}
		files, err := root.ReadDir(SkillDirName, group.Name)
		if err != nil {
			return nil, fmt.Errorf("failed to list skill group %q: %w", group.Name, err)
		}
		for _, file := range files {
			if file.IsDir {
				return nil, fmt.Errorf("invalid skill entry %q in group %q: expected file", file.Name, group.Name)
			}
			if !strings.HasSuffix(file.Name, SkillFileSuffix) {
				continue
			}
			key := strings.TrimSuffix(file.Name, SkillFileSuffix)
			if err := ValidateSkillStorageKey(key); err != nil {
				return nil, fmt.Errorf("invalid historical skill identity: %w", err)
			}
			refs = append(refs, SkillFileRef{Group: group.Name, ID: key})
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Group != refs[j].Group {
			return refs[i].Group < refs[j].Group
		}
		return refs[i].ID < refs[j].ID
	})
	return refs, nil
}

// hasSkillFiles 报告 skills/ 下是否有任何 .enc 密文（orphan 检测用，尽力而为）。
func hasSkillFiles(dataPath string) bool {
	skillsDir := filepath.Join(dataPath, SkillDirName)
	groups, err := os.ReadDir(skillsDir)
	if err != nil {
		return false
	}
	for _, g := range groups {
		if !g.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(skillsDir, g.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if !f.IsDir() && strings.HasSuffix(f.Name(), SkillFileSuffix) {
				return true
			}
		}
	}
	return false
}
