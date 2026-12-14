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
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertNull;

import io.agentscope.core.ReActAgent;
import io.agentscope.core.agent.RuntimeContext;
import io.agentscope.core.message.Msg;
import io.agentscope.core.message.TextBlock;
import io.agentscope.core.message.UserMessage;
import io.agentscope.core.model.AttributedModel;
import io.agentscope.core.model.ChatResponse;
import io.agentscope.core.model.ChatUsage;
import io.agentscope.core.model.GenerateOptions;
import io.agentscope.core.model.Model;
import io.agentscope.core.model.ToolSchema;
import io.agentscope.core.session.InMemorySessionLogStore;
import io.agentscope.core.session.SessionKey;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.Set;
import org.junit.jupiter.api.Test;
import reactor.core.publisher.Flux;

class ManagedUsageEventChainTest {

    @Test
    void realModelEventsCarryPricingMetadataWithoutPromptOrTools() {
        var store = new InMemorySessionLogStore();
        Model model = new AttributedModel(new OfflineModel(), "offline", "default/priced-model");
        var agent =
                ReActAgent.builder().name("managed").model(model).sessionLogStore(store).build();
        var context = RuntimeContext.builder().userId("owner").sessionId("session").build();

        agent.call(List.of(new UserMessage("private prompt")), context)
                .block(Duration.ofSeconds(10));

        var events =
                store.open(new SessionKey("owner", "managed", "session"), context)
                        .readAfter(0, 1_000);
        var attribution =
                Map.<String, Object>ofEntries(
                        Map.entry("session_id", "session"),
                        Map.entry("root_session_id", "session"),
                        Map.entry("execution_node_id", "session"),
                        Map.entry("agent_definition_ref", "agent"));
        var started =
                events.stream()
                        .filter(event -> event.type().equals("model/dispatch"))
                        .findFirst()
                        .flatMap(
                                event -> CommittedSessionEventProjector.project(event, attribution))
                        .orElseThrow();
        var ended =
                events.stream()
                        .filter(event -> event.type().equals("model/end"))
                        .findFirst()
                        .flatMap(
                                event -> CommittedSessionEventProjector.project(event, attribution))
                        .orElseThrow();

        assertEquals("model.started", started.type());
        assertEquals("usage.recorded", ended.type());
        for (var projected : List.of(started, ended)) {
            assertEquals("offline-model", projected.payload().get("model"));
            assertEquals("offline", projected.payload().get("provider"));
            assertEquals("default/priced-model", projected.payload().get("model_config_ref"));
            assertNotNull(projected.payload().get("run_id"));
            assertNotNull(projected.payload().get("model_call_id"));
            assertNotNull(projected.payload().get("started_at"));
            String json = projected.payload().toString();
            assertFalse(json.contains("private prompt"));
            assertFalse(projected.payload().containsKey("messages"));
            assertFalse(projected.payload().containsKey("tools"));
        }
        assertNull(started.payload().get("ended_at"));
        assertNotNull(ended.payload().get("ended_at"));
    }

    private static final class OfflineModel implements Model {
        @Override
        public Flux<ChatResponse> stream(
                List<Msg> messages, List<ToolSchema> tools, GenerateOptions options) {
            return Flux.just(
                    ChatResponse.builder()
                            .content(List.of(TextBlock.builder().text("done").build()))
                            .usage(
                                    ChatUsage.builder()
                                            .inputTokens(1_000_000)
                                            .outputTokens(500_000)
                                            .reportedFields(
                                                    Set.of(
                                                            "inputTokens",
                                                            "outputTokens",
                                                            "cachedTokens"))
                                            .build())
                            .build());
        }

        @Override
        public String getModelName() {
            return "offline-model";
        }
    }
}
