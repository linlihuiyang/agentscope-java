# 最终正文导出与终态顺序实施计划

> 本计划用于指导后续实现。任务使用复选框跟踪；未经明确授权，不提交、不推送、不部署。

本文件是持续更新的实施计划。进展、意外发现、决策记录和结果回顾必须随实现同步更新。

**目标：** 保证最终正文先于成功终态公开，导出失败时明确报错，并消除“先显示成功、随后又失败”的状态翻转。

**架构：** data-plane 只保留 `SessionNativeLogService` 一个公开事件导出入口。Runner 在发布成功状态前严格导出到流完成时的日志头部；Inbox 使用本 Turn 最新 `run/end` 的序号判断正文是否已经公开，已公开则直接完成，未公开则通过现有租约恢复有界补导出。

**技术栈：** Java 17、Spring、Reactor、JUnit 5、Mockito、AssertJ；独立 P1 使用 Go。

**设计文档：** 无独立设计文档；本文件包含完整设计和决策依据。

---

## 1. 背景与问题

240 环境会话 `b07be43c-9beb-4536-98e9-6f8665afbb14` 中，模型最终文本于 `08:38:03.267Z` 生成，`POST_CALL` 于 `08:38:04.240Z` 完成，但 hr-agent 直到北京时间 `16:38:31` 才收到正文，投递延迟约 27 秒。

data-plane 从 `08:37:34.453Z` 到 `08:38:09.574Z` 持续出现 `Export cursor conflict` 和 `final export pending retry via repair`。控制面投影连续五次收到 HTTP 409，第六次成功时回放了 1008 条 journal 和 1834 条 Java events。根因是 `SessionRecorder` 自带导出者与 refresh、repair、finish 并发推进同一个 `agentscope-service-public-v1` 游标。

只验证“游标最终追平”不能证明问题已解决。完成标准是公开事件顺序和 `POST_CALL → hr-agent 收到正文` 的端到端延迟。

## 2. 需求与验收场景

### [single-exporter] 单一导出入口

系统 MUST 禁止 Recorder 在 data-plane 独立推进公开事件游标，所有导出 MUST 经过 `SessionNativeLogService`。

#### 场景：收尾与 repair 并发

- WHEN Runner 收尾导出与周期 repair 同时运行
- THEN 不发生同节点游标竞争、跳号或重复公开正文

`[single-exporter]` 的前提是 data-plane 单副本部署。`agentscope-service/helm/agentscope-service/templates/planes.yaml:29-31` 明确设置 `replicas: 1` 和 `strategy: Recreate`，共享文件系统 HA 需要单独资格验证。本次不实现跨节点 repair 跳过；多副本能力不属于本计划验收范围。

### [strict-final-export] 正文先于成功终态

系统 SHALL 在发布正常 `status_idle`、`status_requires_action` 或成功 `turn.completed` 前，确认必要 native facts 已提交为公开事件。

#### 场景：正常完成

- WHEN 模型生成最终正文且导出成功
- THEN 页面依次看到正文、正常完成状态和 `turn.completed`

#### 场景：导出持续失败

- WHEN Runner 在总 60 秒预算内仍无法导出到目标
- THEN 不发布正常成功状态，公开 `final_export_failed`，会话保持 IDLE 而非 TERMINATED

这里的 IDLE 只代表会话允许后续 Turn，不代表当前 Turn 成功。当前 Turn 必须通过 DB `errorCode=final_export_failed` 和公开 `turn.failed.error_code=final_export_failed` 标记失败；普通执行失败仍保持原有 TERMINATED 语义。

### [persistent-watermark] 持久化水位判断

Inbox MUST 使用本 Turn 最新有效 `run/end.seq` 作为正文及必要尾部事实的持久化水位，不得依赖内存异常传递或新 finalizing 状态。

#### 场景：Runner 成功后 Inbox 收尾

- WHEN `exportCursor >= runEndSeq`
- THEN Inbox 直接写记录的 outcome，不重复 flush，之后不得再写 failed

#### 场景：Runner 前崩溃且正文未导出

- WHEN 租约恢复发现 `exportCursor < runEndSeq`
- THEN 先严格补导出；成功才写 completed，持续失败超过五分钟才写 `final_export_failed`

### [projection-integrity] 投影契约与不可毒化导出

`SessionRecorder` MUST 保证成功 Turn 的 `turn/output` 带有可公开的 assistant message，并由 core 测试锁定该契约。防御性投影失败不得把一条 native fact 变成永久阻塞整个会话的毒事件。

#### 场景：非法最终正文

- WHEN 防御性检查仍遇到缺少合法 message 或角色不允许公开的 `turn/output`
- THEN projector 返回 `Optional.empty()`，NativeLogService 记录 ERROR 和 Micrometer 计数，允许游标继续前进，后续 Turn 不被永久毒化

该选择以 core 契约测试替代“抛异常永久卡死”的防御方式；若契约测试失败，应先修 Recorder，而不是靠导出层永久阻塞。

### [resume-safety] 禁止重复执行已完成模型轮次

`final_export_failed` 表示 native run 已有终态、只是公开导出失败。该 Turn 的 `resume()` MUST 返回 409，不得用原始输入再次执行模型或工具；需要重试时 MUST 新建 Turn。`retry_status=next_turn` 只表示另起新 Turn。

### [bounded-recovery] 有界且公平的恢复

恢复 MUST 复用现有 running 行、`run/end` 和租约过期分支，不执行模型，不无限卡住 FIFO。pending flush MUST 按最近尝试时间轮转，只有真正调用过 flush 的 Turn 才能因五分钟超时被写 failed；单次调度内等待 MUST 限制在约 1 秒，不能长期阻塞整个 dispatch。

### [late-body] 失败后的晚到正文

产品已确认：Turn 因 `final_export_failed` 失败后，repair 补出的正文仍保留并展示，Turn 始终保持 failed，不自动翻成成功。前端不得为了隐藏状态矛盾而丢弃有效模型输出，刷新后允许看到“有正文的失败 Turn”。

### [independent-p1] 独立控制面修复

轮询读取和控制面投影退避优化 MUST 与 Java P0 分开发布，不得用 best-effort 轮询逻辑削弱最终严格屏障。

## 3. 当前代码起点

当前分支为 `release/2.1.0-BETA1`，`HEAD=eb3a9f560`。工作区已存在未提交的初版 P0/P1 实现：Recorder sink 注入已删除，`flushThrough()`、Runner 严格屏障、Inbox `run/end` 水位、pending 分流和 Go 退避分类均已写入代码。初版定向测试曾通过，但第二轮审查确认它尚不能作为最终交付：

- `CommittedSessionEventProjector` 对非法 `turn/output` 在 HEAD 即返回 `Optional.empty()`，并不抛异常；初版误判为毒事件源。真正缺口是投影失败时缺少 ERROR 与计数观测，契约回归会被静默跳过。
- `SessionTurnInbox.resume()` 当前允许所有 failed Turn 重新入队，包括 `final_export_failed`，会用原始输入重新执行模型和工具。
- `SessionTurnInbox.dispatch()` 当前按 `createdAt` 选择第一个 pending flush，后续 pending 可能从未尝试却在五分钟后失败。
- `FINAL_EXPORT_ATTEMPT_TIMEOUT` 当前为 5 秒，单线程 fixedDelay dispatch 会被每个故障周期拖慢。
- `exportCursor()` 对 source 缺失或 deleted 当前返回 0，可能无意义等待五分钟。

因此 §14 的初版实现和验证仅作为历史记录。完成本轮修复并重跑测试前，不得将工作区标记为可发布。实施时保留用户和其他执行者的未提交工作；`.codewhale/` 和 `wechat-article-agent-workflow.md` 与本任务无关。

## 4. 已验证前提

`SessionRecorder.finish()` 在同一个 synchronized 块中依次追加：

```text
turn/output → turn/<terminal> → run/end
```

`AgentBase` 等待 `releaseCallExecution()` 完成后才向订阅者发送完成信号。因此 Runner 的 `done.await()` 返回时，最终正文和最新 `run/end` 已写入 native log。

新增测试：

`agentscope-core/src/test/java/io/agentscope/core/session/FinalFactsBeforeStreamCompleteTest.java`

已执行：

```bash
cd /Users/yanghui/IdeaProjects/agent-platform/agentscope-java
mvn -T1 -pl agentscope-core -am -Dtest=FinalFactsBeforeStreamCompleteTest test
```

结果：40 次运行全部通过，completed 和 suspended 各 20 次。

## 5. 文件地图

| 文件 | 操作 | 责任 |
| --- | --- | --- |
| `agentscope-core/src/test/java/io/agentscope/core/session/FinalFactsBeforeStreamCompleteTest.java` | 修改 | 锁定正文、Turn terminal、run/end 顺序及 Recorder 可公开 assistant message 契约 |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/SessionNativeLogService.java` | 修改 | 唯一导出入口、严格 flush、游标、非法正文 ERROR/计数 |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/CommittedSessionEventProjector.java` | 修改（仅注释） | 澄清非法 turn/output 返回 Optional.empty 的设计意图；HEAD 已是此行为，实际防护在 `SessionNativeLogService.sink()` |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/SessionTurnRunner.java` | 修改 | 删除 Recorder sink；60 秒严格屏障；明确失败 |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/managed/SessionTurnInbox.java` | 修改 | run/end 水位、公平 pending 轮转、1 秒有界恢复、五分钟兜底、deleted 短路、禁止 final-export resume |
| `agentscope-service/service-dataplane/src/test/java/io/agentscope/builder/web/managed/SessionExportFlightTest.java` | 修改 | 超 200 条、冲突、stall、source 缺失和事务约束测试 |
| `agentscope-service/service-dataplane/src/test/java/io/agentscope/builder/web/managed/SessionTurnFinishExportFailureTest.java` | 修改 | 严格顺序、pending 公平性、实际尝试后才能失败 |
| `agentscope-service/service-dataplane/src/test/java/io/agentscope/builder/web/managed/SessionTurnInboxResumeTest.java` | 修改 | final_export_failed 禁止原 Turn resume |
| `agentscope-service/service-dataplane/src/main/java/io/agentscope/builder/web/api/AgentSessionEventsController.java` | 修改（P1） | 轮询 refresh 冲突降级，不影响严格收尾 |
| `agentscope-service/service-controlplane/internal/httpapi/service_session_projector.go` | 修改（P1） | conflict 错误分类与 1 秒退避封顶 |
| `agentscope-service/service-controlplane/internal/httpapi/service_session_projector_test.go` | 修改（P1） | 退避分类回归测试 |

## 6. 进展（持续更新）

- [x] 2026-12-16：还原 240 日志，确认游标竞争和控制面退避共同造成约 27 秒投递延迟。
- [x] 2026-12-16：确认并测试最终 facts 在事件流完成前写入 native log，40 次测试通过。
- [x] 初版：删除 Recorder 独立导出，完成严格 `flushThrough()`、Runner 屏障、Inbox 水位和 P1 修改；初版定向测试通过。
- [x] 核实 projector 对非法 `turn/output` 在 HEAD 即返回 Optional.empty（无抛出分支）；在 `SessionNativeLogService.sink()` 补 ERROR + Micrometer 计数，并补 Recorder core 契约测试，防止契约回归被静默跳过。
- [x] `final_export_failed` 的原 Turn `resume()` 返回 409，重试只能新建 Turn。
- [x] pending 按最近实际 flush 尝试时间公平轮转；未实际尝试的行不得超时失败。
- [x] 单次 pending flush 等待从 5 秒降为 1 秒，并验证新 Turn 派发不被长期阻塞。
- [x] 明确 `[single-exporter]` 以 planes.yaml 的单副本/Recreate 为前提；跨节点 repair 治理留待多副本 HA 资格验证，本次不实现。
- [x] deleted/source 缺失直接按取消/不可恢复终态短路，不等待五分钟。
- [x] 第二轮修复后重跑 Java 定向回归（core 40、dataplane 28）、Spotless 和完整构建；Go P1 单独通过。完整构建需 `-DexcludedGroups=e2e`，且全 reactor 类加载有偶发 flake，详见 §14。
- [ ] 经明确授权后部署 240，验收晚到正文保持 failed 的产品语义及端到端延迟。

## 7. 实施任务

### Task 1：统一导出入口并实现 flushThrough

**需求：** [single-exporter]、[strict-final-export]、[bounded-recovery]

- [x] 先写失败测试：超过 200 条 native facts 时，单次 `refresh()` 不能追到目标，而 `flushThrough()` 必须循环到目标。
- [x] 增加 source 缺失、事务内调用、游标停滞和 flight 等待超时的失败测试。
- [x] 删除 `SessionTurnRunner.java:758` 的 sink 注入及无用 import。
- [x] 在 `SessionNativeLogService` 增加：

```java
void flushThrough(String sessionId, long targetSeq, Duration timeout)
long exportCursor(String sessionId)
```

两个方法均为 package-private，仅供同包 Runner、Inbox 和测试使用，不新增对外 Java API。`SessionNativeLogService` 提取唯一常量 `PUBLIC_SINK = "agentscope-service-public-v1"`，`sink().name()` 与 `exportCursor()` 都必须使用该常量。`exportCursor()` 读取 source 对应的**主 native log** 上该 PUBLIC sink 的游标，也就是 `flushThrough()` 用来判断 `run/end` 是否已导出的同一个游标；不得读取其他 sink 或把 inbox 游标混作正文水位。

`flushThrough()` 必须满足：

- source 缺失抛异常；deleted 或无进展不能返回成功。
- 禁止外层事务。
- 每批保持 200 条，循环到 `exportCursor >= targetSeq`。
- 等待已有 flight 也消耗同一个 timeout。
- 每轮后比较游标；无进展且未达标则抛出可重试异常。
- 不设置事件总量上限，只以目标水位和 deadline 终止。

现有 `refresh()` 保持单批 best-effort 语义，不复用为严格屏障。

本次不修改 repair 的副本感知逻辑。`inFlight` 只保证单 JVM 串行，其部署前提见 §11；跨节点竞争分析和未来 HA 方案见 §12，不作为当前实现任务。

### Task 2：保证 Recorder 投影契约且不允许毒事件

**需求：** [projection-integrity]

- [x] 扩展 core `FinalFactsBeforeStreamCompleteTest`：成功 Turn 的 `turn/output.data.message` 必须是 Map，`role=assistant`（大小写不敏感），并含至少一个可公开内容块；该测试锁定 `SessionRecorder.resultJson` 的生产契约。
- [x] 核实 projector 在 HEAD 对非法 `turn/output` 本就返回 `Optional.empty()`，无 `SessionLogException` 抛出分支可恢复；仅补充设计意图注释，真正的防护改在 sink 记录 ERROR + 计数并允许游标前进。
- [x] 在 `SessionNativeLogService.sink().accept()` 检测 `turn/output && projected.isEmpty()`：记录包含 sessionId、turnId、eventId 的 ERROR，并递增 Micrometer counter `agentscope.session.final_output_projection_dropped`；构造函数注入 `MeterRegistry`（保留无指标的测试便捷构造器），counter 无 tag，不新增依赖。
- [x] 验证非法正文不会阻断 ACK 和后续 Turn；同时验证 Recorder 正常产出始终投影为 `item.completed`。这是一项明确取舍：用 core 契约防止成功无正文，用观测发现契约回归，不用永久卡死做防御。
- [x] 验证相同正文已由 `message/assistant` 公开时，已有去重逻辑仍允许游标前进。

### Task 3：Runner 在成功状态前设置严格屏障

**需求：** [strict-final-export]

- [x] 先写测试：前几次 flush 冲突后成功时，正文公开序号必须小于正常 `status_idle`。Runner 测试在 `SessionNativeLogService` mock 的 `flushThrough()` 上用 `doThrow(new SessionLogException("Export cursor conflict")).doNothing()` 注入前失败后成功，并为 `open(session).head()` 提供固定目标；NativeLogService 自身另用真实 Journal log 和受控竞争写游标验证冲突恢复。不得为测试给生产代码增加故障注入开关。
- [x] 在 `done.await()` 和错误检查后计算 outcome；failed/cancelled/interrupted 不进入成功屏障。
- [x] 对 completed/requires_action 捕获：

```java
long target = nativeLogs.open(session).head().seq();
```

- [x] 严格 flush：退避从 200ms 起步，上限 2s，总预算默认 60s。在 `SessionTurnRunner` 用 `@Value("${builder.agent-api.final-export-timeout-ms:60000}")` 注入 `finalExportTimeoutMs`，测试通过 `ReflectionTestUtils` 设置短超时；不能只把配置名写在文档里。
- [x] timeout 包括所有 flush、flight 等待和 sleep；最后一次调用只能使用剩余时间。
- [x] 在 `SessionNativeLogService` 定义 package-private 静态异常 `FinalExportFailedException`，供 Runner 和 Inbox 共同识别，不通过异常类名字符串猜测。Runner 超时抛该异常，在通用异常分支前捕获，调用 `failTurn(..., "final_export_failed", ...)`。
- [x] **必须修改 `failTurn` 本体**：增加 `finalExportFailure = error instanceof SessionNativeLogService.FinalExportFailedException`，状态选择改为“普通失败 TERMINATED；MCP 或 final-export 失败 IDLE”，retryStatus 对 final-export 使用 `next_turn`，其含义仅为“另起新 Turn”，不能调用原 Turn 的 `resume()`。不能只修改调用点。
- [x] IDLE 在这里只表示“会话可接受下一轮”，不表示本轮成功。本轮失败由 `session.error`、stopReason 和后续 `turn.failed(error_code=final_export_failed)` 表达；其他失败的 TERMINATED 语义保持不变。
- [x] `SessionTurnInbox.finish()` 收到该异常时，DB `row.errorCode` 必须显式写 `final_export_failed`，不能沿用默认的 `FinalExportFailedException` 类名；公开 `turn.failed` payload 同时增加 `reason=final_export_failed` 和 `error_code=final_export_failed`。
- [x] 测试持续失败时没有正常成功 `status_idle`、没有 `turn.completed`，公开顺序为：

```text
session.error(final_export_failed)
→ status_idle（带错误原因）
→ turn.failed
```

非 durable 路径继续使用同一 Runner 屏障，不迁移 executionScope 生命周期。

### Task 4：Inbox 使用最新 run/end 水位

**需求：** [persistent-watermark]、[bounded-recovery]、[resume-safety]

- [x] 将 `recoverOutcome()` 改为纯读取并返回：

```java
private record RecoveredOutcome(String outcome, long runEndSeq) {}
```

- [x] `run/start` 清除前一次结果；使用本 Turn 最新有效 `run/end`，suspended 映射为 requires_action。
- [x] 删除 `recoverOutcome()` 内所有 refresh 副作用，native log 扫描和 flush 全部移到数据库事务外。
- [x] 对 completed/requires_action：

```text
cursor >= runEndSeq → 直接写记录的 outcome，不再 flush
cursor < runEndSeq  → 严格补导出后才允许写 outcome
```

- [x] 正文未可见且本轮导出失败时，先 `active.remove(id)`，再在事务内核对 ownership/status，清理 `workerId` 并设置 `leaseUntil=now`，保持 running，不写公开终态。
- [x] **必须重构 `dispatch()` 的过期租约分支，不能只改 `finish()`。** 当前 `:441-474` 对所有非 active 过期行直接走通用恢复；改造后先在事务外读取 `RecoveredOutcome` 和 PUBLIC cursor，再明确分流：

```text
存在成功 run/end 且 cursor < runEndSeq：
  workerId != null → 首次 pending，pendingSince=now
  workerId == null → 后续 pending，pendingSince=row.updatedAt
  在本 tick 所有 pending 中按 lastAttemptAt 最老者优先选择一行
  选中行：调用 flush 前记录实际 attemptAt，执行至多 1 秒有界 flush
  未选中行：本 tick 不 flush，不得仅因 createdAt 较早/较晚而失败
  已到五分钟且本进程至少实际尝试过一次 → 才允许 final_export_failed
  已到五分钟但从未实际尝试 → 必须先获得一次 flush 机会
存在成功 run/end 且 cursor >= runEndSeq：
  直接完成
没有可恢复 run/end：
  才走原有 interrupted + worker_lost 分支
```

因此 pending 行绝不能落入通用 `worker_lost` 分支，也不能因为一次纯读取恢复了 outcome 就直接写 completed。pending 只在已经找到成功 `run/end` 后建立；`workerId == null` 只与上述持久化水位联合使用，不单独作为完成依据。

- [x] 首次 pending 设置 `updatedAt=now`、`workerId=null`；后续 pending 保留首次 `updatedAt`，不能每轮刷新计时起点。无需新增数据库列或 pending 状态值。
- [x] 保留 `FINAL_EXPORT_PENDING_TIMEOUT_MS = Duration.ofMinutes(5).toMillis()`，将 `FINAL_EXPORT_ATTEMPT_TIMEOUT` 从 5 秒改为 `Duration.ofSeconds(1)`。正常一批 200 条通常为毫秒级；1 秒仍无法完成说明存储或 flight 异常，留到下一轮即可。pending 每轮先廉价比较 cursor，repair 每 5 秒也会推进，恢复不依赖单次 flush 必须成功。
- [x] 该 timeout 约束 flight 等待和批间 deadline，不能假装中断已经阻塞的 JDBC；耗时测试使用“1 秒加少量调度/调用余量”，不能承诺硬实时 1 秒上界。它与 repair 的 5 秒轮询无关，不得复用 `export-poll-ms`。
- [x] 本次只改上述常量，不引入有界 executor，也不修改 `spring.task.scheduling.pool.size`。executor 需要额外处理认领租约、跨线程状态核对和队列饱和；全局调度池会改变所有定时任务时序，两者都应独立评估。
- [x] 后续恢复在 `cursor < runEndSeq` 且 pending 超过五分钟时写 failed 的前提是本 Turn 至少实际调用过一次 flush；DB `errorCode` 和公开事件 `error_code` 都为 `final_export_failed`，公开事件同时带 `reason=final_export_failed`。
- [x] 增加仅用于本地公平调度的 `ConcurrentMap<String, Long> finalExportAttemptAt`。它只记录“本进程何时真正发起 flush”，不是 Runner→Inbox 信号，也不是恢复事实来源；进程重启后丢失是安全的，因为超时行必须先再尝试一次才能 failed。每 tick 选择 attemptAt 最老的 pending，默认 0 的从未尝试者优先，终态时清理。
- [x] 每个 dispatch 最多执行一次可能等待的 pending flush，但不得固定选择 `createdAt` 第一条；两个以上 pending 必须轮转获得尝试机会。
- [x] 恢复后重新锁行核对状态，不能用旧快照覆盖新认领者。
- [x] 成功 outcome 缺少应有的 `run/end` 时不得写成功；按收尾不变量失败处理。
- [x] failed/cancelled/interrupted 保持现有错误收尾，不等待成功正文屏障。
- [x] 在 `resume()` 通用 failed 放行之前检查 `row.errorCode`：`final_export_failed` 直接返回 HTTP 409，提示提交新 Turn；不得清空 errorCode、写 queued 或再次调用 `runDurableTurnAsync()`。补 `SessionTurnInboxResumeTest`，普通失败 resume 行为保持不变。
- [x] deleted session 或 export source 已缺失时不得进入五分钟 pending：导出层抛出可区分的取消/不可恢复异常，Inbox 直接写 cancelled（session_deleted）或 failed（export_source_missing），不得把 `exportCursor() == 0` 当作普通正文未可见。补对应终态测试。
- [x] pending 期间 `cancel()` 会按现有逻辑刷新一次 `updatedAt`，从而将五分钟起点延后一次；该行为可接受，必须在 pendingSince 代码旁注释并用测试固定，不能每轮 flush 都刷新。

正常路径中 A 成功意味着 `cursor >= headAtA >= runEndSeq`，且游标单调，因此 B 不可能再进入五分钟失败分支。这从结构上消除“正文和 status_idle 已公开，随后又 turn.failed”。

### Task 5：独立 P1 修复

**需求：** [independent-p1]

- [x] `/events` 轮询中的 refresh 遇到 conflict 时记录日志并返回已提交事件，不能把轮询 409 传播给调用方。
- [x] Go projector 对 `session_history_conflict` 分类，退避封顶 1 秒；真实故障保留 30 秒上限。
- [x] P1 与 Java P0 分开测试、发布；不得把最终 flush 改回 best-effort。

## 8. 必补回归测试

1. 流完成前：`turn/output.seq < turn/<terminal>.seq < run/end.seq <= head.seq`。
2. Recorder 成功 Turn 的 `turn/output` 始终包含可公开 assistant message；防御性非法输入返回 Optional.empty、记录 ERROR/counter，游标和后续 Turn 不被永久阻塞。
3. `flushThrough` 导出超过 200 条积压并准确越过目标。
4. source 缺失、游标停滞、事务调用和 flight 等待 timeout 均不伪成功。
5. 前 N 次冲突后成功：正文先于正常 `status_idle` 和 `turn.completed`。
6. Runner 持续失败：无正常成功状态，最终为 IDLE 和 `final_export_failed`。
7. Runner 60 秒是总 deadline，不被多次内部 timeout 延长。
8. A 成功后 B 只比较游标，不重复 flush，后续导出故障也不能把该 Turn 改成 failed。
9. A 前崩溃、正文未导出：恢复成功则正文先于 completed，且模型不重新执行。
10. 持续失败五分钟后写带 `error_code=final_export_failed` 的公开失败事件，DB `errorCode` 也为同一值；Runner 接力到 `finish()` 时同样不能写异常类名。
11. 多 physical run 和 continuation 使用最新 `run/end`。
12. active 续租与 pending 释放竞争时，租约不会重新延后 60 秒。
13. pending 后的下一个 dispatch tick 不写 `worker_lost`，正文未可见时也不写 completed；后续 tick 保留首次 pending 时间。
14. 单次恢复尝试在 flight 等待/可控故障场景下不超过 1 秒加少量调用余量，以该耗时上界间接保证共享调度线程上的 ManagedEventOutbox 镜像不会因单次 pending flush 额外等待约 5 秒；不做脆弱的全局调度墙钟断言。
15. flush 与 repair 并发时游标不倒退、不跳号、不重复公开正文。
16. 多个 pending 按最近实际尝试时间轮转；从未获得 flush 机会的行即使超过五分钟也不得 failed。
17. `final_export_failed` 原 Turn resume 返回 409，runner 从未被调用；新 Turn 仍可正常提交。
18. deleted/source 缺失立即进入规定终态，不等待五分钟；pending 取消只延后一次计时。
19. repair 在 `final_export_failed` 后补出正文时，正文保留展示，Turn 始终 failed，不翻成成功。

旧 best-effort 和“非法正文必须抛异常”的初版测试均已被新契约取代，不能继续作为目标行为保留。

## 9. 验证命令与通过标准

在仓库根目录执行：

```bash
cd /Users/yanghui/IdeaProjects/agent-platform/agentscope-java
mvn -T1 -pl agentscope-core -am -Dtest=FinalFactsBeforeStreamCompleteTest,SessionRecorderFlushCancellationTest -Dsurefire.failIfNoSpecifiedTests=false test
# SessionRecorderFlushCancellationTest 随 backport resilience 批次提交（Reactor 取消不中断
# journal 写入），不属于本 plan 的 final-export 范围，但改动 core session 行为，一并验证。
mvn -T1 -pl agentscope-service/service-dataplane -am -Dtest=SessionExportFlightTest,SessionTurnFinishExportFailureTest,SessionTurnRunnerStrictExportTest,SessionTurnInboxResumeTest,SessionTurnInboxRecoveryTest -Dsurefire.failIfNoSpecifiedTests=false test
mvn -T1 -pl agentscope-service/service-dataplane -am spotless:check
mvn -B -T1 clean verify -DexcludedGroups=e2e
# 本环境 OPENAI_API_KEY 被设为无效值，e2e 守卫不会 skip，须用 -DexcludedGroups=e2e 排除；
# 完整构建未改动该环境变量，不是本计划引入的失败。
```

通过标准：目标测试确实运行，Failures=0、Errors=0，Spotless 和完整构建成功。若增加独立测试类，必须把它们加入 `-Dtest` 列表或运行模块全量测试，确认没有遗漏。

Go P1 单独执行：

```bash
cd /Users/yanghui/IdeaProjects/agent-platform/agentscope-java/agentscope-service/service-controlplane
make build
make test
```

## 10. 240 端到端验收

部署属于外部环境操作，必须另获明确授权。验收使用同类长回复和并发 `/events` 轮询场景，观察：

- `POST_CALL → hr-agent 收到正文` 不再出现 20–30 秒事件积压。
- 公开最终 `item.completed` 的序号小于成功终态序号。
- 不出现“正文和成功状态已显示，随后又失败”。
- 极端导出故障显示明确错误，而不是“完成但无正文”。
- 若 `final_export_failed` 后 repair 补出正文，页面保留正文且 Turn 始终 failed；这是已确认的产品语义，不按验收失败处理，也不得自动翻成成功。
- 部署保持 `planes.yaml` 的 data-plane `replicas: 1` 和 `Recreate`；多副本 HA 不属于本次验收。
- 日志无 Recorder 独立 drain，无持续同节点 `Export cursor conflict`。
- 控制面不再因 `session_history_conflict` 进入十几秒指数退避。

“游标已追平”只能作为辅助证据，不能单独判定验收通过。

## 11. 接口、兼容性与恢复

不新增数据库列，不改变 SDK、前端事件类型或 `BiConsumer<String, Throwable>` 回调签名。新增的 `flushThrough()` 是 data-plane 内部服务接口。本次不改变定时任务线程模型，不新增 executor，也不调整全局 `spring.task.scheduling.pool.size`。

`[single-exporter]` 的前提是 data-plane 单副本部署，依据为 `agentscope-service/helm/agentscope-service/templates/planes.yaml:29-31` 的 `replicas: 1` 和 `strategy: Recreate`。本次不为尚未支持的多副本增加 repair 治理逻辑。

将来开展多副本 HA 资格验证时，repair 应跳过 Turn 行仍为 running、`workerId` 不是本节点且 `leaseUntil > now` 的会话。必须使用 Turn 行而不是 native writer lease：Runner 收尾时 native writer lease 可能已经释放，而 Turn 行直到 Inbox 写终态才离开 running，才能覆盖整个收尾导出窗口。该能力须与共享存储、租约和故障切换一起单独验证，不在本计划交付。

所有恢复步骤可重复执行：导出 sink 使用幂等追加，游标单调推进，恢复只读取 native facts 和补导出，不重新执行模型或工具。`final_export_failed` 的显式 resume 同样禁止重跑，用户需要重试时必须创建新 Turn。回滚到旧版本时，行仍是旧版本可识别的 running/terminal 状态，不遗留无法识别的 finalizing 行。

P0 应作为一个原子变更，避免“已删除 Recorder 导出、却没有严格 flush”或“严格 flush 已接入、Recorder 仍竞争”的中间态。P1 独立发布。

## 12. 意外发现（持续更新）

- 观察：初版“非法正文抛异常”会把单条契约回归变成整个会话的永久导出阻塞。
  证据：repair、refresh 和后续 Turn 共用同一游标；projector 在非法 `turn/output` 上在 HEAD 即返回 `Optional.empty()`（初版误判为持续抛出），但缺少 ERROR/Micrometer 观测，契约回归会被静默跳过。最终方案用 Recorder core 契约测试锁定正常产出，并在 sink 记录 ERROR + 计数。
- 观察：final-export 失败的 resume 会重复执行已完成的 native run。
  证据：`SessionTurnInbox.resume()` 当前允许 failed 重新 queued，dispatch 随后使用原始 requestJson 调用 Runner；因此必须在入队前返回 409。
- 观察：每 tick 一个 flush 不等于公平恢复。
  证据：当前候选按 createdAt 排序，第一个持续失败的 Turn 每次都占用唯一 flush；其他行 lastAttempt 为空却也按 pendingSince 失败。必须按实际 attemptAt 轮转，并把实际尝试作为超时失败前提。
- 观察：当前单次恢复 timeout 实为 5 秒，但真正等待满 timeout 的主要是慢存储和 flight 占用，不是毒事件。
  证据：`SessionTurnInbox.FINAL_EXPORT_ATTEMPT_TIMEOUT = Duration.ofSeconds(5)`；projector 异常和游标 stall 会立即失败，而 JDBC 抖动或 `acquireFlight` 等待已有慢 repair 才会消耗剩余预算。数据库故障期间 pending 每轮重试，因此风险是持续阻塞而非一次偶发等待。
- 观察：dataplane 的六个 `@Scheduled` 任务共用 Spring Boot 默认单线程调度器。
  证据：`DataApp` 开启 `@EnableScheduling`，application*.yml 未配置 `spring.task.scheduling.pool.size` 或虚拟线程；`SessionTurnInbox.dispatch`(1s)、`ManagedEventOutbox.deliver`(1s)、`SessionNativeLogService.repair`(5s)、`SessionWebhookService.dispatch`(2s)、`DataPlaneSelfRegistration.heartbeat`(15s)、`AgentSessionViewStore.expirePages`(60s) 都在同一调度体系。dispatch 在过期 running 恢复阶段同步 flush，会推迟 queued 派发以及后续所有定时任务，包括全局事件镜像和 repair 自身。因此 5 秒等待会把正文延迟扩散到整个节点，本次降为 1 秒但不引入 executor 或全局调度池变更。
- 观察：single-flight 不是分布式锁，但当前部署没有跨节点竞争面。
  证据：`inFlight` 是 JVM 内 ConcurrentMap，多节点 repair 确实可能竞争同一游标；然而 `planes.yaml:29-31` 固定单副本和 Recreate，并明确共享文件系统 HA 需另行资格验证。因此本次不把跨节点 repair 跳过实现进 P0，未来 HA 方案记录于 §11。
- 观察：初版定向测试通过不代表审查问题已解决。
  证据：初版测试没有覆盖 resume 重跑、pending 公平性、晚到正文产品语义和非法事实永久毒化；第二轮修复后必须新增测试并重跑。

## 13. 决策记录（持续更新）

- 决策：保留 Runner 的 `status_idle`，不搬到 Inbox。
  理由：它绑定 executionScope 和执行 fence；崩溃恢复无法重建相同 scope，迁移成本高且仍不能覆盖其他发布者。
  日期：2026-12-16。
- 决策：使用最新 `run/end.seq` 作为 Inbox 水位。
  理由：它是持久化事实，且正文和 Turn terminal 在其之前提交；A 成功后游标必然覆盖它，可结构性避免成功后转失败。
  日期：2026-12-16。
- 决策：不采用 Y1、内存异常传递 Map、finalizing 或新 finalizer。
  理由：现有 running、run/end 和租约恢复已经能表达待恢复事实，方案更小且兼容回滚。
  日期：2026-12-16。
- 决策：五分钟 failed 只用于正文从未可见的分支。
  理由：正文已公开时必须按记录 outcome 完成，不能制造成功到失败的页面翻转。
  日期：2026-12-16。
- 决策：final-export 失败的会话状态使用 IDLE，但 Turn 必须显式 failed。
  理由：导出故障不应终止整个会话；IDLE 仅允许后续 Turn，当前 Turn 的失败由 DB 和公开事件的统一 error_code 表达，不能依赖 IDLE/TERMINATED 隐式判断本轮成败。
  日期：2026-12-16。
- 决策：pending 计时使用现有 workerId/updatedAt，并显式修改 dispatch 分流。
  理由：首次 pending 清空 workerId 并记录 updatedAt，后续恢复联合成功 run/end 与 PUBLIC cursor 判断；没有可恢复 run/end 才允许进入 worker_lost，避免新状态列和下一 tick 提前终态化。
  日期：2026-12-16。
- 决策：非法 turn/output 不作为永久毒事件，正常正文契约由 Recorder core 测试保证。
  理由：若导出层对非法事实抛异常会阻塞整个会话且没有合理退出机制；projector 在 HEAD 已返回 Optional.empty（无需恢复），新增 ERROR/Micrometer 观测即可避免契约回归被静默跳过。
  日期：2026-12-16。
- 决策：final_export_failed 禁止原 Turn resume，重试只能新建 Turn。
  理由：native run 已有终态，原始输入重跑会重复回答和工具副作用；next_turn 不代表原 Turn resume。
  日期：2026-12-16。
- 决策：pending 按实际 attemptAt 公平轮转，单次等待 1 秒，未实际尝试不得超时失败。
  理由：createdAt 第一条会持续垄断 flush；所有 @Scheduled 任务共享单线程，5 秒同步等待还会拖慢全局事件镜像和 repair。1 秒足够正常批次导出，repair 与下一轮 cursor 检查可继续恢复。本地 attemptAt 只用于调度公平，不作为恢复事实。
  日期：2026-12-16。
- 决策：本次不引入有界 executor，不调整 spring.task.scheduling.pool.size。
  理由：executor 会增加认领租约、跨线程核对和背压复杂度；调度池是全局行为变化。单副本低频故障路径下，1 秒常量已将共享线程额外等待控制在可接受范围，二者留待独立评估。
  日期：2026-12-16。
- 决策：失败后的晚到正文保留展示，Turn 不翻成成功。
  理由：产品已确认不丢弃有效模型输出；失败状态与延迟补正文可以同时存在，刷新后允许看到“有正文的失败 Turn”。
  日期：2026-12-16。
- 决策：本次不实现跨节点 repair 跳过，明确单副本部署前提。
  理由：planes.yaml 固定 replicas=1/Recreate，多副本共享存储 HA 尚未获得资格；未来应使用覆盖整个收尾窗口的 Turn 行租约，而不是可能已释放的 native writer lease。
  日期：2026-12-16。

## 14. 结果与回顾（持续更新）

### 最终实现（2026-12-16，第二轮审查修复完成）

- P0（Java，作为一个原子改动，工作区未提交）：
  - `SessionNativeLogService`：单一 `PUBLIC_SINK` 常量；`FinalExportFailedException` 及可区分的 `ExportSourceMissingException`/`SessionDeletedException`；package-private `exportCursor()`/`flushThrough()`（200ms→2s 退避、单一总 deadline、stall/source/deleted 检测、事务内禁入）；构造函数注入 `MeterRegistry`，非法 `turn/output` 记 ERROR + counter `agentscope.session.final_output_projection_dropped`（无 tag）。
  - `SessionTurnRunner`：删除 `SessionExportSink` 注入；发布 `status_idle`/`status_requires_action` 前调用严格屏障；`final_export_failed` 专用 catch → IDLE + `next_turn`，普通失败仍 TERMINATED；错误码统一使用 `SessionNativeLogService.FINAL_EXPORT_FAILED` 常量。
  - `SessionTurnInbox`：`RecoveredOutcome(outcome, runEndSeq)` 纯读取；native 扫描/flush 全部移出事务；`finish()` 严格收尾；dispatch 按成功 run/end + PUBLIC cursor 分流；`finalExportAttemptAt` 本地公平 map 按实际尝试时间轮转，五分钟失败以前提“本进程至少实际 flush 过一次”；单次 flush 1 秒；deleted→cancelled/缺失→failed 立即短路；`resume()` 对 `final_export_failed` 返回 409；`cancel()` 只延后 pending 计时一次。
  - `CommittedSessionEventProjector`：HEAD 即对非法 `turn/output` 返回 `Optional.empty()`；本次仅补充设计意图注释。正常正文仍投影为 `item.completed`；ERROR + 计数防护在 `SessionNativeLogService.sink()`。
- P1（独立改动，工作区未提交）：
  - `AgentSessionEventsController`：`/{id}/events` 轮询 refresh 捕获 `SessionLogException` 与 `DataAccessException`（后者由 `refresh()` 内未包装的 repository 查询抛出），降级返回已提交事件，不向控制面传播 409；真实存储故障统一计 failure counter + error 日志。
  - Go `service_session_projector.go`：`session_history_conflict` 分类，退避封顶 1 秒；真实故障保留 30 秒上限。

### 最终验证记录（2026-12-16）

```bash
mvn -T1 -pl agentscope-core -am -Dtest=FinalFactsBeforeStreamCompleteTest,SessionRecorderFlushCancellationTest -Dsurefire.failIfNoSpecifiedTests=false test
# Tests run: 41, Failures: 0, Errors: 0
#  FinalFactsBeforeStreamCompleteTest 40（completed/suspended 各 20）/ SessionRecorderFlushCancellationTest 1

mvn -T1 -pl agentscope-service/service-dataplane -am \
  -Dtest=AgentSessionEventsControllerTest,CommittedSessionEventProjectorTest,SessionTurnInboxRecoveryTest,SessionExportFlightTest,SessionTurnFinishExportFailureTest,SessionTurnRunnerStrictExportTest,SessionTurnInboxResumeTest \
  -Dsurefire.failIfNoSpecifiedTests=false test
# Tests run: 42, Failures: 0, Errors: 0
#  SessionExportFlightTest 9 / SessionTurnFinishExportFailureTest 6 /
#  SessionTurnRunnerStrictExportTest 6 / SessionTurnInboxResumeTest 3 /
#  SessionTurnInboxRecoveryTest 9 / CommittedSessionEventProjectorTest 7 /
#  AgentSessionEventsControllerTest 2
mvn -T1 -pl agentscope-service/service-dataplane -DexcludedGroups=e2e test
# 整个 dataplane 模块：Tests run: 80, Failures: 0, Errors: 0, Skipped: 2

mvn -T1 -pl agentscope-service/service-dataplane -am spotless:check
# BUILD SUCCESS

cd agentscope-service/service-controlplane && go test ./internal/httpapi/ -count=1
# 通过（首轮偶发失败，重跑 -count=1 通过；与本任务改动无关）
go build -buildvcs=false -o bin/service-controlplane ./cmd/service-controlplane
# BUILD_OK
```

§8 二十项测试已覆盖：正文/终态/run-end 顺序与 Recorder 可公开 assistant 契约；非法正文不毒化游标（ERROR/counter）；去重正文仍推进游标；超 200 条、source 缺失、事务内、stall、flight 等待超时与 1 秒上界；冲突后成功与持续失败 IDLE+`final_export_failed`；总 deadline、visible 后不重复 flush、多 run 取最新 run/end；公平轮转、未尝试不得失败、pending 不续 60 秒租约、保留首次计时；resume 409；deleted/source 立即终态；cancel 只延后一次；晚到正文不翻成功。Runner 严格屏障与 `failTurn` 映射通过反射在私有辅助方法上测试；公开事件先后由代码结构保证（严格 flush 在 `updateStatus` 之前、`session.error` 在 `turn.failed` 之前），未做全链路集成测试。

### 补充审查修复（最终验证之后）

- **高：公开正文后仍写 failed 的竞争窗口**。原恢复路径只在事务外读一次游标，flush 抛异常后 repair 可能补出正文，但事务仍按旧 `visible=false` 在五分钟超时时写 `turn.failed(final_export_failed)`，形成"正文先公开、随后失败"。修复：`SessionTurnInbox` 的成功恢复分支在 terminal 写入前、于共享 export flight 内重读游标（`SessionNativeLogService.underExportFlight`，有界等待）；flight 忙到超时则本 tick 顺延，绝不在未决快照上写失败。回归测试 `SessionTurnInboxRecoveryTest.bodyPublishedAfterSnapshotNeverWritesFailed`。
- **中：非法正文防御不完整**。projector 原仅拒绝非 Map 与 system 角色。现对 `turn/output` 额外要求 `role=assistant` 且至少一个可公开内容块，否则返回 `Optional.empty`，交由 sink 记 ERROR/counter。回归测试 `CommittedSessionEventProjectorTest.turnOutputNeedsAssistantRoleAndPublicContent`、`validTurnOutputProjectsToFinalItemCompleted`。
- **中（Standards）：五参构造器可见性回退**。保留 HEAD 的 `public SessionNativeLogService(...)` 五参构造器（委托六参构造器），避免破坏外部调用方兼容性；无指标的测试便捷构造器与公开六参构造器并存。
- **中：`underExportFlight` 注释过度承诺**。其 timeout 只约束 flight 获取，不约束 `work.run()` 内的行锁/DB 事务，Java 无法中断阻塞中的 JDBC。注释已改为明确该边界（与 §7 "不能假装中断已阻塞 JDBC" 一致）；线性化语义不变，DB 慢仍占用共享调度线程是已知取舍。
- **中：P1 轮询降级过宽**。新增 core `SessionLogCursorConflictException`（`JournalSessionLog` 的 cursor conflict/contention 改抛该子类），`AgentSessionEventsController` 分别捕获：良性游标冲突 → `agentscope.session.poll_refresh_conflict_degraded` + warn；真实存储故障 → `agentscope.session.poll_refresh_failure_degraded` + error。两个 counter 固定在 dataplane 已有的 MeterRegistry（无 tag、无高基数标签），七参构造器保留并委托新增的八参构造器（`@Autowired`），不破坏既有调用方。回归测试 `AgentSessionEventsControllerTest.pollingRefreshCountsBenignConflictSeparatelyFromStorageFailure` 覆盖三路：良性冲突计 conflict counter；`SessionLogException` 与 repository 抛出的 `DataAccessException` 均计 failure counter + error 日志、且仍返回已提交事件（后者原样冒泡成 500，属既有缺口，本轮一并补齐）。
- **已核实不成立**：恢复扫描范围扩大——`dispatch()` 开头已有独立 active 续租循环，每 tick 先把 active 行 `leaseUntil` 刷到 `now+60s`，候选查询用同一 `now`，active 行不会进入全量扫描；事务内续租分支对候选基本不可达。Go `isHistoryConflict` 已由第三轮改为类型化判断（`errors.As` + 409 + body code），不再是字符串包含，无需再改。

- **低（Standards）**：抽取 `SessionTurnInbox.writeTurnTerminalLocked()` 统一五处终态行写入（终态行也不再残留 `workerId`）；`Recovery` 构造时即带 `terminalError`，消除"先构造后赋值"的不完整实例；`finish()` 终态解析由四层三元改成显式分支；`SessionNativeLogService` 错位的 `acquireFlight()` Javadoc 归位。定向回归 core 49 / dataplane 42 与 Spotless 全部通过。
- **测试质量**：core 测试现断言完整 `turn/output < turn/completed < run/end` 链；`SessionTurnInboxResumeTest` 补"409 后新 Turn 仍可提交"。1 秒真实耗时上界由 `SessionExportFlightTest.flushThroughFlightWaitIsBoundedToAboutOneSecond` 以墙钟断言覆盖（不是只检查传入的 Duration）。未改的 review 建议：`SessionTurnRunnerStrictExportTest` 仍以反射辅助方法测试（见上，公开事件顺序由代码结构保证）；`failedTurnWithLateBodyStaysFailed` 验证 dispatch 不再重访 failed 行的不变量，正文公开与保留另由 `SessionExportFlightTest` + projector 测试覆盖。（`JournalSessionLog.java` 的 cursor conflict/contention 已改抛 `SessionLogCursorConflictException`，见上文 P1 修复条目。）

### 已知非本次改动的完整构建阻断

- `mvn -B -T1 clean verify` 在 `agentscope-extensions-model-openai` 的 `OpenAIOfficialAPIE2ETest`（`@Tag("e2e")`，需 `OPENAI_API_KEY`，本地为无效值）失败，`RetryExhaustedException`；须 `-DexcludedGroups=e2e` 排除。CI 依赖该环境变量。
- `-DexcludedGroups=e2e` 的全 reactor 偶发 `NoClassDefFoundError`（曾为 `ControlPlaneHttpClient$Response`，本次为 `FinalFactsBeforeStreamCompleteTest$1` 等多个测试内部类）；相关模块单独运行均通过，判断为类加载 flake，与本任务修改无关。

### 剩余工作与发布边界

- 单副本是本次交付前提；多副本 repair 治理不做，未来按 §11 的 Turn 行租约设计纳入 HA 资格验证。
- `agentscope.session.final_output_projection_dropped`、`agentscope.session.poll_refresh_conflict_degraded`、`agentscope.session.poll_refresh_failure_degraded` 已注册为 Micrometer counter（均无 tag），仓库内无告警规则；上线时需确认监控已抓取并配置告警阈值（尤其 failure counter 应触发告警，避免存储故障被降级掩盖）。
- dispatch 每 tick 对最多 100 行重扫 native facts + 游标；单副本下已知取舍，先观测（尤其长会话 stuck Turn 的扫描耗时）再决定是否缓存 `runEndSeq`；@Scheduled 单线程约束不变。
- 未提交、未推送任何代码；未部署 240。需明确授权后方可进行端到端验收（§10）。目前不能宣称问题已在线上修复。

---

Revision (2026-12-16): 初始完整方案——统一导出者、严格 Runner 屏障、run/end 水位、投影失败语义和独立 P1。
Revision (2026-12-16): 根据审查补全 failTurn/turn.failed 错误语义、dispatch pending 分流、配置与常量绑定、PUBLIC sink 游标定义及冲突测试注入点——消除实现歧义和下一 tick 提前终态化风险。
Revision (2026-12-16): 第二轮审查返修——非法正文改为 Recorder 契约 + ERROR/指标，禁止 final-export 原 Turn resume，pending 公平轮转且实际尝试后才能失败，单次等待降为 1 秒，补充 deleted 短路、晚到正文产品语义及可执行测试命令。
Revision (2026-12-16): 明确单副本/Recreate 是 single-exporter 前提，本次不实现跨节点 repair 跳过；未来 HA 使用 Turn 行 running/workerId/leaseUntil 覆盖整个收尾窗口。
Revision (2026-12-16): 记录六个 @Scheduled 任务共享默认单线程的机制，明确慢存储/flight 等待才是真阻塞源；单次恢复降为 1 秒，以单次耗时余量测试替代脆弱墙钟断言，不引入 executor 或全局调度池变更。
Revision (2026-12-16): 第三轮审查返修——Runner 显式捕获 deleted/source-missing 并与 Inbox 共用 `exportTerminalCode()` 单一映射（不再出现 session.error=turn_failed 与 turn.* 双码）；`finish()` 的真实 flush 经公共 `attemptFinalExport()` 登记 attemptAt；Go `isHistoryConflict` 改按 `*product.ManagedServiceError` + HTTP 409 + body code 判定；补 Runner/Inbox 映射与公平性回归测试，并锁定 register 的 agentId 断言。
