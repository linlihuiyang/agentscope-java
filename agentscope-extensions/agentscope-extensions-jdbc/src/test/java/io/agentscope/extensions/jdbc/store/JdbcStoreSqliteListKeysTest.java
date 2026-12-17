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
package io.agentscope.extensions.jdbc.store;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;

import io.agentscope.extensions.jdbc.dialect.AbstractJdbcDialect;
import java.nio.file.Path;
import java.util.List;
import java.util.Map;
import javax.sql.DataSource;
import org.junit.jupiter.api.DisplayName;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;
import org.sqlite.SQLiteDataSource;

/** Exercises the default-collation {@code storeListKeys} path on a second real backend. */
@DisplayName("JdbcStore listKeys (SQLite)")
class JdbcStoreSqliteListKeysTest {

    @TempDir Path tempDir;

    @Test
    @DisplayName("prefix range and strict keyset paging hold without PG's C collation")
    void listKeysOnSqlite() {
        DataSource ds = createDataSource();
        AbstractJdbcDialect dialect = AbstractJdbcDialect.from(ds).build();
        var store = JdbcStore.builder(ds).dialect(dialect).build();
        List<String> ns = List.of("ns");
        for (int i = 0; i < 300; i++) {
            store.put(ns, String.format("grp/%03d", i), Map.of("v", i));
        }
        // Same key under a child namespace must be excluded by the exact-namespace predicate.
        store.put(List.of("ns", "child"), "grp/999", Map.of("v", 1));

        var first = store.listKeys(ns, "grp/", null, 256);
        assertEquals(256, first.size());
        var second = store.listKeys(ns, "grp/", first.get(255), 256);
        assertEquals(44, second.size());
        assertEquals("grp/256", second.get(0));
        assertFalse(store.listKeys(ns, "grp/", null, 1000).contains("grp/999"));
    }

    private DataSource createDataSource() {
        SQLiteDataSource ds = new SQLiteDataSource();
        ds.setUrl("jdbc:sqlite:" + tempDir.resolve("list_keys.db").toAbsolutePath());
        return ds;
    }
}
