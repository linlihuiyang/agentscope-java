# Agent 用量与成本观测设计文档

- 状态：已评审，待实施
- 需求基线：[Agent 用量与成本观测需求文档](./agent-usage-cost-spec.md)
- 实现范围：AgentScope Core、Service Dataplane、Control Plane 与 Console

## 1. 设计目标

本设计将“事实采集”和“成本查询”分别收敛为深模块。采集侧屏蔽三种运行时、重复事件、迟到补全和非法用量；查询侧屏蔽价格版本、执行树、成本覆盖率和多币种。普通统计链路异步执行，不进入模型推理的同步关键路径。

核心决策如下：

1. 以模型调用事实为首选最小统计单位，External/Hosted 可以降级为 Attempt 或 Session 事实。
2. Core 只生产模型调用事实，不理解租户、Agent Catalog 或价格。
3. Dataplane 为 Managed 事件补充模型配置和执行树归属。
4. Control Plane 复用持久事件日志，异步生成用量事实、计价结果和查询结果。
5. 现有快照 Token 指标、Usage API 和 Session 预算保持兼容，不在首期同步替换。

## 2. 现状与约束

当前代码已经提供以下基础：

- `ChatUsage` 保存输入、输出、缓存读取、缓存写入、推理和工具提示 Token，但零值同时承担“未上报”语义。
- Dataplane 的 `CommittedSessionEventProjector` 已将 `model/end` 投影为 `usage.recorded` 或 `model.completed`，并携带 `model_call_id`、模型、状态和用量。
- `SessionUsageService` 已支持 Session 树聚合，`SessionUsagePricer` 提供基础价格扩展点。
- Control Plane 的 `token_usage_metrics` 来自快照增量，适合现有趋势，但不具备稳定调用身份、完整用量维度和历史价格版本。
- ModelConfig 当前使用 `namespace/name` 作为稳定配置标识，而不是 UUID。

因此，本设计不复用 `token_usage_metrics` 作为新成本账本，也不直接扩展旧 Usage 返回结构。

## 3. 总体架构

```mermaid
flowchart LR
    Adapter[模型 Adapter] --> Core[Core 模型调用事件]
    Core --> DP[Dataplane Managed 归属投影]
    DP --> EventLog[Control Plane 持久事件日志]
    External[External / Hosted 上报] --> EventLog
    EventLog --> Projector[Usage Projector]
    Projector --> Ledger[UsageLedger]
    Ledger --> Facts[(用量事实与修订)]
    Ledger --> Pricing[PricingCatalog]
    Pricing --> Prices[(不可变价格版本)]
    Pricing --> Costs[(计价结果)]
    Facts --> Query[UsageQuery]
    Costs --> Query
    Query --> Console[Console / 查询接口]
```

Managed 事件仍先按现有链路写入事件日志。Usage Projector 是独立的异步消费者，统计故障不会改变模型执行结果，也不会阻塞现有事件镜像确认。

## 4. 模块设计

### 4.1 Core：模型用量事实生产模块

Core 负责生成并贯穿 `modelCallId`，记录 dispatch/end 时间、模型名、调用状态和 `ChatUsage`。Core 不读取 Service 配置，不执行计价，也不补充 Agent Catalog 身份。

为区分零值和未上报，`ChatUsage` 增加可选 `reportedFields`：

```json
{
  "inputTokens": 1200,
  "outputTokens": 300,
  "cachedTokens": 0,
  "reportedFields": ["inputTokens", "outputTokens", "time"]
}
```

语义约束：

- 字段出现在 `reportedFields` 中，零才表示明确上报为零。
- 未出现的扩展字段表示未知，不参与“完整计价”判断。
- 旧 JSON 没有 `reportedFields` 时保持可反序列化；输入和输出沿用旧约定，缓存等扩展字段按未知处理。
- 原有构造器与 Builder 保持可用，新增字段采用追加式 Builder 方法。
- 模型 Adapter 只声明实际从厂商响应中读取的字段，不根据 `ChatUsage` 的默认值推断字段存在。

### 4.2 Dataplane：Managed 归属投影模块

Dataplane 在现有 `usage.recorded` 和 `model.completed` 投影处增加以下元数据：

| 分类 | 字段 |
| --- | --- |
| 模型 | `model_config_ref`、Provider、原始 Model |
| 顶层身份 | `root_agent_id`、Agent 名称和版本快照、`root_session_id` |
| 当前执行 | `session_id`、`turn_id`、`run_id`、`attempt_id` |
| 执行树 | `execution_node_id`、`parent_execution_node_id` |
| Agent 定义 | `agent_definition_ref`、`agent_definition_version` |
| 时间 | `started_at`、`ended_at` |

`model_config_ref` 使用现有 `namespace/name`。Managed 子 Agent 的执行节点优先复用其运行时 Session 标识，父子关系来自现有 Session 树。若 Workflow 节点与运行时 Session 不是一一对应，则由 Dataplane 生成稳定的节点标识，并保证同一节点重试时仍可追踪不同模型调用。

投影只加入统计元数据，不复制 Prompt、Completion、工具参数或结果正文。Control Plane 的事件元数据白名单需要显式接收这些新字段，不能依赖整个私有 Payload 透传。

### 4.3 Control Plane：UsageLedger 模块

UsageLedger 是采集侧唯一公开给 Projector 的深模块，接口保持为一个写入口：

```go
type UsageLedger interface {
    Record(ctx context.Context, fact UsageFact) error
}
```

`Record` 的不变量：

- `tenant + source + external_fact_id` 唯一确定一条当前事实。
- 完全相同的重复输入是 No-op。
- 合法的新信息形成新 Revision，并保留完整修订快照。
- 较旧 Revision 不得覆盖较新状态。
- 非法事实以 `usage_invalid` 保存，不向 Agent 执行链路抛错。
- `model_call`、`attempt` 和 `session` 粒度使用同一事实接口，但保留各自能力差异。
- 外部 `reported_cost` 仅保存和单独展示，不进入平台估算成本。

PostgreSQL 与内存 Store 提供两个 Adapter，并复用现有 Store Suite 验证一致行为。Projector 使用持久游标和幂等写入，不引入新的消息中间件。

### 4.4 Control Plane：PricingCatalog 模块

PricingCatalog 负责价格版本管理和历史价格解析：

```go
type PricingCatalog interface {
    AddVersion(ctx context.Context, draft PriceDraft) (PriceVersion, error)
    Resolve(ctx context.Context, ref ModelPriceRef, at time.Time) (PriceVersion, bool, error)
}
```

价格解析顺序：

1. 当前 Tenant 对 `model_config_ref` 的覆盖价格。
2. 平台对 `model_config_ref` 的默认价格。
3. 当前 Tenant 对 Provider + Model 的覆盖价格。
4. 平台对 Provider + Model 的默认价格。
5. 无有效版本，返回 `unpriced`。

模型配置精确匹配优先，Provider + Model 仅作为现有定义缺少 `model_config_ref` 时的显式回退，不根据名称或时间猜测配置。该回退兼容只有模型名的 Managed 定义；同模型存在不同协议价时，必须使用模型配置精确价格。每次解析仍保存实际命中的价格版本和匹配方式。

价格版本包含：

- 平台或 Tenant 作用域。
- 可选模型配置引用，或用于回退匹配的 Provider + Model；两者至少存在一种。
- Provider、模型名展示快照。
- 币种。
- 普通输入、输出、可选缓存读取和缓存写入的每百万 Token 费率。
- 生效时间、创建人和创建时间。

修改价格只能新增版本。已引用版本不能物理删除或原地更新。新增价格版本后，异步任务可以重新处理功能上线后且时间范围匹配的 `unpriced` 事实；已经 `priced` 的事实不自动重算，`legacy` 事实不参与补价。

计价使用纯函数而非单实现接口：

```text
Calculate(usage, priceVersion) -> CostResult
```

所有金额使用十进制定点数。单条事实不在中间步骤舍入，聚合后仅做展示舍入。

### 4.5 Control Plane：UsageQuery 模块

UsageQuery 对 Console 和查询接口隐藏事实、修订、价格和成本表结构：

```go
type UsageQuery interface {
    Query(ctx context.Context, query Query) (Result, error)
}
```

`Query` 支持：

- UTC 时间范围、Tenant、Namespace、Agent、模型配置和状态过滤。
- 按顶层 Agent、Agent 定义、执行节点、模型、Session 或时间桶分组。
- 直接与含子级两种成本口径。
- 明细分页和稳定排序。

`Result` 统一包含：

- `as_of` 和可选 Projector 游标。
- 已知 Token 和各币种已知成本。
- 成本覆盖率及 `partial`、`unpriced`、`usage_unavailable`、`usage_invalid` 数量。
- 运行中调用数。
- 数据粒度及是否存在 `unattributed` 数据。

首期直接使用 PostgreSQL `GROUP BY`、`date_trunc` 和窗口/游标分页完成查询，不预先建设小时、天聚合表。只有基准测试证明需要时，才增加独立读投影。

## 5. 数据模型

### 5.1 `usage_facts`

保存每条事实的当前版本，主要字段为：

| 字段组 | 内容 |
| --- | --- |
| 唯一身份 | Tenant、Source、ExternalFactId、Granularity |
| 权限维度 | Namespace |
| Agent 归属 | RootAgentId、名称/版本快照、AgentDefinitionRef |
| 执行归属 | ExecutionNodeId、ParentExecutionNodeId、RootSessionId、SessionId、InvocationId、TurnId |
| 模型 | ModelConfigRef、Provider、Model |
| 时间 | StartedAt、EndedAt、ReceivedAt |
| 用量 | 可空 Token 数值、ReportedFields、UsageStatus |
| 执行 | CallStatus、Revision、UpdatedAt |
| 外部金额 | ReportedCost，独立保存 |

约束与索引：

- 唯一键：`(tenant, source, external_fact_id)`。
- 全局查询索引：`(tenant, namespace, started_at)`。
- Agent 查询索引：`(tenant, namespace, root_agent_id, started_at)`。
- 执行树索引：`(root_session_id, execution_node_id, parent_execution_node_id)`。
- 待计价索引：`(pricing_status, model_config_ref, started_at)`。

Token 数值必须可空，不能用数据库默认值零代替未上报。

### 5.2 `usage_fact_revisions`

追加保存完整标准化快照、Fact ID、Revision、来源事件 ID、变更类型和接收时间。当前表用于高效查询，修订表用于审计和重放核对。

### 5.3 `model_price_versions`

保存不可变价格版本。表不直接对 Kubernetes ModelConfig 建外键，以避免产品数据库与资源生命周期耦合；通过 `model_config_ref` 关联，并保存展示快照。

### 5.4 `usage_costs`

保存 Fact ID、Fact Revision、Price Version ID、`pricing_status`、可空 `estimated_cost`、可空 Currency 和计算时间。一个事实只有一条当前平台估算成本；外部成本仍留在事实中，不写入该表累加。

### 5.5 `usage_projector_state`

保存持久消费游标、处理时间和错误统计。多副本运行时通过数据库租约或现有等效机制保证同一游标只有一个活跃推进者；事实幂等仍作为最终保护，不依赖“恰好一次”投递。

## 6. 核心算法与口径

### 6.1 Token 分类

```text
totalTokens = inputTokens + outputTokens
uncachedInputTokens = inputTokens - cachedTokens - cacheCreationTokens
```

第二个公式仅在输入及两个缓存子集均明确上报且通过合法性校验时使用。缓存 Token、推理 Token 和工具提示 Token 不再累加到总 Token。

### 6.2 成本

```text
estimatedCost =
    uncachedInputTokens * inputRate
  + cachedTokens * effectiveCachedInputRate
  + cacheCreationTokens * effectiveCacheCreationRate
  + outputTokens * outputRate
```

所有费率均为每百万 Token 价格，因此计算时除以 `1,000,000`。

- 已明确上报缓存数量但专用费率为空时，有效缓存费率回退到普通输入费率。
- 缓存字段未上报时，事实为 `partial`，不进入已知成本。
- 输入或输出完全缺失且无有效用量时为 `usage_unavailable`；部分可用时为 `partial`。
- 非法数值为 `usage_invalid`，不进入已知成本。
- 零费率可以产生 `priced` 且金额为零的事实。

### 6.3 成本覆盖率

```text
costCoverage = pricedFinishedModelCalls / allFinishedModelCalls
```

运行中调用不进入分母。Attempt/Session 粒度的数据不伪造模型调用覆盖率，应返回覆盖率不可用及对应粒度。

### 6.4 执行树聚合

- 顶层 Agent 默认统计其整棵执行树。
- 直接成本只包含当前执行节点。
- 含子级成本通过 Root/Parent 关系一次遍历或递归查询获得，但事实金额只按 Fact ID 汇总一次。
- 全局榜单只使用顶层 Agent，不将父子节点混入同一排行榜。
- 无可靠归属的事实进入 `unattributed`，在覆盖率与数据质量提示中可见。

## 7. 处理流程

### 7.1 正常 Managed 调用

1. 模型 Adapter 返回用量和实际上报字段。
2. Core 写入 dispatch/end 原生事件。
3. Dataplane 投影 `usage.recorded` 或 `model.completed`，补充模型配置和执行树。
4. Control Plane 按现有幂等链路保存事件。
5. Usage Projector 读取事件并调用 `UsageLedger.Record`。
6. PricingCatalog 按 StartedAt 解析价格，纯函数计算成本。
7. UsageQuery 从当前事实与成本表返回汇总或明细。

### 7.2 重复、乱序与迟到

- 完全重复事件不增加 Revision。
- dispatch 和 end 可以分次补全同一事实。
- 旧 Revision 不覆盖新 Revision。
- 有效迟到用量触发同事实重计价，仍使用 StartedAt 对应价格。
- 重试模型调用使用新 ExternalFactId，不计为旧调用修正。
- 冲突或倒退用量进入 `usage_invalid`，等待后续有效修订。

### 7.3 故障与恢复

| 故障 | 行为 |
| --- | --- |
| 统计数据库暂时不可用 | Projector 退避重试，Agent 继续执行 |
| 价格不存在 | 保存 `unpriced`，继续处理其他事实 |
| 永久非法事实 | 保存非法状态和原因，游标可继续推进 |
| Projector 停止 | 原事件保留，恢复后从游标继续，页面 `as_of` 变旧 |
| 查询超时 | 返回明确错误，不回退到全量内存扫描 |
| 启用成本预算且无法计价 | 沿用现有独立预算策略，不改变普通观测故障语义 |

## 8. 接口设计

新增接口，不改变旧 `/usage`、`/metrics/tokens` 返回结构：

```text
GET /api/v1/usage/summary
GET /api/v1/usage/timeseries
GET /api/v1/usage/agents
GET /api/v1/usage/agents/{agentId}/tree
GET /api/v1/usage/facts
```

价格管理：

```text
GET  /api/v1/model-prices
POST /api/v1/model-prices
POST /api/v1/model-prices/{id}/versions
```

不提供覆盖历史价格版本的普通 `PUT`。事实明细使用游标分页，限制最大页大小；所有接口复用现有 Tenant、Namespace 和资源访问控制。Application API Key 只能读取其授权范围内的用量，不得管理或枚举价格目录。

## 9. Console 设计

### 9.1 用量与成本总览

- 时间范围、Namespace、Agent、Provider 和模型配置筛选。
- 输入、输出和总 Token。
- 分币种估算 Token 成本。
- 成本覆盖率、未计价、未报用量、非法用量和运行中数量。
- Token/成本趋势、模型分布和顶层 Agent 排行。
- `as_of` 数据时间和统计口径说明。

### 9.2 Agent 详情

- 直接与含子级成本切换，默认含子级。
- 按模型配置拆分。
- 子 Agent 执行树及 `unattributed` 数据提示。
- Session/Invocation 排行和事实明细入口。

### 9.3 模型配置价格页

- 当前有效价格、平台默认价和 Tenant 覆盖价。
- 模型配置精确价格与 Provider + Model 回退价格。
- 历史版本、生效时间和操作人。
- 新增版本及零价格支持。
- 匹配该配置的未计价事实数量。

金额统一标识为“估算 Token 成本”。已知成本不等于完整总成本时，应在金额附近直接展示覆盖率和缺失数量。

## 10. 兼容、迁移与上线

1. **事件扩展**：先上线 `reportedFields` 和归属字段，验证旧消费者忽略新增字段。
2. **影子采集**：部署新表和 Usage Projector，只写新事实，不替换旧 Token 指标。
3. **并行核对**：验证新统计内部守恒，分析新旧口径差异，不要求数值绝对相等。
4. **开放查询**：启用新查询接口和 Console，旧 Usage API 保持不变。
5. **历史数据**：不强制回填功能上线前的推测成本；可用旧数据保留 `legacy` 标记。
6. **预算隔离**：现有 `SessionUsagePricer` 和 Session Budget 保持原路径，后续以独立变更统一价格来源与预算事实。
7. **数据保留**：首期不自动删除事实、修订或价格历史；Agent/Session 删除不级联清除统计快照。

## 11. 验证策略

### 11.1 模块测试

- Core：旧 JSON 兼容、`reportedFields` 序列化、事件时间与调用 ID。
- Dataplane：模型配置传递、多层及并发子 Agent、无正文泄露。
- UsageLedger：重复、乱序、迟到、修正、非法用量和三种事实粒度。
- 计价纯函数：普通输入输出、缓存回退、零价格、部分字段、非法数值和定点精度。
- PricingCatalog：Tenant 优先级、生效时间、不可变版本和迟到事实补价。
- Store Suite：PostgreSQL 与内存 Adapter 行为一致。

### 11.2 接口与权限测试

- 跨 Tenant/Namespace 访问被拒绝。
- Application API Key 只能访问授权用量，不能管理价格。
- 多币种分组，覆盖率及各类异常数量准确。
- 明细分页稳定，时间区间使用 `[start, end)`。

### 11.3 端到端测试

使用本地 Fake Model，不依赖真实厂商凭证：

```text
配置价格 → 执行含子 Agent 的 Managed 任务 → 查看总览
→ 下钻顶层 Agent 和执行树 → 查看单次模型调用
```

同时覆盖失败/取消调用、重复与迟到事件、统计故障不阻断执行，以及旧 Usage 和预算行为回归。

### 11.4 性能测试

在单 Tenant 100 万条代表性事实上验证：

- 30 天总览、Agent 排行和时间序列 P95 小于 2 秒。
- 明细分页 P95 小于 1 秒。
- 报告记录环境、数据分布、并发、查询参数和测量方式。

## 12. Requirements

完整需求见[需求文档](./agent-usage-cost-spec.md)。以下为本设计直接承担的关键要求。

### 12.1 [observability] 事实完整性

系统必须（SHALL）通过稳定事实标识实现幂等、迟到补全和可审计修正，且不得将聚合事实伪装成单次模型调用。

#### Scenario: 重复与迟到事件

- GIVEN 一条 Managed 模型调用先上报结束状态，随后补报用量并发生重复投递
- WHEN UsageLedger 处理这些事件
- THEN 当前事实只有一条
- AND 有效用量形成可审计的新 Revision
- AND 重复投递不增加 Token 或成本

### 12.2 [observability] 历史价格稳定

系统必须（SHALL）按调用开始时间引用不可变价格版本，调价不得改写历史金额。

#### Scenario: 调价后查询历史

- GIVEN 一次调用已使用 V1 计价
- WHEN 管理员创建更晚生效的 V2
- THEN 原事实仍引用 V1
- AND 新事实按 StartedAt 选择适用版本

### 12.3 [observability] 子 Agent 归因与不重复聚合

系统必须（SHALL）区分 Agent 定义和执行节点，并保证含子级统计中的每条事实只计算一次。

#### Scenario: 并发同名子 Agent

- GIVEN 两个同名子 Agent 并发执行并分别产生调用
- WHEN 用户查看顶层 Agent 和执行树
- THEN 顶层汇总包含两次调用
- AND 两个执行节点可以分别查看
- AND 全局榜单不将子 Agent 作为额外顶层条目

### 12.4 [observability] 数据完整性可见

系统必须（SHALL）区分未知、零值、未计价和非法用量，并同时返回已知成本、成本覆盖率与异常数量。

#### Scenario: 部分事实无法计价

- GIVEN 查询范围内同时存在 `priced`、`unpriced` 和 `usage_invalid` 事实
- WHEN 用户查看汇总
- THEN 已知成本只包含 `priced` 事实
- AND 页面展示覆盖率和各类异常数量
- AND 不将已知成本标识为完整总成本

### 12.5 [observability] 故障隔离与兼容

统计故障不得阻断普通 Agent 执行，且系统必须（SHALL）保持现有 Usage API、Token 指标和预算行为兼容。

#### Scenario: Projector 暂停

- GIVEN Agent 未启用成本预算
- WHEN Usage Projector 暂停后任务继续执行
- THEN 任务正常完成
- AND 原始事件保留供恢复后处理
- AND 旧 Usage API 返回结构不变

### 12.6 [observability] 查询性能

系统必须（SHALL）在约定的 100 万条事实基准上满足聚合与明细分页的性能目标。

#### Scenario: 基准查询

- GIVEN 已装载代表性基准数据并记录测试环境
- WHEN 执行约定的总览、排行、趋势和明细查询
- THEN 聚合查询 P95 小于 2 秒
- AND 明细分页 P95 小于 1 秒

## 13. 明确延期事项

- 厂商账单、汇率、税费、折扣和非 Token 费用。
- 自动价格同步、自动数据保留和长期聚合表。
- 外部告警、异常检测和 OpenTelemetry 导出。
- Session Budget 与新 PricingCatalog/UsageLedger 的统一迁移。

这些延期事项不影响首期成本观测，但文档和 Console 不得暗示其已经具备。

## 14. 审查修复约束

### 14.1 真实事件链与游标

Managed 事件必须从实际 Agent/模型配置快照携带 `model_config_ref`、Provider 和原始 Model，测试不得只在 Projector 输入中手工补字段。Dataplane 在调用准备阶段输出不含 Prompt 和工具参数的 `model.started` 元数据，结束事件更新同一事实并填写 `EndedAt`。Control Plane 通过 `root_session_id` 查找根 Session，子 Agent 事实继承根 Agent 的身份与名称快照；查找失败时归入 `unattributed`，不得按名称猜测。

Projector 状态必须区分“尚未初始化”和“已初始化为事件 0”。首次启动只跳过初始化前已经存在的事件，初始化完成后到达的事件必须逐条处理。External 没有调用或 Attempt 标识时可以按 Session 降级，Managed 不得用 Session 聚合冒充调用级事实。

### 14.2 非法用量与修订

事件数值解析必须拒绝非整数、溢出和非法字符串，并将对应事实保存为 `usage_invalid`，不得静默转为零或阻塞后续事件。Ledger 在处理新 Revision 时比较同一事实的累计 Token 字段；异常倒退保留 Revision 和诊断快照，但不产生可信成本。

### 14.3 聚合与下钻

Usage Repository 为 Summary、Agent、Time Series、Model、Session 和 Invocation 聚合提供统一合同，Memory 与 PostgreSQL 必须通过相同合同测试。PostgreSQL 在 SQL 中完成过滤、分组、排序和限制，明细继续使用游标分页；Query 不再为了汇总读取全部事实。Agent 详情同时返回直接与含子级汇总，执行树保留单条事实下钻。

### 14.4 代码边界与清理

价格创建及未计价重估由 Usage 应用服务编排，HTTP Handler 只解码、调用和映射。共享 Usage 规范化、价格匹配键和 Token 字段名称集中定义；Memory/Postgres 仅保留存储差异。删除无调用方的价格路由和前端请求函数，不为审查之外的扩展预留接口。

### 14.5 验证

每项修复先增加能够复现原问题的失败测试，再实施并运行对应模块测试。最终验证真实 Managed 事件投影、双 Adapter 聚合合同、前端页面请求和完整构建；PostgreSQL 与百万事实性能基准仍需在具备相应环境时单独验收。
