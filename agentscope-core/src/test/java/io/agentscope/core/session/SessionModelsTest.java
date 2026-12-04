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
package io.agentscope.core.session;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.agentscope.core.agent.RuntimeContext;
import io.agentscope.core.message.Msg;
import io.agentscope.core.message.UserMessage;
import io.agentscope.core.model.AttributedModel;
import io.agentscope.core.model.ChatResponse;
import io.agentscope.core.model.GenerateOptions;
import io.agentscope.core.model.Model;
import io.agentscope.core.model.ToolSchema;
import io.agentscope.core.state.AgentState;
import java.util.List;
import org.junit.jupiter.api.Test;
import reactor.core.publisher.Flux;

class SessionModelsTest {

    @Test
    void recordedModelDelegatesTrustedMetadataAndCapabilities() {
        try (var fixture = new Fixture()) {
            Model wrapped =
                    SessionModels.wrap(
                            new AttributedModel(
                                    new OfflineModel(), "test-provider", "default/model-1"),
                            fixture.context(),
                            "REASONING");

            assertEquals("test-provider", wrapped.getProvider());
            assertEquals("default/model-1", wrapped.getModelConfigRef());
            assertTrue(wrapped.supportsNativeStructuredOutput());
            assertFalse(wrapped.supportsNativeStructuredOutputWithTools());
            assertEquals(32_768, wrapped.getContextWindowSize());
        }
    }

    @Test
    void dispatchAndEndRecordCompletePricingMetadataWithoutRequestContent() {
        try (var fixture = new Fixture()) {
            Model wrapped =
                    SessionModels.wrap(
                            new AttributedModel(
                                    new OfflineModel(), "test-provider", "default/model-1"),
                            fixture.context(),
                            "REASONING");

            wrapped.stream(List.of(new UserMessage("private prompt")), List.of(), null).blockLast();

            var dispatch = fixture.event("model/dispatch");
            assertEquals("offline", dispatch.data().get("model"));
            assertEquals("test-provider", dispatch.data().get("provider"));
            assertEquals("default/model-1", dispatch.data().get("modelConfigRef"));
            assertNotNull(dispatch.data().get("startedAt"));
            assertFalse(dispatch.data().containsKey("messages"));
            assertFalse(dispatch.data().containsKey("tools"));

            var end = fixture.event("model/end");
            assertEquals(dispatch.data().get("modelCallId"), end.data().get("modelCallId"));
            assertEquals("offline", end.data().get("model"));
            assertEquals("test-provider", end.data().get("provider"));
            assertEquals("default/model-1", end.data().get("modelConfigRef"));
            assertNotNull(end.data().get("startedAt"));
            assertTrue(end.occurredAt() > 0);
        }
    }

    private static final class Fixture implements AutoCloseable {
        private final RuntimeContext context =
                RuntimeContext.builder()
                        .userId("user")
                        .sessionId("session")
                        .agentState(
                                AgentState.builder().userId("user").sessionId("session").build())
                        .build();
        private final SessionLog log =
                new InMemorySessionLogStore()
                        .open(new SessionKey("user", "agent", "session"), context);
        private final SessionRecorder recorder = new SessionRecorder(log, "turn", "run", null);

        private Fixture() {
            context.put(SessionRecorder.CONTEXT_KEY, recorder);
        }

        private RuntimeContext context() {
            return context;
        }

        private SessionEvent event(String type) {
            return log.readAfter(0, 100).stream()
                    .filter(event -> event.type().equals(type))
                    .findFirst()
                    .orElseThrow();
        }

        @Override
        public void close() {
            recorder.close();
        }
    }

    private static final class OfflineModel implements Model {
        @Override
        public Flux<ChatResponse> stream(
                List<Msg> messages, List<ToolSchema> tools, GenerateOptions options) {
            return Flux.just(ChatResponse.builder().id("response").build());
        }

        @Override
        public String getModelName() {
            return "offline";
        }

        @Override
        public boolean supportsNativeStructuredOutput() {
            return true;
        }

        @Override
        public boolean supportsNativeStructuredOutputWithTools() {
            return false;
        }

        @Override
        public int getContextWindowSize() {
            return 32_768;
        }
    }
}
