/** API 请求错误：保留 HTTP status、业务 code 与完整响应 data（如 identity_mismatch 携带的 account）。 */
export class ApiRequestError extends Error {
  status: number;
  code?: string;
  data?: unknown;

  constructor(
    message: string,
    opts: { status?: number; code?: string; data?: unknown } = {},
  ) {
    super(message);
    this.name = 'ApiRequestError';
    this.status = opts.status ?? 0;
    this.code = opts.code;
    this.data = opts.data;
  }
}

function extractErrorCode(data: unknown): string | undefined {
  if (!data || typeof data !== 'object') return undefined;
  const obj = data as Record<string, unknown>;
  if (typeof obj.code === 'string' && obj.code.trim()) return obj.code.trim();
  const err = obj.error;
  if (err && typeof err === 'object') {
    const nested = (err as Record<string, unknown>).code;
    if (typeof nested === 'string' && nested.trim()) return nested.trim();
  }
  return undefined;
}

export async function apiRequest<T = unknown>(
  path: string,
  opts: RequestInit = {},
  timeoutMs = 20000,
): Promise<T> {
  const headers: Record<string, string> = {
    'content-type': 'application/json',
    ...((opts.headers as Record<string, string>) || {}),
  };
  // 管理接口都是本机/内网调用：20s 足够。没有超时时请求一挂死，
  // 页面就永远停在「加载中…」，既不报错也不恢复。
  const ctrl = new AbortController();
  const timer = window.setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const res = await fetch(path, {
      ...opts,
      headers,
      credentials: 'same-origin',
      // 普通 HTTP 内网没有 Sec-Fetch-Site，仅向同源接口发送站点根地址作为来源。
      referrer: window.isSecureContext ? '' : window.location.origin,
      referrerPolicy: 'same-origin',
      signal: opts.signal ?? ctrl.signal,
    });
    const text = await res.text();
    let data: Record<string, unknown> = {};
    if (text) {
      try {
        data = JSON.parse(text) as Record<string, unknown>;
      } catch {
        throw new ApiRequestError(
          res.ok
            ? `响应不是 JSON（可能是网关错误页）：${text.slice(0, 120)}`
            : `HTTP ${res.status}（响应不是 JSON，可能是网关错误页）：${text.slice(0, 120)}`,
          { status: res.status, code: 'invalid_json', data: text.slice(0, 120) },
        );
      }
    }
    // 200 + {"ok":false} 也是失败：这类响应如果当成功，界面会显示
    // 「已保存」并继续用旧数据，属于本分支最忌讳的静默失效。
    if (data && typeof data === 'object' && (data as { ok?: unknown }).ok === false) {
      const err = (data as { error?: unknown }).error;
      throw new ApiRequestError(typeof err === 'string' && err ? err : '请求返回 ok:false', {
        status: res.status,
        code: extractErrorCode(data),
        data,
      });
    }
    if (!res.ok) {
      const errObj = data?.error as { message?: string } | string | undefined;
      const msg =
        (typeof errObj === 'object' && errObj?.message) ||
        (typeof data?.message === 'string' && data.message) ||
        (typeof errObj === 'string' && errObj) ||
        `HTTP ${res.status}`;
      throw new ApiRequestError(msg, {
        status: res.status,
        code: extractErrorCode(data),
        data,
      });
    }
    return data as T;
  } catch (e) {
    if ((e as { name?: string })?.name === 'AbortError') {
      throw new ApiRequestError(`请求超时（${Math.round(timeoutMs / 1000)}s）：${path}`, {
        status: 0,
        code: 'timeout',
      });
    }
    throw e;
  } finally {
    window.clearTimeout(timer);
  }
}

/**
 * 更新请求单独使用 AbortController 超时控制：
 * 重启交接期间旧连接可能长时间挂起，默认 3 秒用于本地轮询，检查 Release 时放宽至 30 秒。
 */
export async function updateFetch<T = unknown>(
  path: string,
  opts: RequestInit = {},
  timeoutMs = 3000,
): Promise<T> {
  const ctrl = new AbortController();
  const timer = window.setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const res = await fetch(path, {
      ...opts,
      credentials: 'same-origin',
      signal: ctrl.signal,
    });
    const text = await res.text();
    let data: Record<string, unknown> = {};
    if (text) {
      try {
        data = JSON.parse(text) as Record<string, unknown>;
      } catch {
        throw new Error(`响应不是 JSON（可能是网关错误页）：${text.slice(0, 120)}`);
      }
    }
    if (!res.ok) {
      const errObj = data?.error as { message?: string } | string | undefined;
      const msg =
        (typeof errObj === 'object' && errObj?.message) ||
        (typeof data?.message === 'string' && data.message) ||
        (typeof errObj === 'string' && errObj) ||
        `HTTP ${res.status}`;
      throw new Error(msg);
    }
    return data as T;
  } catch (e: unknown) {
    if (e instanceof DOMException && e.name === 'AbortError') {
      throw new Error(`请求超时（${Math.round(timeoutMs / 1000)} 秒）`);
    }
    if (e instanceof Error && e.name === 'AbortError') {
      throw new Error(`请求超时（${Math.round(timeoutMs / 1000)} 秒）`);
    }
    throw e;
  } finally {
    window.clearTimeout(timer);
  }
}

export async function copyToClipboard(text: string): Promise<void> {
  const value = String(text || '');
  if (!value) throw new Error('内容为空');
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(value);
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = value;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  document.execCommand('copy');
  ta.remove();
}
