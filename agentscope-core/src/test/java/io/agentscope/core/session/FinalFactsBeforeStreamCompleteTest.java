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
import static org.junit.jupiter.api.Assertions.assertNotNull;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.agentscope.core.ReActAgent;
import io.agentscope.core.agent.RuntimeContext;
import io.agentscope.core.event.AgentEvent;
import io.agentscope.core.message.ContentBlock;
import io.agentscope.core.message.Msg;
import io.agentscope.core.message.TextBlock;
import io.agentscope.core.message.ToolUseBlock;
import io.agentscope.core.message.UserMessage;
import io.agentscope.core.model.ChatResponse;
import io.agentscope.core.model.GenerateOptions;
import io.agentscope.core.model.Model;
import io.agentscope.core.model.ToolSchema;
import io.agentscope.core.tool.Toolkit;
import java.time.Duration;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.atomic.AtomicReference;
import org.junit.jupiter.api.RepeatedTest;
import org.reactivestreams.Subscription;
import reactor.core.publisher.BaseSubscriber;
import reactor.core.publisher.Flux;

/**
 * Pins the ordering SessionTurnRunner's final export barrier relies on: when the event stream
 * completes, the final turn/output and run/end facts are already committed to the native log, so
 * a head captured inside hookOnComplete covers them.
 */
class FinalFactsBeforeStreamCompleteTest {

    private static ReActAgent agent(boolean external, SessionLogStore store) {
        Model model =
                new Model() {
                    public String getModelName() {
                        return "ordering-model";
                    }

                    public Flux<ChatResponse> stream(
                            List<Msg> messages, List<ToolSchema> tools, GenerateOptions options) {
                        ContentBlock content =
                                external
                                        ? ToolUseBlock.builder()
                                                .id("tool-1")
                                                .name("external")
                                                .input(Map.of())
                                                .build()
                                        : TextBlock.builder().text("final answer").build();
                        // Async emission so completion crosses threads like a real provider.
                        return Flux.just(ChatResponse.builder().content(List.of(content)).build())
                                .delayElements(Duration.ofMillis(5));
                    }
                };
        var toolkit = new Toolkit();
        toolkit.registerSchema(
                ToolSchema.builder()
                        .name("external")
                        .description("external")
                        .parameters(Map.of("type", "object", "properties", Map.of()))
                        .build());
        return ReActAgent.builder()
                .name("stable")
                .model(model)
                .toolkit(toolkit)
                .sessionLogStore(store)
                .build();
    }

    private record Observation(long headAtComplete, List<SessionEvent> facts) {}

    /** Subscribe like SessionTurnRunner: read the head synchronously inside hookOnComplete. */
    private static Observation run(boolean external) throws InterruptedException {
        var store = new InMemorySessionLogStore();
        var agent = agent(external, store);
        var context = RuntimeContext.builder().userId("u").sessionId("s").build();
        var log = store.open(new SessionKey("u", "stable", "s"), context);
        var head = new AtomicLong(-1);
        var error = new AtomicReference<Throwable>();
        var done = new CountDownLatch(1);
        agent.prepareRun(List.of(new UserMessage("hello")), context).stream()
                .subscribe(
                        new BaseSubscriber<AgentEvent>() {
                            @Override
                            protected void hookOnSubscribe(Subscription subscription) {
                                requestUnbounded();
                            }

                            @Override
                            protected void hookOnComplete() {
                                head.set(log.head().seq());
                                done.countDown();
                            }

                            @Override
                            protected void hookOnError(Throwable throwable) {
                                error.set(throwable);
                                done.countDown();
                            }
                        });
        assertTrue(done.await(10, TimeUnit.SECONDS));
        assertNull(error.get());
        return new Observation(head.get(), log.readAfter(0, 10_000));
    }

    private static SessionEvent last(List<SessionEvent> facts, String type) {
        SessionEvent found = null;
        for (var fact : facts) if (fact.type().equals(type)) found = fact;
        return found;
    }

    /** Lock the Recorder contract the export projector relies on: a public assistant message. */
    private static void assertPublicAssistantOutput(SessionEvent output) {
        Object message = output.data().get("message");
        assertNotNull(message, "turn/output must carry a message");
        assertTrue(message instanceof Map<?, ?>, "turn/output message must be a Map");
        Map<?, ?> map = (Map<?, ?>) message;
        assertEquals(
                "assistant", String.valueOf(map.get("role")).toLowerCase(java.util.Locale.ROOT));
        Object content = map.get("content");
        assertTrue(
                content instanceof List<?> blocks && !blocks.isEmpty(),
                "assistant message must carry at least one content block");
        assertTrue(
                ((List<?>) content)
                        .stream()
                                .anyMatch(
                                        block ->
                                                block instanceof Map<?, ?> item
                                                        && java.util.Set.of(
                                                                        "text",
                                                                        "image",
                                                                        "audio",
                                                                        "video",
                                                                        "file",
                                                                        "data",
                                                                        "tool_use",
                                                                        "tool_result")
                                                                .contains(
                                                                        String.valueOf(
                                                                                item.get("type")))),
                "at least one content block must be publicly projectable");
    }

    @RepeatedTest(20)
    void completedTurnCommitsFinalOutputAndRunEndBeforeStreamCompletes() throws Exception {
        var observed = run(false);
        var runEnd = last(observed.facts(), "run/end");
        var terminal = last(observed.facts(), "turn/completed");
        var output = last(observed.facts(), "turn/output");
        assertNotNull(runEnd);
        assertNotNull(terminal);
        assertNotNull(output);
        assertEquals("completed", runEnd.data().get("status"));
        assertPublicAssistantOutput(output);
        assertTrue(output.seq() < terminal.seq(), "turn/output must precede turn/completed");
        assertTrue(terminal.seq() < runEnd.seq(), "turn/completed must precede run/end");
        assertTrue(
                runEnd.seq() <= observed.headAtComplete(),
                "run/end seq "
                        + runEnd.seq()
                        + " must be committed before stream completion (head "
                        + observed.headAtComplete()
                        + ")");
    }

    @RepeatedTest(20)
    void suspendedTurnCommitsRunEndBeforeStreamCompletes() throws Exception {
        var observed = run(true);
        var runEnd = last(observed.facts(), "run/end");
        assertNotNull(runEnd);
        assertEquals("suspended", runEnd.data().get("status"));
        assertTrue(runEnd.seq() <= observed.headAtComplete());
    }
}
