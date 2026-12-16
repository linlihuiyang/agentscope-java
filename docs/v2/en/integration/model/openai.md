---
title: OpenAI
zh_link: /v2/zh/integration/model/openai
---

`agentscope-extensions-model-openai` integrates OpenAI Chat Completions-style models. It is also the module to use for OpenAI-compatible endpoints such as DeepSeek, GLM, Kimi, MiniMax, and similar services when their wire format follows the OpenAI API.

## Add the dependency

```xml
<dependency>
    <groupId>io.agentscope</groupId>
    <artifactId>agentscope-extensions-model-openai</artifactId>
    <version>${agentscope.version}</version>
</dependency>
```

## ModelRegistry

Set `OPENAI_API_KEY`, then use the `openai:<model>` id:

```java
ReActAgent agent = ReActAgent.builder()
    .name("assistant")
    .model("openai:gpt-4.1-mini") // Resolved internally by ModelRegistry.resolve(modelId)
    .build();
```

## Explicit builder

Use the builder when you need a custom endpoint, formatter, transport, or generation options:

```java
import io.agentscope.extensions.model.openai.OpenAIChatModel;

OpenAIChatModel model = OpenAIChatModel.builder()
    .apiKey(System.getenv("OPENAI_API_KEY"))
    .modelName("gpt-4.1-mini")
    .stream(true)
    .build();
```

## Reasoning history

The formatter preserves reasoning detail blocks in conversation history, including encrypted data. When formatting the next request, it copies each detail without the optional `index` field, which strict OpenAI-compatible endpoints reject as a streaming-only field. The original response and persisted history retain their indexes; `id`, `type`, `data`, `text`, `format`, and block order are preserved in requests.

## Transport and retries

The managed OpenAI transport sends an HTTP/2 PING every 10 seconds to detect connections silently dropped by a gateway, and sends each POST once by default. The model also defaults to one attempt. A higher model attempt limit permits retries only after HTTP 429 responses; connection failures, timeouts, and 5xx responses are returned to the caller instead of being replayed.

Customize the managed transport in Java with `OpenAIChatModel.httpTransportDefaults()` and pass the built configuration to `OpenAIChatModel.Builder.httpTransportConfig(...)`:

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

A zero PING interval disables PING. Enabling `retryOnConnectionFailure(true)` lets the transport resend a POST, which can duplicate a model request the provider already accepted. An explicitly supplied `.httpTransport(...)` and application-wide factory overrides use their own connection settings.

## Refusal responses

When a Chat Completions response includes `message.refusal` or streaming `delta.refusal`, the refusal text is preserved as assistant text. Streaming fragments are concatenated in order. If ordinary `content` and `refusal` appear together, both are kept, with `content` first within that response or chunk.

A response containing non-empty refusal text has `openai.refusal=true` in its `ChatResponse` metadata. The marker also reaches the final `Msg` returned by `call()` or `streamEvents()`:

```java
boolean refused = Boolean.TRUE.equals(reply.getMetadata().get("openai.refusal"));
String text = reply.getTextContent();
```

The provider's finish reason is preserved. This handling does not change structured-output validation or retry policies.

## Spring Boot

Spring Boot applications can use the OpenAI starter:

```xml
<dependency>
    <groupId>io.agentscope</groupId>
    <artifactId>agentscope-openai-spring-boot-starter</artifactId>
    <version>${agentscope.version}</version>
</dependency>
```

Full builder options, formatters, credentials, and registry context details are covered in [Model](/v2/en/docs/building-blocks/model).
