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

import io.agentscope.core.session.AtomicSessionStorage;
import io.agentscope.core.session.SessionLogException;
import io.agentscope.harness.agent.filesystem.remote.store.BaseStore;
import io.agentscope.harness.agent.filesystem.remote.store.StoreItem;
import java.util.ArrayList;
import java.util.Base64;
import java.util.Collection;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.TreeSet;

/** Reuses the workspace's distributed store and resolved namespace, with a private runtime partition. */
public final class StoreSessionStorage implements AtomicSessionStorage {
    private final BaseStore store;
    private final List<String> namespace;

    public StoreSessionStorage(BaseStore store, List<String> namespace) {
        if (!store.supportsAtomicSessionStorage())
            throw new UnsupportedOperationException(
                    "Workspace store does not declare atomic session storage: "
                            + store.getClass().getName());
        this.store = store;
        var scoped = new ArrayList<>(namespace);
        scoped.add("__agentscope_session_log_v1__");
        this.namespace = List.copyOf(scoped);
    }

    @Override
    public List<String> listPaths(String prefix) {
        var paths = new TreeSet<String>();
        final int pageSize = 256;
        String after = null;
        while (true) {
            List<String> page;
            try {
                page = store.listKeys(namespace, prefix, after, pageSize);
            } catch (UnsupportedOperationException fallback) {
                return listPathsBySearch(prefix, paths, pageSize);
            }
            if (page.isEmpty()) break;
            for (var key : page) if (key.startsWith(prefix)) paths.add(key);
            if (page.size() < pageSize) break;
            after = page.get(page.size() - 1);
        }
        return List.copyOf(paths);
    }

    /** Legacy fallback for stores without a key-only scan: full scan plus in-memory prefix filter. */
    private List<String> listPathsBySearch(String prefix, TreeSet<String> paths, int pageSize) {
        for (int offset = 0; ; offset += pageSize) {
            var page = store.search(namespace, pageSize, offset);
            for (var item : page) if (item.key().startsWith(prefix)) paths.add(item.key());
            if (page.size() < pageSize) return List.copyOf(paths);
        }
    }

    @Override
    public Value read(String path) {
        return toValue(store.get(namespace, path));
    }

    @Override
    public Map<String, Value> readAll(Collection<String> paths) {
        var items = store.getAll(namespace, paths);
        var result = new HashMap<String, Value>(items.size());
        for (var entry : items.entrySet()) {
            var value = toValue(entry.getValue());
            if (value != null) result.put(entry.getKey(), value);
        }
        return result;
    }

    private static Value toValue(StoreItem item) {
        if (item == null) return null;
        if (item.version() < 1)
            throw new SessionLogException("Workspace store returned an unversioned journal object");
        Object value = item.value().get("bytes");
        if (!(value instanceof String encoded))
            throw new SessionLogException("Invalid journal object");
        return new Value(item.version(), Base64.getDecoder().decode(encoded));
    }

    @Override
    public boolean compareAndSet(String path, long expected, byte[] bytes) {
        return store.putIfVersion(
                namespace,
                path,
                Map.of("bytes", Base64.getEncoder().encodeToString(bytes)),
                expected);
    }
}
