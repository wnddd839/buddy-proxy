package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wnddd839/codebuddy-proxy/internal/atomicwrite"
)

// envFileMu 串行化本进程内所有 .env 写入事务（含读-改-写与回滚）。
var envFileMu sync.Mutex

// LoadDotEnv 从就近 env 文件加载 KEY=VALUE 到进程环境。
// 已存在且非空的环境变量不会被覆盖；空值视为未设置，允许文件回填。
//
// 搜索顺序：
//  1. CODEBUDDY_PROXY_ENV_FILE（若设置）
//  2. ./.env（当前工作目录）
//  3. ../.env（从子目录运行时即仓库根目录）
//  4. <可执行文件目录>/.env
//  5. ~/.codebuddy/proxy.env（与账号池同目录，双击/换目录启动仍固定）
func LoadDotEnv() ([]string, error) {
	return loadDotEnv(currentDotEnvFiles(), setDotEnvValue)
}

type dotEnvFiles struct {
	paths    []string
	explicit bool
}

func currentDotEnvFiles() dotEnvFiles {
	paths := envFileCandidates()
	if custom := strings.TrimSpace(os.Getenv("CODEBUDDY_PROXY_ENV_FILE")); custom != "" {
		return dotEnvFiles{paths: append([]string{expandHome(custom)}, paths...), explicit: true}
	}
	return dotEnvFiles{paths: paths}
}

func loadDotEnv(files dotEnvFiles, apply func(path, key, value string) error) (loaded []string, err error) {
	seen := map[string]struct{}{}
	for _, path := range files.paths {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			continue
		}
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		info, statErr := os.Stat(abs)
		if statErr != nil || info.IsDir() {
			continue
		}
		if loadErr := loadDotEnvFile(abs, apply); loadErr != nil {
			return loaded, fmt.Errorf("load %s: %w", abs, loadErr)
		}
		loaded = append(loaded, abs)
	}
	return loaded, nil
}

func loadDotEnvFile(path string, apply func(path, key, value string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	// 允许较长值（如 JWT），避免 scanner 失败。
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		value = strings.TrimSpace(value)
		value = unquoteEnvValue(value)
		if value == "" {
			continue
		}
		if err := apply(path, key, value); err != nil {
			return fmt.Errorf("line %d: set %s: %w", lineNo, key, err)
		}
	}
	return scanner.Err()
}

func setDotEnvValue(_ string, key, value string) error {
	// 不覆盖已有非空进程环境变量；空字符串视为未设置。
	if strings.TrimSpace(os.Getenv(key)) != "" {
		return nil
	}
	return os.Setenv(key, value)
}

func unquoteEnvValue(value string) string {
	if len(value) < 2 {
		return value
	}
	if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
		inner := value[1 : len(value)-1]
		if value[0] == '"' {
			// Decode once so an escaped backslash cannot become a CR/LF escape.
			inner = strings.NewReplacer(
				`\\`, `\`,
				`\"`, `"`,
				`\n`, "\n",
				`\r`, "\r",
			).Replace(inner)
		}
		return inner
	}
	// 无引号值去掉行内注释：KEY=val # comment
	if i := strings.Index(value, " #"); i >= 0 {
		return strings.TrimSpace(value[:i])
	}
	return value
}

// DefaultEnvFilePath 与账号池同目录，默认 ~/.codebuddy/proxy.env。
func DefaultEnvFilePath() string {
	return filepath.Join(filepath.Dir(defaultAccountsPath()), "proxy.env")
}

// ResolveEnvFilePath 决定生成配置写入哪个 env 文件。
// 已有 .env / proxy.env 则原地更新；都不存在时写入 DefaultEnvFilePath，避免换启动目录就换一把 Key。
func ResolveEnvFilePath() string {
	return currentDotEnvFiles().writePath()
}

func (files dotEnvFiles) writePath() string {
	if files.explicit {
		return files.paths[0]
	}
	for _, path := range files.paths {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return files.paths[len(files.paths)-1]
}

func envFileCandidates() []string {
	out := make([]string, 0, 4)
	if cwd, err := os.Getwd(); err == nil {
		out = append(out, filepath.Join(cwd, ".env"))
		if abs, absErr := filepath.Abs(filepath.Join(cwd, "..", ".env")); absErr == nil {
			out = append(out, abs)
		}
	}
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), ".env"))
	}
	out = append(out, DefaultEnvFilePath())
	return out
}

// UpsertEnvFile 写入/更新 .env 键值（不存在则创建），保留其它行与注释。
// 安全时可不写引号。
func UpsertEnvFile(path string, values map[string]string) error {
	if path == "" {
		return fmt.Errorf("empty env file path")
	}
	envFileMu.Lock()
	defer envFileMu.Unlock()
	return upsertEnvFileLocked(path, values)
}

// upsertEnvFileLocked 要求调用方已持有 envFileMu。
func upsertEnvFileLocked(path string, values map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil && !os.IsExist(err) {
		// 目录可能是 "."，忽略即可。
		if filepath.Dir(path) != "." {
			return err
		}
	}

	existing := []string{}
	if raw, err := os.ReadFile(path); err == nil {
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		existing = strings.Split(text, "\n")
		// 去掉 split 产生的尾部空段。
		if len(existing) > 0 && existing[len(existing)-1] == "" {
			existing = existing[:len(existing)-1]
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	pending := map[string]string{}
	for k, v := range values {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		pending[k] = strings.TrimSpace(v)
	}

	out := make([]string, 0, len(existing)+len(pending)+2)
	seen := map[string]struct{}{}
	for _, line := range existing {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, "=") {
			out = append(out, line)
			continue
		}
		work := trimmed
		if strings.HasPrefix(work, "export ") {
			work = strings.TrimSpace(strings.TrimPrefix(work, "export "))
		}
		key, _, ok := strings.Cut(work, "=")
		if !ok {
			out = append(out, line)
			continue
		}
		key = strings.TrimSpace(key)
		if _, writingPassword := pending[adminPasswordEnvKey]; writingPassword && adminPasswordEnvName(key) == adminPasswordEnvKey {
			key = adminPasswordEnvKey
		}
		if val, hit := pending[key]; hit {
			out = append(out, key+"="+escapeEnvValue(val))
			seen[key] = struct{}{}
			continue
		}
		out = append(out, line)
	}

	// 追加缺失的键。
	ordered := []string{
		"CODEBUDDY_PROXY_API_KEY",
		"CODEBUDDY_PROXY_API_KEYS",
		adminPasswordEnvKey,
		"CODEBUDDY_PROXY_REQUIRE_API_KEY",
		"CODEBUDDY_SITE",
		"CODEBUDDY_PRODUCT",
		"CODEBUDDY_BASE_URL",
		"CODEBUDDY_INTERNET_ENVIRONMENT",
	}
	for _, key := range ordered {
		if _, ok := seen[key]; ok {
			continue
		}
		val, ok := pending[key]
		if !ok {
			continue
		}
		out = append(out, key+"="+escapeEnvValue(val))
		seen[key] = struct{}{}
	}
	for key, val := range pending {
		if _, ok := seen[key]; ok {
			continue
		}
		out = append(out, key+"="+escapeEnvValue(val))
	}

	content := strings.Join(out, "\n") + "\n"
	return atomicwrite.Write(path, []byte(content), 0o600)
}

// RestoreEnvFile 原子恢复 .env 快照（existed=false 表示回滚时应删除文件），
// 与 UpsertEnvFile 共用同一把进程内写锁。
func RestoreEnvFile(path string, data []byte, existed bool) error {
	if path == "" {
		return fmt.Errorf("empty env file path")
	}
	envFileMu.Lock()
	defer envFileMu.Unlock()
	if !existed {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return atomicwrite.Write(path, data, 0o600)
}

func escapeEnvValue(value string) string {
	if value == "" {
		return ""
	}
	if strings.ContainsAny(value, " \t#\"'`\r\n") {
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		// The loader is line-based: a literal CR/LF inside the quotes would
		// split one KEY=value into several lines, silently dropping the part
		// after the break (for example a bound API key's site suffix).
		escaped = strings.ReplaceAll(escaped, "\r", `\r`)
		escaped = strings.ReplaceAll(escaped, "\n", `\n`)
		return `"` + escaped + `"`
	}
	return value
}
