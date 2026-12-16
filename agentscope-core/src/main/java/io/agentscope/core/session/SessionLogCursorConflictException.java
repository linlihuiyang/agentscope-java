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

/**
 * A benign export-cursor race: another drain advanced the cursor concurrently. Callers may retry
 * on the next pass, unlike a genuine storage failure which must stay visible as an error.
 */
public class SessionLogCursorConflictException extends SessionLogException {

    public SessionLogCursorConflictException(String message) {
        super(message);
    }
}
