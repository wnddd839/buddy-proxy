# Buddy Proxy v0.10.0

## 规范化模型目录、成长自动任务、用户画像与全面加固

- **规范化模型目录与免费模型保护（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：统一严格定价分类并按模型族归并 `-paid`/`-sg`/`-free` 变体，零消耗统一暴露为 `<base>-free`、付费暴露为 `<base>`，网关按站点和产品隔离翻译真实上游 ID；国际站补齐 WorkBuddy 桌面 `/v3/config` 与整日促销/试用模型；免费模型选号豁免积分下限与额度冷却；冷启动/切产品自动加载别名，限免转收费时自动清理旧 `-free` 别名并拒绝误路由到收费模型。
- **签到与成长中心自动任务（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)、[#80](https://github.com/wnddd839/buddy-proxy/issues/80)）**：修复 48 小时签到计数按北京时间自然日去重（上限 2）与跨零点调度；国内新账号自动加入自动签到，全部账号支持账号级手动签到；新增成长中心自动兑换奖励与自动点亮「今日活跃」（默认关闭，可在签到页开启）。
- **计费资源包过滤（[#86](https://github.com/wnddd839/buddy-proxy/pull/86)、[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：过滤 `CapacityUnit=point` 等非积分资源点包，修复 Credits 余额虚高与误判不限量；同时保留上游缺失/空 `Accounts` 报错保护，避免误将异常响应当 0 余额封锁号池。
- **WorkBuddy 用户画像、企业分流与 WireProfile（[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：支持脱敏用户画像拉取/回填、身份漂移拦截（`IdentityGuard`）与旧 PII 清理；企业号自动走企业用量端点并跳过消费者签到/成长接口；新增可选 `CODEBUDDY_WIRE_PROFILE=workbuddy-cli`（默认保持 `legacy` 不变）。
- **指纹、DNS 与安全/并发加固（[#87](https://github.com/wnddd839/buddy-proxy/pull/87)、[#76](https://github.com/wnddd839/buddy-proxy/pull/76)、[#81](https://github.com/wnddd839/buddy-proxy/pull/81)、[#88](https://github.com/wnddd839/buddy-proxy/pull/88)）**：
  - 收录国内站 dsh Web GUI 的 11128 指纹句；
  - 修复 Android/Termux 缺失 `/etc/resolv.conf` 时的 DNS 回退；
  - 全面修复安全与并发问题（出口与签到日志凭据脱敏、管理台安全响应头/CSRF/IP 失败退避与密码强度校验、账号池/路由/签到写盘竞态修复、Windows `atomicwrite` 并发重命名重试、SSE 上限与非 chat 看门狗、前端竞态与可访问性优化）；
  - 新增 `.mailmap` 归并贡献者记录与轻量浏览器冒烟脚本。

## 下载与升级

- 二进制部署可在管理台侧边栏「检查更新 / 更新并重启」，也可手动更换对应平台的文件。提供 Windows x64、Linux amd64/arm64/armv7/armv6、macOS arm64/amd64 七种二进制，随附 `SHA256SUMS.txt`。
- Docker 镜像：`ghcr.io/wnddd839/buddy-proxy:v0.10.0`，由标签触发 GitHub Actions 发布。
- 不需要迁移账号池、签到配置或历史用量。`default.env.example` 仅为参考，请勿覆盖现有配置。

## 致谢

- 感谢 [@240xu](https://github.com/240xu) 在 [#88](https://github.com/wnddd839/buddy-proxy/pull/88)、[#87](https://github.com/wnddd839/buddy-proxy/pull/87)、[#81](https://github.com/wnddd839/buddy-proxy/pull/81) 与 [#80](https://github.com/wnddd839/buddy-proxy/issues/80) 的大量实现、实弹取证与审计修复。
- 感谢 [@Chu-Tong](https://github.com/Chu-Tong) 在 [#86](https://github.com/wnddd839/buddy-proxy/pull/86) 修复非积分资源点包虚高余额问题。
- 感谢 [@xm999n](https://github.com/xm999n) 在 [#76](https://github.com/wnddd839/buddy-proxy/pull/76) 提供 Android/Termux DNS 回退修复。

完整变更：[v0.9.1…v0.10.0](https://github.com/wnddd839/buddy-proxy/compare/v0.9.1...v0.10.0)。
