export type ClientSnippetId = 'codex' | 'opencode' | 'cursor' | 'claude' | 'curl' | 'python';

export interface ClientSnippetOption {
  id: ClientSnippetId;
  label: string;
  hint: string;
}

export const CLIENT_SNIPPET_OPTIONS: ClientSnippetOption[] = [
  { id: 'codex', label: 'Codex CLI', hint: '通过 /v1/responses 直连，支持工具调用与 web_search' },
  { id: 'opencode', label: 'OpenCode', hint: '通过 OpenAI Compatible Provider 直连' },
  { id: 'cursor', label: 'Cursor', hint: '在 Models 设置中覆盖 OpenAI Base URL' },
  { id: 'claude', label: 'Claude Code', hint: '原生直连 /v1/messages，支持工具调用与流式' },
  { id: 'curl', label: 'cURL', hint: '终端最小联通验证命令' },
  { id: 'python', label: 'Python SDK', hint: '标准 OpenAI Python 客户端' },
];

export function buildClientSnippet(
  id: ClientSnippetId,
  baseUrl: string,
  model: string,
  apiKeyHint: string,
): string {
  const base = (baseUrl || 'http://127.0.0.1:32126/v1').replace(/\/$/, '');
  const m = model || 'auto';
  const key = apiKeyHint || '你的网关APIKey';
  const origin = base.replace(/\/v1$/, '');

  switch (id) {
    case 'codex':
      return `# ~/.codex/config.toml
model_provider = "buddy-proxy"
model = "${m}"

[model_providers.buddy-proxy]
name = "Buddy Proxy"
base_url = "${base}"
wire_api = "responses"
env_key = "CODEBUDDY_PROXY_API_KEY"

# 终端执行：
# export CODEBUDDY_PROXY_API_KEY="${key}"
# codex "帮我看看这个仓库的结构"`;

    case 'opencode':
      return `// ~/.config/opencode/opencode.json
{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "buddy-proxy": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "Buddy Proxy",
      "options": {
        "baseURL": "${base}",
        "apiKey": "{env:CODEBUDDY_PROXY_API_KEY}"
      },
      "models": {
        "${m}": { "name": "${m}" }
      }
    }
  },
  "model": "buddy-proxy/${m}"
}`;

    case 'cursor':
      return `// Cursor Settings -> Models -> OpenAI API Key
Override OpenAI Base URL: ${base}
OpenAI API Key:           ${key}
Model:                    ${m}（或「模型与路由」编目中的任意模型 ID）`;

    case 'claude':
      // Claude Code 把 base URL 的 /v1 自己补上，这里给到协议头 + 主机即可。
      return `# Claude Code 原生 Anthropic Messages 协议，直连网关 /v1/messages。
# 终端执行：
export ANTHROPIC_BASE_URL="${origin}"
export ANTHROPIC_AUTH_TOKEN="${key}"
export ANTHROPIC_MODEL="${m}"
export ANTHROPIC_SMALL_FAST_MODEL="${m}"

# 模型名可用编目中的任意模型 ID，或带区域前缀：cn:模型ID / global:模型ID
claude "帮我看看这个仓库的结构"`;

    case 'curl':
      return `curl ${base}/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{
    "model": "${m}",
    "stream": true,
    "messages": [{"role": "user", "content": "你好，请做个连通性测试"}]
  }'`;

    case 'python':
      return `from openai import OpenAI

client = OpenAI(
    base_url="${base}",
    api_key="${key}",
)

resp = client.chat.completions.create(
    model="${m}",
    messages=[{"role": "user", "content": "Hello Buddy Proxy!"}],
)
print(resp.choices[0].message.content)`;
  }
}
