# Buddy Proxy v0.9.1

## 签到统计、同站备用链与上游思考档位

- **签到统计（[#83](https://github.com/wnddd839/buddy-proxy/issues/83)）**：普通刷新和强制刷新都能看到今日签到状态、48 小时次数及下次签到时间。未启用签到规则的账号不再计入自动签到统计；确认已签到时统一显示「今日已签到」。
- **模型路由（[#82](https://github.com/wnddd839/buddy-proxy/issues/82)）**：同一个源模型可以保存同站点的多个不同目标模型作为有序备用链，完全重复的规则仍会被拒绝。
- **请求明细（[#80](https://github.com/wnddd839/buddy-proxy/issues/80)）**：「上游思考档位」显示每次尝试实际发送的 `reasoning_effort`，重试按顺序列出。「未传档位」表示该次未发此字段，旧记录显示「—」。悬停可对比客户端档位和已记录的思考 Token。这个功能修复了旧统计推算不准的问题，不改变档位映射策略，也不能证明上游采用了哪个档位。

## 下载与升级

- 二进制部署可在管理台侧边栏「检查更新 / 更新并重启」，也可手动更换对应平台的文件。提供 Windows x64、Linux amd64/arm64/armv7/armv6、macOS arm64/amd64 七种二进制，随附 `SHA256SUMS.txt`。
- Docker 镜像：`ghcr.io/wnddd839/buddy-proxy:v0.9.1`，由标签触发 GitHub Actions 发布。
- 不需要迁移账号池、签到配置或历史用量。`default.env.example` 仅供参考，请勿覆盖现有配置。

完整变更：[v0.9.0…v0.9.1](https://github.com/wnddd839/buddy-proxy/compare/v0.9.0...v0.9.1)。
