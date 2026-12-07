package freeguard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// diskState 是快照的持久化格式。只保存曾免费过的条目：
// 从未免费的模型对守卫没有意义。
type diskState struct {
	Version int         `json:"version"`
	Entries []diskEntry `json:"entries"`
}

type diskEntry struct {
	Site       string   `json:"site"`
	ModelID    string   `json:"modelId"`
	Status     Status   `json:"status"`
	Multiplier *float64 `json:"multiplier,omitempty"`
	Gone       bool     `json:"gone,omitempty"`
	SeenAt     int64    `json:"seenAt"`
}

// LoadFile 从 path 读取快照。
//
// 文件不存在时返回空状态且不报错（首次启动）。损坏时返回空状态 + 错误，
// 由调用方决定是否告警 —— 不能因为一个坏文件就让网关起不来。
func LoadFile(path string) (*State, error) {
	s := New()
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return s, err
	}
	var disk diskState
	if err := json.Unmarshal(raw, &disk); err != nil {
		return s, fmt.Errorf("freeguard state %s: %w", path, err)
	}
	for _, e := range disk.Entries {
		if e.Site == "" || e.ModelID == "" {
			continue
		}
		switch e.Status {
		case StatusFree, StatusPaid:
		default:
			continue
		}
		s.entries[key(e.Site, e.ModelID)] = entry{
			status:     e.Status,
			multiplier: e.Multiplier,
			seenAt:     e.SeenAt,
			gone:       e.Gone,
			everFree:   true,
		}
	}
	return s, nil
}

// SaveFile 原子写入快照。path 为空时不做任何事（测试/未配置持久化）。
func (s *State) SaveFile(path string) error {
	if s == nil || path == "" {
		return nil
	}
	s.mu.RLock()
	disk := diskState{Version: 1}
	for k, e := range s.entries {
		if !e.everFree {
			continue
		}
		site, modelID, ok := splitKey(k)
		if !ok {
			continue
		}
		disk.Entries = append(disk.Entries, diskEntry{
			Site:       site,
			ModelID:    modelID,
			Status:     e.status,
			Multiplier: e.multiplier,
			Gone:       e.gone,
			SeenAt:     e.seenAt,
		})
	}
	s.mu.RUnlock()
	slices.SortFunc(disk.Entries, func(a, b diskEntry) int {
		if c := strings.Compare(a.Site, b.Site); c != 0 {
			return c
		}
		return strings.Compare(a.ModelID, b.ModelID)
	})

	raw, err := json.Marshal(disk)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".freeguard-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // rename 成功后是 no-op
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func splitKey(k string) (site, modelID string, ok bool) {
	i := strings.IndexByte(k, 0)
	if i <= 0 || i == len(k)-1 {
		return "", "", false
	}
	return k[:i], k[i+1:], true
}
