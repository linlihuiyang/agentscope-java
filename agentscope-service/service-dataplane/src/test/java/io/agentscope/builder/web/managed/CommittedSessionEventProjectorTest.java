/*
 * Copyright 2024-2026 the original author or authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *      http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */
package io.agentscope.builder.web.managed;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.agentscope.core.model.ChatUsage;
import io.agentscope.core.session.SessionEvent;
import io.agentscope.core.util.JsonUtils;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.Set;
import org.junit.jupiter.api.Test;

class CommittedSessionEventProjectorTest {

    @Test
    void usageEventIncludesAttributionAndTimesWithoutMessageContent() {
        var data = new LinkedHashMap<String, Object>();
        data.put("modelCallId", "call-1");
        data.put("model", "qwen-max");
        data.put("provider", "dashscope");
        data.put("modelConfigRef", "default/model-1");
        data.put("status", "completed");
        data.put("startedAt", 1_000L);
        data.put(
                "usage",
                ChatUsage.builder()
                        .inputTokens(100)
                        .outputTokens(50)
                        .reportedFields(Set.of("inputTokens", "outputTokens", "cachedTokens"))
                        .build());
        data.put("messages", java.util.List.of(Map.of("content", "private prompt")));
        SessionEvent event =
                new SessionEvent(
                        1,
                        "event-1",
                        1,
                        2_000L,
                        "model/end",
                        "run-1",
                        "turn-1",
                        false,
                        JsonUtils.getJsonCodec().toJson(data));
        Map<String, Object> attribution =
                Map.of(
                        "session_id", "session-1",
                        "root_session_id", "root-1",
                        "execution_node_id", "session-1",
                        "parent_execution_node_id", "root-1",
                        "agent_definition_ref", "agent-1",
                        "agent_definition_version", "7");

        var projected = CommittedSessionEventProjector.project(event, attribution).orElseThrow();

        assertEquals("usage.recorded", projected.type());
        assertEquals("call-1", projected.payload().get("model_call_id"));
        assertEquals(1_000L, ((Number) projected.payload().get("started_at")).longValue());
        assertEquals(2_000L, ((Number) projected.payload().get("ended_at")).longValue());
        assertEquals("session-1", projected.payload().get("execution_node_id"));
        assertEquals("root-1", projected.payload().get("parent_execution_node_id"));
        assertEquals("agent-1", projected.payload().get("agent_definition_ref"));
        assertEquals("7", projected.payload().get("agent_definition_version"));
        assertEquals("run-1", projected.payload().get("run_id"));
        assertEquals("dashscope", projected.payload().get("provider"));
        assertEquals("default/model-1", projected.payload().get("model_config_ref"));
        assertFalse(projected.payload().containsKey("messages"));
        assertFalse(projected.payload().containsKey("prompt"));
        assertTrue(projected.payload().containsKey("usage"));
    }

    @Test
    void dispatchProjectsModelStartedWithOnlyPricingMetadataAndNoRequestContent() {
        var data = new LinkedHashMap<String, Object>();
        data.put("modelCallId", "call-1");
        data.put("attemptId", "call-1");
        data.put("model", "qwen-max");
        data.put("provider", "dashscope");
        data.put("modelConfigRef", "default/model-1");
        data.put("startedAt", 1_000L);
        data.put("purpose", "REASONING");
        data.put("messages", java.util.List.of(Map.of("content", "private prompt")));
        data.put("tools", java.util.List.of(Map.of("name", "private_tool")));
        SessionEvent event =
                new SessionEvent(
                        1,
                        "event-dispatch",
                        1,
                        1_000L,
                        "model/dispatch",
                        "run-1",
                        "turn-1",
                        false,
                        JsonUtils.getJsonCodec().toJson(data));
        Map<String, Object> attribution =
                Map.of(
                        "session_id", "session-1",
                        "root_session_id", "session-1",
                        "execution_node_id", "session-1",
                        "agent_definition_ref", "agent-1",
                        "agent_definition_version", "7");

        var projectedEvent = CommittedSessionEventProjector.project(event, attribution);

        assertTrue(projectedEvent.isPresent(), "model/dispatch must produce model.started");
        var projected = projectedEvent.orElseThrow();
        assertEquals("model.started", projected.type());
        assertEquals(
                Set.of(
                        "schema_version",
                        "turn_id",
                        "run_id",
                        "source",
                        "session_id",
                        "root_session_id",
                        "execution_node_id",
                        "agent_definition_ref",
                        "agent_definition_version",
                        "model_call_id",
                        "model",
                        "provider",
                        "model_config_ref",
                        "started_at",
                        "status"),
                projected.payload().keySet());
        assertEquals("call-1", projected.payload().get("model_call_id"));
        assertEquals("qwen-max", projected.payload().get("model"));
        assertEquals("dashscope", projected.payload().get("provider"));
        assertEquals("default/model-1", projected.payload().get("model_config_ref"));
        assertEquals("run-1", projected.payload().get("run_id"));
        assertEquals("7", projected.payload().get("agent_definition_version"));
        assertEquals(1_000L, ((Number) projected.payload().get("started_at")).longValue());
        assertFalse(projected.payload().containsKey("messages"));
        assertFalse(projected.payload().containsKey("tools"));
        assertFalse(projected.payload().containsKey("usage"));
    }

    private static SessionEvent chunkEvent(int seq, String eventId, Map<String, Object> data) {
        return new SessionEvent(
                1,
                eventId,
                seq,
                1_000L + seq,
                "model/chunk",
                "run-1",
                "turn-1",
                false,
                JsonUtils.getJsonCodec().toJson(data));
    }

    private static Map<String, Object> reasoningChunk(Object content) {
        var data = new LinkedHashMap<String, Object>();
        data.put("purpose", "REASONING");
        data.put("modelCallId", "call-1");
        data.put("chunk", Map.of("id", "msg-1", "content", content));
        return data;
    }

    @Test
    void emptyPublicContentDeltaIsDropped() {
        // Empty content array carries no typing or tool-argument progress.
        assertTrue(
                CommittedSessionEventProjector.project(
                                chunkEvent(11, "e-11", reasoningChunk(java.util.List.of())))
                        .isEmpty());
        // A chunk whose content is only private thinking also projects to empty public content.
        assertTrue(
                CommittedSessionEventProjector.project(
                                chunkEvent(
                                        12,
                                        "e-12",
                                        reasoningChunk(
                                                java.util.List.of(
                                                        Map.of(
                                                                "type",
                                                                "thinking",
                                                                "thinking",
                                                                "secret")))))
                        .isEmpty());
    }

    @Test
    void nonMapChunkDeltaIsDropped() {
        var data = new LinkedHashMap<String, Object>();
        data.put("purpose", "REASONING");
        data.put("modelCallId", "call-1");
        data.put("chunk", "a raw text chunk that is not a map");
        assertTrue(CommittedSessionEventProjector.project(chunkEvent(13, "e-13", data)).isEmpty());
    }

    @Test
    void visibleTextDeltaIsStillProjected() {
        var projected =
                CommittedSessionEventProjector.project(
                                chunkEvent(
                                        14,
                                        "e-14",
                                        reasoningChunk(
                                                java.util.List.of(
                                                        Map.of("type", "text", "text", "hello")))))
                        .orElseThrow();
        assertEquals("item.delta", projected.type());
        assertEquals(
                java.util.List.of(Map.of("type", "text", "text", "hello")),
                projected.payload().get("content"));
        assertEquals("msg-1", projected.payload().get("message_id"));
    }

    private static SessionEvent finalOutputEvent(String role, Object content) {
        var message = new LinkedHashMap<String, Object>();
        message.put("id", "m1");
        message.put("role", role);
        message.put("content", content);
        var data = new LinkedHashMap<String, Object>();
        data.put("status", "completed");
        data.put("message", message);
        return new SessionEvent(
                1,
                "final-1",
                1,
                1_000L,
                "turn/output",
                "run-1",
                "turn-1",
                true,
                JsonUtils.getJsonCodec().toJson(data));
    }

    @Test
    void turnOutputNeedsAssistantRoleAndPublicContent() {
        // A non-assistant role or a body with no projectable block must be dropped so the sink can
        // log/count the contract miss instead of publishing a hollow item.completed.
        assertTrue(
                CommittedSessionEventProjector.project(
                                finalOutputEvent(
                                        "user",
                                        java.util.List.of(Map.of("type", "text", "text", "hi"))))
                        .isEmpty());
        assertTrue(
                CommittedSessionEventProjector.project(
                                finalOutputEvent(
                                        "assistant",
                                        java.util.List.of(Map.of("type", "private", "text", "hi"))))
                        .isEmpty());
        assertTrue(
                CommittedSessionEventProjector.project(
                                finalOutputEvent("assistant", java.util.List.of()))
                        .isEmpty());
    }

    @Test
    void validTurnOutputProjectsToFinalItemCompleted() {
        var projected =
                CommittedSessionEventProjector.project(
                                finalOutputEvent(
                                        "assistant",
                                        java.util.List.of(Map.of("type", "text", "text", "hi"))))
                        .orElseThrow();
        assertEquals("item.completed", projected.type());
        assertEquals(Boolean.TRUE, projected.payload().get("final_output"));
    }
}
