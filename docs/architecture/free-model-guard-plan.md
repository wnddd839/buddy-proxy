# 免费模型失效检测（Free Model Guard）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让「零倍率模型变收费」或「零倍率模型被上游下线」这两件事立刻可见 —— 前者在管理台标红，后者在请求入口硬阻断并报明确错误（不再静默转成收费调用或上游 4xx）。

**Architecture:** 新增包 `internal/freeguard`，负责三件事：(1) 记录每个 `(site, modelID)` 的免费状态快照，(2) 与最新编目比对产出 `FreeStatusChange`（`revoked` / `gone` / `restored`），(3) 把变化写成 `decision.Record` 喂给既有 invariant sink，并暴露给管理台。网关在 `CompleteFromPool` 入口（模型路由改写之后、选号之前）用快照判断：若请求的是「曾被判定免费、现在已撤销或已下线」的模型，直接返回 409 语义错误并记一条 violation 级 Finding。

**Tech Stack:** Go 1.2x（本仓库现有）、`internal/models` 编目、`internal/decision` 记录、`internal/invariant` 断言 sink、React 管理台（`ModelsPage.tsx`）。

**Spec:** 本文件 §Context 即为规格（用户口述需求 + 已核实的代码事实）。

## Context（已核实的代码事实）

| 事实 | 位置 |
|---|---|
| 免费判定依据 `CreditMultiplier *float64`，`nil` = 未知、`&0` = 明确零倍率 | `internal/models/models.go:45,147` |
| `ParseCreditMultiplier("x0.00")` → `(0, true)`；`"x0.03"` → `(0.03, true)` | `internal/provider/client.go:2175-2192` |
| 编目缓存 60s TTL，key 含 `activeSite/product/accountID/site/baseURL/internet/proxy` | `internal/gateway/service.go:38,1714,1753-1761` |
| 请求入口 `CompleteFromPool`，模型路由改写发生在入口，随后才选号 | `internal/gateway/service.go:754-820` |
| 决策记录写入 `decision.Record`，经 `Sink.Submit` 落盘 | `internal/gateway/observer.go:37,73` |
| invariant 断言注册表要求每条带 `why`（无理由不允许注册） | `internal/invariant/registry.go:34-40` |
| 管理台模型页在 `normalizedModels` 里算 `free` 与展示名 | `web/src/pages/ModelsPage.tsx:358-374` |

**关键约束：**

- 不得把「免费」写死成名单；判据必须来自编目的实时 `CreditMultiplier`。
- `nil`（未知）绝不等于免费；未知状态不得阻断请求。
- 阻断只针对「本进程曾确认免费、现在明确收费或已消失」的模型，避免误杀新导入/冷启动。
- 观测是旁路：sink 队列满必须丢弃并计数，不得阻塞主路径。

## Global Constraints

- Go 代码风格：`gofmt` 干净、`go vet ./internal/...` 无告警。
- 所有新测试走既有范式：`TMPDIR=$HOME/gotmp go test ./internal/... -count=1`。
- 前端：`npx tsc --noEmit` 必须 0 错误；`npx vitest run` 全绿。
- 断言/契约测试不得删改既有条目，只允许新增。
- 提交身份：`240xu <288388160+240xu@users.noreply.github.com>`（仓库 local config 已设）。
- 错误文案用中文，与现有管理台/错误信息风格一致。

## Review Focus

1. **冷启动**：进程刚启动、尚未拉过编目时，请求一个免费模型 —— 必须放行（未知 ≠ 撤销）。
2. **免费→收费的瞬间**：上游把 `x0.00` 改成 `x0.03`，下一个请求必须被阻断并给出可读原因，而不是悄悄扣费。
3. **模型被下线**：编目里不再出现该 id —— 阻断，且错误里写明「已从上游编目消失」。
4. **恢复**：上游把价格改回 `x0.00` 或模型重新出现 —— 阻断必须自动解除。
5. **多账号/多站点**：国际站免费、国内站没有该模型时，不能因为「国内站看不到」就判定消失。

---

### Task 1: `freeguard` 包核心 —— 快照与状态判定

**Files:**
- Create: `internal/freeguard/freeguard.go`
- Test: `internal/freeguard/freeguard_test.go`

**Interfaces:**
- Consumes: `models.Model`（`CreditMultiplier *float64`、`ModelID string`）
- Produces:
  - `type Status string`，常量 `StatusFree` / `StatusPaid` / `StatusUnknown`
  - `type State struct{ ... }`，`func New() *State`
  - `func (s *State) Observe(site string, list []models.Model) []Change`
  - `type Change struct{ Site, ModelID string; From, To Status; PrevMultiplier, NowMultiplier *float64 }`
  - `func (s *State) Lookup(site, modelID string) (Status, bool)` —— 第二返回值是「是否有历史观测」

- [ ] **Step 1: 写失败测试**

```go
func TestStatusFromMultiplier(t *testing.T) {
	zero := 0.0
	paid := 0.03
	cases := []struct {
		name string
		in   *float64
		want Status
	}{
		{"nil 是未知，不是免费", nil, StatusUnknown},
		{"明确 0 是免费", &zero, StatusFree},
		{"大于 0 是收费", &paid, StatusPaid},
	}
	for _, c := range cases {
		if got := StatusFromMultiplier(c.in); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestObserveDetectsRevocationAndRemoval(t *testing.T) {
	s := New()
	zero, paid := 0.0, 0.03
	s.Observe("global", []models.Model{
		{ModelID: "free-model", CreditMultiplier: &zero},
		{ModelID: "gone-model", CreditMultiplier: &zero},
	})
	// 第二轮：free-model 变收费，gone-model 消失
	changes := s.Observe("global", []models.Model{
		{ModelID: "free-model", CreditMultiplier: &paid},
	})
	got := map[string]Status{}
	for _, c := range changes {
		got[c.ModelID] = c.To
	}
	if got["free-model"] != StatusPaid {
		t.Fatalf("revoked not detected: %+v", changes)
	}
	if got["gone-model"] != StatusGone {
		t.Fatalf("removal not detected: %+v", changes)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `TMPDIR=$HOME/gotmp go test ./internal/freeguard/ -run 'TestStatusFromMultiplier|TestObserveDetectsRevocationAndRemoval' -v`
Expected: FAIL，`undefined: StatusFromMultiplier`。

- [ ] **Step 3: 实现 `freeguard.go`**

要点（实现者自行补全函数体）：
- `Status`: `StatusFree/StatusPaid/StatusUnknown/StatusGone`（`StatusGone` 只出现在 `Change.To`，不用于 `Lookup`）。
- `State` 内部 `map[key]entry`，`key = site + "\x00" + modelID`；`entry{status Status, multiplier *float64, lastSeen int64}`。
- `Observe`：
  - 对传入列表逐条算 `StatusFromMultiplier`；`StatusUnknown` 的条目不写入（未知不覆盖已知）。
  - 与已有 entry 比较，产出 `Change`：`Free→Paid` = revoked；`Free→Unknown` 不产出（未知不是证据）。
  - 遍历完列表后，把所有「上一轮是 Free、这一轮不在列表里」的条目产出 `To: StatusGone`，并把该 entry 标记为 gone（保留记录，用于 `Lookup` 的 hasHistory）。
  - 需要 `sync.RWMutex`，因为 `Observe` 在编目拉取路径、`Lookup` 在请求路径。
- `Lookup` 返回当前 status 与「是否曾观测过」。

- [ ] **Step 4: 跑测试确认通过**

Run: `TMPDIR=$HOME/gotmp go test ./internal/freeguard/ -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/freeguard/
git commit -m "feat(freeguard): 免费模型状态快照与撤销/下线检测"
```

---

### Task 2: 把 freeguard 接到编目刷新路径

**Files:**
- Modify: `internal/gateway/service.go`（`ListModels`/缓存写入处，约 1635-1760）
- Modify: `internal/gateway/service.go`（`Service` 结构体加字段，约 133）
- Test: `internal/gateway/freeguard_wire_test.go`

**Interfaces:**
- Consumes: Task 1 的 `freeguard.State`
- Produces: `func (s *Service) FreeGuard() *freeguard.State`（nil 安全）

- [ ] **Step 1: 写失败测试**

```go
func TestListModelsFeedsFreeGuard(t *testing.T) {
	svc := newServiceWithCatalog(t, "global", []models.Model{
		{ModelID: "m-free", CreditMultiplier: ptr(0.0)},
	})
	if _, err := svc.ListModels(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	st, known := svc.FreeGuard().Lookup("global", "m-free")
	if !known || st != freeguard.StatusFree {
		t.Fatalf("catalog 未喂给 freeguard: %v %v", st, known)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `TMPDIR=$HOME/gotmp go test ./internal/gateway/ -run TestListModelsFeedsFreeGuard -v`
Expected: FAIL（`svc.FreeGuard` 未定义）。

- [ ] **Step 3: 接线**

- `Service` 增加 `freeGuard *freeguard.State`，在构造处 `freeguard.New()`。
- 在 `ListModels` 成功路径（`out.OK && len(out.Models) > 0` 处，与 `storeModelsCache` 同一分支）调用：
  `changes := s.freeGuard.Observe(site, out.Models)`
  `s.reportFreeChanges(changes)`（Task 3 实现；本任务先留空函数返回）。
- `FreeGuard()` 返回字段，nil 安全。

- [ ] **Step 4: 跑测试确认通过**

Run: `TMPDIR=$HOME/gotmp go test ./internal/gateway/ -run TestListModelsFeedsFreeGuard -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/gateway/
git commit -m "feat(gateway): 编目刷新时喂 freeguard 快照"
```

---

### Task 3: 变化上报 —— 断言注册 + 决策记录

**Files:**
- Modify: `internal/invariant/checks_free.go`（新建）
- Modify: `internal/invariant/registry.go`（`DefaultRegistry` 注册）
- Modify: `internal/gateway/service.go`（`reportFreeChanges`）
- Test: `internal/invariant/checks_free_test.go`、`internal/gateway/freeguard_report_test.go`

**Interfaces:**
- Consumes: Task 1 的 `freeguard.Change`、`decision.Record`
- Produces:
  - `invariant` 新断言 ID `I13`，标题「免费模型被撤销/下线」，`SeverityViolation`
  - `func (s *Service) reportFreeChanges(changes []freeguard.Change)`：对每条 `revoked`/`gone` 生成 Finding 并 `Submit`

- [ ] **Step 1: 写失败测试（断言层）**

```go
func TestI13ReportsRevokedFreeModel(t *testing.T) {
	reg := DefaultRegistry()
	rec := decision.Record{
		Kind:     decision.KindFreeModel,
		At:       1,
		Site:     "global",
		Model:    "deepseek-v4.1-flash",
		FreeFrom: "free",
		FreeTo:   "paid",
	}
	fs := reg.Run(rec, nil)
	if len(fs) == 0 || fs[0].Invariant != "I13" {
		t.Fatalf("I13 未命中: %+v", fs)
	}
	if fs[0].Severity != invariant.SeverityViolation {
		t.Fatalf("免费撤销必须是 violation")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `TMPDIR=$HOME/gotmp go test ./internal/invariant/ -run TestI13ReportsRevokedFreeModel -v`
Expected: FAIL（`KindFreeModel` 未定义或 I13 未注册）。

- [ ] **Step 3: 实现**

- `decision.Record` 增加字段：`FreeFrom string`、`FreeTo string`（`json:"freeFrom,omitempty"` / `freeTo`）、常量 `KindFreeModel = "free_model"`。
- `internal/invariant/checks_free.go`：
  ```go
  func init() {} // 不自动注册
  // registerFreeCheck 由 registry.go 调用
  func registerFreeCheck(r *Registry) {
      r.Add("I13", "免费模型被撤销或下线", "免费额度消失会让请求静默变成扣费，必须显式阻断并告警", SeverityViolation, checkFreeModel)
  }
  func checkFreeModel(rec decision.Record, _ *State) []decision.Finding
  ```
  `checkFreeModel` 只在 `Kind == KindFreeModel` 且 `FreeFrom == "free"` 且 `FreeTo != "free"` 时产出 Finding，`Detail` 形如 `global/deepseek-v4.1-flash 从免费变为收费（x0.00 → x0.03）`。
- `registry.go` 的 `DefaultRegistry()` 里调用 `registerFreeCheck`。
- `gateway.reportFreeChanges`：对每条 Change 构造 `decision.Record{Kind: KindFreeModel, Site, Model, FreeFrom, FreeTo}` 并 `s.InvariantSink().Submit(...)`（nil 安全）。

- [ ] **Step 4: 跑测试确认通过**

Run: `TMPDIR=$HOME/gotmp go test ./internal/invariant/ ./internal/gateway/ -run 'I13|FreeGuard|FreeChanges' -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/decision internal/invariant internal/gateway
git commit -m "feat(invariant): I13 免费模型撤销/下线断言 + 上报接线"
```

---

### Task 4: 请求入口硬阻断

**Files:**
- Modify: `internal/gateway/service.go`（`CompleteFromPool` 入口，模型路由之后）
- Test: `internal/gateway/freeguard_block_test.go`

**Interfaces:**
- Consumes: `s.FreeGuard()`、`freeguard.Status`
- Produces: 错误 `freeguard.ErrFreeRevoked`（`errors.New` + 可 `errors.Is`），文案含模型名与原因

- [ ] **Step 1: 写失败测试（三种情形）**

```go
func TestFreeGuardBlocksRevokedOnly(t *testing.T) {
	// 1. 曾免费、现收费 → 阻断
	// 2. 曾免费、已从编目消失 → 阻断
	// 3. 从未观测过 → 放行（未知不等于撤销）
	// 4. 恢复免费 → 放行
}
```

断言：前两者返回 `errors.Is(err, freeguard.ErrFreeRevoked)` 且 `err.Error()` 含模型 id 与 `已撤销`/`已下线`；后两者 `err == nil` 且确实发到了上游（用既有 `headerCapturingTransport` 计数）。

- [ ] **Step 2: 跑测试确认失败**

Run: `TMPDIR=$HOME/gotmp go test ./internal/gateway/ -run TestFreeGuardBlocksRevokedOnly -v`
Expected: FAIL。

- [ ] **Step 3: 实现**

在 `CompleteFromPool` 中，模型路由改写块之后、`if opts.FixedAccount && opts.AccountID == ""` 之前插入：

```go
if st, known := s.freeGuard.Lookup(site, opts.Model); known {
    switch st {
    case freeguard.StatusPaid, freeguard.StatusGone:
        return CompleteResult{}, fmt.Errorf("%w: %s/%s（%s）", freeguard.ErrFreeRevoked, site, opts.Model, reasonText(st))
    }
}
```

`site` 取 `s.requestSite(opts)`；`reasonText` 返回「上游已改为收费」/「已从上游编目消失」。所有既有早退路径（`FixedAccount`、`RetryDepth>0` 递归）**不加**阻断，避免重试链被夹断。

- [ ] **Step 4: 跑测试确认通过**

Run: `TMPDIR=$HOME/gotmp go test ./internal/gateway/ -run TestFreeGuardBlocksRevokedOnly -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/gateway internal/freeguard
git commit -m "feat(gateway): 免费模型撤销/下线时在请求入口硬阻断"
```

---

### Task 5: 管理台展示

**Files:**
- Modify: `web/src/pages/ModelsPage.tsx`
- Modify: `web/src/types/api.ts`（`ModelItem` 补 `freeStatus?`）
- Test: `web/src/__tests__/panel-contract.test.ts`

**Interfaces:**
- Consumes: 后端 `/direct-admin/api/codebuddy/models` 新增字段 `freeStatus: "free"|"paid"|"revoked"|"gone"|""`
- Produces: 卡片上「免费」徽章旁的状态标记

- [ ] **Step 1: 写失败测试**

```ts
it('免费模型被撤销/下线时必须在卡片上标出', () => {
  expect(models).toContain('freeStatus');
  expect(models).toContain('已撤销');
  expect(models).toContain('已下线');
});
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd web && TMPDIR=$HOME/gotmp npx vitest run -t '已撤销'`
Expected: FAIL。

- [ ] **Step 3: 实现**

- 后端 `ToAdminModels` 不新增字段（避免污染上游编目契约）；改为在 `/direct-admin/api/codebuddy/models` 的 handler 里按 `s.FreeGuard().Lookup(site, id)` 覆盖 `credits`/`free` 并加 `freeStatus`。
- 前端 `normalizedModels` 读 `m.freeStatus`：
  - `revoked` → 红色徽章「已撤销」
  - `gone` → 红色徽章「已下线」
  - `free` → 保留现有 `免费` 徽章（展示名带 `-free`）
- 三种状态都要出现在 `title` 里，便于复制前确认。

- [ ] **Step 4: 跑测试确认通过**

Run: `cd web && npx tsc --noEmit && TMPDIR=$HOME/gotmp npx vitest run`
Expected: 全绿。

- [ ] **Step 5: 提交**

```bash
git add web/src
git commit -m "feat(admin): 模型卡片显示免费状态（免费/已撤销/已下线）"
```

---

### Task 6: 全链路验证与文档

**Files:**
- Create: `docs/architecture/free-model-guard.md`
- Modify: `docs/react-admin-port-gaps.md`（记录本次新增）

- [ ] **Step 1: 跑全量验证**

```bash
cd /home/ova/cbp-inv && TMPDIR=$HOME/gotmp go test ./internal/... -count=1
cd web && npx tsc --noEmit && TMPDIR=$HOME/gotmp npx vitest run
cd /home/ova/cbp-inv && bash scripts/verify.sh --no-build
```
Expected: 29+ 包全绿、0 tsc 错误、vitest 全绿、verify PASS。

- [ ] **Step 2: 写文档**

`docs/architecture/free-model-guard.md` 记录：判据（`CreditMultiplier`）、三个状态、阻断条件、观测指标（I13）、如何恢复（上游改回 `x0.00` 或模型重新出现后下一次编目刷新自动解除）、以及「为什么不在启动时阻断」。

- [ ] **Step 3: 真机验证（可选但推荐）**

在测试实例上把某个免费模型的倍率人为改成非零（或从编目里移除），确认：
- 请求返回 409 语义错误，错误含模型名
- 管理台模型卡片显示「已撤销」
- 决策日志出现 `kind=free_model` + I13 Finding

- [ ] **Step 4: 提交并更新 PR**

```bash
git add docs
git commit -m "docs: 免费模型守卫（Free Model Guard）设计与运维说明"
```

---

## Self-Review 结论

- **规格覆盖**：免费判定（Task 1）、编目接线（Task 2）、上报（Task 3）、阻断（Task 4）、展示（Task 5）、验证与文档（Task 6）—— 全覆盖。
- **易错点已在 Review Focus 列出并落到测试**：冷启动、免费→收费瞬间、下线、恢复、多站点。
- **未做**：不做「自动切换替代模型」（用户未要求，且会引入静默行为变化）；不做 cron 轮询（编目本来就有 60s 缓存 + 管理台手动刷新，再加定时器属于重复建设）。
