package config

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"
)

const adminPasswordEnvKey = "CODEBUDDY_PROXY_ADMIN_PASSWORD"

var adminPasswordEnvKeys = [...]string{adminPasswordEnvKey, "CURSOR_DIRECT_ADMIN_PASSWORD", "CURSOR_GATEWAY_ADMIN_PASSWORD"}

// ErrAdminPasswordEnvConflict means another source would override the change on restart.
var ErrAdminPasswordEnvConflict = errors.New("管理台密码无法持久化")

const minAdminPasswordLen = 8

var weakAdminPasswords = map[string]struct{}{
	"password":      {},
	"password1":     {},
	"password123":   {},
	"passw0rd":      {},
	"p@ssw0rd":      {},
	"12345678":      {},
	"123456789":     {},
	"1234567890":    {},
	"11111111":      {},
	"00000000":      {},
	"qwertyui":      {},
	"qwertyuiop":    {},
	"qwerty123":     {},
	"admin123":      {},
	"admin1234":     {},
	"administrator": {},
	"abc12345":      {},
	"iloveyou":      {},
}

// ValidateAdminPassword 校验管理员设置的新密码。空字符串表示关闭登录，始终允许。
func ValidateAdminPassword(password string) error {
	if password == "" {
		return nil
	}
	if utf8.RuneCountInString(password) < minAdminPasswordLen {
		return fmt.Errorf("管理台密码至少需要 %d 个字符", minAdminPasswordLen)
	}
	first := true
	var prev rune
	allSame := true
	for _, r := range password {
		if first {
			prev, first = r, false
			continue
		}
		if r != prev {
			allSame = false
			break
		}
	}
	if allSame {
		return errors.New("管理台密码不能由重复字符组成")
	}
	if _, weak := weakAdminPasswords[strings.ToLower(password)]; weak {
		return errors.New("管理台密码过于常见，请使用更强的密码")
	}
	return nil
}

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
	if err := ValidateAdminPassword(password); err != nil {
		return "", err
	}
	if firstEnv(adminPasswordEnvKey) != "" {
		return "", fmt.Errorf("%w：%s 由进程环境注入，请在启动配置中修改并重启", ErrAdminPasswordEnvConflict, adminPasswordEnvKey)
	}
	files := c.adminPasswordEnvFiles
	if len(files.paths) == 0 {
		files = currentDotEnvFiles()
	}
	path := files.writePath()
	// 冲突检查与写盘是同一事务：整个读-判-写过程都必须持有统一写锁，
	// 否则其它配置写入或并发改密会在检查之后插入，导致重启回退到旧密码。
	envFileMu.Lock()
	defer envFileMu.Unlock()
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
	return path, upsertEnvFileLocked(path, map[string]string{adminPasswordEnvKey: password})
}
