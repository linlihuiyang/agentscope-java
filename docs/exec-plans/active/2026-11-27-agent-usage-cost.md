# Agent 用量与成本观测实施计划

> **执行要求：** 使用 `executing-plans` 在当前会话逐项实施，不使用子 Agent。步骤使用复选框跟踪。未经用户明确授权，不执行 Git commit 或 push。

本计划是活文档。Progress、Surprises & Discoveries、Decision Log 和 Outcomes & Retrospective 必须随实现更新。

**目标：** 管理员可以配置模型 Token 价格，用户可以从 Console 查看服务 Agent、子 Agent 和单次调用的 Token、估算成本及成本完整性。

**架构：** Core 产生带上报状态的模型用量，Dataplane 补充 Managed 归属，Control Plane 通过异步 Projector 写入幂等事实账本并解析不可变价格版本，Console 通过新查询接口展示汇总、执行树和明细。旧 Token 指标、Usage API 和预算路径不变。

**技术栈：** Java 17、JUnit 5、Jackson、Go、PostgreSQL、Gin、React 18、TypeScript、Vitest。

**设计文档：** `docs/domains/observability/agent-usage-cost-design.md`

---

## Purpose / Big Picture

现有系统能展示部分 Token 快照，但不能解释一个 Agent 或一次执行树花多少钱。完成后，管理员可以维护平台默认价、Tenant 覆盖价及 Provider/Model 回退价格；执行包含子 Agent 的 Managed 任务后，用户可以从总览下钻到执行节点和模型调用，看到已知成本、覆盖率、未计价原因及数据水位。统计采集失败不得影响普通 Agent 执行。

## Requirements

### [observability] 事实完整性

系统必须（SHALL）通过稳定事实标识实现幂等、迟到补全和可审计修正，且不得将聚合事实伪装成单次模型调用。

#### Scenario: 重复与迟到事件

- WHEN 同一调用重复上报并在随后补报用量
- THEN 当前事实只有一条，有效补全产生新 Revision，重复投递不增加 Token 或成本

### [observability] 历史价格稳定

系统必须（SHALL）按调用开始时间引用不可变价格版本，调价不得改写历史金额。

#### Scenario: 调价后查询历史

- WHEN 管理员在 V1 之后创建更晚生效的 V2
- THEN 原事实仍引用 V1，新事实按 StartedAt 选择适用版本

### [observability] 子 Agent 归因与不重复聚合

系统必须（SHALL）区分 Agent 定义和执行节点，并保证含子级统计中的每条事实只计算一次。

#### Scenario: 并发同名子 Agent

- WHEN 两个同名子 Agent 并发执行并分别产生调用
- THEN 顶层汇总包含两次调用，执行树可以分别查看，全局榜单不重复列出子 Agent

### [observability] 数据完整性可见

系统必须（SHALL）区分未知、零值、未计价和非法用量，并同时返回已知成本、成本覆盖率与异常数量。

#### Scenario: 部分事实无法计价

- WHEN 查询范围内同时存在 `priced`、`unpriced` 和 `usage_invalid` 事实
- THEN 已知成本只包含 `priced` 事实，页面展示覆盖率和异常数量，不把已知成本称为完整总成本

### [observability] 故障隔离与兼容

统计故障不得阻断普通 Agent 执行，且系统必须（SHALL）保持现有 Usage API、Token 指标和预算行为兼容。

#### Scenario: Projector 暂停

- WHEN Usage Projector 暂停后未启用成本预算的任务继续执行
- THEN 任务正常完成，事件保留供恢复后处理，旧 Usage API 结构不变

### [observability] 查询性能

系统必须（SHALL）在约定的 100 万条事实基准上满足聚合与明细分页的性能目标。

#### Scenario: 基准查询

- WHEN 在记录过环境和数据分布的基准上执行查询
- THEN 聚合查询 P95 小于 2 秒，明细分页 P95 小于 1 秒

## Context and Orientation

`ChatUsage` 位于 `agentscope-core/src/main/java/io/agentscope/core/model/ChatUsage.java`，当前用零值同时表示零和未上报。主要生产方包括 OpenAI、DashScope、Anthropic、Gemini、Ollama 和 OpenAI Official 响应解析器。

`agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/CommittedSessionEventProjector.java` 已把 `model/end` 转为 `usage.recorded` 或 `model.completed`。Control Plane 在 `internal/httpapi/managed_session_event.go` 持久化事件。新账本复用该事件链路，而不是在 Java 推理线程中同步记账。

Control Plane 的 Store 同时具有 PostgreSQL 与内存实现，接口在 `internal/store/store.go`。现有 `token_usage_metrics` 是快照增量，不作为新成本账本。数据库迁移使用递增编号，本功能从 `0111_usage_cost` 开始。

Console 当前总览为 `frontend/src/features/work/WorkOverviewPage.tsx`，旧趋势组件为 `features/operate/components/TokenTrend.tsx`。新页面只修改前端源码，不手改生成的 `service-controlplane/ui`。

## File Map

| 文件 | 操作 | 责任 |
| --- | --- | --- |
| `agentscope-core/src/main/java/io/agentscope/core/model/ChatUsage.java` | Modify | 追加上报字段集合及兼容语义 |
| `agentscope-core/src/test/java/io/agentscope/core/message/MsgUsageSerializationTest.java` | Modify | 验证新旧 JSON 与 Builder |
| `agentscope-extensions/agentscope-extensions-model/**/src/main/java/**/*Parser*.java` | Modify | 生产方声明实际上报字段 |
| `agentscope-service/service-common/src/main/java/io/agentscope/builder/web/managed/AgentVersionSnapshot.java` | Modify | 可选传递模型配置引用 |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/CommittedSessionEventProjector.java` | Modify | 增加调用与执行树元数据 |
| `agentscope-service/service-dataplane/src/test/java/io/agentscope/builder/web/managed/CommittedSessionEventProjectorTest.java` | Modify | 验证事件字段和无正文泄露 |
| `agentscope-service/service-controlplane/internal/store/usage_cost.go` | Create | 事实、价格、查询类型与 Repository 接口 |
| `agentscope-service/service-controlplane/internal/usage/ledger.go` | Create | 校验、幂等、修订与计价编排 |
| `agentscope-service/service-controlplane/internal/usage/pricing.go` | Create | 纯计价函数与价格解析 |
| `agentscope-service/service-controlplane/internal/usage/projector.go` | Create | 持久游标、事件扫描与恢复 |
| `agentscope-service/service-controlplane/internal/usage/query.go` | Create | 汇总、覆盖率、执行树与多币种结果 |
| `agentscope-service/service-controlplane/internal/store/postgres/usage_cost.go` | Create | PostgreSQL Adapter |
| `agentscope-service/service-controlplane/internal/store/postgres/migrations/0111_usage_cost.{up,down}.sql` | Create | 新账本及价格表 |
| `agentscope-service/service-controlplane/internal/store/memory/usage_cost.go` | Create | 内存 Adapter |
| `agentscope-service/service-controlplane/internal/store/storetest/usage_cost.go` | Create | 双 Adapter 合同测试 |
| `agentscope-service/service-controlplane/internal/httpapi/usage_handler.go` | Create | 用量、明细与价格 HTTP 接口 |
| `agentscope-service/service-controlplane/internal/httpapi/managed_session_event.go` | Modify | 白名单透传用量元数据 |
| `agentscope-service/service-controlplane/cmd/service-controlplane/main.go` | Modify | 启动和停止 Usage Projector |
| `agentscope-service/frontend/src/features/usage/api.ts` | Create | 新用量与价格接口类型和请求 |
| `agentscope-service/frontend/src/features/usage/UsageOverviewPage.tsx` | Create | 总览、排行、覆盖率和筛选 |
| `agentscope-service/frontend/src/features/usage/AgentUsageTree.tsx` | Create | 执行树和调用明细 |
| `agentscope-service/frontend/src/features/usage/ModelPricesPage.tsx` | Create | 默认价、覆盖价和版本管理 |
| `agentscope-service/frontend/src/main.tsx` | Modify | 新页面路由 |
| `agentscope-service/frontend/src/app/AppShell.tsx` | Modify | 新页面导航 |
| `docs/v2/en/service/operations.md` | Modify | 英文用量成本操作说明 |
| `docs/v2/zh/service/operations.md` | Modify | 中文用量成本操作说明 |

## Progress (living)

- [x] (2026-11-27T02:48:52Z) 创建隔离工作区并带入已评审需求/设计。
- [x] (2026-11-27T02:48:52Z) 编写实施计划。
- [ ] 建立 Java、Go、前端和文档测试基线（Java/Go/前端已完成，文档依赖安装待完成）。
- [x] (2026-11-27T03:25:00Z) 完成 Core 与 Dataplane 事实扩展。
- [x] (2026-11-27T03:55:00Z) 完成 Control Plane 账本、价格、Projector 和查询接口。
- [x] (2026-11-27T04:02:00Z) 完成 Console 页面。
- [ ] 完成端到端、性能与全量回归。

## Tasks

### Task 1: 建立可重复的测试基线

**Requirements:** 故障隔离与兼容。

- [ ] 在 worktree 根目录运行 `mvn -T1 -pl agentscope-core -am -Dtest=MsgUsageSerializationTest test`，记录现有结果。
- [ ] 在 `agentscope-service/service-controlplane` 运行 `make test`，记录现有结果。
- [ ] 在 `agentscope-service/frontend` 使用锁文件安装依赖并运行 `npm test`、`npm run lint`、`npm run build`；若网络阻塞，保留明确错误，不跳过最终验证。
- [ ] 在 `docs` 使用锁文件安装依赖并运行 `npm test`、`npm run validate`、`npm run broken-links`。
- [ ] 将任何基线失败写入 Surprises & Discoveries，不把无关失败当成本功能回归。

### Task 2: Core 上报字段语义

**Requirements:** 事实完整性、数据完整性可见。

- [x] 先新增失败测试：旧 JSON 无 `reportedFields` 可读取；显式空集合表示只有基础字段；缓存零值字段可往返；Builder 不修改原构造器行为。
- [x] 运行 `mvn -T1 -pl agentscope-core -am -Dtest=MsgUsageSerializationTest test`，确认新断言先失败。
- [x] 在 `ChatUsage` 追加 `reportedFields`，使用不可变集合、JSON 可空兼容和 `isFieldReported(String)`；不改已有数值字段。
- [x] 为各模型响应解析器添加字段存在性测试，再更新 OpenAI、DashScope、Anthropic、Gemini、Ollama 和 OpenAI Official 生产方。解析器只声明实际存在的厂商字段。
- [x] 运行 Core 与对应模型扩展测试和 Spotless，并验证流式聚合不丢失上报字段。

### Task 3: Dataplane Managed 事件归属

**Requirements:** 事实完整性、子 Agent 归因与不重复聚合。

- [x] 为 `CommittedSessionEventProjector` 新增失败测试，要求 `model_call_id`、模型配置、开始/结束时间、Session/Run/Turn 和执行节点字段被投影，且没有 Prompt、Completion 或工具正文。
- [x] 事件投影支持可选 `modelConfigRef`；当前只有模型名的定义保留空值并交由 Provider/Model 价格回退，不以名称猜测。
- [x] 扩展 Managed 元数据和事件投影，保持原事件类型、ID 和旧字段不变。
- [x] 扩展 Control Plane 元数据白名单，确保字段进入 `FrameworkMeta`。
- [x] 运行 Dataplane 目标测试；Control Plane Managed Event 测试随账本 Projector 一并验证。

### Task 4: 价格计算与事实账本合同

**Requirements:** 事实完整性、历史价格稳定、数据完整性可见。

- [ ] 在 `internal/usage` 编写纯函数失败测试：基础费率、缓存费率回退、零价格、未知字段、非法子集、失败/取消调用、多币种、历史价格选择。
- [ ] 实现 `UsageFact`、`PriceVersion`、`CostResult` 和 `Calculate`。Token 使用指针/可空表示，金额使用十进制定点语义；不得引入未经 BOM/go.mod 支持的依赖。
- [ ] 在 Storetest 编写合同测试：重复 No-op、Revision 补全、旧 Revision 不覆盖、修订审计、价格不可变、Tenant 覆盖优先、Provider/Model 回退、明细分页。
- [ ] 新建 `0111_usage_cost` 迁移和 PostgreSQL/内存 Adapter，再接入 `store.Store`。
- [ ] 运行 Storetest 与 PostgreSQL 迁移测试。

### Task 5: 异步 Projector 与查询接口

**Requirements:** 事实完整性、子 Agent 归因、故障隔离与兼容、查询性能。

- [ ] 为事件仓库增加按全局 Event ID 游标分批读取的合同测试和实现。
- [ ] 编写 Projector 测试：只消费用量事件、重复游标、非法事实、暂时错误重试、恢复后继续、旧事件类型不受影响。
- [ ] 实现 Projector 与 `as_of` 水位，并在 Control Plane 主程序启动/停止。
- [ ] 编写查询测试：内部守恒、父子不重复、顶层榜单、直接与含子级成本、多币种分组、覆盖率和 Attempt 粒度不可用标记。
- [ ] 实现 `GET /api/v1/usage/summary`、`timeseries`、`agents`、`agents/{id}/tree`、`facts` 以及价格管理接口。Transport 仅解析、调用和映射。
- [ ] 添加跨 Tenant、Namespace 和 Application API Key 权限测试。
- [ ] 运行 `make test` 和 `make build`。

### Task 6: Console 垂直切片

**Requirements:** 历史价格稳定、子 Agent 归因、数据完整性可见。

- [ ] 为 API 类型、金额格式化、覆盖率和页面请求编写失败测试。
- [ ] 实现总览：时间/Namespace/Agent/模型筛选，Token、分币种已知成本、趋势、顶层 Agent 排行、异常数量和 `as_of`。
- [ ] 实现 Agent 执行树与明细分页，区分直接和含子级成本，展示 `unattributed` 与粒度降级。
- [ ] 实现价格列表和新增版本表单，支持平台/Tenant、模型配置或 Provider/Model 回退、零价格和缓存费率。
- [ ] 接入路由与导航，保持旧 Token 趋势可用。
- [ ] 运行 `npm test`、`npm run lint`、`npm run build`。

### Task 7: 文档、端到端和性能验收

**Requirements:** 全部。

- [x] 更新中英文 Service 操作文档，说明估算 Token 成本、覆盖率、价格回退、未知用量、故障恢复和预算隔离。
- [ ] 使用本地 Fake Model 走通“配置价格 → 执行含子 Agent 任务 → 总览 → 执行树 → 单次调用”。
- [ ] 验证重复、迟到、失败/取消、非法用量、调价、多币种、权限和 Projector 故障。
- [ ] 在 PostgreSQL 装载 100 万条代表性事实并记录环境，测量 30 天聚合与明细分页 P95；环境不足时明确保留该验收缺口。
- [ ] 从 worktree 根目录运行 `mvn -B -T1 clean verify`、Control Plane 全量检查、前端三项检查和文档三项检查。
- [ ] 检查完整 diff、生成文件、密钥和无关改动；不提交 Git。

## Validation and Acceptance

用户应能在 Console 的价格页面创建输入每百万 Token 1 美元、输出每百万 Token 2 美元的价格。Fake Model 返回 100 万输入、50 万输出且缓存明确为零后，对应调用显示 2 美元。含两个子 Agent 的任务在顶层只汇总一次，父子节点可分别下钻。删除价格或隐藏缓存上报后，页面显示覆盖率下降和未计价原因，而不是把已知成本当成总价。

标准命令：

```bash
# worktree 根目录
mvn -B -T1 clean verify

# Control Plane
cd agentscope-service/service-controlplane && make build && make test

# Console
cd agentscope-service/frontend && npm test && npm run lint && npm run build

# 文档
cd docs && npm test && npm run validate && npm run broken-links
```

所有命令必须确认实际执行了相关测试。任何无法运行的 PostgreSQL、前端或端到端检查都要作为未完成验收记录，不能宣称功能全部完成。

## Interfaces and Dependencies

`ChatUsage` 新增 `getReportedFields()`、`isFieldReported(String)` 和 Builder 的 `reportedFields(...)`，旧构造器及数值字段不变。

Go `UsageLedger.Record(ctx, fact)` 是采集唯一入口；`PricingCatalog.AddVersion/Resolve` 管理不可变价格；`UsageQuery.Query(ctx, query)` 返回汇总或明细。PostgreSQL 与内存 Store 是真实双 Adapter。优先使用标准库和现有依赖；若 Go 标准库不足以安全处理十进制费率，只能在 `go.mod` 已存在十进制库时使用，否则用整数缩放或 `math/big.Rat` 实现，避免新增依赖。

## Idempotence and Recovery

数据库迁移只新增表和索引，回滚迁移不得用于仍有新数据的生产环境。Projector 可随时重启，通过持久游标和事实唯一键恢复。重复测试和 Fake Model 执行不得依赖真实厂商。旧表不删除，旧接口不改结构。

## Surprises & Discoveries (living)

- Observation: Core 基线 `MsgUsageSerializationTest` 10 个测试通过；前端基线 32 个文件、138 个测试通过，lint 为 0 error/99 个既有 warning，build 通过。
  Evidence: 2026-11-27 worktree 基线命令输出。
- Observation: Go 基线全量首次只有 Qoder `TestRunStopsChildWhenApprovalTransportFails` 失败，单独复跑通过，暂记为非稳定基线，最终全量继续观察。
  Evidence: `make test` 失败一次；`go test ./internal/runtimehost/provider/qoder -run '^TestRunStopsChildWhenApprovalTransportFails$' -count=1 -v` 通过。
- Observation: 新版 Managed `AgentVersionSnapshot` 只有模型名，旧 CRD 路径才有 `modelConfigRef`；若只支持模型配置价格，大量现有 Agent 会永久未计价。
  Evidence: `service-common/.../AgentVersionSnapshot.java` 与 Control Plane `modelconfig_handler.go`。
- Observation: 文档依赖此前安装超时，当前主工作区没有 `docs/node_modules`；worktree 需要重新验证环境。
  Evidence: `npm test` 报 `ERR_MODULE_NOT_FOUND`，`mint` 不存在。

## Decision Log (living)

- Decision: 价格解析支持“模型配置精确匹配优先，Provider/Model 回退”，仍保存模型配置和 Provider/Model 快照。
  Rationale: 兼容只有模型名的现有 Managed 定义，同时允许同模型不同配置的协议价。
  Date/Author: 2026-11-27 / Kimi。
- Decision: 不修改 Session Budget 的价格和执行准入路径。
  Rationale: 避免观测上线改变模型执行行为。
  Date/Author: 2026-11-27 / Kimi。
- Decision: 当前功能在 `.worktrees/agent-usage-cost` 开发，不执行提交。
  Rationale: 隔离其他工作区改动并遵守用户未授权提交的约束。
  Date/Author: 2026-11-27 / Kimi。

## Outcomes & Retrospective (living)

已完成 Core/模型解析器上报字段、Dataplane 事件归属、Control Plane 幂等账本与价格版本、异步 Projector、Agent/时间/明细查询、Console 总览/执行树/价格页面及中英文操作文档。Go `go test -p 1 ./...` 全部通过，前端 140 个测试和构建通过，文档三项检查通过，目标 Java 测试通过。

剩余验证与实现缺口：本机没有 Docker/PostgreSQL，尚未执行真实迁移和 PostgreSQL Adapter 验证；100 万事实性能基准未执行，当前汇总采用分页全量读取，尚未达到存储层聚合设计目标；完整 Maven `clean verify` 已执行，因真实 OpenAI E2E 的 401 无效密钥失败；Qoder 与 GracefulShutdown 在并行测试中曾出现单独复跑通过的波动。未提交 Git。

---

Revision (2026-11-27): 初版实施计划；根据现有模型定义补充 Provider/Model 价格回退，并明确不使用子 Agent、不提交代码。
