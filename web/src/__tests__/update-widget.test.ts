import { describe, expect, it } from 'vitest';
import { updateStateMessage } from '@/components/layout/UpdateWidget';

describe('Docker update guidance', () => {
  it('容器模式保留更新检查结果并展示宿主机更新命令', () => {
    const message = updateStateMessage({
      mode: 'docker',
      available: true,
      latest: 'v0.11.0',
      command: 'docker compose pull && docker compose up -d',
    });
    expect(message).toContain('v0.11.0');
    expect(message).toContain('docker compose pull && docker compose up -d');
  });

  it('容器模式无更新时仍显示最新版本，二进制模式保持原提示', () => {
    expect(updateStateMessage({ mode: 'docker', latest: 'v0.11.0' })).toBe('已是最新版本');
    const custom = updateStateMessage({ mode: 'docker', current: 'v0.10.0-local', latest: 'v0.10.0' });
    expect(custom).toContain('当前版本 v0.10.0-local');
    expect(custom).toContain('docker compose pull && docker compose up -d --no-build');
    expect(updateStateMessage({ mode: 'binary', available: true, latest: 'v0.11.0' })).toBe('可更新至 v0.11.0');
    expect(updateStateMessage({ mode: 'unsupported', message: '源码/dev 构建不支持自更新' })).toBe('源码/dev 构建不支持自更新');
  });
});
