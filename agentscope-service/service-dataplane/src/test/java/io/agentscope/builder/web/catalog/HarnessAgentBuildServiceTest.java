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
package io.agentscope.builder.web.catalog;

import static org.assertj.core.api.Assertions.assertThat;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.when;

import io.agentscope.builder.control.ControlPlaneClient;
import io.agentscope.builder.control.SessionResolveResult;
import io.agentscope.builder.web.managed.EnvironmentSpecFactory;
import io.agentscope.builder.web.managed.ManagedSessionDto;
import io.agentscope.builder.web.managed.MemoryMountService;
import io.agentscope.builder.web.managed.SessionAgentBuildSpec;
import io.agentscope.builder.web.managed.SessionResourceMountService;
import io.agentscope.builder.web.managed.VaultCredentialResolver;
import io.agentscope.builder.web.toolbus.ToolConfirmationMiddleware;
import io.agentscope.builder.web.toolbus.ToolEventBus;
import io.agentscope.builder.web.workspace.SharedWorkspacePaths;
import io.agentscope.core.message.Msg;
import io.agentscope.core.model.AttributedModel;
import io.agentscope.core.model.ChatResponse;
import io.agentscope.core.model.GenerateOptions;
import io.agentscope.core.model.Model;
import io.agentscope.core.model.ModelRegistry;
import io.agentscope.core.model.ToolSchema;
import io.agentscope.core.state.InMemoryAgentStateStore;
import java.nio.file.Path;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;
import reactor.core.publisher.Flux;

class HarnessAgentBuildServiceTest {

    @TempDir Path workspace;

    @BeforeEach
    void resetRegistry() {
        ModelRegistry.reset();
    }

    @AfterEach
    void clearRegistry() {
        ModelRegistry.reset();
    }

    @Test
    void declarativeModelConfigRefIsAttachedToResolvedModel() {
        register("declarative-model", "test-provider");
        var builds =
                builds(
                        "declarative-session",
                        Map.of(
                                "name", "declarative",
                                "model", "declarative-model",
                                "modelConfigRef", "default/model-1"));

        try {
            Model model =
                    builds.getOrBuildAgent(
                                    session("declarative-session"),
                                    new SessionAgentBuildSpec(1, null, null, null, null, null))
                            .getModel();

            assertThat(model.getModelName()).isEqualTo("declarative-model");
            assertThat(model.getProvider()).isEqualTo("test-provider");
            assertThat(model.getModelConfigRef()).isEqualTo("default/model-1");
        } finally {
            builds.close();
        }
    }

    @Test
    void managedModelIdKeepsTrustedProviderAndUnknownConfigRef() {
        var builds =
                builds(
                        "managed-session",
                        Map.of("name", "managed", "model", "fixture-spi:managed-model"));

        try {
            Model model =
                    builds.getOrBuildAgent(
                                    session("managed-session"),
                                    new SessionAgentBuildSpec(1, null, null, null, null, null))
                            .getModel();

            assertThat(model.getModelName()).isEqualTo("managed-model");
            assertThat(model.getProvider()).isEqualTo("fixture-spi");
            assertThat(model.getModelConfigRef()).isNull();
        } finally {
            builds.close();
        }
    }

    @Test
    void modelOverrideClearsSnapshotConfigRef() {
        register("original-model", "original-provider");
        register("override-model", "override-provider");
        var builds =
                builds(
                        "override-session",
                        Map.of(
                                "name", "override",
                                "model", "original-model",
                                "modelConfigRef", "default/old-model"));

        try {
            Model model =
                    builds.getOrBuildAgent(
                                    session("override-session"),
                                    new SessionAgentBuildSpec(
                                            1,
                                            null,
                                            null,
                                            "{\"model\":\"override-model\"}",
                                            null,
                                            null))
                            .getModel();

            assertThat(model.getModelName()).isEqualTo("override-model");
            assertThat(model.getProvider()).isEqualTo("override-provider");
            assertThat(model.getModelConfigRef()).isNull();
        } finally {
            builds.close();
        }
    }

    @Test
    void defaultModelDoesNotInheritSnapshotConfigRef() {
        Model defaultModel =
                new AttributedModel(new OfflineModel("default"), "default-provider", null);
        var builds =
                builds(
                        "default-session",
                        Map.of("name", "default", "modelConfigRef", "stale/ref"),
                        Optional.of(defaultModel));

        try {
            Model model =
                    builds.getOrBuildAgent(
                                    session("default-session"),
                                    new SessionAgentBuildSpec(1, null, null, null, null, null))
                            .getModel();

            assertThat(model).isSameAs(defaultModel);
            assertThat(model.getModelConfigRef()).isNull();
        } finally {
            builds.close();
        }
    }

    private static void register(String modelId, String provider) {
        ModelRegistry.register(
                modelId, new AttributedModel(new OfflineModel(modelId), provider, null));
    }

    private HarnessAgentBuildService builds(String sessionId, Map<String, Object> snapshot) {
        return builds(sessionId, snapshot, Optional.empty());
    }

    private HarnessAgentBuildService builds(
            String sessionId, Map<String, Object> snapshot, Optional<Model> defaultModel) {
        var control = mock(ControlPlaneClient.class);
        when(control.resolveSession(sessionId))
                .thenReturn(
                        new SessionResolveResult(
                                session(sessionId),
                                snapshot,
                                null,
                                null,
                                null,
                                Map.of(),
                                null,
                                List.of(),
                                List.of(),
                                null,
                                null));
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

    private record OfflineModel(String name) implements Model {
        @Override
        public Flux<ChatResponse> stream(
                List<Msg> messages, List<ToolSchema> tools, GenerateOptions options) {
            return Flux.empty();
        }

        @Override
        public String getModelName() {
            return name;
        }
    }
}
