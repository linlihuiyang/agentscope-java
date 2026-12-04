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

import io.agentscope.core.model.Model;
import io.agentscope.core.model.spi.ModelProvider;
import io.agentscope.extensions.model.dashscope.DashScopeChatModel;

public final class FixtureDashScopeModelProvider implements ModelProvider {
    @Override
    public String providerId() {
        return "fixture-spi";
    }

    @Override
    public boolean supports(String modelId) {
        return modelId != null && modelId.startsWith("fixture-spi:");
    }

    @Override
    public Model create(String modelId) {
        return DashScopeChatModel.builder()
                .apiKey("offline-test-key")
                .modelName(modelId.substring("fixture-spi:".length()))
                .stream(false)
                .build();
    }
}
