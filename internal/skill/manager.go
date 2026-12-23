package skill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wii/senv/internal/storage"
)

// DefaultKeepVersions 是 bundled skill 默认保留的最多历史版本快照数（含当前活跃版）。
const DefaultKeepVersions = 5

// ErrExternalSkillNoArchive 表示目标 skill 处于 external 指针模式，不在 vault 内存储 .enc 归档。
var ErrExternalSkillNoArchive = errors.New("external pointer skill has no vault archive")

// Manager 管理 vault 中的 skill 条目：索引在数据目录的 skill_index.json，
// 正文是加密的 ustar tar（skills/<group>/<id>.enc）。
type Manager struct {
	storage        *storage.Manager
	password       string
	key            []byte
	mutationLocked bool
}

// NewManager 用口令创建 Manager。
func NewManager(store *storage.Manager, password string) *Manager {
	return &Manager{storage: store, password: password}
}

// NewManagerWithKey 用已派生的 vault key 创建 Manager。
func NewManagerWithKey(store *storage.Manager, key []byte) *Manager {
	return &Manager{storage: store, key: key}
}

func (m *Manager) mutate(fn func(*Manager) error) error {
	if m.mutationLocked {
		return fn(m)
	}
	return m.storage.WithVaultMutation(func(locked *storage.Manager) error {
		clone := *m
		clone.storage = locked
		clone.mutationLocked = true
		return fn(&clone)
	})
}

func (m *Manager) cryptoKey() ([]byte, error) {
	if m.key != nil {
		return m.key, nil
	}
	return m.storage.DeriveKeyFromPassword(m.password)
}

// AddOptions 是 Add 的参数。
type AddOptions struct {
	ID                 string
	SourceDir          string
	Group              string // 空：新建时用 default；Force 替换时沿用原分组
	ExtraGroups        []string
	Description        string
	DescriptionSet     bool // Force 替换时：false 且 Description=="" 则保留原说明；true 则按 Description 覆盖（可清空）
	DefaultInstall     *bool
	InstallScope       string
	InstallPath        string
	Targets            []string
	ExtraInfo          string
	ExtraInfoSet       bool                    // Force 替换时：false 且 ExtraInfo=="" 则保留原扩展信息；true 则按 ExtraInfo 覆盖（可清空）
	Upstream           string                  // 单上游快捷入口：本地路径（~/... 或绝对路径）、http(s) URL 或 skillhub:// URI
	UpstreamName       string                  // 配合 Upstream 使用的上游名称（缺省为 ID）
	UpstreamMount      string                  // 配合 Upstream 使用的挂载路径（缺省为 references/<name>；"." 为单根模式）
	UpstreamAuth       string                  // 配合 Upstream 使用的凭据引用（{{env:group:key}} / {{text:group:key}} / env:VAR）
	UpstreamAuthHeader string                  // 配合 UpstreamAuth 使用的自定义 HTTP 头名（默认 Authorization Bearer）
	UpstreamSet        bool                    // Force 替换时：true 则按本次传入覆盖上游配置
	Upstreams          []storage.SkillUpstream // 多上游显式列表（优先级高于 Upstream 单字段）
	UpstreamsSet       bool                    // Force 替换时：false 且 Upstreams 为空则保留原上游列表
	Fetch              FetchOptions
	Version         string // 显式指定版本号（优先级高于 SKILL.md frontmatter）
	Note            string // 本次版本发布说明
	StorageMode     string // "" / "bundled"（默认密文托管）或 "external"（单根远端指针，不入 vault）
	KeepVersions    int    // 写入后每个 skill 最多保留的版本快照数（KeepVersionsSet=false 默认 DefaultKeepVersions；<=0 关闭自动裁剪）
	KeepVersionsSet bool
	// Force 允许替换已存在的同 id skill 或同版本号快照（CreatedAt 与未传入的元数据保留）。
	Force bool
	// StrictLinks 为 true 时，包内运行时 Markdown 存在失效相对链接则拒绝入库。
	StrictLinks bool
	// OnBrokenLinks 在非严格模式下检出包内断链时触发（由 CLI/TUI 输出告警）。
	OnBrokenLinks func([]BrokenLink)
}

// EditOptions 是 Edit 的参数（只修改索引元数据，不解包重打 tar；改组时迁移密文；--mode 时支持 bundled <-> external 互转）。
type EditOptions struct {
	ID                    string
	Group                 *string
	AddGroups             []string
	RemoveGroups          []string
	Description           *string
	DefaultInstallSet     bool
	DefaultInstall        *bool // DefaultInstallSet=true 且为 nil 表示清除回继承
	InstallScopeSet       bool
	InstallScope          string // InstallScopeSet=true 且为空串表示清除回继承
	InstallPathSet        bool
	InstallPath           string // InstallPathSet=true 且为空串表示清除回继承
	TargetsSet            bool
	Targets               []string // TargetsSet=true 且为空表示清除回继承
	ExtraInfoSet          bool
	ExtraInfo             string // ExtraInfoSet=true 且为空串表示清空扩展信息
	UpstreamSet           bool
	Upstream              string // UpstreamSet=true 且为空串表示清空全部上游；单上游时快捷修改 source
	UpstreamMount         string // 配合单上游首次绑定时指定 mount（缺省为 references/<id>）
	UpstreamAuthSet       bool
	UpstreamAuth          string // 单上游时快捷修改 auth（空串表示清空）
	UpstreamAuthHeaderSet bool
	UpstreamAuthHeader    string // 单上游时快捷修改 auth_header（空串表示回默认 Authorization）
	StorageModeSet        bool
	StorageMode           string       // "bundled" | "external"
	Force                 bool         // bundled -> external 存在本地修改时允许按远端重锁
	Fetch                 FetchOptions // 模式转换或修改 external 上游时的拉取与缓存选项
}

// EditUpstreamOptions 控制 EditUpstreamWithOptions 的字段更新（nil 表示保持原值）。
type EditUpstreamOptions struct {
	Source     *string
	Mount      *string
	Auth       *string // 指向 "" 表示清空 auth（未同时指定 AuthHeader 时一并清空 auth_header）
	AuthHeader *string // 指向 "" 表示恢复默认 Authorization Bearer
}

// GroupOptions 是 AddGroup 的参数。
type GroupOptions struct {
	Name           string
	Description    string
	DefaultInstall *bool
	InstallScope   string
	InstallPath    string
	Targets        []string
	Skills         []string
}

// GroupEditOptions 是 EditGroup 的参数。
type GroupEditOptions struct {
	Name              string
	Description       *string
	DefaultInstallSet bool
	DefaultInstall    *bool
	InstallScopeSet   bool
	InstallScope      string
	InstallPathSet    bool
	InstallPath       string
	TargetsSet        bool
	Targets           []string
}

// GroupSummary 是 ListGroups 返回的分组摘要。
type GroupSummary struct {
	Group        storage.SkillGroup `json:"group"`
	Count        int                `json:"count"`
	PrimaryCount int                `json:"primary_count"`
	ExtraCount   int                `json:"extra_count"`
	Explicit     bool               `json:"explicit"` // 是否已在 index.Groups 中显式登记
}

// GroupMember 描述一个分组内的成员条目及其角色（主归属或额外成员）。
type GroupMember struct {
	Entry   storage.SkillEntry           `json:"entry"`
	Policy  storage.SkillEffectivePolicy `json:"policy"`
	Primary bool                         `json:"primary"`
}

// GroupDetail 是 GetGroup 返回的分组详情。
type GroupDetail struct {
	Group        storage.SkillGroup `json:"group"`
	Explicit     bool               `json:"explicit"`
	PrimaryCount int                `json:"primary_count"`
	ExtraCount   int                `json:"extra_count"`
	Members      []GroupMember      `json:"members"`
}

// ListFilter 是 ListWithPolicy 的过滤条件。
type ListFilter struct {
	Group       string
	Groups      []string
	DefaultOnly bool
	Scope       string // "" | "global" | "project"
}

// ListedSkill 包含条目元数据与其继承分组后的生效策略。
type ListedSkill struct {
	Entry       storage.SkillEntry           `json:"entry"`
	Policy      storage.SkillEffectivePolicy `json:"policy"`
	ExtraGroups []string                     `json:"extra_groups,omitempty"`
}

// Add 把 SourceDir 打包、校验并加密入库。id 在整个 vault 内全局唯一。
func (m *Manager) Add(opts AddOptions) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(opts.ID); err != nil {
		return nil, err
	}
	if opts.Group != "" {
		if _, err := storage.ValidateSkillGroup(opts.Group); err != nil {
			return nil, err
		}
	}
	extraGroups, err := normalizeSkillGroupList(opts.ExtraGroups)
	if err != nil {
		return nil, err
	}
	opts.ExtraGroups = extraGroups
	description, err := storage.ValidateDescription(opts.Description, true)
	if err != nil {
		return nil, err
	}
	opts.Description = description

	scope, err := storage.ValidateSkillInstallScope(opts.InstallScope)
	if err != nil {
		return nil, err
	}
	opts.InstallScope = scope

	installPath, err := storage.ValidateSkillInstallPath(opts.InstallPath)
	if err != nil {
		return nil, err
	}
	opts.InstallPath = installPath

	targets, err := storage.ValidateSkillTargets(opts.Targets)
	if err != nil {
		return nil, err
	}
	opts.Targets = targets

	extraInfo, err := storage.ValidateSkillExtraInfo(opts.ExtraInfo)
	if err != nil {
		return nil, err
	}
	opts.ExtraInfo = extraInfo

	storageMode, err := storage.ValidateSkillStorageMode(opts.StorageMode)
	if err != nil {
		return nil, err
	}
	opts.StorageMode = storageMode
	isExternal := storageMode == storage.SkillStorageExternal

	resolvedUpstreams := opts.Upstreams
	if len(resolvedUpstreams) == 0 && !opts.UpstreamsSet && strings.TrimSpace(opts.Upstream) != "" {
		upName := strings.TrimSpace(opts.UpstreamName)
		if upName == "" {
			upName = opts.ID
		}
		upMount := strings.TrimSpace(opts.UpstreamMount)
		if upMount == "" {
			if isExternal {
				upMount = storage.SkillUpstreamRootMount
			} else {
				upMount = storage.DefaultSkillUpstreamMount(upName)
			}
		}
		resolvedUpstreams = []storage.SkillUpstream{{
			Name:       upName,
			Source:     opts.Upstream,
			Mount:      upMount,
			Auth:       opts.UpstreamAuth,
			AuthHeader: opts.UpstreamAuthHeader,
		}}
		opts.UpstreamsSet = true
	} else if len(resolvedUpstreams) > 0 {
		opts.UpstreamsSet = true
	} else if opts.UpstreamSet {
		opts.UpstreamsSet = true
	}
	for i := range resolvedUpstreams {
		normSrc, err := ValidateUpstreamAccess(resolvedUpstreams[i].Source)
		if err != nil {
			return nil, err
		}
		resolvedUpstreams[i].Source = normSrc
	}
	resolvedUpstreams, err = storage.ValidateSkillUpstreams(resolvedUpstreams)
	if err != nil {
		return nil, err
	}
	opts.Upstreams = resolvedUpstreams
	opts.Upstream = ""

	if isExternal {
		if strings.TrimSpace(opts.SourceDir) != "" {
			return nil, fmt.Errorf("external mode cannot be used with --source; specify only --upstream")
		}
		if strings.TrimSpace(opts.Version) != "" || strings.TrimSpace(opts.Note) != "" {
			return nil, fmt.Errorf("external mode does not support --version or --note (pin is tracked via upstream fingerprint)")
		}
		if len(opts.Upstreams) != 1 {
			return nil, fmt.Errorf("external mode requires exactly one remote root upstream")
		}
		if err := validateExternalEntryUpstream(opts.ID, opts.Upstreams[0]); err != nil {
			return nil, err
		}
		if opts.InstallScope == storage.SkillScopeGlobal && opts.InstallPath != "" {
			return nil, fmt.Errorf("install_path cannot be set when install_scope is global")
		}
		fetchOpts := m.withDefaultFetchOptions(opts.Fetch)
		fetchedTree, err := FetchExternalTree(context.Background(), opts.ID, opts.Upstreams[0], fetchOpts)
		if err != nil {
			return nil, err
		}
		if broken := CheckFilesRelativeLinks(fetchedTree.Files); len(broken) > 0 {
			if opts.StrictLinks {
				return nil, fmt.Errorf("%s", FormatBrokenLinks(opts.ID, broken))
			}
			if opts.OnBrokenLinks != nil {
				opts.OnBrokenLinks(broken)
			}
		}
		if cacheDir, cerr := ResolveExternalCacheDir(fetchOpts); cerr == nil {
			if _, werr := WriteExternalCache(cacheDir, opts.ID, fetchedTree.SubtreeSHA256, fetchedTree.Files, fetchedTree.ExecModes); werr != nil {
				return nil, werr
			}
		}
		opts.Upstreams[0].LastSyncedSHA256 = fetchedTree.SubtreeSHA256
		opts.Upstreams[0].LastSyncedVersion = fetchedTree.Version
		opts.Upstreams[0].LastSyncedFingerprint = fetchedTree.Fingerprint

		var result *storage.SkillEntry
		err = m.mutate(func(locked *Manager) error {
			entry, err := locked.addExternalLocked(opts, fetchedTree)
			result = entry
			return err
		})
		if err != nil {
			return nil, err
		}
		return result, nil
	}

	note, err := storage.ValidateSkillVersionNote(opts.Note)
	if err != nil {
		return nil, err
	}
	opts.Note = note

	if opts.Version != "" {
		ver, err := storage.ValidateSkillVersion(opts.Version)
		if err != nil {
			return nil, err
		}
		if len(opts.ID)+1+len(ver) > storage.MaxSkillStorageKeyLen {
			return nil, fmt.Errorf("skill version storage key %q exceeds %d bytes", storage.SkillVersionStorageKey(opts.ID, ver), storage.MaxSkillStorageKeyLen)
		}
		opts.Version = ver
	}

	if opts.InstallScope == storage.SkillScopeGlobal && opts.InstallPath != "" {
		return nil, fmt.Errorf("install_path cannot be set when install_scope is global")
	}

	// 先在锁外打包校验：失败不占锁，也不碰 vault。
	var (
		archive []byte
		fmVer   string
	)
	switch {
	case opts.SourceDir != "":
		archive, err = PackPath(opts.SourceDir)
		if err != nil {
			return nil, err
		}
		parsed, err := Validate(archive, opts.ID)
		if err != nil {
			return nil, err
		}
		fmVer = ParseVersion(parsed.SkillMD)
		if opts.Version == "" && fmVer != "" {
			normVer, err := storage.ValidateSkillVersion(fmVer)
			if err != nil {
				return nil, fmt.Errorf("SKILL.md frontmatter version: %w", err)
			}
			if len(opts.ID)+1+len(normVer) > storage.MaxSkillStorageKeyLen {
				return nil, fmt.Errorf("skill version storage key %q exceeds %d bytes", storage.SkillVersionStorageKey(opts.ID, normVer), storage.MaxSkillStorageKeyLen)
			}
			fmVer = normVer
		}
	case len(opts.Upstreams) > 0:
		fetchOpts := m.withDefaultFetchOptions(opts.Fetch)
		if len(opts.Upstreams) == 1 && opts.Upstreams[0].IsRoot() {
			fetched, err := FetchUpstreamSpec(context.Background(), opts.ID, opts.Upstreams[0], fetchOpts)
			if err != nil {
				if isArchiveLimitError(err) && storage.IsRemoteSkillUpstream(opts.Upstreams[0].Source) {
					return nil, fmt.Errorf("%w (hint: use --mode external to store this remote upstream as a pointer without bundling into the vault)", err)
				}
				return nil, err
			}
			archive = fetched.Archive
			fmVer = fetched.Version
			opts.Upstreams[0].LastSyncedSHA256 = fetched.SubtreeSHA256
			opts.Upstreams[0].LastSyncedVersion = fetched.Version
			opts.Upstreams[0].LastSyncedFingerprint = fetched.Fingerprint
		} else {
			stub := BuildStubRootSkillMD(opts.ID, opts.Description, opts.Upstreams)
			archive, err = PackSingleSkillMD(stub)
			if err != nil {
				return nil, err
			}
			for i := range opts.Upstreams {
				fetched, err := FetchUpstreamSpec(context.Background(), opts.ID, opts.Upstreams[i], fetchOpts)
				if err != nil {
					return nil, err
				}
				archive, err = ReplaceSubtree(archive, opts.Upstreams[i].Mount, fetched.Files, fetched.ExecModes)
				if err != nil {
					return nil, err
				}
				opts.Upstreams[i].LastSyncedSHA256 = fetched.SubtreeSHA256
				opts.Upstreams[i].LastSyncedVersion = fetched.Version
				opts.Upstreams[i].LastSyncedFingerprint = fetched.Fingerprint
			}
			if _, err := Validate(archive, opts.ID); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf("either --source or --upstream is required")
	}

	if broken, lerr := CheckArchiveRelativeLinks(archive); lerr == nil && len(broken) > 0 {
		if opts.StrictLinks {
			return nil, fmt.Errorf("%s", FormatBrokenLinks(opts.ID, broken))
		}
		if opts.OnBrokenLinks != nil {
			opts.OnBrokenLinks(broken)
		}
	}

	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		entry, err := locked.addLocked(opts, archive, fmVer)
		result = entry
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// parseSemver 解析标准三段语义化版本号（X.Y.Z 或 vX.Y.Z，不含 pre-release/build 后缀）。
func parseSemver(ver string) (prefix string, major, minor, patch int, ok bool) {
	s := ver
	if strings.HasPrefix(s, "v") {
		prefix = "v"
		s = s[1:]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return "", 0, 0, 0, false
	}
	for _, p := range parts {
		if p == "" {
			return "", 0, 0, 0, false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return "", 0, 0, 0, false
			}
		}
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return "", 0, 0, 0, false
	}
	return prefix, maj, min, pat, true
}

// nextAutoVersion 分配下一个不冲突的自动版本号：
//   - 若当前活跃版本（或最新历史版本）为标准三段 semver（X.Y.Z / vX.Y.Z），沿用前缀并递增 patch 位；
//   - 否则沿用 v1 -> v2 -> ... 序列。
func nextAutoVersion(existing []storage.SkillVersion, current string) string {
	used := make(map[string]bool, len(existing))
	maxN := 0
	for _, v := range existing {
		used[v.Version] = true
		if len(v.Version) >= 2 && v.Version[0] == 'v' {
			if n, err := strconv.Atoi(v.Version[1:]); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	base := current
	if base == "" && len(existing) > 0 {
		base = existing[len(existing)-1].Version
	}
	if prefix, maj, min, pat, ok := parseSemver(base); ok {
		maxPatch := pat
		for _, v := range existing {
			if p2, maj2, min2, pat2, ok2 := parseSemver(v.Version); ok2 && p2 == prefix && maj2 == maj && min2 == min && pat2 > maxPatch {
				maxPatch = pat2
			}
		}
		for p := maxPatch + 1; ; p++ {
			cand := fmt.Sprintf("%s%d.%d.%d", prefix, maj, min, p)
			if !used[cand] {
				return cand
			}
		}
	}
	for n := maxN + 1; ; n++ {
		cand := "v" + strconv.Itoa(n)
		if !used[cand] {
			return cand
		}
	}
}

func (m *Manager) addLocked(opts AddOptions, archive []byte, fmVer string) (*storage.SkillEntry, error) {
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	existing, exists := index.Skills[opts.ID]
	declaredVer := opts.Version
	if declaredVer == "" {
		declaredVer = fmVer
	}

	group := opts.Group
	if group == "" {
		group = storage.SkillDefaultGroup
		if exists {
			group = existing.NormalizedGroup()
		}
	}

	if exists && !opts.Force {
		if opts.Group != "" && opts.Group != existing.NormalizedGroup() {
			return nil, fmt.Errorf("skill %q already exists in group %q (ids are unique across groups); use --force to move or replace it", opts.ID, existing.NormalizedGroup())
		}
		if declaredVer == "" {
			return nil, fmt.Errorf("skill %q already exists in group %q (ids are unique across groups); use --force to replace it", opts.ID, existing.NormalizedGroup())
		}
		if _, dup := existing.FindVersion(declaredVer); dup {
			return nil, fmt.Errorf("version %q already exists for skill %q (use --force to replace it)", declaredVer, opts.ID)
		}
	}

	archiveHash := sha256Hex(archive)
	archiveSize := len(archive)

	var targetVer string
	switch {
	case !exists:
		targetVer = declaredVer
		if targetVer == "" {
			targetVer = "v1"
		}
	case declaredVer != "":
		targetVer = declaredVer
	default: // exists && declaredVer == "" && opts.Force
		if len(existing.Versions) > 0 {
			if curMeta, ok := existing.FindVersion(existing.CurrentVersion); ok && curMeta.SHA256 == archiveHash && opts.Note == "" {
				targetVer = existing.CurrentVersion
			} else {
				targetVer = nextAutoVersion(existing.Versions, existing.CurrentVersion)
			}
		} else {
			targetVer = "v1"
		}
	}

	desc := opts.Description
	defaultInstall := opts.DefaultInstall
	installScope := opts.InstallScope
	installPath := opts.InstallPath
	targets := opts.Targets
	extraInfo := opts.ExtraInfo
	upstreams := opts.Upstreams

	if exists {
		if !opts.DescriptionSet && opts.Description == "" {
			desc = existing.Description
		}
		if defaultInstall == nil {
			defaultInstall = existing.DefaultInstall
		}
		if installScope == "" {
			installScope = existing.InstallScope
		}
		if installPath == "" {
			installPath = existing.InstallPath
		}
		if len(targets) == 0 {
			targets = existing.Targets
		}
		if !opts.ExtraInfoSet && opts.ExtraInfo == "" {
			extraInfo = existing.ExtraInfo
		}
		if !opts.UpstreamsSet && len(opts.Upstreams) == 0 {
			upstreams = existing.EffectiveUpstreams()
		}
	}
	if installScope == storage.SkillScopeGlobal && installPath != "" {
		return nil, fmt.Errorf("install_path cannot be set when install_scope is global")
	}

	now := time.Now()
	versions := append([]storage.SkillVersion(nil), existing.Versions...)

	// 存量无版本 bundled skill 首次版本化升级时，自动把旧归档留存为快照，防止历史丢失。
	if exists && !existing.IsExternal() && len(existing.Versions) == 0 {
		oldArchive, loadErr := m.storage.LoadSkillWithKey(existing.NormalizedGroup(), opts.ID, key)
		if loadErr == nil {
			oldHash := sha256Hex(oldArchive)
			if oldHash != archiveHash {
				legacyVer := ""
				if oldParsed, vErr := Validate(oldArchive, opts.ID); vErr == nil {
					if parsedVer := ParseVersion(oldParsed.SkillMD); parsedVer != "" {
						if norm, nErr := storage.ValidateSkillVersion(parsedVer); nErr == nil && len(opts.ID)+1+len(norm) <= storage.MaxSkillStorageKeyLen {
							legacyVer = norm
						}
					}
				}
				if legacyVer == "" || legacyVer == targetVer {
					legacyVer = "v0"
					if legacyVer == targetVer {
						legacyVer = "v0-legacy"
					}
				}
				if err := m.storage.SaveSkillVersionWithKey(group, opts.ID, legacyVer, oldArchive, key); err != nil {
					return nil, err
				}
				legacyCreated := existing.UpdatedAt
				if legacyCreated.IsZero() {
					legacyCreated = now
				}
				versions = append(versions, storage.SkillVersion{
					Version:   legacyVer,
					SHA256:    oldHash,
					Size:      len(oldArchive),
					CreatedAt: legacyCreated,
				})
			}
		}
	}

	// 改组时把已有 bundled 版本快照一并迁入新组（先写新组，索引落盘后再清旧组）。
	if exists && !existing.IsExternal() && existing.NormalizedGroup() != group {
		for _, v := range existing.Versions {
			verArchive, err := m.storage.LoadSkillVersionWithKey(existing.NormalizedGroup(), opts.ID, v.Version, key)
			if err != nil {
				return nil, err
			}
			if err := m.storage.SaveSkillVersionWithKey(group, opts.ID, v.Version, verArchive, key); err != nil {
				return nil, err
			}
		}
	}

	if err := m.storage.SaveSkillVersionWithKey(group, opts.ID, targetVer, archive, key); err != nil {
		return nil, err
	}
	if err := m.storage.SaveSkillWithKey(group, opts.ID, archive, key); err != nil {
		return nil, err
	}

	replaced := false
	for i := range versions {
		if versions[i].Version == targetVer {
			versions[i].SHA256 = archiveHash
			versions[i].Size = archiveSize
			if opts.Note != "" {
				versions[i].Note = opts.Note
			}
			versions[i].CreatedAt = now
			replaced = true
			break
		}
	}
	if !replaced {
		versions = append(versions, storage.SkillVersion{
			Version:   targetVer,
			SHA256:    archiveHash,
			Size:      archiveSize,
			Note:      opts.Note,
			CreatedAt: now,
		})
	}

	keepLimit := DefaultKeepVersions
	if opts.KeepVersionsSet {
		keepLimit = opts.KeepVersions
	}
	var prunedVersions []storage.SkillVersion
	if keepLimit > 0 && len(versions) > keepLimit {
		versions, prunedVersions = trimSkillVersions(versions, targetVer, keepLimit)
	}

	entry := storage.SkillEntry{
		ID:             opts.ID,
		Group:          group,
		Description:    desc,
		DefaultInstall: defaultInstall,
		InstallScope:   installScope,
		InstallPath:    installPath,
		Targets:        targets,
		ExtraInfo:      extraInfo,
		Upstreams:      upstreams,
		CurrentVersion: targetVer,
		Versions:       versions,
		EncryptedFile:  storage.SkillEncryptedFile(group, opts.ID),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if exists {
		entry.CreatedAt = existing.CreatedAt
	}
	if entry.InstallPath != "" && index.EffectivePolicy(entry).InstallScope != storage.SkillScopeProject {
		return nil, fmt.Errorf("install_path %q requires install_scope=project (on the skill or its group %q)", entry.InstallPath, group)
	}

	for _, extraGrp := range opts.ExtraGroups {
		if extraGrp == group {
			continue
		}
		grp, err := ensureExistingGroupLocked(index, extraGrp)
		if err != nil {
			return nil, err
		}
		addMemberToGroup(&grp, opts.ID)
		index.Groups[extraGrp] = grp
	}
	if exists && existing.NormalizedGroup() != group {
		if grp, ok := index.Groups[group]; ok {
			removeMemberFromGroup(&grp, opts.ID)
			index.Groups[group] = grp
		}
	}

	index.Skills[opts.ID] = entry
	if err := m.storage.SaveSkillIndexWithKey(index, key); err != nil {
		return nil, fmt.Errorf("failed to save skill index: %w", err)
	}
	// 索引已更新后再删除被自动裁剪掉的旧版本密文（失败只留可被 doctor 看到的孤儿文件）。
	for _, pv := range prunedVersions {
		if err := m.storage.DeleteSkillVersion(group, opts.ID, pv.Version); err != nil {
			return nil, err
		}
	}
	// 索引已指向新位置后再清理旧分组里的密文；失败只留下可被 doctor 看到的孤儿文件。
	if exists && !existing.IsExternal() && existing.NormalizedGroup() != group {
		if err := m.storage.DeleteSkill(existing.NormalizedGroup(), opts.ID); err != nil {
			return nil, err
		}
		for _, v := range existing.Versions {
			if err := m.storage.DeleteSkillVersion(existing.NormalizedGroup(), opts.ID, v.Version); err != nil {
				return nil, err
			}
		}
	}
	return &entry, nil
}

func (m *Manager) addExternalLocked(opts AddOptions, tree *FetchedTree) (*storage.SkillEntry, error) {
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	existing, exists := index.Skills[opts.ID]
	group := opts.Group
	if group == "" {
		group = storage.SkillDefaultGroup
		if exists {
			group = existing.NormalizedGroup()
		}
	}
	if exists && !opts.Force {
		if opts.Group != "" && opts.Group != existing.NormalizedGroup() {
			return nil, fmt.Errorf("skill %q already exists in group %q (ids are unique across groups); use --force to move or replace it", opts.ID, existing.NormalizedGroup())
		}
		return nil, fmt.Errorf("skill %q already exists in group %q (ids are unique across groups); use --force to replace it", opts.ID, existing.NormalizedGroup())
	}

	desc := opts.Description
	defaultInstall := opts.DefaultInstall
	installScope := opts.InstallScope
	installPath := opts.InstallPath
	targets := opts.Targets
	extraInfo := opts.ExtraInfo
	if exists {
		if !opts.DescriptionSet && opts.Description == "" {
			desc = existing.Description
		}
		if defaultInstall == nil {
			defaultInstall = existing.DefaultInstall
		}
		if installScope == "" {
			installScope = existing.InstallScope
		}
		if installPath == "" {
			installPath = existing.InstallPath
		}
		if len(targets) == 0 {
			targets = existing.Targets
		}
		if !opts.ExtraInfoSet && opts.ExtraInfo == "" {
			extraInfo = existing.ExtraInfo
		}
	}
	if installScope == storage.SkillScopeGlobal && installPath != "" {
		return nil, fmt.Errorf("install_path cannot be set when install_scope is global")
	}

	now := time.Now()
	entry := storage.SkillEntry{
		ID:             opts.ID,
		Group:          group,
		Description:    desc,
		DefaultInstall: defaultInstall,
		InstallScope:   installScope,
		InstallPath:    installPath,
		Targets:        targets,
		ExtraInfo:      extraInfo,
		Upstreams:      opts.Upstreams,
		StorageMode:    storage.SkillStorageExternal,
		ExternalFiles:  tree.FileCount,
		ExternalSize:   tree.TotalBytes,
		EncryptedFile:  "",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if exists {
		entry.CreatedAt = existing.CreatedAt
	}
	if entry.InstallPath != "" && index.EffectivePolicy(entry).InstallScope != storage.SkillScopeProject {
		return nil, fmt.Errorf("install_path %q requires install_scope=project (on the skill or its group %q)", entry.InstallPath, group)
	}

	for _, extraGrp := range opts.ExtraGroups {
		if extraGrp == group {
			continue
		}
		grp, err := ensureExistingGroupLocked(index, extraGrp)
		if err != nil {
			return nil, err
		}
		addMemberToGroup(&grp, opts.ID)
		index.Groups[extraGrp] = grp
	}
	if exists && existing.NormalizedGroup() != group {
		if grp, ok := index.Groups[group]; ok {
			removeMemberFromGroup(&grp, opts.ID)
			index.Groups[group] = grp
		}
	}

	index.Skills[opts.ID] = entry
	if err := m.storage.SaveSkillIndexWithKey(index, key); err != nil {
		return nil, fmt.Errorf("failed to save skill index: %w", err)
	}
	// 若 --force 将存量 bundled 替换为 external，索引落盘后删除所有旧密文（sync 自动生成 tombstone 清理远端）。
	if exists && !existing.IsExternal() {
		if err := m.storage.DeleteSkill(existing.NormalizedGroup(), opts.ID); err != nil {
			return nil, err
		}
		for _, v := range existing.Versions {
			if err := m.storage.DeleteSkillVersion(existing.NormalizedGroup(), opts.ID, v.Version); err != nil {
				return nil, err
			}
		}
	}
	return &entry, nil
}

// Edit 就地修改 skill 的索引元数据（不动归档正文；改组时原子迁移密文）。
func (m *Manager) Edit(opts EditOptions) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(opts.ID); err != nil {
		return nil, err
	}
	var newGroup string
	if opts.Group != nil {
		g, err := storage.ValidateSkillGroup(*opts.Group)
		if err != nil {
			return nil, err
		}
		newGroup = g
	}
	addGroups, err := normalizeSkillGroupList(opts.AddGroups)
	if err != nil {
		return nil, err
	}
	removeGroups, err := normalizeSkillGroupList(opts.RemoveGroups)
	if err != nil {
		return nil, err
	}
	if len(addGroups) > 0 && len(removeGroups) > 0 {
		addSet := make(map[string]bool, len(addGroups))
		for _, g := range addGroups {
			addSet[g] = true
		}
		for _, g := range removeGroups {
			if addSet[g] {
				return nil, fmt.Errorf("group %q cannot be in both --add-group and --remove-group", g)
			}
		}
	}
	var newDesc string
	if opts.Description != nil {
		d, err := storage.ValidateDescription(*opts.Description, true)
		if err != nil {
			return nil, err
		}
		newDesc = d
	}
	var newScope string
	if opts.InstallScopeSet {
		s, err := storage.ValidateSkillInstallScope(opts.InstallScope)
		if err != nil {
			return nil, err
		}
		newScope = s
	}
	var newPath string
	if opts.InstallPathSet {
		p, err := storage.ValidateSkillInstallPath(opts.InstallPath)
		if err != nil {
			return nil, err
		}
		newPath = p
	}
	var newTargets []string
	if opts.TargetsSet {
		t, err := storage.ValidateSkillTargets(opts.Targets)
		if err != nil {
			return nil, err
		}
		newTargets = t
	}
	var newExtra string
	if opts.ExtraInfoSet {
		ex, err := storage.ValidateSkillExtraInfo(opts.ExtraInfo)
		if err != nil {
			return nil, err
		}
		newExtra = ex
	}
	var newUpstream string
	var newUpstreamMount string
	if opts.UpstreamSet {
		up, err := ValidateUpstreamAccess(opts.Upstream)
		if err != nil {
			return nil, err
		}
		newUpstream = up
		if strings.TrimSpace(opts.UpstreamMount) != "" {
			m, err := storage.ValidateSkillUpstreamMount(opts.UpstreamMount)
			if err != nil {
				return nil, err
			}
			newUpstreamMount = m
		}
	}
	var newUpstreamAuth string
	if opts.UpstreamAuthSet {
		a, err := storage.ValidateSkillUpstreamAuth(opts.UpstreamAuth)
		if err != nil {
			return nil, err
		}
		newUpstreamAuth = a
	}
	var newUpstreamAuthHeader string
	if opts.UpstreamAuthHeaderSet {
		h, err := storage.ValidateSkillUpstreamAuthHeader(opts.UpstreamAuthHeader)
		if err != nil {
			return nil, err
		}
		newUpstreamAuthHeader = h
	}
	var newStorageMode string
	if opts.StorageModeSet {
		sm, err := storage.ValidateSkillStorageMode(opts.StorageMode)
		if err != nil {
			return nil, err
		}
		newStorageMode = sm
	}

	// 涉及模式转换或修改 external 上游 source 时，在持锁前先准备所需内容（网络拉取或零网络快路径），避免持锁跨网。
	var (
		preparedExternalTree *FetchedTree
		preparedBundledArc   []byte
		preparedBundledVer   string
	)
	if opts.StorageModeSet || opts.UpstreamSet || opts.UpstreamAuthSet || opts.UpstreamAuthHeaderSet {
		preEntry, preErr := m.Get(opts.ID)
		if preErr != nil {
			return nil, preErr
		}
		targetIsExternal := preEntry.IsExternal()
		if opts.StorageModeSet {
			targetIsExternal = newStorageMode == storage.SkillStorageExternal
		}
		fetchOpts := m.withDefaultFetchOptions(opts.Fetch)

		if targetIsExternal {
			// 计算转换/编辑后的唯一候选上游。
			if opts.UpstreamSet && newUpstream == "" {
				return nil, fmt.Errorf("external skill %q cannot clear its upstream (switch to --mode bundled first or remove the skill)", opts.ID)
			}
			curUps := preEntry.EffectiveUpstreams()
			var cand storage.SkillUpstream
			switch len(curUps) {
			case 0:
				if !opts.UpstreamSet || newUpstream == "" {
					return nil, fmt.Errorf("external skill %q requires a remote root upstream (pass --upstream <url>)", opts.ID)
				}
				mnt := newUpstreamMount
				if mnt == "" {
					mnt = storage.SkillUpstreamRootMount
				}
				cand = storage.SkillUpstream{
					Name:       opts.ID,
					Source:     newUpstream,
					Mount:      mnt,
					Auth:       newUpstreamAuth,
					AuthHeader: newUpstreamAuthHeader,
				}
			case 1:
				cand = curUps[0]
				if opts.UpstreamSet {
					if cand.Source != newUpstream {
						cand.Source = newUpstream
						cand.LastSyncedSHA256 = ""
						cand.LastSyncedVersion = ""
						cand.LastSyncedFingerprint = ""
					}
					if newUpstreamMount != "" {
						cand.Mount = newUpstreamMount
					}
				}
				if opts.UpstreamAuthSet {
					cand.Auth = newUpstreamAuth
					if cand.Auth == "" && !opts.UpstreamAuthHeaderSet {
						cand.AuthHeader = ""
					}
				}
				if opts.UpstreamAuthHeaderSet {
					cand.AuthHeader = newUpstreamAuthHeader
				}
			default:
				return nil, fmt.Errorf("external skill %q supports only a single root upstream (currently has %d)", opts.ID, len(curUps))
			}
			if err := validateExternalEntryUpstream(opts.ID, cand); err != nil {
				return nil, err
			}

			needFetch := false
			if !preEntry.IsExternal() {
				// bundled -> external：优先尝试零网络快路径（复用已同步且无本地修改的 .enc）。
				_, archiveBytes, _, aerr := m.ArchiveVersion(opts.ID, "")
				if aerr != nil {
					return nil, aerr
				}
				_, curFiles, curExec, rerr := ReadArchiveFilesWithModes(archiveBytes)
				if rerr != nil {
					return nil, fmt.Errorf("read current archive: %w", rerr)
				}
				curHash := SubtreeHash(curFiles, curExec)
				if cand.LastSyncedSHA256 != "" && curHash != cand.LastSyncedSHA256 && !opts.Force {
					return nil, fmt.Errorf("skill %q has local modifications compared to last synced upstream (%s != %s); push upstream first or re-run with --force to discard local edits and pin upstream",
						opts.ID, curHash[:12], cand.LastSyncedSHA256[:12])
				}
				hasPin := cand.LastSyncedSHA256 != "" && curHash == cand.LastSyncedSHA256
				if hasPin && ClassifyUpstream(cand.Source) == UpstreamKindGitHub && !validGitHubSHARE.MatchString(cand.LastSyncedFingerprint) {
					hasPin = false
				}
				if hasPin && !opts.Force {
					fc, tb, _, verr := ValidateFetchedTree(opts.ID, curFiles, curExec, true)
					if verr != nil {
						return nil, verr
					}
					if cacheDir, cerr := ResolveExternalCacheDir(fetchOpts); cerr == nil {
						if _, werr := WriteExternalCache(cacheDir, opts.ID, curHash, curFiles, curExec); werr != nil {
							return nil, werr
						}
					}
					preparedExternalTree = &FetchedTree{
						Files:         curFiles,
						ExecModes:     curExec,
						SubtreeSHA256: curHash,
						Version:       cand.LastSyncedVersion,
						Fingerprint:   cand.LastSyncedFingerprint,
						FileCount:     fc,
						TotalBytes:    tb,
					}
				} else {
					needFetch = true
				}
			} else if opts.UpstreamSet && cand.Source != curUps[0].Source {
				// external 修改 source：必须拉取新源并重新锁定指纹/SHA。
				needFetch = true
			}
			if needFetch {
				tree, ferr := FetchExternalTree(context.Background(), opts.ID, cand, fetchOpts)
				if ferr != nil {
					return nil, ferr
				}
				if cacheDir, cerr := ResolveExternalCacheDir(fetchOpts); cerr == nil {
					if _, werr := WriteExternalCache(cacheDir, opts.ID, tree.SubtreeSHA256, tree.Files, tree.ExecModes); werr != nil {
						return nil, werr
					}
				}
				preparedExternalTree = tree
			}
		} else if preEntry.IsExternal() && opts.StorageModeSet {
			// external -> bundled：从缓存或锁定上游物化目录，经 bundled 1 MiB/8 MiB/ustar 校验打包。
			_, dir, cerr := m.EnsureExternalCached(context.Background(), opts.ID, fetchOpts)
			if cerr != nil {
				return nil, cerr
			}
			files, execModes, _, _, rerr := ReadDirTree(dir, BundledFetchLimits)
			if rerr != nil {
				return nil, fmt.Errorf("convert external skill %q to bundled: %w", opts.ID, rerr)
			}
			arc, perr := PackFiles(files, execModes)
			if perr != nil {
				return nil, fmt.Errorf("pack skill %q for bundled mode: %w", opts.ID, perr)
			}
			parsed, verr := Validate(arc, opts.ID)
			if verr != nil {
				return nil, verr
			}
			preparedBundledArc = arc
			if v := ParseVersion(parsed.SkillMD); v != "" {
				if nv, nvErr := storage.ValidateSkillVersion(v); nvErr == nil && len(opts.ID)+1+len(nv) <= storage.MaxSkillStorageKeyLen {
					preparedBundledVer = nv
				}
			}
			if preparedBundledVer == "" {
				if up, ok := preEntry.ExternalUpstream(); ok && up.LastSyncedVersion != "" {
					if nv, nvErr := storage.ValidateSkillVersion(up.LastSyncedVersion); nvErr == nil && len(opts.ID)+1+len(nv) <= storage.MaxSkillStorageKeyLen {
						preparedBundledVer = nv
					}
				}
			}
			if preparedBundledVer == "" {
				preparedBundledVer = "v1"
			}
		}
	}

	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		existing, ok := index.Skills[opts.ID]
		if !ok {
			return fmt.Errorf("skill %q not found", opts.ID)
		}
		updated := existing
		oldGroup := existing.NormalizedGroup()
		targetGroup := oldGroup
		wasExternal := existing.IsExternal()
		targetExternal := wasExternal
		if opts.StorageModeSet {
			targetExternal = newStorageMode == storage.SkillStorageExternal
		}

		if opts.Group != nil {
			targetGroup = newGroup
			updated.Group = targetGroup
			if !targetExternal {
				updated.EncryptedFile = storage.SkillEncryptedFile(targetGroup, opts.ID)
			}
		}
		if opts.Description != nil {
			updated.Description = newDesc
		}
		if opts.DefaultInstallSet {
			updated.DefaultInstall = opts.DefaultInstall
		}
		if opts.InstallScopeSet {
			updated.InstallScope = newScope
			if newScope == storage.SkillScopeGlobal && !opts.InstallPathSet {
				updated.InstallPath = ""
			}
		}
		if opts.InstallPathSet {
			updated.InstallPath = newPath
		}
		if opts.TargetsSet {
			updated.Targets = newTargets
		}
		if opts.ExtraInfoSet {
			updated.ExtraInfo = newExtra
		}
		if opts.UpstreamSet || opts.UpstreamAuthSet || opts.UpstreamAuthHeaderSet {
			updated.Upstream = ""
			if opts.UpstreamSet && newUpstream == "" {
				if targetExternal {
					return fmt.Errorf("external skill %q cannot clear its upstream (switch to --mode bundled first)", opts.ID)
				}
				updated.Upstreams = nil
			} else {
				curUps := existing.EffectiveUpstreams()
				switch len(curUps) {
				case 0:
					if !opts.UpstreamSet || newUpstream == "" {
						return fmt.Errorf("skill %q has no upstream configured; pass --upstream <source> or use 'senv skill upstream add'", opts.ID)
					}
					mnt := newUpstreamMount
					if mnt == "" {
						if targetExternal {
							mnt = storage.SkillUpstreamRootMount
						} else {
							mnt = storage.DefaultSkillUpstreamMount(opts.ID)
						}
					}
					u := storage.SkillUpstream{
						Name:       opts.ID,
						Source:     newUpstream,
						Mount:      mnt,
						Auth:       newUpstreamAuth,
						AuthHeader: newUpstreamAuthHeader,
					}
					validated, err := storage.ValidateSkillUpstreams([]storage.SkillUpstream{u})
					if err != nil {
						return err
					}
					updated.Upstreams = validated
				case 1:
					u := curUps[0]
					if opts.UpstreamSet {
						if u.Source != newUpstream {
							u.Source = newUpstream
							u.LastSyncedFingerprint = ""
						}
						if newUpstreamMount != "" && newUpstreamMount != u.Mount {
							if targetExternal && newUpstreamMount != storage.SkillUpstreamRootMount {
								return fmt.Errorf("external skill %q requires root mount %q", opts.ID, storage.SkillUpstreamRootMount)
							}
							u.Mount = newUpstreamMount
							u.LastSyncedSHA256 = ""
							u.LastSyncedVersion = ""
							u.LastSyncedFingerprint = ""
						}
					}
					if opts.UpstreamAuthSet {
						u.Auth = newUpstreamAuth
						if u.Auth == "" && !opts.UpstreamAuthHeaderSet {
							u.AuthHeader = ""
						}
					}
					if opts.UpstreamAuthHeaderSet {
						u.AuthHeader = newUpstreamAuthHeader
					}
					validated, err := storage.ValidateSkillUpstreams([]storage.SkillUpstream{u})
					if err != nil {
						return err
					}
					updated.Upstreams = validated
				default:
					return fmt.Errorf("skill %q has %d upstreams; use 'senv skill upstream' to add/edit/remove them (or pass --upstream clear to remove all)", opts.ID, len(curUps))
				}
			}
		}

		// 应用 external 锁定元数据或模式转换。
		if targetExternal {
			if len(updated.Upstreams) != 1 {
				return fmt.Errorf("external skill %q requires exactly one remote root upstream", opts.ID)
			}
			if err := validateExternalEntryUpstream(opts.ID, updated.Upstreams[0]); err != nil {
				return err
			}
			if preparedExternalTree != nil {
				updated.Upstreams[0].LastSyncedSHA256 = preparedExternalTree.SubtreeSHA256
				updated.Upstreams[0].LastSyncedVersion = preparedExternalTree.Version
				updated.Upstreams[0].LastSyncedFingerprint = preparedExternalTree.Fingerprint
				updated.ExternalFiles = preparedExternalTree.FileCount
				updated.ExternalSize = preparedExternalTree.TotalBytes
			}
			updated.StorageMode = storage.SkillStorageExternal
			updated.EncryptedFile = ""
			updated.CurrentVersion = ""
			updated.Versions = nil
		} else if wasExternal && opts.StorageModeSet {
			if len(preparedBundledArc) == 0 {
				return fmt.Errorf("missing packed archive for bundled conversion of %q", opts.ID)
			}
			now := time.Now()
			if err := locked.storage.SaveSkillVersionWithKey(targetGroup, opts.ID, preparedBundledVer, preparedBundledArc, key); err != nil {
				return err
			}
			if err := locked.storage.SaveSkillWithKey(targetGroup, opts.ID, preparedBundledArc, key); err != nil {
				return err
			}
			updated.StorageMode = ""
			updated.ExternalFiles = 0
			updated.ExternalSize = 0
			updated.EncryptedFile = storage.SkillEncryptedFile(targetGroup, opts.ID)
			updated.CurrentVersion = preparedBundledVer
			updated.Versions = []storage.SkillVersion{{
				Version:   preparedBundledVer,
				SHA256:    sha256Hex(preparedBundledArc),
				Size:      len(preparedBundledArc),
				Note:      "converted from external pointer mode",
				CreatedAt: now,
			}}
		}

		if updated.InstallScope == storage.SkillScopeGlobal && updated.InstallPath != "" {
			return fmt.Errorf("install_path cannot be set when install_scope is global")
		}
		if updated.InstallPath != "" && index.EffectivePolicy(updated).InstallScope != storage.SkillScopeProject {
			return fmt.Errorf("install_path %q requires install_scope=project (on the skill or its group %q)", updated.InstallPath, targetGroup)
		}

		if targetGroup != oldGroup {
			if grp, ok := index.Groups[targetGroup]; ok {
				removeMemberFromGroup(&grp, opts.ID)
				index.Groups[targetGroup] = grp
			}
		}
		for _, g := range removeGroups {
			if !index.HasGroup(g) {
				return fmt.Errorf("skill group %q not found", g)
			}
			if g == targetGroup {
				return fmt.Errorf("cannot remove skill %q from its primary group %q (use --group to change primary group)", opts.ID, targetGroup)
			}
			if grp, ok := index.Groups[g]; ok {
				removeMemberFromGroup(&grp, opts.ID)
				index.Groups[g] = grp
			}
		}
		for _, g := range addGroups {
			if g == targetGroup {
				continue
			}
			grp, err := ensureExistingGroupLocked(index, g)
			if err != nil {
				return err
			}
			addMemberToGroup(&grp, opts.ID)
			index.Groups[g] = grp
		}

		if !wasExternal && !targetExternal && targetGroup != oldGroup {
			archive, err := locked.storage.LoadSkillWithKey(oldGroup, opts.ID, key)
			if err != nil {
				return err
			}
			if err := locked.storage.SaveSkillWithKey(targetGroup, opts.ID, archive, key); err != nil {
				return err
			}
			for _, v := range existing.Versions {
				verArchive, err := locked.storage.LoadSkillVersionWithKey(oldGroup, opts.ID, v.Version, key)
				if err != nil {
					return err
				}
				if err := locked.storage.SaveSkillVersionWithKey(targetGroup, opts.ID, v.Version, verArchive, key); err != nil {
					return err
				}
			}
		}
		updated.UpdatedAt = time.Now()
		index.Skills[opts.ID] = updated
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		// 索引落盘后删除不再需要的旧 .enc（改组或 bundled -> external）。
		if !wasExternal && (targetExternal || targetGroup != oldGroup) {
			if err := locked.storage.DeleteSkill(oldGroup, opts.ID); err != nil {
				return err
			}
			for _, v := range existing.Versions {
				if err := locked.storage.DeleteSkillVersion(oldGroup, opts.ID, v.Version); err != nil {
					return err
				}
			}
		}
		result = &updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ListUpstreams 返回指定 skill 已绑定的规范上游列表。
func (m *Manager) ListUpstreams(id string) ([]storage.SkillUpstream, error) {
	entry, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	return entry.EffectiveUpstreams(), nil
}

// AddUpstream 为指定 skill 新增一条 (name, source, mount) 上游绑定（不动归档正文）。
func (m *Manager) AddUpstream(id string, spec storage.SkillUpstream) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	normSpec, err := storage.NormalizeSkillUpstream(spec)
	if err != nil {
		return nil, err
	}
	normSrc, err := ValidateUpstreamAccess(normSpec.Source)
	if err != nil {
		return nil, err
	}
	normSpec.Source = normSrc

	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		existing, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		if existing.IsExternal() {
			return fmt.Errorf("external skill %q supports only a single root upstream (switch to --mode bundled to bind multiple upstreams)", id)
		}
		next := append(existing.EffectiveUpstreams(), normSpec)
		validated, err := storage.ValidateSkillUpstreams(next)
		if err != nil {
			return err
		}
		updated := existing
		updated.Upstream = ""
		updated.Upstreams = validated
		updated.UpdatedAt = time.Now()
		index.Skills[id] = updated
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		result = &updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// EditUpstream 修改指定 skill 中名为 name 的上游的 source 和/或 mount（保留向后兼容签名）。
func (m *Manager) EditUpstream(id, name string, source *string, mount *string) (*storage.SkillEntry, error) {
	return m.EditUpstreamWithOptions(id, name, EditUpstreamOptions{
		Source: source,
		Mount:  mount,
	})
}

// EditUpstreamWithOptions 修改指定 skill 中名为 name 的上游的 source / mount / auth / auth_header；
// 若 source 变更则清除 LastSyncedFingerprint，若 mount 变更则清除全部同步水位以便按新子树对账。
func (m *Manager) EditUpstreamWithOptions(id, name string, opts EditUpstreamOptions) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	normName, err := storage.ValidateSkillUpstreamName(name)
	if err != nil {
		return nil, err
	}
	if opts.Source == nil && opts.Mount == nil && opts.Auth == nil && opts.AuthHeader == nil {
		return nil, fmt.Errorf("at least one of --source, --mount, --auth, or --auth-header is required")
	}
	var newSrc string
	if opts.Source != nil {
		s, err := ValidateUpstreamAccess(*opts.Source)
		if err != nil {
			return nil, err
		}
		if s == "" {
			return nil, fmt.Errorf("upstream source cannot be empty (use 'senv skill upstream remove' to unbind)")
		}
		newSrc = s
	}
	var newMount string
	if opts.Mount != nil {
		mt, err := storage.ValidateSkillUpstreamMount(*opts.Mount)
		if err != nil {
			return nil, err
		}
		newMount = mt
	}
	var newAuth string
	if opts.Auth != nil {
		a, err := storage.ValidateSkillUpstreamAuth(*opts.Auth)
		if err != nil {
			return nil, err
		}
		newAuth = a
	}
	var newAuthHeader string
	if opts.AuthHeader != nil {
		h, err := storage.ValidateSkillUpstreamAuthHeader(*opts.AuthHeader)
		if err != nil {
			return nil, err
		}
		newAuthHeader = h
	}

	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		existing, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		if existing.IsExternal() {
			return fmt.Errorf("external skill %q cannot remove its upstream (switch to --mode bundled first or remove the skill)", id)
		}
		ups := existing.EffectiveUpstreams()
		found := -1
		for i, u := range ups {
			if u.Name == normName {
				found = i
				break
			}
		}
		if found < 0 {
			return fmt.Errorf("upstream %q not found on skill %q", normName, id)
		}
		if opts.Source != nil && ups[found].Source != newSrc {
			if existing.IsExternal() {
				return fmt.Errorf("external skill %q upstream source must be changed via 'senv skill edit %s --upstream <url>' so the new pin is verified", id, id)
			}
			ups[found].Source = newSrc
			ups[found].LastSyncedFingerprint = ""
		}
		if opts.Mount != nil && ups[found].Mount != newMount {
			if existing.IsExternal() && newMount != storage.SkillUpstreamRootMount {
				return fmt.Errorf("external skill %q requires root mount %q", id, storage.SkillUpstreamRootMount)
			}
			ups[found].Mount = newMount
			ups[found].LastSyncedSHA256 = ""
			ups[found].LastSyncedVersion = ""
			ups[found].LastSyncedFingerprint = ""
		}
		if opts.Auth != nil {
			ups[found].Auth = newAuth
			if newAuth == "" && opts.AuthHeader == nil {
				ups[found].AuthHeader = ""
			}
		}
		if opts.AuthHeader != nil {
			ups[found].AuthHeader = newAuthHeader
		}
		validated, err := storage.ValidateSkillUpstreams(ups)
		if err != nil {
			return err
		}
		updated := existing
		updated.Upstream = ""
		updated.Upstreams = validated
		updated.UpdatedAt = time.Now()
		index.Skills[id] = updated
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		result = &updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RemoveUpstream 解绑指定 skill 中名为 name 的上游（不动归档中已有文件）。
func (m *Manager) RemoveUpstream(id, name string) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	normName, err := storage.ValidateSkillUpstreamName(name)
	if err != nil {
		return nil, err
	}

	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		existing, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		if existing.IsExternal() {
			return fmt.Errorf("external skill %q cannot remove its upstream (switch to --mode bundled first or remove the skill)", id)
		}
		ups := existing.EffectiveUpstreams()
		var kept []storage.SkillUpstream
		removed := false
		for _, u := range ups {
			if u.Name == normName {
				removed = true
				continue
			}
			kept = append(kept, u)
		}
		if !removed {
			return fmt.Errorf("upstream %q not found on skill %q", normName, id)
		}
		updated := existing
		updated.Upstream = ""
		updated.Upstreams = kept
		updated.UpdatedAt = time.Now()
		index.Skills[id] = updated
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		result = &updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ListGroups 返回所有已知分组（显式登记的分组 + 被条目引用的分组）。
func (m *Manager) ListGroups() ([]GroupSummary, error) {
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	primaryCounts := map[string]int{}
	names := map[string]bool{}
	for name := range index.Groups {
		names[name] = true
	}
	for _, entry := range index.Skills {
		g := entry.NormalizedGroup()
		primaryCounts[g]++
		names[g] = true
	}
	out := make([]GroupSummary, 0, len(names))
	for name := range names {
		grp, explicit := index.Groups[name]
		if !explicit {
			grp = storage.SkillGroup{Name: name}
		}
		primaryCount := primaryCounts[name]
		extraCount := len(index.GroupExtraMemberIDs(name))
		out = append(out, GroupSummary{
			Group:        grp,
			Count:        primaryCount + extraCount,
			PrimaryCount: primaryCount,
			ExtraCount:   extraCount,
			Explicit:     explicit,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group.Name == storage.SkillDefaultGroup {
			return true
		}
		if out[j].Group.Name == storage.SkillDefaultGroup {
			return false
		}
		return out[i].Group.Name < out[j].Group.Name
	})
	return out, nil
}

// GetGroup 返回单个分组的详情（元信息、主归属成员与额外成员）。
func (m *Manager) GetGroup(name string) (*GroupDetail, error) {
	norm, err := storage.ValidateSkillGroup(name)
	if err != nil {
		return nil, err
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	if !index.HasGroup(norm) {
		return nil, fmt.Errorf("skill group %q not found", norm)
	}
	grp, explicit := index.Groups[norm]
	if !explicit {
		grp = storage.SkillGroup{Name: norm}
	}
	memberIDs := index.GroupMemberIDs(norm)
	members := make([]GroupMember, 0, len(memberIDs))
	primaryCount, extraCount := 0, 0
	for _, id := range memberIDs {
		entry, ok := index.Skills[id]
		if !ok {
			continue
		}
		primary := entry.NormalizedGroup() == norm
		if primary {
			primaryCount++
		} else {
			extraCount++
		}
		members = append(members, GroupMember{
			Entry:   entry,
			Policy:  index.EffectivePolicy(entry),
			Primary: primary,
		})
	}
	return &GroupDetail{
		Group:        grp,
		Explicit:     explicit,
		PrimaryCount: primaryCount,
		ExtraCount:   extraCount,
		Members:      members,
	}, nil
}

// AddGroup 显式登记一个 skill 分组及其默认安装策略。
// 已被存量条目隐式引用但尚未登记元数据的分组也允许通过 AddGroup 补登。
func (m *Manager) AddGroup(opts GroupOptions) (*storage.SkillGroup, error) {
	name, err := storage.ValidateSkillGroup(opts.Name)
	if err != nil {
		return nil, err
	}
	desc, err := storage.ValidateDescription(opts.Description, true)
	if err != nil {
		return nil, err
	}
	scope, err := storage.ValidateSkillInstallScope(opts.InstallScope)
	if err != nil {
		return nil, err
	}
	installPath, err := storage.ValidateSkillInstallPath(opts.InstallPath)
	if err != nil {
		return nil, err
	}
	if scope == storage.SkillScopeGlobal && installPath != "" {
		return nil, fmt.Errorf("install_path cannot be set when install_scope is global")
	}
	if installPath != "" && scope == "" {
		return nil, fmt.Errorf("install_path %q requires install_scope=project", installPath)
	}
	targets, err := storage.ValidateSkillTargets(opts.Targets)
	if err != nil {
		return nil, err
	}
	skillIDs, err := normalizeSkillIDList(opts.Skills)
	if err != nil {
		return nil, err
	}

	var result *storage.SkillGroup
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		if _, exists := index.Groups[name]; exists {
			return fmt.Errorf("skill group %q already exists (use 'senv skill group edit' to update it)", name)
		}
		var extraSkills []string
		for _, id := range skillIDs {
			entry, ok := index.Skills[id]
			if !ok {
				return fmt.Errorf("skill %q not found", id)
			}
			if entry.NormalizedGroup() != name {
				extraSkills = append(extraSkills, id)
			}
		}
		sort.Strings(extraSkills)
		grp := storage.SkillGroup{
			Name:           name,
			Description:    desc,
			DefaultInstall: opts.DefaultInstall,
			InstallScope:   scope,
			InstallPath:    installPath,
			Targets:        targets,
			Skills:         extraSkills,
		}
		index.Groups[name] = grp
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		saved := index.Groups[name]
		result = &saved
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// EditGroup 修改分组元数据与组级默认安装策略。
func (m *Manager) EditGroup(opts GroupEditOptions) (*storage.SkillGroup, error) {
	name, err := storage.ValidateSkillGroup(opts.Name)
	if err != nil {
		return nil, err
	}
	var newDesc string
	if opts.Description != nil {
		d, err := storage.ValidateDescription(*opts.Description, true)
		if err != nil {
			return nil, err
		}
		newDesc = d
	}
	var newScope string
	if opts.InstallScopeSet {
		s, err := storage.ValidateSkillInstallScope(opts.InstallScope)
		if err != nil {
			return nil, err
		}
		newScope = s
	}
	var newPath string
	if opts.InstallPathSet {
		p, err := storage.ValidateSkillInstallPath(opts.InstallPath)
		if err != nil {
			return nil, err
		}
		newPath = p
	}
	var newTargets []string
	if opts.TargetsSet {
		t, err := storage.ValidateSkillTargets(opts.Targets)
		if err != nil {
			return nil, err
		}
		newTargets = t
	}

	var result *storage.SkillGroup
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		grp, exists := index.Groups[name]
		if !exists {
			// 若组被存量条目引用或是 default 组，允许直接 edit 补登。
			referenced := name == storage.SkillDefaultGroup
			for _, e := range index.Skills {
				if e.NormalizedGroup() == name {
					referenced = true
					break
				}
			}
			if !referenced {
				return fmt.Errorf("skill group %q not found", name)
			}
			grp = storage.SkillGroup{Name: name}
		}
		if opts.Description != nil {
			grp.Description = newDesc
		}
		if opts.DefaultInstallSet {
			grp.DefaultInstall = opts.DefaultInstall
		}
		if opts.InstallScopeSet {
			grp.InstallScope = newScope
			if newScope == storage.SkillScopeGlobal && !opts.InstallPathSet {
				grp.InstallPath = ""
			}
		}
		if opts.InstallPathSet {
			grp.InstallPath = newPath
		}
		if opts.TargetsSet {
			grp.Targets = newTargets
		}
		if grp.InstallScope == storage.SkillScopeGlobal && grp.InstallPath != "" {
			return fmt.Errorf("install_path cannot be set when install_scope is global")
		}
		if grp.InstallPath != "" && grp.InstallScope != storage.SkillScopeProject {
			return fmt.Errorf("install_path %q requires install_scope=project", grp.InstallPath)
		}
		index.Groups[name] = grp
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		result = &grp
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// DeleteGroup 删除空的 skill 分组（default 组及含主/额外成员的组均不可直接删除）。
func (m *Manager) DeleteGroup(name string) error {
	return m.DeleteGroupWithOptions(name, false)
}

// DeleteGroupWithOptions 删除 skill 分组；仅含额外成员引用的自定义组在 force=true 时允许删除（保留所有 skill 本体）。
func (m *Manager) DeleteGroupWithOptions(name string, force bool) error {
	norm, err := storage.ValidateSkillGroup(name)
	if err != nil {
		return err
	}
	if norm == storage.SkillDefaultGroup {
		return fmt.Errorf("cannot delete built-in group %q", storage.SkillDefaultGroup)
	}
	return m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		for _, e := range index.Skills {
			if e.NormalizedGroup() == norm {
				return fmt.Errorf("skill group %q is not empty (contains primary skill %q)", norm, e.ID)
			}
		}
		if _, exists := index.Groups[norm]; !exists {
			return fmt.Errorf("skill group %q not found", norm)
		}
		if extra := index.GroupExtraMemberIDs(norm); len(extra) > 0 && !force {
			return fmt.Errorf("skill group %q has %d extra skill member(s); pass --force to delete the group without removing skills", norm, len(extra))
		}
		delete(index.Groups, norm)
		return locked.storage.SaveSkillIndexWithKey(index, key)
	})
}

// AddGroupMembers 为分组新增额外 skill 成员（目标组须已存在；主归属已为该组的条目自动跳过）。
func (m *Manager) AddGroupMembers(group string, ids []string) (*storage.SkillGroup, error) {
	normGroup, err := storage.ValidateSkillGroup(group)
	if err != nil {
		return nil, err
	}
	cleanIDs, err := normalizeSkillIDList(ids)
	if err != nil {
		return nil, err
	}
	if len(cleanIDs) == 0 {
		return nil, fmt.Errorf("at least one skill id is required")
	}
	var result *storage.SkillGroup
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		grp, err := ensureExistingGroupLocked(index, normGroup)
		if err != nil {
			return err
		}
		for _, id := range cleanIDs {
			entry, ok := index.Skills[id]
			if !ok {
				return fmt.Errorf("skill %q not found", id)
			}
			if entry.NormalizedGroup() == normGroup {
				continue
			}
			addMemberToGroup(&grp, id)
		}
		index.Groups[normGroup] = grp
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		saved := index.Groups[normGroup]
		result = &saved
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RemoveGroupMembers 从分组移除额外 skill 成员；遇到主归属为该组的条目时报错提示改用 skill edit --group。
func (m *Manager) RemoveGroupMembers(group string, ids []string) (*storage.SkillGroup, error) {
	normGroup, err := storage.ValidateSkillGroup(group)
	if err != nil {
		return nil, err
	}
	cleanIDs, err := normalizeSkillIDList(ids)
	if err != nil {
		return nil, err
	}
	if len(cleanIDs) == 0 {
		return nil, fmt.Errorf("at least one skill id is required")
	}
	var result *storage.SkillGroup
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		grp, err := ensureExistingGroupLocked(index, normGroup)
		if err != nil {
			return err
		}
		for _, id := range cleanIDs {
			entry, ok := index.Skills[id]
			if !ok {
				return fmt.Errorf("skill %q not found", id)
			}
			if entry.NormalizedGroup() == normGroup {
				return fmt.Errorf("skill %q has primary group %q (use 'senv skill edit %s --group <new>' to move primary group)", id, normGroup, id)
			}
			removeMemberFromGroup(&grp, id)
		}
		index.Groups[normGroup] = grp
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		saved := index.Groups[normGroup]
		result = &saved
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// SetGroupMembers 整体替换指定分组的额外成员列表（空切片表示清空额外成员；主归属成员保持不变）。
func (m *Manager) SetGroupMembers(group string, ids []string) (*storage.SkillGroup, error) {
	normGroup, err := storage.ValidateSkillGroup(group)
	if err != nil {
		return nil, err
	}
	cleanIDs, err := normalizeSkillIDList(ids)
	if err != nil {
		return nil, err
	}
	var result *storage.SkillGroup
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		grp, err := ensureExistingGroupLocked(index, normGroup)
		if err != nil {
			return err
		}
		var next []string
		for _, id := range cleanIDs {
			entry, ok := index.Skills[id]
			if !ok {
				return fmt.Errorf("skill %q not found", id)
			}
			if entry.NormalizedGroup() != normGroup {
				next = append(next, id)
			}
		}
		sort.Strings(next)
		if len(next) == 0 {
			next = nil
		}
		grp.Skills = next
		index.Groups[normGroup] = grp
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		saved := index.Groups[normGroup]
		result = &saved
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// SetSkillExtraGroups 以 skill 为视角整体设定其所属的额外自定义分组列表。
func (m *Manager) SetSkillExtraGroups(id string, groups []string) ([]string, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	cleanGroups, err := normalizeSkillGroupList(groups)
	if err != nil {
		return nil, err
	}
	var out []string
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		entry, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		want := make(map[string]bool, len(cleanGroups))
		for _, g := range cleanGroups {
			if g == entry.NormalizedGroup() {
				continue
			}
			if _, err := ensureExistingGroupLocked(index, g); err != nil {
				return err
			}
			want[g] = true
		}
		for name, grp := range index.Groups {
			if want[name] {
				addMemberToGroup(&grp, id)
			} else {
				removeMemberFromGroup(&grp, id)
			}
			index.Groups[name] = grp
		}
		for g := range want {
			if _, ok := index.Groups[g]; !ok {
				grp := storage.SkillGroup{Name: g}
				addMemberToGroup(&grp, id)
				index.Groups[g] = grp
			}
		}
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		out = index.SkillExtraGroups(id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RequireGroupsExist 校验给定分组列表合法且在索引中全部存在。
func (m *Manager) RequireGroupsExist(groups []string) error {
	clean, err := normalizeSkillGroupList(groups)
	if err != nil {
		return err
	}
	if len(clean) == 0 {
		return nil
	}
	key, err := m.cryptoKey()
	if err != nil {
		return err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return fmt.Errorf("failed to load skill index: %w", err)
	}
	for _, g := range clean {
		if !index.HasGroup(g) {
			return fmt.Errorf("skill group %q not found", g)
		}
	}
	return nil
}

// ListWithPolicy 返回按 id 排序的 skill 及其生效安装策略。
func (m *Manager) ListWithPolicy(filter ListFilter) ([]ListedSkill, map[string]storage.SkillGroup, error) {
	filterGroups, err := combineFilterGroups(filter.Group, filter.Groups)
	if err != nil {
		return nil, nil, err
	}
	if filter.Scope != "" {
		s, err := storage.ValidateSkillInstallScope(filter.Scope)
		if err != nil {
			return nil, nil, err
		}
		filter.Scope = s
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	out := make([]ListedSkill, 0, len(index.Skills))
	for _, entry := range index.Skills {
		if len(filterGroups) > 0 {
			matched := false
			for _, g := range filterGroups {
				if index.SkillInGroup(entry.ID, g) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		policy := index.EffectivePolicy(entry)
		if filter.DefaultOnly && !policy.DefaultInstall {
			continue
		}
		if filter.Scope != "" && policy.InstallScope != filter.Scope {
			continue
		}
		out = append(out, ListedSkill{
			Entry:       entry,
			Policy:      policy,
			ExtraGroups: index.SkillExtraGroups(entry.ID),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Entry.ID < out[j].Entry.ID })
	return out, index.Groups, nil
}

// List 返回按 id 排序的 skill 元数据；group 非空时只返回属于该分组（主归属或额外成员）的条目。
func (m *Manager) List(group string) ([]storage.SkillEntry, error) {
	if group != "" {
		var err error
		group, err = storage.ValidateSkillGroup(group)
		if err != nil {
			return nil, err
		}
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	entries := make([]storage.SkillEntry, 0, len(index.Skills))
	for _, entry := range index.Skills {
		if group != "" && !index.SkillInGroup(entry.ID, group) {
			continue
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	return entries, nil
}

// Get 返回单个 skill 的索引元数据。
func (m *Manager) Get(id string) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	entry, ok := index.Skills[id]
	if !ok {
		return nil, fmt.Errorf("skill %q not found", id)
	}
	return &entry, nil
}

// Detail 是 Show 的结果：索引元数据 + 生效策略 + 归档/缓存清单（不含文件内容）。
type Detail struct {
	Entry          storage.SkillEntry
	Policy         storage.SkillEffectivePolicy
	ExtraGroups    []string
	DisplayVersion string // 实际展示的版本（为空表示存量无版本）
	Entries        []Entry
	// ArchiveSize 是入库归档明文字节数（gzip 归档为压缩后大小；external 为 0）。
	ArchiveSize int
	// Compressed 表示归档是否为 gzip 压缩的 tar.gz。
	Compressed bool
	// UncompressedSize 是解压后 ustar tar 的字节数（external 为内容总字节数）。
	UncompressedSize int
	// Cached / CacheDir 仅对 external 模式有意义：表示本机内容寻址缓存是否已命中。
	Cached   bool
	CacheDir string
}

// GetWithPolicy 返回单个 skill 的索引元数据与生效安装策略。
func (m *Manager) GetWithPolicy(id string) (*storage.SkillEntry, storage.SkillEffectivePolicy, error) {
	entry, policy, _, err := m.getWithPolicyAndGroups(id)
	return entry, policy, err
}

func (m *Manager) getWithPolicyAndGroups(id string) (*storage.SkillEntry, storage.SkillEffectivePolicy, []string, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, storage.SkillEffectivePolicy{}, nil, err
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, storage.SkillEffectivePolicy{}, nil, err
	}
	index, err := m.storage.LoadSkillIndexWithKey(key)
	if err != nil {
		return nil, storage.SkillEffectivePolicy{}, nil, fmt.Errorf("failed to load skill index: %w", err)
	}
	entry, ok := index.Skills[id]
	if !ok {
		return nil, storage.SkillEffectivePolicy{}, nil, fmt.Errorf("skill %q not found", id)
	}
	return &entry, index.EffectivePolicy(entry), index.SkillExtraGroups(id), nil
}

// Show 解密并校验 skill 当前活跃归档，返回元数据与文件清单。不返回任何文件内容。
func (m *Manager) Show(id string) (*Detail, error) {
	return m.ShowVersion(id, "")
}

// ShowVersion 解密并校验 skill 指定版本（为空时取当前活跃版）归档，返回元数据与文件清单。
// external 模式下不触网：优先读取本机缓存目录列出文件清单，未命中时仅返回索引元数据。
func (m *Manager) ShowVersion(id, version string) (*Detail, error) {
	return m.ShowVersionWithFetchOptions(id, version, FetchOptions{})
}

// ShowVersionWithFetchOptions 与 ShowVersion 相同，支持显式覆写 external 缓存根目录。
func (m *Manager) ShowVersionWithFetchOptions(id, version string, fetchOpts FetchOptions) (*Detail, error) {
	entry, policy, extraGroups, err := m.getWithPolicyAndGroups(id)
	if err != nil {
		return nil, err
	}
	if entry.IsExternal() {
		if strings.TrimSpace(version) != "" {
			return nil, fmt.Errorf("external skill %q does not store archive versions (cannot show @%s)", id, version)
		}
		up, _ := entry.ExternalUpstream()
		detail := &Detail{
			Entry:            *entry,
			Policy:           policy,
			ExtraGroups:      extraGroups,
			DisplayVersion:   up.LastSyncedVersion,
			UncompressedSize: int(entry.ExternalSize),
		}
		if dir, ok := m.LookupExternalCacheDir(*entry, fetchOpts); ok {
			detail.Cached = true
			detail.CacheDir = dir
			if entries, _, _, ierr := InspectDirEntries(dir); ierr == nil {
				detail.Entries = entries
			}
		} else if cacheDir, cerr := ResolveExternalCacheDir(fetchOpts); cerr == nil && up.LastSyncedSHA256 != "" {
			detail.CacheDir = ExternalCacheTreeDir(cacheDir, up.LastSyncedSHA256)
		}
		return detail, nil
	}
	archive, displayVer, err := m.loadArchiveForVersion(entry, version)
	if err != nil {
		return nil, err
	}
	a, err := Validate(archive, id)
	if err != nil {
		return nil, fmt.Errorf("skill %q is invalid: %w", id, err)
	}
	return &Detail{
		Entry:            *entry,
		Policy:           policy,
		ExtraGroups:      extraGroups,
		DisplayVersion:   displayVer,
		Entries:          a.Entries,
		ArchiveSize:      len(archive),
		Compressed:       a.Compressed,
		UncompressedSize: a.UncompressedSize,
	}, nil
}

// LookupExternalCacheDir 仅检查本机缓存是否已包含 external 条目当前锁定的内容树，绝不触发网络请求。
func (m *Manager) LookupExternalCacheDir(entry storage.SkillEntry, opts FetchOptions) (string, bool) {
	up, ok := entry.ExternalUpstream()
	if !ok || up.LastSyncedSHA256 == "" {
		return "", false
	}
	cacheDir, err := ResolveExternalCacheDir(opts)
	if err != nil {
		return "", false
	}
	return LookupExternalCache(cacheDir, up.LastSyncedSHA256)
}

// EnsureExternalCached 确保 external 指针型 skill 当前锁定内容已在本机缓存完整落盘并通过 SHA-256 校验：
//   - 命中本机缓存且内容哈希一致时零网络直接返回缓存目录路径；
//   - 未命中或缓存损坏时，按锁定指纹/版本从远端直拉校验并写入本机缓存。
func (m *Manager) EnsureExternalCached(ctx context.Context, id string, opts FetchOptions) (*storage.SkillEntry, string, error) {
	entry, err := m.Get(id)
	if err != nil {
		return nil, "", err
	}
	if !entry.IsExternal() {
		return nil, "", fmt.Errorf("skill %q is not an external pointer skill", id)
	}
	up, ok := entry.ExternalUpstream()
	if !ok {
		return nil, "", fmt.Errorf("external skill %q is missing its root upstream", id)
	}
	cacheDir, err := ResolveExternalCacheDir(opts)
	if err != nil {
		return nil, "", err
	}
	if dir, hit := LookupExternalCache(cacheDir, up.LastSyncedSHA256); hit {
		if valid, verr := VerifyCachedTreeHash(dir, up.LastSyncedSHA256); verr == nil && valid {
			return entry, dir, nil
		}
		// 缓存目录损坏或被外部篡改：清理后按锁定指纹重拉恢复。
		_ = os.RemoveAll(dir)
	}
	fetchOpts := m.withDefaultFetchOptions(opts)
	tree, err := FetchExternalTreePinned(ctx, id, up, fetchOpts)
	if err != nil {
		return nil, "", err
	}
	dir, err := WriteExternalCache(cacheDir, id, tree.SubtreeSHA256, tree.Files, tree.ExecModes)
	if err != nil {
		return nil, "", err
	}
	return entry, dir, nil
}

// Archive 返回已解密当前活跃版 tar 明文，供展开（apply）使用。调用方展开前必须再用
// Validate 校验——这里只负责取出。
func (m *Manager) Archive(id string) (*storage.SkillEntry, []byte, error) {
	entry, archive, _, err := m.ArchiveVersion(id, "")
	return entry, archive, err
}

// ArchiveVersion 返回指定版本（为空时取当前活跃版）的已解密 tar 明文及实际版本号。
func (m *Manager) ArchiveVersion(id, version string) (*storage.SkillEntry, []byte, string, error) {
	entry, err := m.Get(id)
	if err != nil {
		return nil, nil, "", err
	}
	archive, resolvedVer, err := m.loadArchiveForVersion(entry, version)
	if err != nil {
		return nil, nil, "", err
	}
	return entry, archive, resolvedVer, nil
}

func (m *Manager) loadArchiveForVersion(entry *storage.SkillEntry, version string) ([]byte, string, error) {
	if entry != nil && entry.IsExternal() {
		return nil, "", fmt.Errorf("%w: %s", ErrExternalSkillNoArchive, entry.ID)
	}
	key, err := m.cryptoKey()
	if err != nil {
		return nil, "", err
	}
	if version == "" {
		archive, err := m.storage.LoadSkillWithKey(entry.NormalizedGroup(), entry.ID, key)
		if err != nil {
			return nil, "", err
		}
		return archive, entry.CurrentVersion, nil
	}
	normVer, err := storage.ValidateSkillVersion(version)
	if err != nil {
		return nil, "", err
	}
	if _, ok := entry.FindVersion(normVer); !ok {
		return nil, "", fmt.Errorf("version %q not found for skill %q", normVer, entry.ID)
	}
	archive, err := m.storage.LoadSkillVersionWithKey(entry.NormalizedGroup(), entry.ID, normVer, key)
	if err != nil {
		return nil, "", err
	}
	return archive, normVer, nil
}

// ListVersions 返回 skill 的所有版本快照与当前活跃版本。
func (m *Manager) ListVersions(id string) ([]storage.SkillVersion, string, error) {
	entry, err := m.Get(id)
	if err != nil {
		return nil, "", err
	}
	out := append([]storage.SkillVersion(nil), entry.Versions...)
	return out, entry.CurrentVersion, nil
}

// UseVersion 切换 skill 的当前活跃版本（把指定版本快照写入 <id>.enc 并更新 CurrentVersion）。
func (m *Manager) UseVersion(id, version string) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	normVer, err := storage.ValidateSkillVersion(version)
	if err != nil {
		return nil, err
	}
	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		entry, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		if entry.IsExternal() {
			return fmt.Errorf("external skill %q does not store archive versions (pin is tracked via upstream)", id)
		}
		if _, hasVer := entry.FindVersion(normVer); !hasVer {
			return fmt.Errorf("version %q not found for skill %q", normVer, id)
		}
		archive, err := locked.storage.LoadSkillVersionWithKey(entry.NormalizedGroup(), id, normVer, key)
		if err != nil {
			return err
		}
		if _, err := Validate(archive, id); err != nil {
			return fmt.Errorf("skill %q version %q is invalid: %w", id, normVer, err)
		}
		if err := locked.storage.SaveSkillWithKey(entry.NormalizedGroup(), id, archive, key); err != nil {
			return err
		}
		entry.CurrentVersion = normVer
		entry.UpdatedAt = time.Now()
		index.Skills[id] = entry
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		result = &entry
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RemoveVersion 删除非当前活跃的版本快照。
func (m *Manager) RemoveVersion(id, version string) (*storage.SkillEntry, error) {
	if err := storage.ValidateSkillID(id); err != nil {
		return nil, err
	}
	normVer, err := storage.ValidateSkillVersion(version)
	if err != nil {
		return nil, err
	}
	var result *storage.SkillEntry
	err = m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		entry, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		if entry.IsExternal() {
			return fmt.Errorf("external skill %q does not store archive versions", id)
		}
		if entry.CurrentVersion == normVer {
			return fmt.Errorf("cannot remove active version %q of skill %q; switch to another version first or use 'skill remove %s'", normVer, id, id)
		}
		idx := -1
		for i, v := range entry.Versions {
			if v.Version == normVer {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("version %q not found for skill %q", normVer, id)
		}
		entry.Versions = append(entry.Versions[:idx], entry.Versions[idx+1:]...)
		entry.UpdatedAt = time.Now()
		index.Skills[id] = entry
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		if err := locked.storage.DeleteSkillVersion(entry.NormalizedGroup(), id, normVer); err != nil {
			return err
		}
		result = &entry
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// trimSkillVersions 将版本列表裁剪到最多 keep 版，始终保留 active 版本，
// 其余按列表末尾优先保留最新快照，返回保持原有相对顺序的 (kept, removed)。
func trimSkillVersions(versions []storage.SkillVersion, active string, keep int) (kept, removed []storage.SkillVersion) {
	if keep <= 0 || len(versions) <= keep {
		return append([]storage.SkillVersion(nil), versions...), nil
	}
	keepIdx := make(map[int]bool, keep)
	if active != "" {
		for i := len(versions) - 1; i >= 0; i-- {
			if versions[i].Version == active {
				keepIdx[i] = true
				break
			}
		}
	}
	for i := len(versions) - 1; i >= 0 && len(keepIdx) < keep; i-- {
		if keepIdx[i] {
			continue
		}
		keepIdx[i] = true
	}
	kept = make([]storage.SkillVersion, 0, len(keepIdx))
	removed = make([]storage.SkillVersion, 0, len(versions)-len(keepIdx))
	for i, v := range versions {
		if keepIdx[i] {
			kept = append(kept, v)
		} else {
			removed = append(removed, v)
		}
	}
	return kept, removed
}

// PruneVersionsOptions 控制批量裁剪旧版本快照的参数。
type PruneVersionsOptions struct {
	IDs    []string // 指定裁剪的 skill id 列表（与 All 互斥）
	All    bool     // 裁剪全部 bundled skill
	Keep   int      // 每个 skill 保留的最新版本数（含活跃版本，必须 >= 1）
	DryRun bool     // 仅计算预览，不修改索引也不删除密文
}

// PruneSkillResult 描述单个 skill 的版本裁剪结果。
type PruneSkillResult struct {
	ID            string   `json:"id"`
	Group         string   `json:"group"`
	ActiveVersion string   `json:"active_version,omitempty"`
	KeptCount     int      `json:"kept_count"`
	Removed       []string `json:"removed"`
	FreedBytes    int64    `json:"freed_bytes"`
}

// PruneVersionsResult 汇总一次批量裁剪的结果。
type PruneVersionsResult struct {
	Keep            int                `json:"keep"`
	DryRun          bool               `json:"dry_run"`
	Skills          []PruneSkillResult `json:"skills"`
	TotalRemoved    int                `json:"total_removed"`
	TotalFreedBytes int64              `json:"total_freed_bytes"`
}

// PruneVersions 批量裁剪指定或全部 bundled skill 的历史版本快照，每项保留最新 opts.Keep 版（始终保留活跃版本）。
func (m *Manager) PruneVersions(opts PruneVersionsOptions) (*PruneVersionsResult, error) {
	if opts.Keep <= 0 {
		return nil, fmt.Errorf("keep must be >= 1, got %d", opts.Keep)
	}
	if opts.All && len(opts.IDs) > 0 {
		return nil, fmt.Errorf("cannot specify both --all and explicit skill ids")
	}
	if !opts.All && len(opts.IDs) == 0 {
		return nil, fmt.Errorf("specify at least one skill id or pass --all")
	}
	var uniqueIDs []string
	if !opts.All {
		seen := make(map[string]bool, len(opts.IDs))
		for _, id := range opts.IDs {
			if err := storage.ValidateSkillID(id); err != nil {
				return nil, err
			}
			if !seen[id] {
				seen[id] = true
				uniqueIDs = append(uniqueIDs, id)
			}
		}
	}

	type pendingDelete struct {
		group   string
		id      string
		version string
	}

	compute := func(index *storage.SkillIndex) (*PruneVersionsResult, []pendingDelete, error) {
		var targets []string
		if opts.All {
			targets = make([]string, 0, len(index.Skills))
			for id := range index.Skills {
				targets = append(targets, id)
			}
			sort.Strings(targets)
		} else {
			targets = uniqueIDs
			for _, id := range targets {
				entry, ok := index.Skills[id]
				if !ok {
					return nil, nil, fmt.Errorf("skill %q not found", id)
				}
				if entry.IsExternal() {
					return nil, nil, fmt.Errorf("external skill %q does not store archive versions", id)
				}
			}
		}

		res := &PruneVersionsResult{
			Keep:   opts.Keep,
			DryRun: opts.DryRun,
			Skills: []PruneSkillResult{},
		}
		var deletes []pendingDelete
		now := time.Now()
		for _, id := range targets {
			entry := index.Skills[id]
			if entry.IsExternal() || len(entry.Versions) <= opts.Keep {
				continue
			}
			kept, removed := trimSkillVersions(entry.Versions, entry.CurrentVersion, opts.Keep)
			if len(removed) == 0 {
				continue
			}
			grp := entry.NormalizedGroup()
			sr := PruneSkillResult{
				ID:            id,
				Group:         grp,
				ActiveVersion: entry.CurrentVersion,
				KeptCount:     len(kept),
				Removed:       make([]string, 0, len(removed)),
			}
			for _, v := range removed {
				sr.Removed = append(sr.Removed, v.Version)
				sr.FreedBytes += int64(v.Size)
				deletes = append(deletes, pendingDelete{group: grp, id: id, version: v.Version})
			}
			res.Skills = append(res.Skills, sr)
			res.TotalRemoved += len(removed)
			res.TotalFreedBytes += sr.FreedBytes

			if !opts.DryRun {
				entry.Versions = kept
				entry.UpdatedAt = now
				index.Skills[id] = entry
			}
		}
		return res, deletes, nil
	}

	if opts.DryRun {
		key, err := m.cryptoKey()
		if err != nil {
			return nil, err
		}
		index, err := m.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return nil, fmt.Errorf("failed to load skill index: %w", err)
		}
		res, _, err := compute(index)
		return res, err
	}

	var result *PruneVersionsResult
	err := m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		res, deletes, err := compute(index)
		if err != nil {
			return err
		}
		if len(deletes) > 0 {
			if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
				return fmt.Errorf("failed to save skill index: %w", err)
			}
			for _, d := range deletes {
				if err := locked.storage.DeleteSkillVersion(d.group, d.id, d.version); err != nil {
					return err
				}
			}
		}
		result = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Remove 从索引与存储中删除 skill 及其全部版本快照。已 apply 到本机的目录不受影响。
func (m *Manager) Remove(id string) error {
	if err := storage.ValidateSkillID(id); err != nil {
		return err
	}
	return m.mutate(func(locked *Manager) error {
		key, err := locked.cryptoKey()
		if err != nil {
			return err
		}
		index, err := locked.storage.LoadSkillIndexWithKey(key)
		if err != nil {
			return fmt.Errorf("failed to load skill index: %w", err)
		}
		entry, ok := index.Skills[id]
		if !ok {
			return fmt.Errorf("skill %q not found", id)
		}
		delete(index.Skills, id)
		for gName, grp := range index.Groups {
			if removeMemberFromGroup(&grp, id) {
				index.Groups[gName] = grp
			}
		}
		if err := locked.storage.SaveSkillIndexWithKey(index, key); err != nil {
			return fmt.Errorf("failed to save skill index: %w", err)
		}
		if !entry.IsExternal() {
			if err := locked.storage.DeleteSkill(entry.NormalizedGroup(), id); err != nil {
				return err
			}
			for _, v := range entry.Versions {
				if err := locked.storage.DeleteSkillVersion(entry.NormalizedGroup(), id, v.Version); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func normalizeSkillGroupList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			norm, err := storage.ValidateSkillGroup(trimmed)
			if err != nil {
				return nil, err
			}
			if !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		}
	}
	return out, nil
}

func normalizeSkillIDList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			if err := storage.ValidateSkillID(trimmed); err != nil {
				return nil, err
			}
			if !seen[trimmed] {
				seen[trimmed] = true
				out = append(out, trimmed)
			}
		}
	}
	return out, nil
}

func combineFilterGroups(single string, multi []string) ([]string, error) {
	var raw []string
	if strings.TrimSpace(single) != "" {
		raw = append(raw, single)
	}
	raw = append(raw, multi...)
	return normalizeSkillGroupList(raw)
}

func ensureExistingGroupLocked(index *storage.SkillIndex, group string) (storage.SkillGroup, error) {
	if !index.HasGroup(group) {
		return storage.SkillGroup{}, fmt.Errorf("skill group %q not found (create it first with 'senv skill group add %s --description \"...\"')", group, group)
	}
	if index.Groups == nil {
		index.Groups = make(map[string]storage.SkillGroup)
	}
	grp, ok := index.Groups[group]
	if !ok {
		grp = storage.SkillGroup{Name: group}
	}
	return grp, nil
}

func addMemberToGroup(grp *storage.SkillGroup, id string) bool {
	for _, existing := range grp.Skills {
		if existing == id {
			return false
		}
	}
	grp.Skills = append(grp.Skills, id)
	sort.Strings(grp.Skills)
	return true
}

func removeMemberFromGroup(grp *storage.SkillGroup, id string) bool {
	if len(grp.Skills) == 0 {
		return false
	}
	var kept []string
	removed := false
	for _, existing := range grp.Skills {
		if existing == id {
			removed = true
			continue
		}
		kept = append(kept, existing)
	}
	if !removed {
		return false
	}
	if len(kept) == 0 {
		kept = nil
	}
	grp.Skills = kept
	return true
}
