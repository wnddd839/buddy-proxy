# Buddy Proxy v0.10.1

- 修复 [#90](https://github.com/wnddd839/buddy-proxy/issues/90)。通过普通 HTTP 内网地址打开管理台时，刷新、查余额、自动签到和模型路由可正常提供同源信息。只向同源接口发送站点根地址，跨站检查保持不变。
- 合并 [@240xu](https://github.com/240xu) 的 [#91](https://github.com/wnddd839/buddy-proxy/pull/91)。Docker 管理台可检查官方版本，并复制宿主机更新命令。容器不会自行替换程序或访问 Docker socket。

## 升级

二进制部署可使用管理台更新，或按平台下载并核对 `SHA256SUMS.txt`。保留现有配置和数据，升级后重新加载页面。反向代理如改写 Host，仍需将 `CODEBUDDY_PROXY_PUBLIC_BASE_URL` 配置为浏览器实际访问的地址。

使用官方镜像 `ghcr.io/wnddd839/buddy-proxy:v0.10.1` 时，在宿主机的 Compose 目录执行 `docker compose pull && docker compose up -d --no-build`。固定版本的部署请先修改镜像标签。

[查看本次全部变更](https://github.com/wnddd839/buddy-proxy/compare/v0.10.0...v0.10.1)
