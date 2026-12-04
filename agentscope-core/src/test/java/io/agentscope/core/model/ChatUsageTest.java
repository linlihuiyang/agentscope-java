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
package io.agentscope.core.model;

import static org.junit.jupiter.api.Assertions.assertEquals;

import java.util.HashSet;
import java.util.Set;
import java.util.stream.Stream;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.Arguments;
import org.junit.jupiter.params.provider.MethodSource;

class ChatUsageTest {

    static Stream<Arguments> reportedFieldMerges() {
        return Stream.of(
                Arguments.of(
                        "legacy fields",
                        null,
                        Set.of(ChatUsage.INPUT_TOKENS, ChatUsage.OUTPUT_TOKENS, ChatUsage.TIME)),
                Arguments.of("explicit empty fields", Set.of(), Set.of()),
                Arguments.of(
                        "explicit fields",
                        Set.of(ChatUsage.CACHED_TOKENS, ChatUsage.TIME),
                        Set.of(ChatUsage.CACHED_TOKENS, ChatUsage.TIME)));
    }

    @ParameterizedTest(name = "{0}")
    @MethodSource("reportedFieldMerges")
    void mergeReportedFieldsInto(
            String name, Set<String> reportedFields, Set<String> contributedFields) {
        ChatUsage usage = ChatUsage.builder().reportedFields(reportedFields).build();
        Set<String> target = new HashSet<>(Set.of("existing"));
        Set<String> expected = new HashSet<>(contributedFields);
        expected.add("existing");

        usage.mergeReportedFieldsInto(target);

        assertEquals(expected, target);
    }
}
