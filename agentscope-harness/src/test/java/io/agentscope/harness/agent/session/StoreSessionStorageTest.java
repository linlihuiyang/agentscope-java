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
package io.agentscope.harness.agent.session;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.agentscope.harness.agent.filesystem.remote.store.BaseStore;
import io.agentscope.harness.agent.filesystem.remote.store.StoreItem;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Base64;
import java.util.Collection;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.NavigableMap;
import java.util.TreeMap;
import org.junit.jupiter.api.DisplayName;
import org.junit.jupiter.api.Test;

/** Regression tests for {@link StoreSessionStorage#listPaths(String)}. */
@DisplayName("StoreSessionStorage.listPaths")
class StoreSessionStorageTest {

    private static final String COMMITS = "agents/s1/commits/";

    @Test
    @DisplayName("keyset pages are strictly after the previous last key and never repeat a key")
    void keysetPaginationReturnsEveryKeyOnce() {
        var store = new FakeStore();
        for (int i = 0; i < 600; i++) {
            addKey(store, String.format("%s%03d.json", COMMITS, i));
        }

        var paths = new StoreSessionStorage(store, List.of("tenant")).listPaths(COMMITS);

        assertEquals(600, paths.size());
        assertEquals(COMMITS + "000.json", paths.get(0));
        assertEquals(COMMITS + "599.json", paths.get(599));
        assertEquals(
                java.util.Arrays.asList(null, COMMITS + "255.json", COMMITS + "511.json"),
                store.cursors);
        assertEquals(0, store.searchCalls);
    }

    @Test
    @DisplayName("stores without key-only listing fall back to the legacy full scan")
    void fallsBackToSearchWhenUnsupported() {
        var store = new FakeStore();
        store.supportsKeys = false;
        for (int i = 0; i < 300; i++) {
            addKey(store, String.format("%s%03d.json", COMMITS, i));
        }

        var paths = new StoreSessionStorage(store, List.of("tenant")).listPaths(COMMITS);

        assertEquals(300, paths.size());
        assertTrue(store.searchCalls > 0);
    }

    @Test
    @DisplayName("agents/ discovery is ordered, deduplicated and spans multiple sessions")
    void agentsPrefixDiscoveryIsSortedAndDeduplicated() {
        var store = new FakeStore();
        addKey(store, "agents/s2/session.json");
        addKey(store, "agents/s1/session.json");
        addKey(store, "agents/s1/inbox/session.json");
        addKey(store, "agents/s1/commits/000.json");
        addKey(store, "agents/s1/commits/000.json"); // duplicate put

        var paths = new StoreSessionStorage(store, List.of("tenant")).listPaths("agents/");

        assertEquals(
                List.of(
                        "agents/s1/commits/000.json",
                        "agents/s1/inbox/session.json",
                        "agents/s1/session.json",
                        "agents/s2/session.json"),
                paths);
    }

    @Test
    @DisplayName("readAll delegates to BaseStore.getAll so a journal replay is one batch")
    void readAllUsesBatchGet() {
        var store = new FakeStore();
        addBytes(store, COMMITS + "001.json");
        addBytes(store, COMMITS + "002.json");
        var paths = List.of(COMMITS + "001.json", COMMITS + "002.json", COMMITS + "999.json");

        var values = new StoreSessionStorage(store, List.of("tenant")).readAll(paths);

        assertEquals(2, values.size());
        assertEquals(1, store.batchCalls);
        assertEquals(1L, values.get(COMMITS + "001.json").version());
    }

    private static void addBytes(FakeStore store, String key) {
        store.items.put(
                key,
                new StoreItem(
                        key,
                        Map.of(
                                "bytes",
                                Base64.getEncoder()
                                        .encodeToString("x".getBytes(StandardCharsets.UTF_8))),
                        1));
    }

    private static void addKey(FakeStore store, String key) {
        store.items.put(key, new StoreItem(key, Map.of(), 1));
    }

    /** Minimal BaseStore that records cursors and implements the listKeys contract in memory. */
    private static final class FakeStore implements BaseStore {
        int batchCalls;
        final NavigableMap<String, StoreItem> items = new TreeMap<>();
        final List<String> cursors = new ArrayList<>();
        boolean supportsKeys = true;
        int searchCalls;

        @Override
        public boolean supportsAtomicSessionStorage() {
            return true;
        }

        @Override
        public StoreItem get(List<String> namespace, String key) {
            return items.get(key);
        }

        @Override
        public Map<String, StoreItem> getAll(List<String> namespace, Collection<String> keys) {
            batchCalls++;
            var result = new HashMap<String, StoreItem>();
            for (String key : keys) {
                var item = items.get(key);
                if (item != null) result.put(key, item);
            }
            return result;
        }

        @Override
        public void put(List<String> namespace, String key, Map<String, Object> value) {
            items.put(key, new StoreItem(key, value, 1));
        }

        @Override
        public void delete(List<String> namespace, String key) {
            items.remove(key);
        }

        @Override
        public List<StoreItem> search(List<String> namespace, int limit, int offset) {
            searchCalls++;
            return items.values().stream().skip(offset).limit(limit).toList();
        }

        @Override
        public List<String> listKeys(
                List<String> namespace, String prefix, String after, int limit) {
            if (!supportsKeys) {
                throw new UnsupportedOperationException();
            }
            cursors.add(after);
            var tail =
                    after == null
                            ? items.navigableKeySet().tailSet(prefix, true)
                            : items.navigableKeySet().tailSet(after, false);
            return tail.stream().filter(k -> k.startsWith(prefix)).limit(limit).toList();
        }
    }
}
