# Agent 用量与成本观测需求文档

- 状态：已评审，待实施
- 适用范围：AgentScope Service Console、Control Plane、Dataplane 及模型用量事件
- 统计定位：运营观测与成本估算，不作为财务结算凭证

## 1. 背景

AgentScope Service 已具备部分 Token 用量采集、会话用量查询和趋势展示能力，但缺少统一的模型价格管理、子 Agent 成本归因、历史价格版本及调用级成本下钻。现有快照增量与单次模型调用事实的统计口径也不同，不能直接混用为可信成本。

本需求以单次模型调用为首选最小事实，向服务 Agent、子 Agent、Session、Invocation、Turn、模型和时间窗口聚合。External Application 与 Hosted Runtime 无法提供调用级数据时，可以按实际上报粒度降级，但必须明确展示限制。

## 2. 目标

1. 管理员可以维护平台默认模型价格和 Tenant 覆盖价格。
2. 用户可以查看 Agent、子 Agent、Session、Invocation 和模型维度的 Token 用量与估算 Token 成本。
3. 用户可以从全局总览下钻到执行树和单次模型调用。
4. 价格调整不改写已产生调用所使用的历史价格版本。
5. 系统明确区分已计价、缺少价格、缺少用量、非法用量和部分数据，不将未知成本显示为零。
6. 统计功能故障不影响普通 Agent 执行，现有 Usage API 与预算行为保持兼容。

## 3. 术语与统计口径

- **用量事实**：一次模型调用、一次 Attempt 或一个 Session 上报的规范化用量记录。
- **模型调用事实**：`granularity=model_call` 的用量事实，是 Managed 完整统计的最小单位。
- **直接成本**：仅归属当前 Agent 执行节点的模型调用成本。
- **含子级成本**：当前顶层 Agent 或执行节点及其全部后代的成本，每条事实只计算一次。
- **已知成本**：状态为 `priced` 的事实的估算成本之和，不代表所有调用的最终完整成本。
- **成本覆盖率**：已结束且状态为 `priced` 的模型调用数除以全部已结束模型调用数。运行中调用不进入分母。
- **估算 Token 成本**：根据上报 Token 和人工配置价格计算的成本，不包含非 Token 费用、税费、折扣或汇率换算。

## 4. Requirements

### 4.1 [observability] 成本估算定位

系统必须（SHALL）将本功能产生的金额标识为“估算 Token 成本”，且不得将其描述为厂商账单、财务结算金额或包含全部运行费用的总成本。

#### Scenario: 用户查看成本总览

- WHEN 用户打开用量与成本总览
- THEN 页面展示“估算 Token 成本”及统计口径说明
- AND 页面不暗示金额已经包含服务器端工具、存储、税费、折扣或汇率换算

### 4.2 [observability] 运行时覆盖与能力降级

系统必须（SHALL）为 Managed Agent 提供调用级和子 Agent 级统计；对 External Application 与 Hosted Runtime，必须（SHALL）按实际上报能力保存 `model_call`、`attempt` 或 `session` 粒度，不得将聚合用量伪装成单次模型调用。

#### Scenario: External Application 只上报 Attempt 用量

- GIVEN 一个 External Application 仅在 Attempt 完成时上报总用量
- WHEN 系统保存并展示该用量
- THEN 事实粒度为 `attempt`
- AND 系统可以提供 Attempt 级 Token 与可用成本
- AND 页面不展示虚构的模型调用次数或子 Agent 明细

### 4.3 [observability] 事实身份、幂等与修正

系统必须（SHALL）使用 `tenant + source + external_fact_id` 唯一标识事实，并允许同一事实通过递增 Revision 补全或修正。重复投递不得重复累计，修正必须（SHALL）保留来源事件、变更时间和快照审计信息。

#### Scenario: 同一事件重复投递

- GIVEN 一条 `model_call_id=call-1` 的用量事实已经入库
- WHEN 相同来源再次投递相同事实
- THEN 系统仍只有一条当前事实
- AND 全局 Token 与成本不增加

#### Scenario: 迟到用量补全

- GIVEN `call-1` 已结束但未返回用量
- WHEN 同一调用随后补报有效用量
- THEN 系统更新该事实并保留新 Revision
- AND 系统重新执行计价
- AND 不产生新的调用记录

### 4.4 [observability] 用量上报状态与合法性

系统必须（SHALL）区分“明确上报为零”和“未上报”，并记录关键字段的 `reportedFields`。Token 为负数、子集大于父级或同一事实的累计值异常倒退时，系统必须（SHALL）标记为 `usage_invalid`，不得静默截断为零或继续生成可信成本。

#### Scenario: 缓存字段未上报

- GIVEN 厂商返回输入和输出 Token，但未返回缓存字段
- WHEN 系统规范化用量
- THEN 输入和输出字段按上报值保存
- AND 缓存字段状态为未知
- AND 该事实不得仅因缓存字段值为零而标记为完整计价

#### Scenario: 缓存 Token 大于输入 Token

- GIVEN 一条事实的 `cachedTokens` 大于 `inputTokens`
- WHEN 系统校验该事实
- THEN 事实状态为 `usage_invalid`
- AND 该事实不计入已知成本
- AND 系统保留可诊断原因

### 4.5 [observability] 调用状态与重试

系统必须（SHALL）将调用执行状态与计价状态分开。成功、失败、超时或取消的调用只要返回有效用量，就必须（SHALL）纳入 Token 和成本统计；重试产生的新模型调用必须（SHALL）使用新的事实标识。

#### Scenario: 取消调用已产生用量

- GIVEN 一次模型调用被取消，厂商返回 1,000 输入 Token 和 100 输出 Token
- WHEN 系统处理该调用
- THEN 调用状态保持为取消
- AND 返回的 Token 计入统计
- AND 存在有效价格时计算估算成本

### 4.6 [observability] Agent 定义与执行节点归因

系统必须（SHALL）分别保存顶层 Agent、Agent 定义及版本、执行节点和父执行节点。无法提供可靠节点信息的外部事实必须（SHALL）归入 `unattributed`，不得按名称或时间猜测归属。

#### Scenario: 同名子 Agent 并发执行

- GIVEN 一个顶层 Agent 并发调用两个同名子 Agent
- WHEN 两个子 Agent 分别产生模型调用
- THEN 系统按不同 `execution_node_id` 保存两条执行路径
- AND 用户可以按 Agent 定义汇总
- AND 用户也可以在执行树中分别查看两个节点

### 4.7 [observability] Token 与执行树聚合

系统必须（SHALL）按 `totalTokens = inputTokens + outputTokens` 计算总 Token，不得将缓存读取、缓存写入、推理或工具提示等子集再次累加。含子级聚合必须（SHALL）保证每条事实只计算一次。

#### Scenario: 父 Agent 聚合两个子 Agent

- GIVEN 父节点、子节点 A 和子节点 B 各有一次有效模型调用
- WHEN 用户查看顶层 Agent 的含子级统计
- THEN 总量等于三次调用之和
- AND 子节点详情仍分别展示各自用量
- AND 父级汇总不会因同时包含父子记录而重复计算

### 4.8 [observability] 价格绑定与配置快照

价格必须（SHALL）优先绑定稳定的模型配置标识，并保存调用发生时的 Provider 和原始模型名快照。系统不得仅依赖 Provider 与模型名区分所有协议价或部署价格。

#### Scenario: 相同模型使用不同模型配置

- GIVEN 两个模型配置指向相同 Provider 和模型名，但适用不同价格
- WHEN 两个配置分别产生模型调用
- THEN 系统根据各自模型配置解析价格
- AND 历史事实保留对应 Provider 和模型名快照

### 4.9 [observability] 平台默认价与 Tenant 覆盖价

系统必须（SHALL）支持平台管理员维护默认价格，并支持 Tenant 管理员维护本 Tenant 覆盖价格。价格解析必须（SHALL）先比较模型配置精确价格，再比较 Provider + Model 回退价格；同一匹配级别优先使用 Tenant 覆盖价，其次使用平台默认价。所有匹配方式均不存在时标记为 `unpriced`，系统不得通过名称或时间猜测模型配置。

#### Scenario: Tenant 使用协议价

- GIVEN 平台默认输入价为每百万 Token 2 美元
- AND Tenant A 的覆盖输入价为每百万 Token 1 美元
- WHEN Tenant A 与 Tenant B 分别产生相同用量
- THEN Tenant A 使用覆盖价
- AND Tenant B 使用平台默认价

#### Scenario: 现有定义只有模型名

- GIVEN 一个 Managed 定义只有 Provider 和模型名，没有模型配置引用
- AND 管理员配置了对应 Provider + Model 回退价格
- WHEN 该定义产生模型调用
- THEN 系统使用显式配置的回退价格
- AND 事实记录实际匹配方式，不伪造模型配置引用

### 4.10 [observability] 不可变价格版本与零价格

系统必须（SHALL）通过新增版本修改价格，并根据调用开始时间选择价格版本。已被事实引用的版本不得物理删除或原地修改。单价允许为零，负数必须（SHALL）被拒绝；零价格与未配置价格必须（SHALL）具有不同状态。

#### Scenario: 调用完成后调价

- GIVEN 一次调用已使用价格版本 V1 完成计价
- WHEN 管理员创建更晚生效的 V2
- THEN 原调用仍引用 V1 且金额不变
- AND 新价格生效后的调用使用 V2

#### Scenario: 配置免费模型

- GIVEN 某模型配置的输入和输出价格均为零
- WHEN 一次调用具有完整有效用量
- THEN 该事实状态为 `priced`
- AND 估算成本为零
- AND 页面不将其显示为未配置价格

### 4.11 [observability] Token 成本计算

系统必须（SHALL）使用定点小数按每百万 Token 费率计算成本。已明确上报缓存数量但未配置专用缓存费率时，缓存读取和缓存写入必须（SHALL）按普通输入费率计算；字段未上报时不得将该回退解释为已知完整成本。推理 Token 不单独重复计费。

#### Scenario: 基础成本计算

- GIVEN 输入费率为每百万 Token 1 美元，输出费率为每百万 Token 2 美元
- AND 一次调用明确上报 1,000,000 输入 Token 和 500,000 输出 Token
- AND 缓存用量明确为零
- WHEN 系统计算成本
- THEN 估算成本为 2 美元
- AND 状态为 `priced`

#### Scenario: 缓存分类计费

- GIVEN 输入包含普通输入、缓存读取和缓存写入三部分
- AND 三类输入及输出均具有有效费率
- WHEN 系统计算成本
- THEN 每部分仅计费一次
- AND 总 Token 仍只等于输入 Token 加输出 Token

### 4.12 [observability] 成本状态、已知成本与覆盖率

系统必须（SHALL）区分 `priced`、`partial`、`unpriced`、`usage_unavailable` 和 `usage_invalid`。只有 `priced` 事实进入已知成本；聚合结果必须（SHALL）同时提供已知成本、成本覆盖率及各类未完整计价数量。

#### Scenario: 部分调用未计价

- GIVEN 10 次已结束模型调用中 8 次为 `priced`，2 次为 `unpriced`
- AND 8 次已计价调用的成本合计为 3 美元
- WHEN 用户查看汇总
- THEN 页面展示已知成本 3 美元
- AND 成本覆盖率为 80%
- AND 未计价调用数为 2
- AND 页面不得将 3 美元标识为完整总成本

### 4.13 [observability] 外部上报成本隔离

系统必须（SHALL）分别保存外部 `reported_cost` 与平台 `estimated_cost`，默认汇总平台估算成本，且不得将两类金额相加。使用外部成本补充展示时必须（SHALL）明确标识来源。

#### Scenario: 外部 Attempt 同时上报用量和成本

- GIVEN 外部 Attempt 上报用量、1 美元成本，平台也配置了模型价格
- WHEN 系统完成计价
- THEN 系统分别保存外部上报成本与平台估算成本
- AND 默认成本汇总只包含平台估算成本

### 4.14 [observability] 多币种统计

系统必须（SHALL）按币种分别保存和汇总成本，不得在没有汇率规则时直接相加不同币种。接口和页面必须（SHALL）为每个金额返回或展示币种。

#### Scenario: 同一 Tenant 使用两种币种

- GIVEN 查询范围内存在 USD 与 CNY 计价事实
- WHEN 用户查看全局或 Agent 汇总
- THEN 系统分别展示 USD 与 CNY 已知成本
- AND 不生成跨币种单一总价

### 4.15 [observability] 时间口径与数据新鲜度

系统必须（SHALL）以 UTC 存储时间，按用户时区展示，并使用左闭右开查询区间 `[start, end)`。已完成模型调用按调用开始时间进入趋势区间；统计接口必须（SHALL）返回 `as_of`，并将运行中调用单独计数。

#### Scenario: 用量迟到入库

- GIVEN 一次调用在 10:00 开始，其用量在 10:05 才完成入库
- WHEN 用户查询 10:00 至 11:00 的小时趋势
- THEN 用量归入 10:00 所在时间桶
- AND 结果中的 `as_of` 反映已处理数据水位

### 4.16 [observability] 总览、排行与下钻

系统必须（SHALL）提供用量与成本总览、趋势、模型分布、顶层 Agent 排行、Agent 详情、执行树和事实明细。全局 Agent 排行只能比较顶层 Agent，默认展示含子级成本；子 Agent 排行必须（SHALL）限定在对应顶层 Agent 或执行树中。

#### Scenario: 从总览定位高成本子 Agent

- GIVEN 用户有对应 Agent 的查看权限
- WHEN 用户从总览进入一个顶层 Agent
- THEN 用户可以查看直接成本与含子级成本
- AND 可以下钻到子 Agent、Session/Invocation 和模型调用明细
- AND 全局榜单不会将同一执行树中的父子 Agent 作为独立顶层条目重复比较

### 4.17 [observability] 查询接口与访问控制

系统必须（SHALL）提供汇总、时间序列、Agent 分组、执行树、明细分页及价格管理接口。所有查询必须（SHALL）遵守 Tenant、Namespace 和 Agent/Session 权限；Application API Key 不得管理或枚举价格目录。

#### Scenario: 跨 Tenant 查询

- GIVEN 用户只有 Tenant A 的访问权限
- WHEN 用户尝试查询 Tenant B 的成本或事实明细
- THEN 请求被拒绝
- AND 响应不泄露 Tenant B 的用量、成本或价格信息

#### Scenario: 应用凭证读取自身用量

- GIVEN Application API Key 只有指定目标的调用和读取权限
- WHEN 该凭证读取可访问调用的用量
- THEN 系统仅返回授权范围内的数据
- AND 不允许该凭证修改价格或列出价格目录

### 4.18 [observability] 隐私与故障隔离

用量事实必须（SHALL）只保存统计所需元数据和数值，不得保存 Prompt、Completion、工具参数或结果正文。普通用量采集、计价和聚合故障不得阻断 Agent 执行；只有显式配置成本预算时，预算策略才可以独立阻断调用。

#### Scenario: 统计存储暂时不可用

- GIVEN Agent 未启用成本预算
- WHEN 统计 Projector 或计价存储暂时不可用
- THEN Agent 仍可正常执行
- AND 原始事件不丢失
- AND 页面通过数据水位体现统计延迟

### 4.19 [observability] 兼容与历史数据

系统必须（SHALL）保留现有 Usage API、Token 指标和预算行为，不得通过改变旧返回结构完成本需求。新功能不得强制回填功能上线前的推测成本；可验证的旧数据只能按明确标记的 `legacy` 口径使用。

#### Scenario: 新旧指标并行

- GIVEN 新用量事实统计已以影子方式运行
- WHEN 运维人员对比新旧指标
- THEN 系统可以说明快照增量与调用事实之间的口径差异
- AND 验收要求新统计内部守恒
- AND 不要求新旧数值绝对相等

### 4.20 [observability] 数据保留与生命周期

首期系统不得自动删除调用事实或价格历史。Agent、Session 或模型配置被删除后，历史统计必须（SHALL）保留稳定标识和展示快照；明细查询必须（SHALL）分页，汇总查询必须（SHALL）在存储层完成。

#### Scenario: 删除 Agent 后查看历史

- GIVEN 某 Agent 已产生历史用量并被删除
- WHEN 有权限的用户查询该时间段历史
- THEN 系统仍可展示历史用量及 Agent 名称快照
- AND 不要求恢复原 Agent 定义

### 4.21 [observability] 性能基准

系统必须（SHALL）在单 Tenant 100 万条用量事实的约定测试数据与环境上验证：30 天总览、Agent 排行和时间序列查询 P95 小于 2 秒，明细分页查询 P95 小于 1 秒。测试结果必须（SHALL）记录数据分布、环境、查询参数与测量方式。

#### Scenario: 基准数据查询

- GIVEN 单 Tenant 已装载 100 万条具有代表性时间和 Agent 分布的事实
- WHEN 按约定并发执行总览、排行、趋势和明细分页查询
- THEN 各查询满足对应 P95 目标
- AND 测试报告记录环境与数据分布

## 5. 首期非目标

- 财务结算、厂商账单导入或差异调节。
- 汇率、税费、折扣和免费额度计算。
- 联网搜索、文件存储、图片生成及服务器端工具等非 Token 费用。
- 自动同步厂商价格。
- 自动删除历史明细或长期聚合保留策略。
- 外部告警、成本异常检测和 OpenTelemetry 导出。
- 将现有 Session 成本预算同步迁移到新的价格与事实模块。

## 6. 端到端验收

至少完成以下真实调用链验收，而非仅验证类导入或页面渲染：

1. 配置平台默认价格和 Tenant 覆盖价格。
2. 使用本地 Fake Model 执行包含子 Agent 的 Managed 任务。
3. 验证总览、顶层 Agent、执行树和单次调用明细的 Token 与成本内部守恒。
4. 验证重复、迟到、失败/取消、缺少价格、缺少用量和非法用量场景。
5. 验证调价前后历史金额稳定，以及多币种不混合。
6. 验证跨 Tenant 权限和统计故障不阻断普通 Agent 执行。
7. 验证旧 Usage API、Token 趋势和 Session 预算行为没有回归。
