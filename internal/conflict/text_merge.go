package conflict

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wii/senv/internal/crypto"
	"github.com/wii/senv/internal/provider"
	"github.com/wii/senv/internal/storage"
)

const (
	// MaxTextAutoMergeLines 限制通用按行 LCS 三方合并的行数上限，防止超大文本带来 O(N*M) 内存与耗时开销。
	MaxTextAutoMergeLines = 4096
	// maxTextMergeDPStates 限制单次 LCS 动态规划矩阵单元格总数（4M 格 ≈ 16 MiB）。
	maxTextMergeDPStates = 4_000_000
)

type lineHunk struct {
	start int      // base 起始行号（含）
	end   int      // base 结束行号（不含）
	lines []string // 替换后的行内容
}

// MergeText3Way 基于精确共同祖先 base 对 local 与 remote 做严格无冲突的三方文本合并。
// 仅在以下确定无歧义的情形下返回 ok=true，其余一切重叠或紧邻同点插入均 fail-closed 返回 ok=false：
//  1. 任意一侧未修改或两侧改动完全一致；
//  2. 双端均在 base 末尾纯追加（常见于偏好/日志/笔记类文本，远端新增在前、本地新增在后，完全相同的追加去重）；
//  3. 通用按行三方合并：base->local 与 base->remote 的修改区间在 base 坐标上严格不重叠且不在同一点做不同插入。
func MergeText3Way(base, local, remote string) (string, bool) {
	if !utf8.ValidString(base) || !utf8.ValidString(local) || !utf8.ValidString(remote) {
		return "", false
	}
	if strings.ContainsRune(base, 0) || strings.ContainsRune(local, 0) || strings.ContainsRune(remote, 0) {
		return "", false
	}
	if local == remote {
		return local, true
	}
	if local == base {
		return remote, true
	}
	if remote == base {
		return local, true
	}

	// 检测换行符风格：仅当三端均含 CRLF 且不含裸 LF 时保留 CRLF，否则统一用 LF。
	sep := "\n"
	if usesCRLF(base) && usesCRLF(local) && usesCRLF(remote) {
		sep = "\r\n"
	}
	baseLines, baseTrail := splitMergeLines(base)
	localLines, localTrail := splitMergeLines(local)
	remoteLines, remoteTrail := splitMergeLines(remote)
	trailing := localTrail || remoteTrail || baseTrail

	// 快速路径：双端纯末尾追加（O(N)，不受行数矩阵限制）。
	if hasLinePrefix(localLines, baseLines) && hasLinePrefix(remoteLines, baseLines) {
		localTail := localLines[len(baseLines):]
		remoteTail := remoteLines[len(baseLines):]
		mergedLines := make([]string, 0, len(baseLines)+len(remoteTail)+len(localTail))
		mergedLines = append(mergedLines, baseLines...)
		mergedLines = append(mergedLines, remoteTail...)
		if !slices.Equal(localTail, remoteTail) {
			mergedLines = append(mergedLines, localTail...)
		}
		out := joinMergeLines(mergedLines, sep, trailing)
		if len(out) > storage.MaxTextSize {
			return "", false
		}
		return out, true
	}

	// 通用路径：基于 LCS 提取修改 hunks，严格检查无重叠后归并。
	if len(baseLines) > MaxTextAutoMergeLines ||
		len(localLines) > MaxTextAutoMergeLines ||
		len(remoteLines) > MaxTextAutoMergeLines ||
		len(baseLines)*len(localLines) > maxTextMergeDPStates ||
		len(baseLines)*len(remoteLines) > maxTextMergeDPStates {
		return "", false
	}

	localHunks := diffLineHunks(baseLines, localLines)
	remoteHunks := diffLineHunks(baseLines, remoteLines)

	type taggedHunk struct {
		hunk   lineHunk
		source int // 0=remote, 1=local
	}
	combined := make([]taggedHunk, 0, len(localHunks)+len(remoteHunks))
	for _, h := range remoteHunks {
		combined = append(combined, taggedHunk{hunk: h, source: 0})
	}
	for _, h := range localHunks {
		combined = append(combined, taggedHunk{hunk: h, source: 1})
	}
	sort.SliceStable(combined, func(i, j int) bool {
		if combined[i].hunk.start != combined[j].hunk.start {
			return combined[i].hunk.start < combined[j].hunk.start
		}
		if combined[i].hunk.end != combined[j].hunk.end {
			return combined[i].hunk.end < combined[j].hunk.end
		}
		return combined[i].source < combined[j].source
	})

	finalHunks := make([]lineHunk, 0, len(combined))
	for _, th := range combined {
		h := th.hunk
		if len(finalHunks) == 0 {
			finalHunks = append(finalHunks, h)
			continue
		}
		prev := finalHunks[len(finalHunks)-1]
		if prev.start == h.start && prev.end == h.end && slices.Equal(prev.lines, h.lines) {
			// 两端对同一区域做了完全相同的修改，幂等合并。
			continue
		}
		// 重叠修改，或在同一位置做不同插入，或插入紧贴被删除/修改区域边界：均视为冲突。
		if h.start < prev.end || (h.start == prev.end && (prev.start == prev.end || h.start == h.end)) {
			return "", false
		}
		finalHunks = append(finalHunks, h)
	}

	mergedLines := make([]string, 0, len(baseLines))
	cursor := 0
	for _, h := range finalHunks {
		mergedLines = append(mergedLines, baseLines[cursor:h.start]...)
		mergedLines = append(mergedLines, h.lines...)
		cursor = h.end
	}
	mergedLines = append(mergedLines, baseLines[cursor:]...)

	out := joinMergeLines(mergedLines, sep, trailing)
	if len(out) > storage.MaxTextSize {
		return "", false
	}
	return out, true
}

// MergeTextEntry3Way 对 storage.TextEntry 做三方自动合并（同时保护 Value 与 Description）。
func MergeTextEntry3Way(base, local, remote storage.TextEntry) (storage.TextEntry, bool) {
	// Description 三方合并：双端改成不同值视为冲突。
	desc := base.Description
	lDescChanged := local.Description != base.Description
	rDescChanged := remote.Description != base.Description
	switch {
	case lDescChanged && !rDescChanged:
		desc = local.Description
	case !lDescChanged && rDescChanged:
		desc = remote.Description
	case lDescChanged && rDescChanged:
		if local.Description != remote.Description {
			return storage.TextEntry{}, false
		}
		desc = local.Description
	}

	mergedVal, ok := MergeText3Way(base.Value, local.Value, remote.Value)
	if !ok {
		return storage.TextEntry{}, false
	}

	created := local.CreatedAt
	if created.IsZero() {
		created = remote.CreatedAt
	}
	if created.IsZero() {
		created = base.CreatedAt
	}
	return storage.TextEntry{
		Value:       mergedVal,
		Description: desc,
		Size:        len(mergedVal),
		CreatedAt:   created,
		UpdatedAt:   time.Now(),
	}, true
}

// EncryptMergedTextEntry 将合并后的 TextEntry 序列化并以当前 epoch 加密。
func EncryptMergedTextEntry(grp, key string, entry storage.TextEntry, auth Auth) ([]byte, error) {
	if len(auth.Key) == 0 {
		return nil, fmt.Errorf("encrypt merged text requires vault key")
	}
	plain, err := storage.ToJSON(entry)
	if err != nil {
		return nil, err
	}
	aad := crypto.BuildEntryAAD(provider.KindText, grp, key, auth.KeyEpoch)
	cipher, err := crypto.EncryptWithAAD(auth.Key, plain, aad)
	if err != nil {
		return nil, err
	}
	return []byte(cipher), nil
}

func usesCRLF(s string) bool {
	if !strings.Contains(s, "\r\n") {
		return false
	}
	return !strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n")
}

func splitMergeLines(s string) ([]string, bool) {
	if s == "" {
		return nil, false
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	trailing := strings.HasSuffix(norm, "\n")
	if trailing {
		norm = strings.TrimSuffix(norm, "\n")
	}
	if norm == "" {
		return []string{""}, trailing
	}
	return strings.Split(norm, "\n"), trailing
}

func joinMergeLines(lines []string, sep string, trailing bool) string {
	if len(lines) == 0 {
		return ""
	}
	out := strings.Join(lines, sep)
	if trailing {
		out += sep
	}
	return out
}

func hasLinePrefix(lines, prefix []string) bool {
	if len(lines) < len(prefix) {
		return false
	}
	return slices.Equal(lines[:len(prefix)], prefix)
}

// diffLineHunks 使用标准 LCS 提取 base -> target 的最小变更区间列表。
func diffLineHunks(base, target []string) []lineHunk {
	// 裁剪公共前后缀以大幅缩减 DP 规模。
	prefix := 0
	for prefix < len(base) && prefix < len(target) && base[prefix] == target[prefix] {
		prefix++
	}
	bEnd, tEnd := len(base), len(target)
	for bEnd > prefix && tEnd > prefix && base[bEnd-1] == target[tEnd-1] {
		bEnd--
		tEnd--
	}
	if prefix == bEnd && prefix == tEnd {
		return nil
	}

	bSub := base[prefix:bEnd]
	tSub := target[prefix:tEnd]
	m, n := len(bSub), len(tSub)
	if m == 0 || n == 0 {
		return []lineHunk{{
			start: prefix,
			end:   bEnd,
			lines: append([]string(nil), tSub...),
		}}
	}

	// 后向 LCS 表：dp[i*(n+1)+j] 表示 bSub[i:] 与 tSub[j:] 的 LCS 长度。
	cols := n + 1
	dp := make([]int32, (m+1)*cols)
	for i := m - 1; i >= 0; i-- {
		row := i * cols
		nextRow := (i + 1) * cols
		for j := n - 1; j >= 0; j-- {
			if bSub[i] == tSub[j] {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else if dp[nextRow+j] >= dp[row+j+1] {
				dp[row+j] = dp[nextRow+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}

	var hunks []lineHunk
	i, j := 0, 0
	inHunk := false
	hStart := 0
	var hLines []string

	flush := func(bPos int) {
		if !inHunk {
			return
		}
		hunks = append(hunks, lineHunk{
			start: prefix + hStart,
			end:   prefix + bPos,
			lines: append([]string(nil), hLines...),
		})
		inHunk = false
		hLines = nil
	}

	for i < m && j < n {
		if bSub[i] == tSub[j] {
			flush(i)
			i++
			j++
		} else if dp[(i+1)*cols+j] >= dp[i*cols+j+1] {
			if !inHunk {
				inHunk = true
				hStart = i
			}
			i++
		} else {
			if !inHunk {
				inHunk = true
				hStart = i
			}
			hLines = append(hLines, tSub[j])
			j++
		}
	}
	if i < m || j < n {
		if !inHunk {
			inHunk = true
			hStart = i
		}
		hLines = append(hLines, tSub[j:]...)
		i = m
	}
	flush(i)
	return hunks
}
