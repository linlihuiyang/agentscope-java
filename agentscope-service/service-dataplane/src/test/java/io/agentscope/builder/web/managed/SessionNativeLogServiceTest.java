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
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.Mockito.doAnswer;
import static org.mockito.Mockito.doNothing;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.spy;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;

import io.agentscope.builder.control.ManagedEventOutbox;
import io.agentscope.builder.web.managed.service.DeletedSessionRegistry;
import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.managed.service.SessionEventScope;
import io.agentscope.builder.web.persistence.jpa.SessionExportSourceEntity;
import io.agentscope.builder.web.persistence.jpa.SessionExportSourceRepository;
import io.agentscope.core.session.SessionEvent;
import io.agentscope.core.session.SessionLog;
import io.agentscope.core.session.SessionLogStore;
import io.agentscope.core.util.JsonUtils;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.junit.jupiter.api.Test;
import org.mockito.ArgumentCaptor;
import org.springframework.data.domain.PageImpl;
import org.springframework.data.domain.Pageable;

class SessionNativeLogServiceTest {

    @Test
    void rootChildAndGrandchildShareRootAttributionAndKeepDirectParent() {
        var sources = mock(SessionExportSourceRepository.class);
        var stored = new HashMap<String, SessionExportSourceEntity>();
        stored.put("root", source("root", null, "log-root", "root-agent", "7"));
        when(sources.findById(anyString()))
                .thenAnswer(call -> Optional.ofNullable(stored.get(call.getArgument(0))));
        when(sources.save(any()))
                .thenAnswer(
                        call -> {
                            SessionExportSourceEntity source = call.getArgument(0);
                            stored.put(source.sessionId, source);
                            return source;
                        });
        var logs =
                Map.of(
                        "root", log("root", spawned("child", "log-child", "child~1/x")),
                        "child", log("child", spawned("grand", "log-grand", "shared")),
                        "grand", log("grand"));
        var store = mock(SessionLogStore.class);
        when(store.open(any(), any()))
                .thenAnswer(
                        call ->
                                logs.get(
                                        call.getArgument(
                                                        0,
                                                        io.agentscope.core.session.SessionKey.class)
                                                .sessionId()));
        var events = mock(SessionEventLog.class);
        var outbox = mock(ManagedEventOutbox.class);
        when(outbox.scopeForRun("root", "run")).thenReturn(SessionEventScope.NONE);
        var service =
                spy(
                        new SessionNativeLogService(
                                store, events, sources, new DeletedSessionRegistry(), outbox));
        doNothing().when(service).refresh(anyString());

        service.descendants(session("root"));
        service.sink("root").accept(modelEnd("root-event"));
        service.sink("child").accept(modelEnd("child-event"));
        service.sink("grand").accept(modelEnd("grand-event"));

        assertEquals("root", stored.get("child").parentSessionId);
        assertEquals("child", stored.get("grand").parentSessionId);
        var rootPayload = ArgumentCaptor.forClass(Map.class);
        verify(events)
                .appendIdempotentScoped(
                        org.mockito.ArgumentMatchers.eq("root"),
                        org.mockito.ArgumentMatchers.eq("model.completed"),
                        rootPayload.capture(),
                        org.mockito.ArgumentMatchers.eq("root-event"),
                        any());
        assertEquals("root", rootPayload.getValue().get("root_session_id"));
        assertEquals("root", rootPayload.getValue().get("execution_node_id"));
        assertFalse(rootPayload.getValue().containsKey("parent_execution_node_id"));
        assertEquals("root-agent", rootPayload.getValue().get("agent_definition_ref"));
        assertEquals("7", rootPayload.getValue().get("agent_definition_version"));

        var payloads = ArgumentCaptor.forClass(Map.class);
        verify(events, org.mockito.Mockito.times(2))
                .appendIdempotentLocal(anyString(), anyString(), payloads.capture(), anyString());
        var childPayload = payloads.getAllValues().get(0);
        assertEquals("root", childPayload.get("root_session_id"));
        assertEquals("root", childPayload.get("parent_execution_node_id"));
        assertEquals("child", childPayload.get("execution_node_id"));
        assertEquals("root-agent/child~01~1x", childPayload.get("agent_definition_ref"));
        assertEquals("7", childPayload.get("agent_definition_version"));
        var grandPayload = payloads.getAllValues().get(1);
        assertEquals("root", grandPayload.get("root_session_id"));
        assertEquals("child", grandPayload.get("parent_execution_node_id"));
        assertEquals("grand", grandPayload.get("execution_node_id"));
        assertEquals("root-agent/child~01~1x/shared", grandPayload.get("agent_definition_ref"));
        assertEquals("7", grandPayload.get("agent_definition_version"));
    }

    @Test
    void registeringExistingRootRepairsDefinitionSnapshot() {
        var sources = mock(SessionExportSourceRepository.class);
        var existing = source("root", null, "log-root", null, null);
        when(sources.existsById("root")).thenReturn(true);
        when(sources.findById("root")).thenReturn(Optional.of(existing));
        var service =
                new SessionNativeLogService(
                        mock(SessionLogStore.class),
                        mock(SessionEventLog.class),
                        sources,
                        new DeletedSessionRegistry(),
                        mock(ManagedEventOutbox.class));

        service.register(session("root"));

        assertEquals("root-agent", existing.agentDefinitionRef);
        assertEquals("7", existing.agentDefinitionVersion);
        verify(sources).save(existing);
    }

    @Test
    void legacySourceWithoutDefinitionDoesNotFabricateOneOnDirectSink() {
        var sources = mock(SessionExportSourceRepository.class);
        var legacy = source("legacy", null, "dpa-log-instance", null, null);
        when(sources.findById("legacy")).thenReturn(Optional.of(legacy));
        var events = mock(SessionEventLog.class);
        var outbox = mock(ManagedEventOutbox.class);
        when(outbox.scopeForRun("legacy", "run")).thenReturn(SessionEventScope.NONE);
        var service =
                new SessionNativeLogService(
                        mock(SessionLogStore.class),
                        events,
                        sources,
                        new DeletedSessionRegistry(),
                        outbox);

        service.sink("legacy").accept(modelEnd("legacy-event"));

        var payload = ArgumentCaptor.forClass(Map.class);
        verify(events)
                .appendIdempotentScoped(
                        org.mockito.ArgumentMatchers.eq("legacy"),
                        org.mockito.ArgumentMatchers.eq("model.completed"),
                        payload.capture(),
                        org.mockito.ArgumentMatchers.eq("legacy-event"),
                        any());
        assertFalse(payload.getValue().containsKey("agent_definition_ref"));
    }

    @Test
    void legacySourceWithoutDefinitionDoesNotFabricateOneDuringRepair() {
        var sources = mock(SessionExportSourceRepository.class);
        var legacy = source("legacy", null, "dpa-log-instance", null, null);
        when(sources.findById("legacy")).thenReturn(Optional.of(legacy));
        when(sources.findAll(any(Pageable.class))).thenReturn(new PageImpl<>(List.of(legacy)));
        var log = log("legacy", modelEnd("legacy-event"));
        var inbox = log("legacy-inbox");
        when(log.inbox()).thenReturn(inbox);
        var store = mock(SessionLogStore.class);
        when(store.open(any(), any())).thenReturn(log);
        var events = mock(SessionEventLog.class);
        var outbox = mock(ManagedEventOutbox.class);
        when(outbox.scopeForRun("legacy", "run")).thenReturn(SessionEventScope.NONE);
        var service =
                new SessionNativeLogService(
                        store, events, sources, new DeletedSessionRegistry(), outbox);

        service.repair();

        var payload = ArgumentCaptor.forClass(Map.class);
        verify(events)
                .appendIdempotentScoped(
                        org.mockito.ArgumentMatchers.eq("legacy"),
                        org.mockito.ArgumentMatchers.eq("model.completed"),
                        payload.capture(),
                        org.mockito.ArgumentMatchers.eq("legacy-event"),
                        any());
        assertFalse(payload.getValue().containsKey("agent_definition_ref"));
    }

    @Test
    void missingOrCyclicParentChainIsExplicitlyUnattributed() {
        var sources = mock(SessionExportSourceRepository.class);
        var stored =
                new HashMap<>(
                        Map.of(
                                "orphan", source("orphan", "missing", "log-orphan", "orphan", "1"),
                                "cycle-a", source("cycle-a", "cycle-b", "log-a", "a", "1"),
                                "cycle-b", source("cycle-b", "cycle-a", "log-b", "b", "1")));
        when(sources.findById(anyString()))
                .thenAnswer(call -> Optional.ofNullable(stored.get(call.getArgument(0))));
        var events = mock(SessionEventLog.class);
        var service =
                new SessionNativeLogService(
                        mock(SessionLogStore.class),
                        events,
                        sources,
                        new DeletedSessionRegistry(),
                        mock(ManagedEventOutbox.class));

        service.sink("orphan").accept(modelEnd("orphan-event"));
        service.sink("cycle-a").accept(modelEnd("cycle-event"));

        var payload = ArgumentCaptor.forClass(Map.class);
        verify(events, org.mockito.Mockito.times(2))
                .appendIdempotentLocal(anyString(), anyString(), payload.capture(), anyString());
        assertEquals("unattributed", payload.getAllValues().get(0).get("root_session_id"));
        assertEquals("unattributed", payload.getAllValues().get(1).get("root_session_id"));
        assertEquals("missing", payload.getAllValues().get(0).get("parent_execution_node_id"));
        assertEquals("cycle-b", payload.getAllValues().get(1).get("parent_execution_node_id"));
    }

    @Test
    void concurrentExecutionsOfSameDeclarationShareDefinitionButKeepExecutionNodes() {
        var sources = mock(SessionExportSourceRepository.class);
        var stored = new HashMap<String, SessionExportSourceEntity>();
        stored.put("root", source("root", null, "log-root", "root-agent", "7"));
        when(sources.findById(anyString()))
                .thenAnswer(call -> Optional.ofNullable(stored.get(call.getArgument(0))));
        when(sources.save(any()))
                .thenAnswer(
                        call -> {
                            SessionExportSourceEntity source = call.getArgument(0);
                            stored.put(source.sessionId, source);
                            return source;
                        });
        var logs =
                Map.of(
                        "root",
                        log(
                                "root",
                                spawned("child-a", "log-child-a", "shared"),
                                spawned("child-b", "log-child-b", "shared")),
                        "child-a",
                        log("child-a"),
                        "child-b",
                        log("child-b"));
        var store = mock(SessionLogStore.class);
        when(store.open(any(), any()))
                .thenAnswer(
                        call ->
                                logs.get(
                                        call.getArgument(
                                                        0,
                                                        io.agentscope.core.session.SessionKey.class)
                                                .sessionId()));
        var events = mock(SessionEventLog.class);
        var service =
                spy(
                        new SessionNativeLogService(
                                store,
                                events,
                                sources,
                                new DeletedSessionRegistry(),
                                mock(ManagedEventOutbox.class)));
        doNothing().when(service).refresh(anyString());

        service.descendants(session("root"));
        service.sink("child-a").accept(modelEnd("child-a-event"));
        service.sink("child-b").accept(modelEnd("child-b-event"));

        assertEquals("root-agent/shared", stored.get("child-a").agentDefinitionRef);
        assertEquals("root-agent/shared", stored.get("child-b").agentDefinitionRef);
        assertEquals("7", stored.get("child-a").agentDefinitionVersion);
        assertEquals("7", stored.get("child-b").agentDefinitionVersion);
        var payloads = ArgumentCaptor.forClass(Map.class);
        verify(events, org.mockito.Mockito.times(2))
                .appendIdempotentLocal(anyString(), anyString(), payloads.capture(), anyString());
        assertEquals("child-a", payloads.getAllValues().get(0).get("execution_node_id"));
        assertEquals("child-b", payloads.getAllValues().get(1).get("execution_node_id"));
        for (var payload : payloads.getAllValues()) {
            assertEquals("root", payload.get("root_session_id"));
            assertEquals("root", payload.get("parent_execution_node_id"));
            assertEquals("root-agent/shared", payload.get("agent_definition_ref"));
            assertEquals("7", payload.get("agent_definition_version"));
        }
    }

    @Test
    void sameNamedGrandchildrenUnderDifferentParentsHaveDistinctDefinitionPaths() {
        var sources = mock(SessionExportSourceRepository.class);
        var stored = new HashMap<String, SessionExportSourceEntity>();
        stored.put("root", source("root", null, "log-root", "root-agent", "7"));
        when(sources.findById(anyString()))
                .thenAnswer(call -> Optional.ofNullable(stored.get(call.getArgument(0))));
        when(sources.save(any()))
                .thenAnswer(
                        call -> {
                            SessionExportSourceEntity source = call.getArgument(0);
                            stored.put(source.sessionId, source);
                            return source;
                        });
        var logs =
                Map.of(
                        "root",
                        log(
                                "root",
                                spawned("left", "log-left", "left-definition"),
                                spawned("right", "log-right", "right-definition")),
                        "left",
                        log("left", spawned("left-grand", "log-left-grand", "shared")),
                        "right",
                        log("right", spawned("right-grand", "log-right-grand", "shared")),
                        "left-grand",
                        log("left-grand"),
                        "right-grand",
                        log("right-grand"));
        var store = mock(SessionLogStore.class);
        when(store.open(any(), any()))
                .thenAnswer(
                        call ->
                                logs.get(
                                        call.getArgument(
                                                        0,
                                                        io.agentscope.core.session.SessionKey.class)
                                                .sessionId()));
        var service =
                spy(
                        new SessionNativeLogService(
                                store,
                                mock(SessionEventLog.class),
                                sources,
                                new DeletedSessionRegistry(),
                                mock(ManagedEventOutbox.class)));
        doNothing().when(service).refresh(anyString());

        service.descendants(session("root"));

        assertEquals(
                "root-agent/left-definition/shared", stored.get("left-grand").agentDefinitionRef);
        assertEquals(
                "root-agent/right-definition/shared", stored.get("right-grand").agentDefinitionRef);
        assertEquals("left", stored.get("left-grand").parentSessionId);
        assertEquals("right", stored.get("right-grand").parentSessionId);
        assertEquals("7", stored.get("left-grand").agentDefinitionVersion);
        assertEquals("7", stored.get("right-grand").agentDefinitionVersion);
    }

    @Test
    void rootDefinitionIsEscapedForNewAndExistingRegistrations() {
        for (boolean existingRoot : List.of(false, true)) {
            var sources = mock(SessionExportSourceRepository.class);
            var existing = source("root", null, "log-root", null, null);
            when(sources.existsById("root")).thenReturn(existingRoot);
            when(sources.findById("root"))
                    .thenReturn(existingRoot ? Optional.of(existing) : Optional.empty());
            var service =
                    new SessionNativeLogService(
                            mock(SessionLogStore.class),
                            mock(SessionEventLog.class),
                            sources,
                            new DeletedSessionRegistry(),
                            mock(ManagedEventOutbox.class));

            service.register(session("root", "root~/agent"));

            if (existingRoot) {
                assertEquals("root~0~1agent", existing.agentDefinitionRef);
            } else {
                var saved = ArgumentCaptor.forClass(SessionExportSourceEntity.class);
                verify(sources).save(saved.capture());
                assertEquals("root~0~1agent", saved.getValue().agentDefinitionRef);
            }
        }
    }

    @Test
    void escapedRootDefinitionsCannotCollideWithNestedDefinitions() {
        var sources = mock(SessionExportSourceRepository.class);
        var stored = new HashMap<String, SessionExportSourceEntity>();
        stored.put("root-slash", source("root-slash", null, "log-root-slash", "a/b", "7"));
        stored.put("root-plain", source("root-plain", null, "log-root-plain", "a", "7"));
        when(sources.findById(anyString()))
                .thenAnswer(call -> Optional.ofNullable(stored.get(call.getArgument(0))));
        when(sources.save(any()))
                .thenAnswer(
                        call -> {
                            SessionExportSourceEntity source = call.getArgument(0);
                            stored.put(source.sessionId, source);
                            return source;
                        });
        var logs =
                Map.of(
                        "root-slash",
                        log("root-slash", spawned("child-slash", "log-child-slash", "c")),
                        "child-slash",
                        log("child-slash"),
                        "root-plain",
                        log("root-plain", spawned("child-plain", "log-child-plain", "b")),
                        "child-plain",
                        log("child-plain", spawned("grand-plain", "log-grand-plain", "c")),
                        "grand-plain",
                        log("grand-plain"));
        var store = mock(SessionLogStore.class);
        when(store.open(any(), any()))
                .thenAnswer(
                        call ->
                                logs.get(
                                        call.getArgument(
                                                        0,
                                                        io.agentscope.core.session.SessionKey.class)
                                                .sessionId()));
        var service =
                spy(
                        new SessionNativeLogService(
                                store,
                                mock(SessionEventLog.class),
                                sources,
                                new DeletedSessionRegistry(),
                                mock(ManagedEventOutbox.class)));
        doNothing().when(service).refresh(anyString());

        service.descendants(session("root-slash", "a/b"));
        service.descendants(session("root-plain", "a"));

        assertEquals("a~1b/c", stored.get("child-slash").agentDefinitionRef);
        assertEquals("a/b/c", stored.get("grand-plain").agentDefinitionRef);
    }

    private static SessionExportSourceEntity source(
            String session, String parent, String logAgent, String definition, String version) {
        var source = new SessionExportSourceEntity();
        source.sessionId = session;
        source.userId = "owner";
        source.agentId = logAgent;
        source.parentSessionId = parent;
        source.agentDefinitionRef = definition;
        source.agentDefinitionVersion = version;
        return source;
    }

    private static SessionLog log(String session, SessionEvent... events) {
        var log = mock(SessionLog.class);
        when(log.head()).thenReturn(new SessionLog.Head(events.length, 0, null, 0, null));
        when(log.scan(0, events.length)).thenReturn(List.of(events));
        return log;
    }

    private static SessionEvent spawned(
            String childSession, String childLogAgent, String childAgent) {
        return event(
                "spawn-" + childSession,
                "subagent/spawned",
                Map.of(
                        "childSessionId", childSession,
                        "childLogAgentId", childLogAgent,
                        "childAgentId", childAgent));
    }

    private static SessionEvent modelEnd(String id) {
        return event(
                id,
                "model/end",
                Map.of("modelCallId", "call-" + id, "model", "offline", "status", "completed"));
    }

    private static SessionEvent event(String id, String type, Map<String, Object> data) {
        return new SessionEvent(
                1,
                id,
                1,
                1_000L,
                type,
                "run",
                "turn",
                false,
                JsonUtils.getJsonCodec().toJson(data));
    }

    private static ManagedSessionDto session(String id) {
        return session(id, "root-agent");
    }

    private static ManagedSessionDto session(String id, String agentId) {
        return new ManagedSessionDto(
                id, "owner", agentId, "owner", 7, "latest", null, null, null, null, null, null,
                "idle", null, 0, 0, null);
    }

    // ---- duplicate final assistant output regression tests ----

    private static final String DUP_MESSAGE_ID = "dup-msg";

    private static SessionEvent dupEvent(
            String type, String eventId, long seq, String text, String status) {
        var message = new LinkedHashMap<String, Object>();
        message.put("id", DUP_MESSAGE_ID);
        message.put("role", "assistant");
        message.put("content", List.of(Map.of("type", "text", "text", text)));
        var data = new LinkedHashMap<String, Object>();
        data.put("message", message);
        if (status != null) data.put("status", status);
        return new SessionEvent(
                1,
                eventId,
                seq,
                123L,
                type,
                "run",
                "turn",
                true,
                io.agentscope.core.util.JsonUtils.getJsonCodec().toJson(data));
    }

    private static SessionNativeLogService dupService(SessionEventLog events) {
        var sources = mock(SessionExportSourceRepository.class);
        when(sources.findById(anyString())).thenReturn(Optional.empty());
        var outbox = mock(ManagedEventOutbox.class);
        when(outbox.scopeForRun(anyString(), anyString())).thenReturn(SessionEventScope.NONE);
        return new SessionNativeLogService(
                mock(SessionLogStore.class), events, sources, new DeletedSessionRegistry(), outbox);
    }

    private static SessionEventLog memoryEvents(List<SessionEventDto> stored) {
        var events = mock(SessionEventLog.class);
        when(events.list(anyString(), any()))
                .thenAnswer(
                        call -> {
                            java.util.Collection<String> types = call.getArgument(1);
                            return stored.stream()
                                    .filter(
                                            e ->
                                                    types == null
                                                            || types.isEmpty()
                                                            || types.contains(e.type()))
                                    .toList();
                        });
        doAnswer(
                        call -> {
                            String session = call.getArgument(0);
                            String type = call.getArgument(1);
                            Map<String, Object> payload = call.getArgument(2);
                            String eventId = call.getArgument(3);
                            stored.add(
                                    new SessionEventDto(
                                            eventId,
                                            session,
                                            stored.size() + 1L,
                                            type,
                                            payload,
                                            null,
                                            123L));
                            return null;
                        })
                .when(events)
                .appendIdempotentScoped(anyString(), anyString(), any(), anyString(), any());
        return events;
    }

    @Test
    void identicalFinalAssistantRevisionIsDeduplicated() {
        var stored = new ArrayList<SessionEventDto>();
        var sink = dupService(memoryEvents(stored)).sink("s");
        sink.accept(dupEvent("message/assistant", "e1", 1, "answer", null));
        sink.accept(dupEvent("turn/output", "e2", 2, "answer", "completed"));
        assertEquals(1, stored.size());
        assertEquals("item.completed", stored.get(0).type());
    }

    @Test
    void differentTextRevisionKeepsBoth() {
        var stored = new ArrayList<SessionEventDto>();
        var sink = dupService(memoryEvents(stored)).sink("s");
        sink.accept(dupEvent("message/assistant", "e1", 1, "first", null));
        sink.accept(dupEvent("turn/output", "e2", 2, "final", "completed"));
        assertEquals(2, stored.size());
    }

    @Test
    void emptyFinalOutputIsKept() {
        var stored = new ArrayList<SessionEventDto>();
        var sink = dupService(memoryEvents(stored)).sink("s");
        sink.accept(dupEvent("message/assistant", "e1", 1, "", null));
        sink.accept(dupEvent("turn/output", "e2", 2, "", "completed"));
        assertEquals(2, stored.size());
    }

    @Test
    void sameTextButIncompleteStatusIsKept() {
        var stored = new ArrayList<SessionEventDto>();
        var sink = dupService(memoryEvents(stored)).sink("s");
        sink.accept(dupEvent("message/assistant", "e1", 1, "answer", null));
        sink.accept(dupEvent("turn/output", "e2", 2, "answer", "incomplete"));
        assertEquals(2, stored.size());
    }

    @Test
    void dedupSurvivesSinkRecreationBetweenEvents() {
        var stored = new ArrayList<SessionEventDto>();
        var service = dupService(memoryEvents(stored));
        service.sink("s").accept(dupEvent("message/assistant", "e1", 1, "answer", null));
        service.sink("s").accept(dupEvent("turn/output", "e2", 2, "answer", "completed"));
        assertEquals(1, stored.size());
    }

    @Test
    void isolatedFinalOutputIsKept() {
        var stored = new ArrayList<SessionEventDto>();
        dupService(memoryEvents(stored))
                .sink("s")
                .accept(dupEvent("turn/output", "e1", 1, "answer", "completed"));
        assertEquals(1, stored.size());
    }
}
