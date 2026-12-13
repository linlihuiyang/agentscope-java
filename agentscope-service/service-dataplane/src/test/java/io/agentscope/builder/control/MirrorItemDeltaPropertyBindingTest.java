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
package io.agentscope.builder.control;

import static org.assertj.core.api.Assertions.assertThat;

import java.util.Map;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.boot.context.properties.source.ConfigurationPropertySources;
import org.springframework.core.env.StandardEnvironment;
import org.springframework.core.env.SystemEnvironmentPropertySource;

/** The Compose variable name must resolve the @Value placeholder via Boot's relaxed binding. */
class MirrorItemDeltaPropertyBindingTest {
    private static final String PLACEHOLDER = mirrorItemDeltaPlaceholder();
    private static final String ENVIRONMENT_VARIABLE =
            "BUILDER_SESSIONEVENT_MIRRORITEMDELTAENABLED";

    private static String mirrorItemDeltaPlaceholder() {
        for (var constructor : ManagedEventOutbox.class.getDeclaredConstructors()) {
            for (var parameter : constructor.getParameters()) {
                var value = parameter.getAnnotation(Value.class);
                if (value != null && parameter.getType() == boolean.class) {
                    return value.value();
                }
            }
        }
        throw new IllegalStateException("ManagedEventOutbox has no @Value boolean parameter");
    }

    private static StandardEnvironment environment(Map<String, Object> variables) {
        var environment =
                new StandardEnvironment() {
                    @Override
                    protected void customizePropertySources(
                            org.springframework.core.env.MutablePropertySources sources) {
                        sources.addLast(
                                new SystemEnvironmentPropertySource(
                                        SYSTEM_ENVIRONMENT_PROPERTY_SOURCE_NAME, variables));
                    }
                };
        ConfigurationPropertySources.attach(environment);
        return environment;
    }

    @Test
    void composeVariableSwitchesOffTheMirror() {
        assertThat(
                        environment(Map.of(ENVIRONMENT_VARIABLE, "false"))
                                .resolveRequiredPlaceholders(PLACEHOLDER))
                .isEqualTo("false");
    }

    @Test
    void missingVariableKeepsTheCompatibleDefault() {
        assertThat(environment(Map.of()).resolveRequiredPlaceholders(PLACEHOLDER))
                .isEqualTo("true");
    }
}
