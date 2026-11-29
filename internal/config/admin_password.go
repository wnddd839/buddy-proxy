package config

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const adminPasswordEnvKey = "CODEBUDDY_PROXY_ADMIN_PASSWORD"

var adminPasswordEnvKeys = [...]string{adminPasswordEnvKey, "CURSOR_DIRECT_ADMIN_PASSWORD", "CURSOR_GATEWAY_ADMIN_PASSWORD"}

// ErrAdminPasswordEnvConflict means another source would override the change on restart.
var ErrAdminPasswordEnvConflict = errors.New("管理台密码无法持久化")

type adminPasswordValues [len(adminPasswordEnvKeys)]string

func adminPasswordEnvName(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

func (values *adminPasswordValues) collect(key, value string) bool {
	i := slices.Index(adminPasswordEnvKeys[:], adminPasswordEnvName(key))
	if i < 0 {
		return false
	}
	if values[i] == "" {
		values[i] = strings.TrimSpace(value)
	}
	return true
}

func (values adminPasswordValues) effective() (key, value string) {
	for i, key := range adminPasswordEnvKeys {
		if value := cmp.Or(firstEnv(key), values[i]); value != "" {
			return key, value
		}
	}
	return "", ""
}

// PersistAdminPassword only writes changes that won't be overridden on restart.
func (c Config) PersistAdminPassword(password string) (string, error) {
	if firstEnv(adminPasswordEnvKey) != "" {
		return "", fmt.Errorf("%w：%s 由进程环境注入，请在启动配置中修改并重启", ErrAdminPasswordEnvConflict, adminPasswordEnvKey)
	}
	files := c.adminPasswordEnvFiles
	if len(files.paths) == 0 {
		files = currentDotEnvFiles()
	}
	path := files.writePath()
	if password == "" {
		target, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		// 模拟把目标文件的主密码置空；其它文件和旧变量仍按启动顺序回退。
		var remaining adminPasswordValues
		if _, err := loadDotEnv(files, func(path, key, value string) error {
			if path != target || adminPasswordEnvName(key) != adminPasswordEnvKey {
				remaining.collect(key, value)
			}
			return nil
		}); err != nil {
			return "", err
		}
		if key, _ := remaining.effective(); key != "" {
			return "", fmt.Errorf("%w：%s 会在重启后恢复密码，请先从其他 .env 或启动环境移除该设置", ErrAdminPasswordEnvConflict, key)
		}
	}
	return path, UpsertEnvFile(path, map[string]string{adminPasswordEnvKey: password})
}
