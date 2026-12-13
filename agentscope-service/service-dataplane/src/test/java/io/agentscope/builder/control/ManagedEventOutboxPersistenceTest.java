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
import static org.assertj.core.api.Assertions.assertThatThrownBy;
import static org.mockito.ArgumentMatchers.any;
import static org.mockito.ArgumentMatchers.anyString;
import static org.mockito.Mockito.doNothing;
import static org.mockito.Mockito.doThrow;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.spy;
import static org.mockito.Mockito.times;
import static org.mockito.Mockito.verify;

import com.fasterxml.jackson.databind.ObjectMapper;
import io.agentscope.builder.control.ManagedEventOutbox.DeliveryStatus;
import io.agentscope.builder.web.managed.SessionEventDto;
import io.agentscope.builder.web.managed.service.DeletedSessionRegistry;
import io.agentscope.builder.web.managed.service.ManagedJsonHelper;
import io.agentscope.builder.web.managed.service.SessionEventLog;
import io.agentscope.builder.web.managed.service.SessionEventNotifier;
import io.agentscope.builder.web.managed.service.SessionEventScope;
import io.agentscope.builder.web.persistence.jpa.SessionEventAppendOperationsImpl;
import io.agentscope.builder.web.persistence.jpa.SessionEventEntity;
import io.agentscope.builder.web.persistence.jpa.SessionEventEntityRepository;
import io.agentscope.builder.web.persistence.jpa.SessionEventFenceEntity;
import io.agentscope.builder.web.persistence.jpa.SessionEventFenceRepository;
import io.agentscope.builder.web.persistence.jpa.SessionEventIdentityEntity;
import io.agentscope.builder.web.persistence.jpa.SessionEventOutboxEntity;
import io.agentscope.builder.web.persistence.jpa.SessionEventOutboxOperationsImpl;
import io.agentscope.builder.web.persistence.jpa.SessionEventOutboxRepository;
import io.agentscope.builder.web.persistence.jpa.SessionEventSequenceEntity;
import io.agentscope.builder.web.persistence.jpa.SessionExecutionScopeEntity;
import io.agentscope.builder.web.persistence.jpa.SessionExecutionScopeRepository;
import java.util.List;
import java.util.Map;
import org.hibernate.SessionFactory;
import org.hibernate.cfg.Configuration;
import org.junit.jupiter.api.Test;
import org.mockito.ArgumentCaptor;
import org.springframework.data.domain.PageRequest;
import org.springframework.data.jpa.repository.support.JpaRepositoryFactory;
import org.springframework.data.repository.core.support.RepositoryComposition.RepositoryFragments;
import org.springframework.orm.jpa.JpaTransactionManager;
import org.springframework.orm.jpa.SharedEntityManagerCreator;
import org.springframework.orm.jpa.vendor.HibernateJpaDialect;
import org.springframework.transaction.support.TransactionTemplate;

class ManagedEventOutboxPersistenceTest {
    @Test
    @SuppressWarnings("unchecked")
    void personalChatCommitsWithTheSourceLogAndDeliversInOrderAfterRestart() {
        try (var fixture = new Fixture("chat-outbox", true)) {
            var events = fixture.events;
            var sources = fixture.sources;
            var scopes = fixture.scopes;
            var fences = fixture.fences;
            var tx = fixture.tx;
            var mapper = fixture.mapper;
            var client = fixture.client;
            var outbox = fixture.outbox(true);
            var log = fixture.log(outbox);
            outbox.beginAdmission("chat", "chat-admission", SessionEventScope.NONE);
            outbox.bindRun("chat-admission", "chat-run", 0);
            assertThatThrownBy(
                            () ->
                                    tx.executeWithoutResult(
                                            status -> {
                                                log.append(
                                                        "chat",
                                                        "message.created",
                                                        Map.of("text", "rolled back"),
                                                        "rolled-back");
                                                throw new IllegalStateException(
                                                        "source transaction failed");
                                            }))
                    .isInstanceOf(IllegalStateException.class);
            assertThat(sources.findAll()).isEmpty();
            assertThat(events.findAll()).isEmpty();
            var user =
                    log.appendIdempotentScoped(
                            "chat",
                            "item.completed",
                            message("user", "hello"),
                            "user-event",
                            SessionEventScope.NONE);
            var assistant =
                    log.appendIdempotentScoped(
                            "chat",
                            "item.completed",
                            message("assistant", "reply"),
                            "assistant-event",
                            outbox.scopeForRun("chat", "chat-run").forNativeFact());
            log.appendIdempotentScoped(
                    "chat",
                    "item.completed",
                    assistant.payload(),
                    assistant.id(),
                    SessionEventScope.NONE.forNativeFact());
            assertThat(sources.count()).isEqualTo(2);
            assertThat(events.count()).isEqualTo(2);
            assertThat(fences.count()).isZero();
            assertThat(events.findDeliverable(System.currentTimeMillis(), PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactly(user.id());
            doThrow(new IllegalStateException("CP unavailable"))
                    .doNothing()
                    .when(client)
                    .sendSessionEventReport(anyString(), any());
            assertThat(outbox.deliver(user.id())).isFalse();
            assertThat(events.findDeliverable(System.currentTimeMillis(), PageRequest.of(0, 8)))
                    .isEmpty();
            tx.executeWithoutResult(
                    status -> {
                        var row = events.lockById(user.id()).orElseThrow();
                        row.nextAttemptAt = 0;
                        events.saveAndFlush(row);
                    });
            var restarted = fixture.outbox(true);
            assertThat(restarted.deliver(user.id())).isTrue();
            assertThat(events.findDeliverable(System.currentTimeMillis(), PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactly(assistant.id());
            assertThat(restarted.deliver(assistant.id())).isTrue();
            assertThat(events.findDeliverable(System.currentTimeMillis(), PageRequest.of(0, 8)))
                    .isEmpty();
            ArgumentCaptor<Map<String, Object>> reports = ArgumentCaptor.forClass(Map.class);
            verify(client, times(3)).sendSessionEventReport(anyString(), reports.capture());
            assertThat(reports.getAllValues())
                    .extracting(report -> report.get("type"))
                    .containsExactly("user.message", "user.message", "agent.message");
            assertThat(reports.getAllValues())
                    .extracting(report -> (String) ((Map<?, ?>) report.get("payload")).get("text"))
                    .containsExactly("hello", "hello", "reply");
        }
    }

    private static Map<String, Object> message(String role, String text) {
        return Map.of(
                "item",
                Map.of(
                        "id",
                        role + "-item",
                        "role",
                        role,
                        "content",
                        List.of(Map.of("type", "text", "text", text))));
    }

    @Test
    void rollbackLeavesNoDeliveryAndTheQueryOnlyClaimsTheEarliestPendingSessionEvent() {
        try (var fixture = new Fixture("mirror-outbox", false)) {
            var events = fixture.events;
            var scopes = fixture.scopes;
            var fences = fixture.fences;
            var tx = fixture.tx;
            tx.executeWithoutResult(
                    status -> {
                        var fence = new SessionEventFenceEntity();
                        fence.attemptId = "attempt";
                        fence.sessionId = "session";
                        fence.sealed = true;
                        fences.saveAndFlush(fence);
                    });
            Boolean sealed = tx.execute(status -> fences.lockById("attempt").orElseThrow().sealed);
            assertThat(sealed).isTrue();
            assertThatThrownBy(
                            () ->
                                    tx.executeWithoutResult(
                                            status -> {
                                                events.saveAndFlush(row("rolled-back", 1));
                                                throw new IllegalStateException(
                                                        "source transaction failed");
                                            }))
                    .isInstanceOf(IllegalStateException.class);
            assertThat(events.findAll()).isEmpty();
            tx.executeWithoutResult(
                    status -> {
                        events.saveAndFlush(row("first", 2));
                        events.saveAndFlush(row("second", 3));
                    });
            assertThat(events.findDeliverable(10, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactly("first");
            tx.executeWithoutResult(
                    status -> {
                        var first = events.lockById("first").orElseThrow();
                        first.deliveredAt = 9;
                        events.save(first);
                    });
            assertThat(events.findDeliverable(10, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactly("second");
            assertThat(scopes.findByRunId("never-started")).isEmpty();
        }
    }

    @Test
    void disabledDeltaMirrorKeepsJavaEventsAndStillDeliversAcrossASequenceGap() {
        try (var fixture = new Fixture("delta-filter-outbox", true)) {
            var events = fixture.events;
            var sources = fixture.sources;
            var client = fixture.client;
            var filtered = fixture.outbox(false);
            var log = fixture.log(filtered);
            filtered.beginAdmission("session", "admission", SessionEventScope.NONE);
            filtered.bindRun("admission", "run", 0);
            var nativeFact = filtered.scopeForRun("session", "run").forNativeFact();
            log.appendIdempotentScoped("session", "item.started", Map.of(), "101", nativeFact);
            log.appendIdempotentScoped("session", "item.delta", Map.of(), "102", nativeFact);
            log.appendIdempotentScoped("session", "item.delta", Map.of(), "103", nativeFact);
            log.appendIdempotentScoped(
                    "session", "item.completed", message("assistant", "done"), "104", nativeFact);
            // The Java public event table is untouched; only the control-plane mirror shrinks.
            assertThat(sources.count()).isEqualTo(4);
            assertThat(events.findAll())
                    .extracting(event -> event.eventId)
                    .containsExactlyInAnyOrder("101", "104");
            doNothing().when(client).sendSessionEventReport(anyString(), any());
            assertThat(events.findPending("session", PageRequest.of(0, 1)))
                    .extracting(event -> event.eventId)
                    .containsExactly("101");
            assertThat(filtered.deliver("101")).isTrue();
            assertThat(events.findDeliverable(System.currentTimeMillis(), PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactly("104");
            assertThat(filtered.deliver("104")).isTrue();
            // The mirrored watermark only covers mirrored events, and the filtered tail
            // delta does not leave anything behind for the terminal barrier.
            assertThat(filtered.status("session", "")).isEqualTo(new DeliveryStatus(0, 4, 4));
        }
    }

    @Test
    void existingDeltaRowsSurviveSwitchingOffAndAreStillDelivered() {
        try (var fixture = new Fixture("outbox-toggle", false)) {
            var events = fixture.events;
            var tx = fixture.tx;
            var client = fixture.client;
            var enabled = fixture.outbox(true);
            enabled.beginAdmission("session", "admission", SessionEventScope.NONE);
            enabled.bindRun("admission", "run", 0);
            var delta =
                    new SessionEventDto("old-delta", "session", 2, "item.delta", Map.of(), null, 7);
            tx.executeWithoutResult(
                    status ->
                            enabled.enqueue(
                                    delta, enabled.scopeForRun("session", "run").forNativeFact()));
            var disabled = fixture.outbox(false);
            tx.executeWithoutResult(
                    status ->
                            disabled.enqueue(
                                    new SessionEventDto(
                                            "new-delta",
                                            "session",
                                            3,
                                            "item.delta",
                                            Map.of(),
                                            null,
                                            7),
                                    SessionEventScope.NONE.forNativeFact()));
            assertThat(events.findAll())
                    .extracting(event -> event.eventId)
                    .containsExactly("old-delta");
            assertThat(events.findById("old-delta").orElseThrow().deliveredAt).isZero();
            doNothing().when(client).sendSessionEventReport(anyString(), any());
            assertThat(disabled.deliver("old-delta")).isTrue();
        }
    }

    @Test
    void deliverableQueryUsesEachSessionsEarliestPendingAndBlocksOnBackoffOrLease() {
        try (var fixture = new Fixture("outbox-query", false)) {
            var events = fixture.events;
            var tx = fixture.tx;
            tx.executeWithoutResult(
                    status -> {
                        // A large delivered history must not be scanned for candidates.
                        for (int seq = 10; seq < 50; seq++) {
                            var delivered = row("a-delivered-" + seq, "session-a", seq);
                            delivered.deliveredAt = 9;
                            events.saveAndFlush(delivered);
                        }
                        var aBackoff = row("a-2", "session-a", 2);
                        aBackoff.nextAttemptAt = 25;
                        events.saveAndFlush(aBackoff);
                        events.saveAndFlush(row("a-3", "session-a", 3));
                        events.saveAndFlush(row("a-4", "session-a", 4));
                        var bDelivered = row("b-1", "session-b", 1);
                        bDelivered.deliveredAt = 9;
                        events.saveAndFlush(bDelivered);
                        events.saveAndFlush(row("b-2", "session-b", 2));
                        // Sequence gap in session-c (102/103 never mirrored).
                        events.saveAndFlush(row("c-101", "session-c", 101));
                        events.saveAndFlush(row("c-104", "session-c", 104));
                    });
            assertThat(events.findDeliverable(20, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactlyInAnyOrder("b-2", "c-101");
            // The head query ignores backoff/lease and only looks at pending rows.
            assertThat(events.findPending("session-a", PageRequest.of(0, 1)))
                    .extracting(event -> event.eventId)
                    .containsExactly("a-2");
            assertThat(events.findPending("session-b", PageRequest.of(0, 1)))
                    .extracting(event -> event.eventId)
                    .containsExactly("b-2");
            tx.executeWithoutResult(
                    status -> {
                        var backoff = events.lockById("a-2").orElseThrow();
                        backoff.nextAttemptAt = 0;
                        events.saveAndFlush(backoff);
                    });
            assertThat(events.findDeliverable(20, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactlyInAnyOrder("a-2", "b-2", "c-101");
            tx.executeWithoutResult(
                    status -> {
                        var leased = events.lockById("a-2").orElseThrow();
                        leased.leaseUntil = 30;
                        events.saveAndFlush(leased);
                    });
            assertThat(events.findDeliverable(20, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactlyInAnyOrder("b-2", "c-101");
            // Once the lease expires the same earliest event becomes deliverable again.
            assertThat(events.findDeliverable(40, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactlyInAnyOrder("a-2", "b-2", "c-101");
            tx.executeWithoutResult(
                    status -> {
                        var first = events.lockById("c-101").orElseThrow();
                        first.deliveredAt = 9;
                        events.saveAndFlush(first);
                    });
            assertThat(events.findDeliverable(40, PageRequest.of(0, 8)))
                    .extracting(event -> event.eventId)
                    .containsExactlyInAnyOrder("a-2", "b-2", "c-104");
            assertThat(events.findPending("session-c", PageRequest.of(0, 1)))
                    .extracting(event -> event.eventId)
                    .containsExactly("c-104");
        }
    }

    /** Shared in-memory schema plus the collaborators every outbox test needs. */
    private static final class Fixture implements AutoCloseable {
        private final SessionFactory factory;
        final SessionEventOutboxRepository events;
        final SessionEventEntityRepository sources;
        final SessionExecutionScopeRepository scopes;
        final SessionEventFenceRepository fences;
        final TransactionTemplate tx;
        final ObjectMapper mapper = new ObjectMapper();
        final ControlPlaneClient client;

        Fixture(String database, boolean withSourceLog) {
            var configuration =
                    new Configuration()
                            .addAnnotatedClass(SessionEventOutboxEntity.class)
                            .addAnnotatedClass(SessionEventFenceEntity.class)
                            .addAnnotatedClass(SessionExecutionScopeEntity.class)
                            .setProperty(
                                    "hibernate.connection.url",
                                    "jdbc:h2:mem:" + database + ";DB_CLOSE_DELAY=-1")
                            .setProperty("hibernate.hbm2ddl.auto", "create-drop")
                            .setProperty("hibernate.show_sql", "false");
            if (withSourceLog) {
                configuration
                        .addAnnotatedClass(SessionEventEntity.class)
                        .addAnnotatedClass(SessionEventSequenceEntity.class)
                        .addAnnotatedClass(SessionEventIdentityEntity.class)
                        .setProperty(
                                "hibernate.connection.handling_mode",
                                "DELAYED_ACQUISITION_AND_HOLD");
            }
            factory = configuration.buildSessionFactory();
            var repositories =
                    new JpaRepositoryFactory(
                            SharedEntityManagerCreator.createSharedEntityManager(factory));
            events =
                    repositories.getRepository(
                            SessionEventOutboxRepository.class,
                            RepositoryFragments.just(
                                    new SessionEventOutboxOperationsImpl(
                                            SharedEntityManagerCreator.createSharedEntityManager(
                                                    factory))));
            sources =
                    withSourceLog
                            ? repositories.getRepository(
                                    SessionEventEntityRepository.class,
                                    RepositoryFragments.just(
                                            new SessionEventAppendOperationsImpl(
                                                    SharedEntityManagerCreator
                                                            .createSharedEntityManager(factory))))
                            : null;
            scopes = repositories.getRepository(SessionExecutionScopeRepository.class);
            fences = repositories.getRepository(SessionEventFenceRepository.class);
            var txManager = new JpaTransactionManager(factory);
            txManager.setJpaDialect(new HibernateJpaDialect());
            tx = new TransactionTemplate(txManager);
            client = spy(new ControlPlaneClient("http://unused.invalid", "test", mapper));
        }

        ManagedEventOutbox outbox(boolean mirrorItemDeltaEnabled) {
            return new ManagedEventOutbox(
                    events, scopes, fences, tx, mapper, client, mirrorItemDeltaEnabled);
        }

        SessionEventLog log(ManagedEventOutbox outbox) {
            return new SessionEventLog(
                    sources,
                    new ManagedJsonHelper(mapper),
                    tx,
                    new DeletedSessionRegistry(),
                    mock(SessionEventNotifier.class),
                    List.of(new ControlPlaneSessionEventMirror(outbox)),
                    1000);
        }

        @Override
        public void close() {
            factory.close();
        }
    }

    private static SessionEventOutboxEntity row(String id, long sequence) {
        return row(id, "session", sequence);
    }

    private static SessionEventOutboxEntity row(String id, String session, long sequence) {
        var row = new SessionEventOutboxEntity();
        row.eventId = id;
        row.sessionId = session;
        row.attemptId = "attempt";
        row.eventSeq = sequence;
        row.reportJson = "{}";
        row.createdAt = sequence;
        return row;
    }
}
