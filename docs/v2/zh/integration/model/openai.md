---
title: OpenAI
en_link: /v2/en/integration/model/openai
---

`agentscope-extensions-model-openai` 接入 OpenAI Chat Completions 风格的模型。OpenAI 兼容端点也使用这个适配模块，例如 DeepSeek、GLM、Kimi、MiniMax 等遵循 OpenAI API 载荷格式的服务。

## 添加依赖

```xml
<dependency>
    <groupId>io.agentscope</groupId>
    <artifactId>agentscope-extensions-model-openai</artifactId>
    <version>${agentscope.version}</version>
</dependency>
```

## ModelRegistry

设置 `OPENAI_API_KEY` 后，使用 `openai:<model>` 字符串 id：

```java
ReActAgent agent = ReActAgent.builder()
    .name("assistant")
    .model("openai:gpt-4.1-mini") // 底层由 ModelRegistry.resolve(modelId) 解析
    .build();
```

## 显式 builder

需要自定义 endpoint、formatter、transport 或生成参数时，使用 builder：

```java
import io.agentscope.extensions.model.openai.OpenAIChatModel;

OpenAIChatModel model = OpenAIChatModel.builder()
    .apiKey(System.getenv("OPENAI_API_KEY"))
    .modelName("gpt-4.1-mini")
    .stream(true)
    .build();
```

## 推理历史

Formatter 会在会话历史中保留推理详情块，包括加密数据。生成下一轮请求时，每条详情会复制到请求对象，并省略可选的 `index` 字段，避免严格的 OpenAI 兼容端点将其判为不允许回传的流式字段。原始响应与持久化历史仍保留 index；请求中的 `id`、`type`、`data`、`text`、`format` 及块顺序保持不变。

## 传输与重试

OpenAI 默认传输每 10 秒发送一次 HTTP/2 PING，用于探测被网关静默丢弃的连接，并且默认每个 POST 只发送一次。模型层默认也只尝试一次；提高尝试上限后，只对 HTTP 429 响应进行模型层重试。断连、超时和 5xx 会直接返回给调用方，不会重放请求。

Java 调用方可从 `OpenAIChatModel.httpTransportDefaults()` 开始定制，并将构建好的配置传给 `OpenAIChatModel.Builder.httpTransportConfig(...)`：

```java
import java.time.Duration;

OpenAIChatModel model = OpenAIChatModel.builder()
    .apiKey(System.getenv("OPENAI_API_KEY"))
    .modelName("gpt-4.1-mini")
    .httpTransportConfig(
            OpenAIChatModel.httpTransportDefaults()
                    .http2PingInterval(Duration.ofSeconds(5))
                    .build())
    .build();
```

PING 间隔设为零可关闭 PING。开启 `retryOnConnectionFailure(true)` 会允许连接层重发 POST，可能导致服务端已接受的模型请求被重复执行。显式传入的 `.httpTransport(...)` 以及应用级工厂覆盖项使用自身的连接配置。

## 拒绝响应

当 Chat Completions 响应包含 `message.refusal` 或流式 `delta.refusal` 时，拒绝文本会保留为助手文本，流式片段按顺序拼接。如果普通 `content` 和 `refusal` 同时出现，两者都会保留，同一响应或分片内先放 `content`。

包含非空拒绝文本的响应会在 `ChatResponse` 元数据中设置 `openai.refusal=true`。该标记也会传递到 `call()` 或 `streamEvents()` 返回的最终 `Msg`：

```java
boolean refused = Boolean.TRUE.equals(reply.getMetadata().get("openai.refusal"));
String text = reply.getTextContent();
```

模型返回的结束原因保持原样。这项处理不改变结构化输出校验及重试策略。

## Spring Boot

Spring Boot 应用可以使用 OpenAI starter：

```xml
<dependency>
    <groupId>io.agentscope</groupId>
    <artifactId>agentscope-openai-spring-boot-starter</artifactId>
    <version>${agentscope.version}</version>
</dependency>
```

完整 builder 选项、formatter、credential 和 registry context 细节见 [模型](/v2/zh/docs/building-blocks/model)。
