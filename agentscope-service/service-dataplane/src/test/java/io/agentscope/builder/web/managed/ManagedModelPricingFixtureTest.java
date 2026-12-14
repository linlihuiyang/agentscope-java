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

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import com.fasterxml.jackson.databind.ObjectMapper;
import io.agentscope.builder.control.ControlPlaneClient;
import io.agentscope.builder.control.SessionResolveResult;
import io.agentscope.builder.web.catalog.DefinitionStore;
import io.agentscope.builder.web.catalog.HarnessAgentBuildService;
import io.agentscope.builder.web.config.DataPlaneConfig;
import io.agentscope.builder.web.toolbus.ToolConfirmationMiddleware;
import io.agentscope.builder.web.toolbus.ToolEventBus;
import io.agentscope.builder.web.workspace.SharedWorkspacePaths;
import io.agentscope.core.agent.RuntimeContext;
import io.agentscope.core.message.UserMessage;
import io.agentscope.core.model.Model;
import io.agentscope.core.model.ModelRegistry;
import io.agentscope.core.model.transport.HttpRequest;
import io.agentscope.core.model.transport.HttpResponse;
import io.agentscope.core.model.transport.HttpTransport;
import io.agentscope.core.model.transport.HttpTransportFactory;
import io.agentscope.core.session.InMemorySessionLogStore;
import io.agentscope.core.session.SessionEvent;
import io.agentscope.core.session.SessionExportSink;
import io.agentscope.core.session.SessionKey;
import io.agentscope.core.session.SessionLogExporter;
import io.agentscope.core.state.InMemoryAgentStateStore;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Collection;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.ConcurrentHashMap;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;
import org.springframework.test.util.ReflectionTestUtils;

class ManagedModelPricingFixtureTest {
    private static final ObjectMapper MAPPER = new ObjectMapper();
    private static final Path FIXTURE =
            Path.of(
                    "..",
                    "service-controlplane",
                    "internal",
                    "usage",
                    "testdata",
                    "managed_model_pricing_events.json");
    private static final String RESPONSE =
            """
            {
              "request_id": "offline-response",
              "output": {
                "choices": [{
                  "message": {"role": "assistant", "content": "offline response"},
                  "finish_reason": "stop"
                }]
              },
              "usage": {
                "input_tokens": 1000000,
                "output_tokens": 500000,
                "prompt_tokens_details": {
                  "cached_tokens": 0,
                  "cache_creation_input_tokens": 0
                }
              }
            }
            """;

    @TempDir Path workspace;
    private HttpTransport originalTransport;
    private HttpTransport offlineTransport;

    @BeforeEach
    void useOfflineTransport() {
        ModelRegistry.reset();
        originalTransport = HttpTransportFactory.getDefault();
        offlineTransport = mock(HttpTransport.class);
        when(offlineTransport.execute(any(HttpRequest.class)))
                .thenReturn(HttpResponse.builder().statusCode(200).body(RESPONSE).build());
        HttpTransportFactory.setDefault(offlineTransport);
    }

    @AfterEach
    void restoreTransport() {
        HttpTransportFactory.setDefault(originalTransport);
        HttpTransportFactory.unregister(offlineTransport);
        ModelRegistry.reset();
    }

    @Test
    void productionManagedChainsGenerateSharedPricingFixture() throws Exception {
        var events = new ArrayList<Map<String, Object>>();
        events.addAll(defaultBeanEvents());
        events.addAll(managedSpiEvents());
        String actual = MAPPER.writerWithDefaultPrettyPrinter().writeValueAsString(events) + "\n";
        Files.writeString(Path.of("target", "managed_model_pricing_events.json"), actual);

        assertThat(MAPPER.readTree(actual)).isEqualTo(MAPPER.readTree(Files.readString(FIXTURE)));
    }

    private List<Map<String, Object>> defaultBeanEvents() {
        var config = new DataPlaneConfig();
        ReflectionTestUtils.setField(config, "dashscopeApiKey", "offline-test-key");
        ReflectionTestUtils.setField(config, "dashscopeModelName", "qwen-max");
        ReflectionTestUtils.setField(config, "dashscopeStream", false);
        Model productionDefault = config.dashscopeModel();
        return runScenario(
                "default_bean", Map.of("name", "default-bean"), Optional.of(productionDefault));
    }

    private List<Map<String, Object>> managedSpiEvents() {
        return runScenario(
                "managed_spi",
                Map.of("name", "managed-spi", "model", "fixture-spi:qwen-max"),
                Optional.empty());
    }

    private List<Map<String, Object>> runScenario(
            String scenario, Map<String, Object> snapshot, Optional<Model> defaultModel) {
        var session = session(scenario);
        var builds = builds(session, snapshot, defaultModel);
        var sessionLogs = new InMemorySessionLogStore();
        builds.setSessionLogStore(sessionLogs);
        var projected = new ArrayList<CommittedSessionEventProjector.Event>();
        var exportedEventIds = ConcurrentHashMap.<String>newKeySet();
        var attribution =
                Map.<String, Object>of(
                        "session_id", scenario,
                        "root_session_id", scenario,
                        "execution_node_id", scenario,
                        "agent_definition_ref", "agent-" + scenario);
        SessionExportSink sink =
                new SessionExportSink() {
                    @Override
                    public String name() {
                        return scenario;
                    }

                    @Override
                    public synchronized void accept(SessionEvent event) {
                        if (!exportedEventIds.add(event.eventId())) return;
                        CommittedSessionEventProjector.project(event, attribution)
                                .filter(
                                        projectedEvent ->
                                                projectedEvent.type().equals("model.started")
                                                        || projectedEvent
                                                                .type()
                                                                .equals("usage.recorded")
                                                        || projectedEvent
                                                                .type()
                                                                .equals("model.completed"))
                                .ifPresent(projected::add);
                    }
                };
        try {
            var agent =
                    builds.getOrBuildAgent(
                            session, new SessionAgentBuildSpec(1, null, null, null, null, null));
            var context =
                    RuntimeContext.builder()
                            .userId("owner")
                            .sessionId(scenario)
                            .put(SessionExportSink.CONTEXT_KEY, sink)
                            .build();
            var result =
                    agent.call(List.of(new UserMessage("offline request")), context)
                            .block(Duration.ofSeconds(10));
            assertThat(result.getTextContent()).isEqualTo("offline response");
            var log =
                    sessionLogs.open(
                            new SessionKey(
                                    "owner",
                                    HarnessAgentBuildService.sessionLogAgentId(session),
                                    scenario),
                            context);
            new SessionLogExporter(log, sink).drain();
        } finally {
            builds.close();
        }
        assertThat(projected)
                .extracting(CommittedSessionEventProjector.Event::type)
                .containsExactly("model.started", "usage.recorded");
        return normalize(scenario, projected);
    }

    private HarnessAgentBuildService builds(
            ManagedSessionDto session, Map<String, Object> snapshot, Optional<Model> defaultModel) {
        var control = mock(ControlPlaneClient.class);
        when(control.resolveSession(session.id()))
                .thenReturn(
                        new SessionResolveResult(
                                session, snapshot, null, null, null, Map.of(), null, List.of(),
                                List.of(), null, null));
        return new HarnessAgentBuildService(
                defaultModel,
                mock(ToolEventBus.class),
                new SharedWorkspacePaths(workspace),
                mock(EnvironmentSpecFactory.class),
                mock(ToolConfirmationMiddleware.class),
                mock(MemoryMountService.class),
                mock(VaultCredentialResolver.class),
                new InMemoryAgentStateStore(),
                mock(SessionResourceMountService.class),
                mock(DefinitionStore.class),
                control);
    }

    private static ManagedSessionDto session(String sessionId) {
        return new ManagedSessionDto(
                sessionId, "owner", "agent", "owner", 1, "latest", null, null, null, null, null,
                null, "idle", null, 0, 0, null);
    }

    private static List<Map<String, Object>> normalize(
            String scenario, List<CommittedSessionEventProjector.Event> events) {
        var normalized = new ArrayList<Map<String, Object>>();
        for (int index = 0; index < events.size(); index++) {
            var event = events.get(index);
            var payload = new LinkedHashMap<>(event.payload());
            payload.put("model_call_id", scenario + "-call");
            payload.put("turn_id", "turn-" + scenario);
            payload.put("run_id", "run-" + scenario);
            payload.put("started_at", 1_000L);
            payload.remove("source");
            if (payload.containsKey("ended_at")) payload.put("ended_at", 2_000L);
            if (payload.containsKey("item_id")) payload.put("item_id", "item-" + scenario);
            if (payload.get("usage") instanceof Map<?, ?> rawUsage) {
                var usage = new LinkedHashMap<String, Object>();
                rawUsage.forEach((key, value) -> usage.put(String.valueOf(key), value));
                usage.put("time", 0);
                if (usage.get("reportedFields") instanceof Collection<?> fields) {
                    usage.put(
                            "reportedFields",
                            fields.stream().map(String::valueOf).sorted().toList());
                }
                payload.put("usage", usage);
            }
            var fixtureEvent = new LinkedHashMap<String, Object>();
            fixtureEvent.put("id", scenario + "-" + index);
            fixtureEvent.put("scenario", scenario);
            fixtureEvent.put("type", event.type());
            fixtureEvent.put("createdAt", index == 0 ? 1_000L : 2_000L);
            fixtureEvent.put("payload", payload);
            normalized.add(fixtureEvent);
        }
        return normalized;
    }
}
