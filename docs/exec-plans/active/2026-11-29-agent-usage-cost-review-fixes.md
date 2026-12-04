# Agent 用量与成本观测审查修复实施计划

> **执行要求：** 使用 `subagent-driven-development` 或 `executing-plans` 逐项实施。未经用户明确授权，不执行 Git commit 或 push。

本计划是活文档。Progress、Surprises & Discoveries、Decision Log 和 Outcomes & Retrospective 必须随实现更新。

**目标：** 真实 Managed/External 调用能够不漏记地形成可归因、可计价、可下钻的用量事实，Console 展示完整的模型、Session、Invocation 与直接/含子级成本。

**架构：** Core 为模型实例附加稳定的 Provider 元数据并产生无正文的调用开始事件；Dataplane 从真实 Agent 快照传递显式模型配置引用，并沿 Session 父链投影根归属；没有显式配置引用的产品 Managed Agent 保留空引用并走 Provider/Model 回退，不把 `provider:model` 冒充配置引用。Control Plane 用显式初始化游标、严格数值解析和 Revision 校验生成事实。Repository 提供双 Adapter 聚合与游标分页合同，PostgreSQL 在 SQL 中聚合；HTTP 与 Console 只消费应用服务和聚合结果。

**技术栈：** Java 17、JUnit 5、Jackson、Go、PostgreSQL、Gin、React 18、TypeScript、Vitest。

**设计文档：** `docs/domains/observability/agent-usage-cost-design.md`

---

## Purpose / Big Picture

当前实现虽然能展示空页面，但真实 Managed 事件缺少价格匹配字段，子 Agent 会错误进入顶层排行，空库首批事件可能漏记，汇总还会读取全部事实。修复后，管理员配置 Provider/Model 或模型配置价格，执行包含子 Agent 的任务，即可在总览、模型分布、Agent 执行树、Session/Invocation 和单次调用中看到守恒的 Token 与已知成本。

## Requirements

### [observability] 事实完整性

系统必须（SHALL）通过稳定事实标识实现幂等、迟到补全和可审计修正，支持运行中事实及 External Session 降级，且不得将聚合事实伪装成单次模型调用。

#### Scenario: 初始化后首条事件

- WHEN Projector 在空库完成初始化后收到第一条模型调用事件
- THEN 该事件形成一条调用事实，而不是被初始化游标跳过

### [observability] 历史价格稳定

系统必须（SHALL）按真实模型配置或 Provider/Model 快照匹配调用开始时的不可变价格版本。

#### Scenario: Managed 调用使用回退价格

- GIVEN 管理员配置了实际 Provider 和 Model 的回退价格
- WHEN Managed Agent 通过正常 Dataplane 事件链完成调用
- THEN 事实命中该价格，不依赖测试手工补字段

### [observability] 子 Agent 归因与不重复聚合

系统必须（SHALL）让子 Agent 事实继承根 Agent 身份，区分直接与含子级统计，并保证每条事实只计算一次。

#### Scenario: 并发同名子 Agent

- WHEN 两个同名子 Agent 分别产生调用
- THEN 顶层汇总包含两次调用，全局榜单只有根 Agent，执行节点仍分别可见

### [observability] 数据完整性可见

系统必须（SHALL）拒绝非法数值和累计倒退，区分未知、零值、未计价与非法用量，同时返回已知成本、覆盖率和运行中数量。

#### Scenario: 非法 Token 字符串

- WHEN 外部事件把 Token 上报为无法解析的字符串或非整数
- THEN 事实保存为 `usage_invalid` 和可诊断原因，不静默变成零，也不阻塞后续事件

### [observability] 故障隔离与兼容

统计故障不得阻断普通 Agent 执行，且系统必须（SHALL）保持现有 Usage API、Token 指标、预算行为和旧事件 JSON 兼容。

#### Scenario: Projector 暂时失败

- WHEN 统计存储暂时不可用
- THEN Agent 继续执行，原始事件保留，恢复后从已提交游标继续

### [observability] 查询性能与下钻

系统必须（SHALL）在存储层完成汇总、Agent、趋势、模型、Session 和 Invocation 聚合，明细使用游标分页。

#### Scenario: 大结果集汇总

- WHEN 查询范围包含超过单页上限的事实
- THEN PostgreSQL 仅向应用返回聚合行，Query 不分页读取全部事实

## Context and Orientation

原始提交是 `493886325`，审查基线是 `3366a433d...493886325`。主要问题位于 `agentscope-service/service-controlplane/internal/usage/{projector,ledger,query}.go`。真实 Managed 投影位于 `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/{SessionNativeLogService,CommittedSessionEventProjector}.java`。Core 的 `SessionRecorder.prepareModel` 当前把 Prompt 和工具写入私有日志，公共投影不得复制这些字段；应使用只含 ID、模型和时间的 `model/dispatch` 元数据。

声明式 Agent 的 `modelConfigRef` 已由 `adapter.RenderAgentConfig` 产生，但 `AgentVersionSnapshot` 当前丢弃该字段；需要让它随快照进入 `HarnessAgentBuildService`，再附加到实际解析的 Model。产品 Managed Agent 的 `agentSnapshot` 只有 `model`（ModelRegistry ID），没有独立 ModelConfig 资源：其 `model_config_ref` 必须保持为空，通过真实 Provider/Model 回退价格，不能编造配置引用。模型覆盖后不得保留覆盖前的配置引用。

`SessionNativeLogService.sink` 当前只给根 Session 写 `root_session_id`，子 Session 只有直接父节点。导出时必须沿 `SessionExportSourceEntity.parentSessionId` 父链解析并传递同一个根 ID，覆盖多层子 Agent；父链缺失或成环时显式进入 `unattributed`，不能退化为当前 Session。

Store 同时具有 Memory/PostgreSQL 实现。`UsageFact.snapshot` 保存完整事实，SQL 可以使用已索引列过滤，并用 JSONB 数值字段聚合；动态 SQL 的字段和分组必须来自固定白名单。Console 源码只修改 `agentscope-service/frontend/`，不手改生成的 `service-controlplane/ui/`。

## File Map

| 文件 | 操作 | 责任 |
| --- | --- | --- |
| `agentscope-core/src/main/java/io/agentscope/core/model/{Model,ModelRegistry}.java` | Modify | Provider 元数据与兼容委托 |
| `agentscope-core/src/main/java/io/agentscope/core/model/AttributedModel.java` | Create | 不丢模型能力的元数据装饰器，支持追加快照配置引用 |
| `agentscope-core/src/main/java/io/agentscope/core/session/SessionModels.java` | Modify | 产生无正文的调用开始元数据 |
| `agentscope-core/src/main/java/io/agentscope/core/model/ChatUsage.java` | Modify | 集中字段名和 reportedFields 合并 |
| `agentscope-service/service-common/src/main/java/io/agentscope/builder/web/managed/{AgentVersionSnapshot,service/AgentVersionService}.java` | Modify | 保留声明式快照的显式 `modelConfigRef`，兼容旧构造器与 JSON |
| `agentscope-service/service-common/src/main/java/io/agentscope/builder/web/persistence/jpa/SessionExportSourceEntity.java` | Modify | 分别持久化日志实例 ID、稳定定义引用/版本和直接父 Session |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/{catalog/HarnessAgentBuildService,config/DataPlaneConfig}.java` | Modify | 附加真实快照配置引用；为默认 DashScope Bean 附加可信 Provider；覆盖时清除旧引用 |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/{SessionNativeLogService,CommittedSessionEventProjector}.java` | Modify | 沿真实父链传播根 Session，投影开始/结束、Run、定义版本、Provider 和配置引用 |
| `agentscope-service/service-dataplane/src/main/resources/db/manual/agent-api-v1-postgresql.sql` | Modify | 新导出源列同时进入全新建表与旧表幂等升级 |
| `agentscope-service/service-controlplane/internal/store/usage_cost.go` | Modify | 聚合类型、PriceMatchKey、游标状态与共享校验 |
| `agentscope-service/service-controlplane/internal/store/{memory,postgres}/usage_cost.go` | Modify | 双 Adapter 聚合与显式游标初始化 |
| `agentscope-service/service-controlplane/internal/store/storetest/{usage_cost.go,suite.go}` | Create/Modify | 双 Adapter 事实、价格、聚合和分页合同，并注册到 `RunSuite` 实际执行 |
| `agentscope-service/service-controlplane/internal/store/postgres/migrations/0114_usage_query.{up,down}.sql` | Create | 游标初始化状态和聚合索引 |
| `agentscope-service/service-controlplane/internal/usage/{projector,ledger,pricing,query,service}.go` | Modify/Create | 严格投影、修订校验、应用服务与聚合查询 |
| `agentscope-service/service-controlplane/internal/httpapi/{usage_handler,server}.go` | Modify | 薄 Handler、新聚合并删除无消费路由 |
| `agentscope-service/frontend/src/features/usage/*` | Modify | 模型分布、执行树、Session/Invocation 和直接/含子级展示 |
| `docs/v2/{en,zh}/service/operations.md` | Modify | 同步真实统计口径和恢复行为 |

## Progress (living)

- [x] 完成两轴代码审查并复核关键发现。
- [x] 记录审查修复设计与实施计划。
- [x] 修复真实模型元数据和调用开始事件。
- [x] 修复 Projector、Ledger 与游标（Task 2 代码和离线验收完成；真实 PostgreSQL 新装/升级及 Append/Projector 交错验收保留）。
- [x] 完成严格数值解析、累计倒退诊断和 ChatUsage 字段集中化（Task 3 目标测试与 Spotless 通过；真实 OpenAI E2E 凭据缺口保留）。
- [x] 完成双 Adapter 存储聚合和新查询接口（Task 4 离线合同通过；真实 PostgreSQL 与百万事实 P95 验收保留）。
- [x] 完成应用服务与薄 HTTP Handler（Task 5 目标 Go/前端测试通过；真实 PostgreSQL 与百万事实 P95 验收保留，Console 完整下钻见 Task 6）。
- [x] 完成 Console 下钻与代码边界清理（Task 6 前端三项检查通过，`fetchUsageFacts` 重新引入时带有真实调用方，未恢复无调用方函数）。
- [ ] 执行全量回归并记录剩余验收缺口。

## Chunk 1: 事实生产、账本和聚合修复

### Task 1: 模型元数据与真实 Managed 投影

**Requirements:** 事实完整性、历史价格稳定、故障隔离与兼容。

- [x] 为 ModelRegistry 创建的 `provider:model` 实例编写真实 Provider 元数据测试，并验证委托模型保留结构化输出和上下文窗口能力；先运行目标测试确认失败。命名 Model 和用户工厂没有可信 Provider 时保持未知，不按名称猜测。
- [x] 增加 `Model` 默认元数据方法和 `AttributedModel` 装饰器，SessionModels 委托这些方法；直接构造的旧 Model 不需要修改。
- [x] 增加快照到模型的失败测试：声明式 `AgentVersionSnapshot.modelConfigRef` 经 `HarnessAgentBuildService` 附加到实际解析模型；产品 Managed 只有模型 ID 时引用为空并走 Provider/Model 回退；模型覆盖后清除旧配置引用。
- [x] `AgentVersionSnapshot` 保留旧参数列表的重载构造器并委托到新签名（引用置空），更新 `AgentVersionService` 两个调用点；测试旧 JSON 无字段可读取，产品 Managed 序列化不产生伪引用。
- [x] 将无 `snapshot.model` 的默认模型路径纳入修复：`DataPlaneConfig.dashscopeModel` 显式附加可信 `dashscope` Provider，测试默认 Managed 模型命中 Provider/Model 回退价格；其他无可信 Provider 的自定义 Bean 保持未知。
- [x] 为 `model/dispatch` 编写公共 `model.started` 投影测试，断言只有调用 ID、模型、Provider、配置引用和时间，没有 messages/tools；开始和结束事件都携带完整计价元数据。
- [x] 在 SessionModels 补齐 dispatch/end 的模型、Provider、配置引用和时间，在 CommittedSessionEventProjector 投影开始/结束及真实元数据，并扩展 Control Plane 白名单。
- [x] 运行相关 Maven 目标测试；实际新增类名为 `HarnessAgentBuildServiceTest`、`ManagedUsageEventChainTest`、`ManagedModelPricingFixtureTest` 和 `AgentVersionSnapshotTest`，并确认每个新增测试均执行。
- [x] 通过生产 `DataPlaneConfig` 默认 DashScope Bean 与产品 Managed 模型 ID 的真实 ModelRegistry SPI 两条离线链生成 `internal/usage/testdata/managed_model_pricing_events.json`；Java 逐字段核对 fixture，Go Projector/Ledger 实际消费 fixture，两条事实均按 Provider/Model 回退价格得到 2 USD。

### Task 2: Projector 初始化、运行中、Session 降级和根归属

**Requirements:** 事实完整性、子 Agent 归因与不重复聚合、故障隔离与兼容。

- [x] 增加失败测试：空库初始化后的首条事件；运行中到完成同事实 Revision；External 无 Attempt ID 的 Session 降级；子 Session 继承根 Agent；根查找失败进入 `unattributed`。
- [x] 为根 → 子 → 孙的多层 Managed Session 导出编写失败测试，断言每个事件携带同一个 `root_session_id` 和真实直接 `parent_execution_node_id`，并覆盖父链缺失、成环及并发同名子 Agent；在 `SessionNativeLogServiceTest` 执行，不以 Go 测试代替。
- [x] 新增 `UsageProjectorState{LastEventID, Initialized}` 和初始化方法。首次无 Backfill 只跳过初始化前已有事件，初始化完成后的事件逐条处理。
- [x] 用固定全局 key 的现有 `Store.WithSessionLock` 包住初始化和每轮推进，保证同一游标跨副本只有一个活跃推进者；可控交错的双 Projector 测试覆盖并发初始化、事件处理和错误后的锁释放，不丢事件且不重复投影。
- [x] Projector 消费 `model.started`、`usage.recorded`、`model.completed`；按字段存在性合并补丁，空值不得清除已有 Token、EndedAt、价格或归属，完成事件更新同一事实。迟到的开始事件不得把已完成事实改回运行中。
- [x] 增加 `model.started → usage.recorded/model.completed → 迟到 model.started` 测试，断言最终 Token、成本、价格版本、EndedAt、根归属均保持不变；需要显式清除的修正必须带字段存在标记，不能与“未上报”混淆。
- [x] `SessionNativeLogService` 沿真实直接父链传递根 Session ID；Control Plane 只通过该 ID 和 SessionRepository 查询根 Session，继承根 Agent ID/名称，不按 Agent 名称猜测，也不以当前子 Session 代替根。
- [x] 分离执行实例和定义身份：根导出源使用 `ManagedSessionDto.agentId/agentVersion`，子导出源以“父定义引用 + 当前 `subagent/spawned.childAgentId`”逐层构造完整声明路径并继承根版本；各路径段使用 RFC 6901 转义（`~`→`~0`、`/`→`~1`），避免同名孙声明或分隔符碰撞。`agentId` 仍只用于打开日志。
- [x] 测试两个不同父节点下的同名孙 Agent 具有不同定义引用；同一声明的并发执行共享定义引用/版本但具有不同 execution node。
- [x] 统一 `run_id` 的投影、HTTP 白名单和 Projector 映射（不混用顶层 `execution_run_id`），开始/结束事件均保留 RunID；定义引用与版本分别进入白名单和事实。
- [x] 在手工 `agent-api-v1-postgresql.sql` 的 `CREATE TABLE` 和幂等 `ALTER TABLE ... ADD COLUMN IF NOT EXISTS` 中同步新增定义引用/版本列；离线结构测试通过，真实 PostgreSQL 全新 schema/旧表升级测试已加入 DSN 门控，当前环境跳过并保留验收缺口。
- [x] 添加 `0115_usage_projector_state` 迁移（`0114` 已被占用），旧零游标行按未初始化处理，不回填历史事件。
- [x] 复审回归：先以“根 → 子 started → 裸 completion → 裸迟到 started”证明旧实现把根归属改成子 Session；Projector 现在仅对新事实应用当前 Session 根和 `unattributed` 默认值，已有事实的缺失归属字段由 Ledger 继承，显式根值仍按根 Session 解析。
- [x] 复审回归：先证明完成后新增同键高价版本会被迟到 started 错选（成本由 2 变为 200），以及缺失/null `started_at` 会覆盖已有开始时间；已计价事实的普通补丁复用原 PriceVersionID，只有新建、未计价或显式计价键修正重新解析，显式 `RepriceUnpriced` 保持强制重估。
- [x] 复审回归：根注册、旧根修复和 descendants 初始根路径统一使用 RFC 6901 段转义；覆盖根 ID 含 `~/`，以及根 `a/b` + 子 `c` 与根 `a` + 子 `b` + 孙 `c` 不碰撞。
- [x] 运行 `go test ./internal/usage ./internal/store/... -count=1`，并运行包含 `SessionNativeLogServiceTest`、`CommittedSessionEventProjectorTest` 的 Maven 目标测试。
- [x] 复审回归：运行中首次完成的显式不同 `started_at` 作为修正保留并按新时间选价，缺失/null 继承原开始时间；完成后同值迟到 started 保持原价，不同值可重选。先观察到修正时间被重置且成本选旧价，修复后目标测试通过。
- [x] 复审回归：`execution_node_id` 与完成事实的 `ended_at` 默认值仅用于新事实；已有事实的缺失/null 补丁分别继承自定义执行节点和原结束时间。先观察到当前 SessionID/OccurredAt 覆盖，修复后目标测试通过。
- [x] 复审回归：旧导出源 `definitionRef=null` 时，直接 sink 和 repair 均省略 `agent_definition_ref`，不再用 DPA 日志实例 ID 伪造定义身份；register/descendants 的合法旧根修复测试保持通过。两条旧源生产路径均先失败后通过。
- [x] 本轮验证：`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过；`SessionNativeLogServiceTest` 与 `CommittedSessionEventProjectorTest` 共 11 项通过，相关 Maven reactor `spotless:check` 通过。
- [x] 复审回归：为 `started → completed/failed/cancelled（ended_at 缺失/null）→ 迟到 started` 增加 6 组测试；旧实现均重开为 `in_progress` 并产生 Revision 3。Ledger 改为按既有终态而非仅按 `EndedAt` 防止重开，修复后终态、空 EndedAt 和 Revision 2 保持稳定。
- [x] 代码质量 Critical：PostgreSQL `eventRepo.Append` 与 Projector 通过复用 `advisorySessionKey` 和共享 `UsageProjectorSessionLockKey` 覆盖初始化 MAX 和整轮推进。新增 DSN 门控的普通推进、初始化低 ID 晚提交/高 ID 竞争交错测试，以及冲突回滚后锁释放和 `pg_notify` 测试；可控 writer/reader 同键单元测试已通过。
- [x] 代码质量 Critical：消除 Append 占池连接等待 Projector、Projector 持独立连接锁后等待池连接的循环等待。Append 改为先用独立 `pgx.Conn` 获取同 key 的 session-level advisory lock，再 `pool.Begin`；整个 commit/rollback 收尾后才关闭独立连接。新增真实 PG 单连接池、Projector 先持锁且 Append 后到的可控回归，并保留现有低 ID writer 先持锁交错及冲突/通知场景；当前未设置 DSN，四项真实 PG 测试明确跳过，同键协议单测通过。
- [x] 代码质量 Important：旧 Managed 事件在顶层 `run_id`、`execution_run_id` 都缺失时回退到 `source.execution_run_id`；新增 Backfill 重放测试，旧实现先观察到 RunID 为空，修复后通过。
- [x] 代码质量 Important：Projector 将已读取的 current 传给 Ledger 内部入口，去掉同一事件锁内的重复 `UsageFactByKey`；新增 `PriceVersionByID` 及 Memory/Postgres 实现和共享合同，已计价补丁不再全量 `ListPriceVersions`。新建、未计价、显式修正和 `RepriceUnpriced` 原路径保持，显式 Reprice 抢先提交的可控交错仍使普通补丁返回 `ErrConflict` 且不覆盖重估结果。
- [x] 本轮验证：`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过；`SessionNativeLogServiceTest` 与 `CommittedSessionEventProjectorTest` 共 11 项通过，Maven reactor `BUILD SUCCESS`。真实 PostgreSQL 新增用例未执行，不以离线测试替代。

### Task 3: 严格数值与 Revision 倒退

**Requirements:** 数据完整性可见、事实完整性。

- [x] 为非法字符串、小数、溢出和累计倒退编写先失败的回归测试，同时验证后续事件仍能处理；负数和子集超限已由现有实现正确拒绝，只新增特征/回归测试，不虚构“旧实现失败”。
- [x] FrameworkMeta 使用 `json.Decoder.UseNumber` 保留 JSON 整数精度，再用统一数值转换替代 Projector 的重复类型分派。Usage 数值必须恰好为整数；错误写入事实诊断，不作为阻断批次的系统错误。
- [x] 测试 `2^53+1` 精确保留、`math.MaxInt64` 合法，超出 int64、小数和非法字符串进入 `usage_invalid`。
- [x] Ledger 比较同事实旧/新累计 Token 字段；倒退产生新 Revision、`usage_invalid` 和空估算成本。
- [x] 组合复审：非法解析或累计倒退后的裸迟到 `started` 与 `RepriceUnpriced` 均保持 `usage_invalid`、原原因、空成本和原价格引用；只有显式 `usage` 修正重新校验。`UsageProvided` 使用 `json:"-"`，`sameFactState` 忽略该内部标记，直接构造完整 UsageFact 的旧 Ledger 调用仍按显式用量处理。
- [x] 集中 ChatUsage Token 字段名及 reportedFields 合并逻辑，替换两个聚合器和各解析器中的字符串副本。
- [x] 运行 Go 目标测试及 Core/模型扩展目标测试和 Spotless。
- [x] 复审回归：Projector 对缺失/null `reportedFields` 保持继承，对显式 `[]` 生成非 nil 空切片；UsageFact 移除该字段的 `omitempty`，JSON 旧缺失/null 输入兼容且 nil 序列化为 null、空切片序列化为 []。显式空集合修正重新校验为 partial 并清除 cached 计价结果；共享 Store 合同覆盖 Memory/PostgreSQL 当前与 Revision 快照的空数组往返。旧实现分别观察到空数组继承旧字段继续 priced、JSON/Memory 快照丢失空数组，修复后目标测试通过。
- [x] 本轮验证：`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 全部通过；PostgreSQL 共享合同已注册，实际执行仍受 `CONTROL_PLANE_TEST_POSTGRES_DSN` 门控。
- [x] 复审回归：`Calculate` 对 `input=MaxInt64、cached=MaxInt64、cacheCreation=1` 的零价用例先观察到旧实现因 int64 加法回绕返回零成本 `priced`；改用 `cached > input-cacheCreation` 比较后再计算 uncached，非法结果保持 `usage_invalid`、空成本和原诊断，`cached+cacheCreation=input` 的 MaxInt64 等值边界合法。`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过。
- [x] 复审回归：cached/cacheCreation 单项超 input、两者合计超 input 与已有 reasoning/toolUse 父/子集关系全部在任何 `partial` 提前返回前校验；仅父值和子值均非 nil 时比较，未知 nil 不按 0 处理。新增 output 缺失、cacheCreation 未上报/缺失等场景，旧实现六项缓存冲突均错误返回 `partial`，修复后必须返回 `usage_invalid`；MaxInt64 溢出与等值边界保持通过。`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过。
- [x] 质量审查 Critical：为六个累计 Token 字段补充重复倒退、无关元数据补丁和恢复到最后合法值的回归，另覆盖 output-only 补丁、损坏 Revision 快照和无合法基线。旧实现让六字段重复倒退及 output-only 补丁恢复 `priced`，且不读取损坏快照；修复后仅对当前非法的显式用量修正倒序解析 Revision，以最近 `usage_status != usage_invalid` 的快照为基线，解析失败返回错误，无合法基线不做历史倒退比较。无语义变化的重复修正仍不新增 Revision，裸补丁和 Revision 冲突语义保持。
- [x] 质量审查 Important：负数校验由 map 遍历改为 input、output、cached、cacheCreation、reasoning、toolUsePrompt 的固定字段顺序切片；多字段同时负数的 100 次诊断稳定性测试在旧实现首轮观察到 `outputTokens`，修复后始终精确返回 `inputTokens is negative`。
- [x] 质量审查 Minor：新增 `ChatUsage.mergeReportedFieldsInto` 直接表驱动测试，覆盖 legacy、显式空集合及非空集合与 target 的并集；真实 `StreamChatResponseAggregator` 分别验证 legacy 最终贡献 input/output/time、显式空集合最终不贡献字段。
- [x] 本轮验证：`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过；Core `ChatUsageTest` 3 项与 Studio `StreamChatResponseAggregatorTest` 5 项通过；相关 reactor `spotless:check` 通过。

### Task 4: 双 Adapter 存储聚合

**Requirements:** 查询性能与下钻、子 Agent 归因与不重复聚合、历史价格稳定。

- [x] 在 Storetest 编写超过 1000 条事实的 Summary、Agent、小时趋势、Model、Session、Invocation、执行节点直接与含子级合同，覆盖多币种、运行中、覆盖率和排序，并在 `storetest.RunSuite` 注册，确保 Memory/PostgreSQL 入口实际执行。
- [x] 扩展 `UsageFactFilter`，在 Memory、PostgreSQL 和 Query 链路支持 `sessionId`、`invocationId`、`executionNodeId`；Repository 明细固定 `ORDER BY id`，使用 `afterId + limit`，Page 返回 `hasMore` 和 `nextAfterId`，不混用 `(started_at,id)` 游标。HTTP 参数接入按任务边界留到 Task 5。
- [x] Storetest 增加同 RootSession 下多子 Session、多 Invocation、多执行节点及至少三页明细的合同，包含相同 StartedAt 和 ID/时间乱序，断言过滤准确且跨页无重复、无遗漏；PostgreSQL 不下拉全量后筛选。
- [x] 定义 `scope=direct|inclusive` 与可选 `nodeId`：Agent 直接口径仅统计各 RootSession 的根执行节点，Agent 含子级统计全部后代；节点直接口径等值过滤 execution node，节点含子级按 Session 执行树解析后代后聚合。增加子节点含后代且每条 Fact 仅计一次的 Store 合同。
- [x] 增加 Query 的 fake/spy，令旧 `ListUsageFacts` 全量读取路径被调用即失败，证明 Summary/Agent/TimeSeries/Model/Session/Invocation 只走新聚合方法；超过 1000 条正确性测试本身不冒充性能或实现证明。
- [x] PostgreSQL 合同使用 pgx query tracer 和离线 SQL 合同，断言聚合 SQL 只返回聚合行且过滤下推，而非读取 snapshot 全量后内存筛选；真实 tracer 执行仍需 DSN。
- [x] 定义 `PriceMatchKey`、共享价格校验和匹配优先级，Memory/Postgres 复用；保持 Tenant model_config→Platform model_config→Tenant provider/model→Platform provider/model。
- [x] Repository 新增 Summary、分组和趋势聚合方法。Memory 在存储实现内聚合；PostgreSQL 使用参数化 SQL 与固定分组白名单，仅返回聚合行。
- [x] Query 改为调用 Repository，不再 `listAll`。保留 Summary JSON 字段和多币种字符串金额。
- [x] 运行 `go test ./internal/store/... ./internal/usage -count=1` 及必要 HTTP 兼容测试；当前无 PostgreSQL DSN，真实合同明确跳过并保留缺口。

## Chunk 2: API、Console、清理和验收

### Task 5: 应用服务与薄 HTTP Handler

**Requirements:** 查询性能与下钻、故障隔离与兼容。

- [x] 为价格创建后重估、模型/Session/Invocation 聚合和 Agent 树汇总编写 Handler 失败测试（先在 `usage_query_handler_test.go` 观察到 `server.usageSvc`/`usage.NewService` 未定义的编译红灯，再转绿）。
- [x] 新建 Usage 应用服务编排 `AddPriceVersion + RepriceUnpriced`；`internal/usage/service.go` 的 `Service` 提供 `CreatePrice`/`RepriceUnpriced`/`ListPriceVersions`，重估失败用 `ErrPriceReprice` 标记；Handler 只解析、调用和映射。
- [x] 添加 `/usage/models`、`/usage/sessions`、`/usage/invocations`；这些端点及 `/usage/facts` 接受 `agentId`、`rootSessionId`、`sessionId`、`invocationId`、`executionNodeId` 等白名单过滤条件。模型聚合选择 Agent/节点时必须带对应过滤条件（`TestUsageWhitelistFiltersReachApplicationService` 断言 `agentId`/`nodeId`/`scope` 下传）。
- [x] 聚合和事实下钻统一接受 `scope=direct|inclusive` 与 `nodeId`：无 `nodeId` 时表示所选根 Agent 的直接/含子级口径，有 `nodeId` 时表示该节点直接/含子级子树；`executionNodeId` 只保留精确直接过滤语义。Handler/Store 测试验证子节点含子级包含全部后代且 Fact 仅计一次（`TestUsageAgentTreeReturnsDirectInclusiveAndPagedFacts` 断言子树 inclusive=6、direct=2）。
- [x] Agent 树返回含子级汇总、节点直接汇总及分页事实；事实响应包含 `hasMore` 和 `nextAfterId`，请求固定按 ID 排序并携带 `afterId + limit`，非法游标和超限 limit 返回明确 400（`TestUsageRejectsInvalidCursorLimitAndScope`）。
- [x] Handler 测试覆盖同 RootSession 多子 Session、多 Invocation 和三页事实（含相同 StartedAt、乱序 ID），验证过滤参数传到应用服务且跨页无重复遗漏（模型/Session/Invocation 端点与 Agent 树用例覆盖多子 Session/Invocation，游标用例覆盖 9 条/三页/相同 StartedAt/乱序 ID，白名单 spy 覆盖参数下传）。
- [x] 合并重复事实响应逻辑（`usageFacts` 与 Agent 树共用 `FactPage`/`usageFilter`），删除未读取 `priceId` 的路由和无调用方 `fetchUsageFacts`。
- [x] 验证 Console JWT、Tenant/Namespace 和 Application API Key 权限仍由现有中间件执行（路由保留在 `/api/v1` 的 auth/scope/namespace/RBAC/authz 中间件组内，Handler 单测刻意绕过 console 资源鉴权，授权由 `namespace_access` 测试覆盖）。

### Task 6: Console 完整下钻

**Requirements:** 查询性能与下钻、数据完整性可见、子 Agent 归因与不重复聚合。

- [x] 为新增 API 类型、模型分布、Session/Invocation 请求、过滤分页和节点直接汇总编写失败测试（新增 `usageModel.test.ts`、`UsageOverviewPage.test.tsx`、`AgentUsageTree.test.tsx` 并扩展 `api.test.ts`；先观察到 `usageModel` 模块缺失、新 fetcher 未定义和总览缺少模型分布的红灯，共 4 文件/7 项失败，再转绿）。
- [x] 总览增加模型分布；Agent 页调用带 `agentId` 和 `scope` 的 `/usage/models`，选择执行节点后传递 `nodeId` 而不是仅做等值过滤，按当前直接/含子级口径展示各模型的 Token、分币种已知成本和计价覆盖率；测试根 Agent 直接口径和子节点含子级请求（`usageDrilldownParams` 纯合同 + `fetchUsageModels` 实际 URL 断言）。
- [x] Agent 页展示直接与含子级 Token/成本、执行树、Session/Invocation 和调用明细，不依赖固定 1000 条事实计算节点总量（汇总/节点来自 tree 端点服务端聚合，事实每页 `limit=100`）；点击 Session/Invocation/节点时携带对应过滤条件，并提供清除入口。
- [x] 明细使用 `nextAfterId` 加载后续页并追加结果，覆盖至少三页无重复遗漏（`useInfiniteQuery` + `flattenFactPages` 按 ID 去重排序，组件三页测试断言 8 条事实无重复无遗漏）；切换过滤条件或统计口径时由 `usageDrilldownKey` 变更重置游标和已加载明细。
- [x] 保留分币种金额（`formatCost`）、未知用量（`?`）、异常状态（`pricingStatus`/`invalidReason`）、运行中（`runningCalls`/`callStatus`）与 `asOf`；文案统一为 `Known estimated cost` 并保留 `not a provider invoice`，不把已知成本描述为完整账单。
- [x] 运行 `npm test && npm run lint && npm run build`（36 文件/160 用例通过；0 errors/102 warnings 沿用既有基线；`tsc --noEmit && vite build` 通过）。

### Task 7: 文档与全量验证

**Requirements:** 全部。

- [x] 更新中英文操作文档，说明真实 Provider/配置价格、运行中事实、Session 降级、游标恢复和下钻口径。
- [x] 运行 `go test -p 1 ./... && go vet ./... && make build`。
- [x] 运行相关 Maven 模块测试与 Spotless；执行前端和文档标准检查。
- [x] 因修改 Core 公共 `Model` 合同且跨 Core/Harness/Service，必须从仓库根目录执行完整 `mvn -B -T1 clean verify`；若被既有 OpenAI E2E 401 等环境失败阻断，记录准确命令、失败用例和环境原因，不能用目标测试代替全量验收。
- [x] 使用 Fake Model 走通价格配置、父子 Agent、重复/迟到/非法事件、模型/Session/Invocation 下钻及三页明细；不能执行的项目明确记录。
- [x] 检查 `git diff --check`、完整 diff、生成文件和密钥；不提交或部署，除非用户另行授权。
Task 7 结果见下方 Outcomes & Retrospective 的 Task 7 段：全部 6 项已执行；`make build`、`mint validate`、Maven 模块 `test` 与完整 `mvn -B -T1 clean verify` 因环境阻断未通过，均如实记录，不冒充通过。

## Validation and Acceptance

从仓库根目录运行目标 Go 测试、Java 测试和前端测试。针对本次已确认缺陷新增的回归测试必须先证明旧实现失败；对负数和子集超限等现有正确行为只增加特征测试，不要求人为制造红灯。PostgreSQL 测试使用独立临时 schema，不连接业务数据。人工验收时配置输入每百万 Token 1 USD、输出 2 USD，Fake Model 上报 100 万输入、50 万输出且缓存明确为零，单次调用应显示 2 USD；含两个子 Agent 的根 Agent 只出现一次，含子级结果等于三次调用之和，节点直接结果各自独立。

标准命令：

```bash
(cd agentscope-service/service-controlplane && go test -p 1 ./... && go vet ./... && make build)
mvn -T1 -pl agentscope-core,agentscope-service/service-dataplane -am test
mvn -B -T1 clean verify
(cd agentscope-service/frontend && npm test && npm run lint && npm run build)
(cd docs && npm test && npm run validate && npm run broken-links)
```

百万事实 P95 基准不是用单元测试替代；若未装载约定数据，最终报告必须保留该性能验收缺口。

## Interfaces and Dependencies

不新增第三方依赖。Core `Model` 只增加带默认值的元数据方法，旧实现保持二进制/源码兼容。Go `UsageRepository` 使用 `PriceMatchKey`、显式 ProjectorState 和聚合类型；Memory/Postgres 必须满足同一 Storetest。HTTP 保留现有 Summary 字段，新字段和端点均为增量。

## Idempotence and Recovery

迁移只新增列和索引。初始化操作可重复执行；Backfill 仍是显式选择。事实唯一键、Revision 审计和来源事件保持不变。聚合 SQL 可重试且无副作用；价格创建后的重估失败需要可重试入口，不得删除已创建价格版本。

## Surprises & Discoveries (living)

- Observation: 产品 Managed Agent 的 `model` 是 ModelRegistry ID，真实 Provider 只有在模型解析后才能确定。
  Evidence: `HarnessAgentBuildService.java:394-399` 与 `ModelRegistry.java`。
- Observation: `request/prepared` 私有事件包含 messages/tools，公共开始事实应使用 `model/dispatch`。
  Evidence: `SessionRecorder.java:592-609`。

## Decision Log (living)

- Decision: 采用现有模块内增量修复，不重写账本，不修改旧 Usage API 和预算路径。
  Rationale: 控制回归面并保持已部署数据兼容。
  Date/Author: 2026-11-29 / Kimi。
- Decision: 不为修复前事件强制补算历史成本。
  Rationale: 遵守 Spec 4.19；游标修复只保证初始化后的新事件不漏记。
  Date/Author: 2026-11-29 / Kimi。
- Decision: 当前事实非法且收到显式用量修正时，累计倒退以最近合法 Revision 为基线，而不是当前非法快照；只有该路径读取 Revision，避免给裸补丁和重估增加存储依赖。
  Rationale: 当前非法值可能已低于最后合法累计值，以其为基线会让重复倒退或仅修改其他字段的事件错误恢复计价；没有合法基线时不凭空做历史比较。
  Date/Author: 2026-11-30 / Kimi。
- Decision: PostgreSQL 的所有 `session_events` Append 与 Usage Projector 使用同一 advisory key 全局互斥；二者均在独立 `pgx.Conn` 上获取 session-level 锁，Append 在借用池连接和 `pool.Begin` 前完成锁等待。
  Rationale: BIGSERIAL 在提交前分配 ID，只有让 ID 分配、提交与 MAX/游标读取排序互斥，才能避免游标越过晚提交的低 ID。Append 持锁期间完成整个事务，随后关闭独立连接释放锁，避免占池连接等待 Projector 而形成循环等待。权衡是同一数据库的事件写入被全局串行化，牺牲写入吞吐和并发度以换取不漏事件；Memory 继续使用自身 keyed mutex，原 `pg_notify` 和 `ErrConflict` 语义不变。
  Date/Author: 2026-11-30 / Kimi。
- Decision: Usage 明细 `limit` 上限固定为 1000（合法区间 1..1000）；新增聚合端点与价格重估重试路由全部保留在 `/api/v1` 现有中间件组内，Handler 单测刻意绕过 console 资源鉴权。
  Rationale: 既有 `AgentUsageTree.tsx` 请求 `limit=1000`，上限取 1000 不破坏现有调用；权限由生产中间件组继续保证，单测只覆盖解析/编排/映射，避免为测试伪造 Tenant/Namespace 授权或撞上 `/invocations`、`tenant` 的中间件启发式规则。
  Date/Author: 2026-11-30 / Kimi。
- Decision: Agent 页汇总与明细分两个请求：tree 端点以 `limit=1` 只取服务端 `directSummary`/`inclusiveSummary`/`nodes`，明细改由 `/usage/facts` 的无限查询按 `nextAfterId` 翻页；所有下钻过滤条件进入 React Query key。
  Rationale: 翻页若继续打 tree 端点会重复执行四次聚合；拆分后每页只做一次游标查询，且 `fetchUsageFacts` 有真实调用方，不恢复 Task 5 删除的无调用方函数。过滤/口径变化换 key 让无限查询自然重置游标与已加载事实，无需手动清空状态。代价是 Agent 页不带总览时间范围，按全部历史用量下钻。
  Date/Author: 2026-12-01 / Kimi。
- Decision: Task 7 文档对齐只改 `docs/v2/en/service/operations.md` 与 `docs/v2/zh/service/operations.md`，不改 `docs/v2/zh/jev/operations.md`。
  Rationale: 后者是 JEV SDK 的 ZH-only 页面、无 EN 对应、被 `docs/.mintignore` 排除，也不属于 Service Usage & cost 主题；保持两页逐段对齐与双向语言链接即可。
  Date/Author: 2026-12-01 / Kimi。
- Decision: `make build` 因 `/Users/yanghui/.svn` 与项目 git 双 VCS 触发 Go 1.27 VCS stamping 报错，不修改 Makefile，记录为环境缺口；`GOFLAGS=-buildvcs=false make build` 只作可编译性诊断，不代替标准命令。
  Rationale: 该问题与本次用量/成本改动无关，加 `-buildvcs=false` 属范围外代码改动；保持 diff 最小并如实保留失败。
  Date/Author: 2026-12-01 / Kimi。
- Decision: 完整 `mvn -B -T1 clean verify` 与模块 `test` 因 `OpenAIOfficialAPIE2ETest` 的 401 `invalid_api_key` 失败时，不禁用、跳过、弱化测试或改凭据，也不以目标测试替代全量验收。
  Rationale: 该在线 E2E 套件需要有效厂商凭据；按 Task 7 要求记录准确命令、5 个失败用例与环境原因，保留该验收缺口。
  Date/Author: 2026-12-01 / Kimi。
- Decision: 人工 Fake Model Console 走查无可运行产物（无脚本、无 main/CLI、无 `FakeModel` 类），改以离线等价链路替代并明确记录未执行项。
  Rationale: 该走查仅以 prose 存在于 spec/design/exec plan；离线链路覆盖价格配置、父子 Agent、重复/迟到/非法事件、模型/Session/Invocation 下钻与多页 ID 游标，但不能冒充已部署 Console 的人工验收。
  Date/Author: 2026-12-01 / Kimi。

## Outcomes & Retrospective (living)

Task 1 的两条真实离线生产链保持通过：默认 DashScope Bean 和产品 Managed SPI 模型经真实 Agent、SessionModels 与公共投影生成共享 fixture，Go Projector/Ledger 均通过 Provider/Model 回退得到同一条 2 USD 事实。Task 2 已补齐 External 无 Attempt ID 的 Session 粒度降级（Managed 不做 Session 降级）、双 Projector 可控交错与故障恢复、根→子→孙全事件根归属、同名声明并发执行及不同父节点同名孙定义路径。迟到 started 既可补全完成事实的缺失元数据，也不会重开事实；重复无语义变化补丁不新增 Revision。

Task 2 Spec 复审的三项必须修复均按先红后绿完成：裸 completion/started 不再覆盖子调用既有根归属；普通补丁不再因新价格版本或缺失/null `started_at` 改写已计价事实的历史价格与开始时间；根定义路径段在注册、修复和 descendants 遍历中统一转义。旧实现红灯分别直接观察到子 Agent 覆盖根 Agent、新高价使成本从 2 变为 200、事件时间覆盖 StartedAt，以及根路径未转义和路径碰撞；新增测试修复后全部通过，原有 `RepriceUnpriced` 重估测试保持通过。

验证结果：`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过，双 Projector 交错测试额外 `-count=20` 通过；相关 Maven 目标共 53 个测试，51 个通过、2 个真实 PostgreSQL 测试跳过，包含真实生产链 fixture、`SessionNativeLogServiceTest` 和 `CommittedSessionEventProjectorTest`；相关模块 `spotless:check` 与 `git diff --check` 通过。

Task 3 先红后绿证据：旧 Projector 将 `2^53+1` 截成 `2^53`，并把非法字符串、小数和溢出值写成零或部分用量；旧 Ledger 对六个累计 Token 字段的倒退均仍写入 `priced` Revision 2。修复后新增回归全部通过，非法值保留空指针和诊断、后续合法事件继续处理，倒退保留新 Revision 但清除估算成本。负数与子集超限作为既有正确行为的特征测试保留，没有虚构红灯。ChatUsage 字段常量及 legacy/显式上报字段合并入口已被两个聚合器和六类模型解析器复用。

Task 3 验证：`go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 通过；9 个 Core/模型解析/流式聚合目标测试类通过，相关模块显式 `spotless:check` 通过。Core、DashScope、OpenAI Official、Gemini、Anthropic、Ollama、Studio 完整模块测试通过；OpenAI 模块完整测试执行 604 项，仅真实 `OpenAIOfficialAPIE2ETest` 的 5 个外部调用因 HTTP 401 无效 API Key 失败，另有 4 项跳过，未修改凭据或弱化测试。

Task 2/3 组合缺陷按先红后绿修复：旧实现对非法解析后的裸迟到 `started` 清除原因并选中新价格得到 200 USD，对累计倒退后的同类事件得到 190 USD；两条新增回归均直接观察到该失败。修复后非法状态、原因、空成本、价格引用和 Revision 保持稳定，显式合法用量修正可恢复计价，重复修正不产生伪 Revision，直接完整 UsageFact 修正及原有未计价重估保持通过。最终 `go test ./internal/usage ./internal/store/... ./internal/httpapi -count=1` 全部通过。

Task 2/3 最后两项复审修复同样完成先红后绿：无 EndedAt 的三种终态在迟到 started 后保持稳定；reportedFields 的缺失/null 继承与显式空集合清除语义分离，空数组贯穿 JSON、Memory 当前/Revision 快照，并纳入 PostgreSQL 共享合同。显式空集合的用量修正会重新校验为 partial，不再沿用旧 cached 计价信息。目标 Go 测试全部通过，未提交、未改 worktrees。

Task 2 代码质量三项复审已修复：旧 Managed 嵌套 RunID 重放、Projector 重复事实读取和已计价补丁全量价格扫描均先观察到失败再转绿；PostgreSQL writer/reader 同键协议由可控单元测试验证，真实 PG 测试通过触发器暂停生产 Append 来构造低 ID 未提交、高 ID 和 Projector 竞争，而非只检查 SQL。显式 Reprice 与普通观察值补丁的 Revision 冲突保持。完整 Go usage/store/httpapi 和必要 Java 11 项测试通过。

Task 2 收尾复核：单连接池通知回归将 Store 池固定为 1，LISTEN/WaitForNotification 改用独立 `pgx.Conn`，避免监听占用唯一池连接而使后续 Append 等待自身；该用例仍覆盖冲突回滚后的锁释放、后续 Append 和通知载荷。2026-11-30 复跑完整 Go usage/store/httpapi 与 11 项 Java 目标测试均通过，postgres 同键协议单测通过；三个真实 PG 用例（含单连接池通知用例）因未设置 `CONTROL_PLANE_TEST_POSTGRES_DSN` 明确跳过，不能记为真实数据库验证通过。`git diff --check` 通过，未提交、未改 worktrees。

Task 2 最新 Critical 已修复：Append 不再先 `pool.Begin` 后等锁，而是在独立连接上取得与 Projector 同 key 的 session-level advisory lock 后才借用池连接；事务 commit/rollback 收尾后关闭独立连接。新增单连接池真实 PG 回归，以受控 Projector 游标读取暂停确保持锁顺序，并在 Append 已成为同 key waiter 后放行；旧实现会占住唯一池连接导致 Projector 无法继续，新实现应由 Projector 先完成再 Append。现有低 ID writer 先持锁、冲突回滚和通知测试保持。`go test ./internal/store/... ./internal/usage ./internal/httpapi -count=1` 通过；当前无 DSN，四个真实 PG 场景均明确跳过，未观察旧实现真实红灯，也未把新场景记为真实数据库验证通过。

Task 3 定价复审已修复缓存子集加法溢出：旧实现将 `MaxInt64 + 1` 回绕为负数并返回零成本 `priced`，新增回归先复现该结果；修复使用减法比较，保留等值合法边界，完整 Go usage/store/httpapi 目标回归通过。未提交、未改 worktrees。

Task 3 缺失字段与非法子集顺序复审已修复：旧实现因 output 缺失或 cacheCreation 未上报/缺失，在缓存冲突检查前返回 `partial`，六项新增缓存回归均先观察到该错误；现将 cached/cacheCreation 单项及合计关系与 reasoning/toolUse 一并放在 `partial` 前校验，合计使用无溢出的减法比较，未知 nil 仍保持未知。修复后非法冲突统一返回 `usage_invalid`，未知 input 仍为 `partial`，MaxInt64 溢出与等值边界保持；完整 Go usage/store/httpapi 目标回归通过。未提交、未改 worktrees。

Task 3 本轮三项质量审查已完成：非法当前值不再充当显式修正的历史基线，六字段重复倒退和 output-only 补丁均保持 `usage_invalid`，真正恢复到最后合法累计值才重新计价；Revision 快照解析错误显式返回，无合法基线不做倒退比较。负数诊断采用固定字段顺序，ChatUsage 合并及真实 Studio 聚合器的 legacy/显式空集合行为均有直接测试。完整 Go usage/store/httpapi、Core 3 项、Studio 5 项目标测试和 Spotless 通过；未提交、未改 worktrees。

Task 4 已完成 Repository/Storetest/Query 范围：Storetest 注册并实际由 Memory 入口执行 1005 条事实的 Summary、Agent direct/inclusive、小时趋势、Model、Session、Invocation 合同，另覆盖执行树中间无用量节点、空 seed、多子 Session/Invocation、五页 ID 游标和价格优先级。Query 的六种聚合与明细 Page 均走新 Repository 方法，spy 将旧 `ListUsageFacts` 路径设为直接失败；Summary JSON 字段保持原名，成本仍按币种输出字符串。Memory 在实现内聚合，PostgreSQL 以参数化过滤、固定分组白名单、递归 CTE 和 JSONB 数值 SUM/COUNT 聚合，汇总与分币种成本 SQL 都只产生聚合行。

Task 4 先红后绿记录：新聚合类型、共享价格规则和 Storetest 合同在旧代码上首先编译失败；补充的 `executionNodeId + scope=direct` 精确语义合同在旧 Memory 上实际得到 0 而非 2，修正后转绿。`go test ./internal/store/... ./internal/usage -count=1` 全部通过，`go test ./internal/httpapi -run 'TestModelPriceEndpointsAndSummary|TestModelPriceRejectsNegativeRate' -count=1` 通过，`git diff --check` 通过。未修改 HTTP/Console、未提交/stage/push/部署、未改 `.worktrees/*`。

Task 4 剩余验收缺口：未设置 `CONTROL_PLANE_TEST_POSTGRES_DSN`，因此 PostgreSQL Storetest 与 pgx tracer 真实执行均明确跳过；离线 SQL 下推/白名单断言和 Memory 共享合同已通过，但不能记为真实 PostgreSQL 通过。1005 条单元合同只证明正确性，百万事实 P95 性能验收仍未执行。

Task 4 存储聚合复审两处口径已修复：终态（completed/failed/cancelled）缺少 `endedAt` 的事实此前被 Memory 的 `EndedAt==nil` 与 PostgreSQL 的 `endedAt IS NULL` 判为运行中，现 Memory `usageModelCallFinished` 与 PostgreSQL `usageFinishedModelCall`/`usageRunningModelCall` 统一以终态 `CallStatus` 或 `endedAt` 判定完成；空归属事实（缺 `rootSessionId` 或 `executionNodeId`）在 `scope=direct` 下两 Adapter 口径不一致，现统一要求执行节点与根 Session 非空且相等。新增 `TerminalStatusWithoutEndedAt`、`DirectScopeExcludesEmptyAttribution` 共享合同及对应离线 SQL 断言；执行树合同补充中间无用量节点、环（`UNION` 去重）、空 seed 与跨 Tenant 同名节点，并断言 `executionNodeId` 精确过滤不随 scope 改变。验证：`go test ./internal/store/... ./internal/usage ./internal/httpapi -count=1` 通过；`go test ./... -count=1` 仅 `internal/runtimehost/provider/qoder` 审批传输用例偶发失败（与 Task 4 无关，单独 `-count=3` 通过）；`git diff --check` 与 gofmt 通过。真实 PostgreSQL RunSuite/tracer 仍受 `CONTROL_PLANE_TEST_POSTGRES_DSN` 门控跳过，百万事实 P95 未执行，不记为真实数据库或性能验收通过。未提交、未改 worktrees。

Task 5 已完成应用服务与薄 HTTP Handler：`internal/usage/service.go` 的 `Service` 编排 `AddPriceVersion + RepriceUnpriced`，重估失败保留已创建价格并以 `ErrPriceReprice` 映射 500 与 `/model-prices/reprice` 重试入口；Handler 只做白名单参数解析、调用与映射，统一 `afterId + limit`（1..1000）、`scope=direct|inclusive` 及 RFC3339 `start/end`，非法游标/超限/非法 scope/非法日期返回 400。新增 `/usage/models`、`/usage/sessions`、`/usage/invocations`；`usageFilter` 将 `agentId`、`rootSessionId`、`sessionId`、`invocationId`、`executionNodeId`、`nodeId`、`scope` 等参数下传应用服务，模型聚合选择 Agent/节点时携带对应过滤条件。Agent 树返回 `items`、`asOf`、`hasMore`、`nextAfterId`、`directSummary`、`inclusiveSummary`、`nodes`，汇总/节点剥离游标仅用过滤条件，事实页按 ID 稳定游标分页；子节点 `scope=inclusive` 含全部后代且每条事实仅计一次。删除未读取 `priceId` 的 `POST /model-prices/:priceId/versions` 路由与无调用方 `fetchUsageFacts`；Memory/Storetest 的 Agent 名称规则与 PostgreSQL `COALESCE(MAX(NULLIF(snapshot->>'rootAgentName','')),'')` 对齐，新增 `UsageAgentDisplayName` 共享合同。

Task 5 验证：`go test ./internal/store/... ./internal/usage ./internal/httpapi -count=1` 通过；`go test ./... -count=1` 仅 `internal/runtimehost/provider/qoder` 审批传输用例偶发失败（与 Task 5 无关，单独 `-count=3` 通过）；前端 `npm test`（33 文件/140 用例）、`npm run lint`（0 errors/102 warnings）、`npm run build`（`tsc --noEmit && vite build`）通过；`git diff --check` 与 gofmt 通过，生成的 `service-controlplane/ui/` 输出被 `.gitignore` 忽略。真实 PostgreSQL Storetest/pgx tracer 仍受 `CONTROL_PLANE_TEST_POSTGRES_DSN` 门控跳过，1005 条单元合同只证明正确性，百万事实 P95 未执行，不记为真实数据库或性能验收通过。Task 7 文档/全量验证仍待执行（Task 6 见下段）。未提交、未改 `.worktrees/*`。

Task 6 已完成 Console 完整下钻：`api.ts` 新增 `UsageScope`、`UsageQueryParams`、`ModelUsage`、`SessionUsage`、`InvocationUsage`、`ExecutionNodeUsage`、`UsageFactPage`、`AgentUsageTreeResponse` 类型与 `/usage/models|sessions|invocations|facts` 请求函数；`usageModel.ts` 集中 `usageDrilldownParams`（选中节点传 `nodeId` 而非 `executionNodeId` 等值过滤）、`usagePageParams`（`afterId + limit`）、`usageDrilldownKey`（口径/过滤变化即换 key 重置游标与已加载明细）、`flattenFactPages`（按 ID 去重排序）与 `selectedUsageSummary`。总览新增模型分布卡片；Agent 页用一次 tree 请求（`limit=1`）取服务端 `directSummary`/`inclusiveSummary`/`nodes`，另用 `/usage/facts` 的 `useInfiniteQuery` 按 `nextAfterId` 翻页，避免每翻一页重复执行四次聚合；`/usage/models|sessions|invocations` 均携带 `agentId`、`scope` 及当前 `nodeId`/`sessionId`/`invocationId`。点击节点、Session、Invocation 时改状态并驱动全部请求重新下钻，提供清除入口。明细保留分币种已知成本、未知用量、异常状态、运行中与 `asOf`，文案统一为 `Known estimated cost` 并注明非账单。

Task 6 先红后绿：新增/扩展测试先在旧实现上观察到 `usageModel` 模块缺失、5 个新 fetcher 未定义及总览缺少模型分布，共 4 文件/7 项失败；实现后 `npm test` 36 文件/160 用例通过，`npm run lint` 0 errors/102 warnings（沿用既有基线，usage 新文件 0 warning），`npm run build`（`tsc --noEmit && vite build`）通过，`git diff --check` 通过，生成的 `service-controlplane/ui/` 仍被 `.gitignore` 忽略。Agent 页当前按全部历史用量下钻、未带总览的时间范围选择，属本轮有意收窄的展示范围。真实 PostgreSQL Storetest/pgx tracer 仍受 `CONTROL_PLANE_TEST_POSTGRES_DSN` 门控跳过，百万事实 P95 未执行，不记为真实数据库或性能验收通过。Task 7 文档与全量验证仍待执行。未提交、未改 `.worktrees/*`。

剩余验收缺口：当前环境没有 `AGENTSCOPE_TEST_POSTGRES_URL`，Docker daemon 也未运行，因此 `AgentApiPostgresSchemaTest` 的真实全新 schema 与旧表升级两项未实际执行；离线 SQL 结构断言已通过，但不冒充真实 PostgreSQL 验收。真实 OpenAI E2E 需要有效凭据后重跑。Task 7 全量构建不在本轮 Task 2/3 范围内。

Task 7 文档对齐已完成：`docs/v2/en/service/operations.md` 与 `docs/v2/zh/service/operations.md` 各以一次精确替换把 `## Observe token usage and estimated cost` / `## 观测 Token 用量与估算成本` 扩为 9 段逐行对齐的说明，补齐真实 Provider/配置价格（Managed Agent 的 `modelConfigRef` 为空、按真实 Provider + Model 回退计价；价格来自配置，不是厂商实时价或账单）、运行中事实（终态 `CallStatus` 优先于 `endedAt`，迟到开始事件不能重开已完成事实，运行中调用不进覆盖率分母）、Session 降级（仅 External 无调用级标识时可降级，`granularity`/`reportedFields`/`unattributed` 让限制可见，覆盖率不可用而非零）、持久游标恢复与 `afterId + limit`/`nextAfterId`/`hasMore` 的 ID 游标恢复，以及 `scope=direct|inclusive`、`nodeId` 子树与 `executionNodeId` 等值过滤、`directSummary`/`inclusiveSummary` 服务端聚合的下钻口径；新增 `/usage/models|sessions|invocations|facts` 与 `POST /api/v1/model-prices/reprice` 端点说明。保留分币种已知成本、`partial`/`unpriced`/`usage_unavailable`/`usage_invalid`、明确零与未上报字段的区别、`as_of`、`not a provider invoice` 与 Session Budget 独立链路。两页均为单 hunk `@@ -88,13 +88,21 @@`，`2 files changed, 22 insertions(+), 6 deletions(-)`，LF/final newline/无尾随空格，`<span id="troubleshooting"></span>` 仅作上下文未变；`docs/v2/zh/jev/operations.md` 未改。

Task 7 验证结果（通过项）：Go `go test -p 1 ./...` exit 0（39 ok、14 无测试包、0 FAIL），`go vet ./...` exit 0（无输出）；`TestRunStopsChildWhenApprovalTransportFails` 全量通过且 `-count=3` 隔离通过。`mvn -T1 -pl agentscope-core,agentscope-service/service-dataplane -am spotless:check` exit 0（22/22 SUCCESS、0 violations）。`mvn -T1 -pl agentscope-service/service-dataplane -am test -Dtest=ManagedModelPricingFixtureTest -Dsurefire.failIfNoSpecifiedTests=false` exit 0（Tests run: 1, Failures: 0）。前端 `npm test` 36 文件/160 用例、`npm run lint` 0 errors/102 warnings（usage 新文件 0 warning）、`npm run build` 均 exit 0；产物只落在 `.gitignore:110` 忽略的 `service-controlplane/ui/`。文档 `npm test` 13/13、`npm run broken-links` 报 `success no broken links found`、`npm run validate` 的本地半段 `npm run check` 报 `430 pages, 584 redirects: navigation, syntax, local links, anchors and assets passed.`。`git diff --check` exit 0；完整 diff 54 文件 `3680 insertions(+), 461 deletions(-)` 全为 `M`、无二进制/生成物/已跟踪 UI 输出；密钥扫描无真实凭据（仅文档化假 fixture 与环境变量名）；无暂存，`.worktrees/*` 未改，状态 86 = 54 改 + 32 未跟踪。

Task 7 验证结果（未通过与环境阻断，如实记录、不冒充通过）：`(cd agentscope-service/service-controlplane && go test -p 1 ./... && go vet ./... && make build)` 前两项 PASS，但 `make build` exit 2——Go 1.27 VCS stamping 同时发现项目 git 与父目录 `/Users/yanghui/.svn`（`error obtaining VCS status: multiple VCS detected`）；仅以 `GOFLAGS=-buildvcs=false make build` 诊断可编译性通过，未改 Makefile。`mvn -T1 -pl agentscope-core,agentscope-service/service-dataplane -am test` exit 1：reactor 19 SUCCESS / 1 FAILURE / 2 SKIPPED，5805 用例中 5 失败、0 errors、34 skipped。`mvn -B -T1 clean verify`（仓库根目录、准确命令）exit 1：97 模块 20 SUCCESS / 1 FAILURE / 76 SKIPPED，5809 用例中 5 失败、0 errors、34 skipped，耗时 06:40 min，构建在第 20 个模块 `agentscope-extensions-model-openai` 中止。5 个失败用例全部位于 `io.agentscope.extensions.model.openai.OpenAIOfficialAPIE2ETest`：`testApplyOptions`、`testDefaultBaseUrlCall`、`testMultiTurnConversation`、`testNonStreamingCall`、`testStreamingCall`；错误为 `ModelException: Failed to call OpenAI API: OpenAI API request failed with status 401 | ... "code": "invalid_api_key" [model=gpt-4o-mini, provider=openai]`，流式用例为 `AuthenticationException: HTTP transport error during streaming: HTTP request failed with status 401`。根因是该在线 E2E 套件需要有效厂商凭据，当前 `OPENAI_API_KEY` 已设置但被拒绝；另有 4 个 surefire 跳过（`MINIMAX_API_KEY` 缺失、一个已记录不可达的 converter 回退用例、两个 GLM 手工调试用例）。环境为 Maven 3.9.9 / Java 21.0.7（项目目标 Java 17）。未禁用、跳过、弱化任何测试，未改凭据，未用目标测试替代全量验收。`(cd docs && npm run validate)` 的 `mint validate` 因未登录挂起（`mint status`: `error not logged in. Run mint login to authenticate.`，`api.mintlify.com` 返回 401），记为环境缺口。

Task 7 Fake Model 走查：仓库中没有名为 `FakeModel` 的类、脚本、main 或 CLI，也没有可运行的已部署 Console 走查产物；该场景仅以 prose 存在于 `docs/exec-plans/active/2026-11-29-agent-usage-cost-review-fixes.md:238,243`、`docs/exec-plans/active/2026-11-27-agent-usage-cost.md:198,206,234`、`docs/domains/observability/agent-usage-cost-spec.md:340` 与 `docs/domains/observability/agent-usage-cost-design.md:384`。本轮以离线等价链路替代并记录：价格配置与真实 Provider/配置价格（Java `ManagedModelPricingFixtureTest` 只逐字段核对 JSON fixture、PASS；Go `TestManagedProductionFixtureProjectsProviderFallbackCost` PASS，2 USD 断言在 `managed_model_pricing_fixture_test.go:120 fact.EstimatedCost != "2"`、`projector_test.go:125`、`ledger_test.go:551 Costs["USD"] == "2"`）；父子 Agent 根归属（Java `SessionNativeLogServiceTest.java`、Go `TestProjectorManagedChildBarePatchesKeepRootAttribution` 与 `TestProjectorAttributesManagedChildToRootSession` PASS）；重复/迟到/非法事件（`internal/usage/ledger_test.go` 10 项 PASS）；模型/Session/Invocation 下钻与多页明细（`internal/httpapi/usage_query_handler_test.go` 6 项、`TestMemoryStore` 的 1005 条事实与 Limit 2 → 5 页 ID 游标、前端 36 文件/160 用例 PASS）。人工 Console 走查（配置输入 1 USD/百万、输出 2 USD/百万，Fake Model 上报 100 万输入、50 万输出、缓存明确为零，两个子 Agent 只汇总一次并显示 2 USD）**未执行**；真实 PostgreSQL Storetest/pgx tracer 仍受 `CONTROL_PLANE_TEST_POSTGRES_DSN` 门控跳过，1005 条只证明正确性，百万事实 P95 未执行，不记为真实数据库或性能验收通过。

Task 7 剩余验收缺口与状态：`CONTROL_PLANE_TEST_POSTGRES_DSN` 与 `AGENTSCOPE_TEST_POSTGRES_URL` 均为 UNSET，Docker/colima daemon 不可用（`unix:///Users/yanghui/.colima/default/docker.sock` 不存在），真实 PostgreSQL Storetest/pgx tracer 与 `AgentApiPostgresSchemaTest` 真实全新/升级 schema 跳过，只有离线 SQL 结构断言通过；百万事实 P95 未执行；OpenAI E2E 401、`make build` 双 VCS、`mint validate` 未登录、人工 Fake Model Console 走查均需有效凭据或修复环境后重跑。Task 1–7 全部执行完毕，工作树 86 项变更仍未提交、未暂存、未推送、未部署、未合并，`.worktrees/*` 未改；未经用户单独授权不提交或部署。

---
Revision (2026-11-29): 根据完整代码审查创建修复计划，覆盖 9 项 Spec 问题和 8 项 Standards 问题。
Revision (2026-11-30): 记录 Task 3 非法修正历史基线、稳定负数诊断及 reportedFields 合并测试三项质量审查修复与验证结果。
Revision (2026-11-30): 记录 Task 4 存储聚合复审两处口径修复与执行树/环/跨 Tenant 行为合同及验证结果。
Revision (2026-11-30): 记录 Task 5 应用服务与薄 HTTP Handler 的复选框、验证结果，以及真实 PostgreSQL/百万事实 P95 剩余验收缺口；Task 6/7 仍待执行。
Revision (2026-12-01): 记录 Task 6 Console 完整下钻的复选框、先红后绿验证结果与真实 PostgreSQL/百万事实 P95 剩余验收缺口；仅 Task 7 待执行。
Revision (2026-12-01): 记录 Task 7 中英文操作文档对齐与全部验证结果；`make build` 双 VCS、`mint validate` 未登录、Maven 模块 `test` 与完整 `mvn -B -T1 clean verify` 的 OpenAI E2E 401 失败，以及真实 PostgreSQL/百万事实 P95 与人工 Fake Model Console 走查缺口均如实保留；Task 1–7 全部执行完毕，仍未提交或部署。
