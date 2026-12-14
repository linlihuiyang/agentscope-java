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
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.sql.DriverManager;
import java.util.HashMap;
import java.util.Map;
import java.util.UUID;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;

class AgentApiPostgresSchemaTest {
    private final String url = System.getenv("AGENTSCOPE_TEST_POSTGRES_URL");
    private final String user = System.getenv("AGENTSCOPE_TEST_POSTGRES_USER");
    private final String password = System.getenv("AGENTSCOPE_TEST_POSTGRES_PASSWORD");
    private final String schema = "regression_" + UUID.randomUUID().toString().replace("-", "");

    @BeforeEach
    void createIsolatedSchema() throws Exception {
        if (url != null) execute("CREATE SCHEMA " + schema);
    }

    @AfterEach
    void removeOnlyThisTestsSchema() throws Exception {
        if (url != null) execute("DROP SCHEMA IF EXISTS " + schema + " CASCADE");
    }

    @Test
    void scriptDeclaresDefinitionColumnsForNewAndExistingTables() throws Exception {
        String script = schemaScript();
        String createTable = script.split("ALTER TABLE builder_session_export_source", 2)[0];
        assertTrue(
                createTable.contains("agent_definition_ref varchar(1024)"),
                "fresh CREATE TABLE must contain the definition reference");
        assertTrue(
                createTable.contains("agent_definition_version varchar(64)"),
                "fresh CREATE TABLE must contain the definition version");
        assertTrue(
                script.contains(
                        "ALTER TABLE builder_session_export_source ADD COLUMN IF NOT EXISTS"
                                + " agent_definition_ref varchar(1024);"),
                "existing tables must receive the definition reference idempotently");
        assertTrue(
                script.contains(
                        "ALTER TABLE builder_session_export_source ADD COLUMN IF NOT EXISTS"
                                + " agent_definition_version varchar(64);"),
                "existing tables must receive the definition version idempotently");
    }

    @Test
    @EnabledIfEnvironmentVariable(named = "AGENTSCOPE_TEST_POSTGRES_URL", matches = ".+")
    void freshPostgreSQLSchemaContainsDefinitionColumnsAndIsRepeatable() throws Exception {
        executeScoped(schemaScript());
        assertDefinitionColumns();
        executeScoped(schemaScript());
        assertDefinitionColumns();
    }

    @Test
    @EnabledIfEnvironmentVariable(named = "AGENTSCOPE_TEST_POSTGRES_URL", matches = ".+")
    void existingPostgreSQLTableIsUpgradedWithoutLosingRows() throws Exception {
        executeScoped(
                "CREATE TABLE builder_session_export_source ("
                        + "session_id varchar(64) PRIMARY KEY,"
                        + "user_id varchar(128) NOT NULL,"
                        + "agent_id varchar(512) NOT NULL,"
                        + "parent_session_id varchar(64))");
        executeScoped(
                "INSERT INTO builder_session_export_source "
                        + "(session_id,user_id,agent_id,parent_session_id) "
                        + "VALUES ('child','owner','log-child','root')");

        executeScoped(schemaScript());

        assertDefinitionColumns();
        try (var connection = DriverManager.getConnection(scopedUrl(), user, password);
                var statement = connection.createStatement();
                var result =
                        statement.executeQuery(
                                "SELECT"
                                    + " session_id,parent_session_id,agent_definition_ref,agent_definition_version"
                                    + " FROM builder_session_export_source")) {
            assertTrue(result.next());
            assertEquals("child", result.getString(1));
            assertEquals("root", result.getString(2));
            assertNull(result.getString(3));
            assertNull(result.getString(4));
        }
    }

    private void assertDefinitionColumns() throws Exception {
        var columns = new HashMap<String, Integer>();
        try (var connection = DriverManager.getConnection(scopedUrl(), user, password);
                var statement = connection.createStatement();
                var result =
                        statement.executeQuery(
                                "SELECT column_name,character_maximum_length FROM"
                                    + " information_schema.columns WHERE"
                                    + " table_schema=current_schema() AND"
                                    + " table_name='builder_session_export_source' AND column_name"
                                    + " IN ('agent_definition_ref','agent_definition_version')")) {
            while (result.next()) columns.put(result.getString(1), result.getInt(2));
        }
        assertEquals(Map.of("agent_definition_ref", 1024, "agent_definition_version", 64), columns);
    }

    private static String schemaScript() throws IOException {
        try (var input =
                AgentApiPostgresSchemaTest.class.getResourceAsStream(
                        "/db/manual/agent-api-v1-postgresql.sql")) {
            if (input == null) throw new IOException("agent API PostgreSQL schema not found");
            return new String(input.readAllBytes(), StandardCharsets.UTF_8);
        }
    }

    private String scopedUrl() {
        return url + (url.contains("?") ? "&" : "?") + "currentSchema=" + schema;
    }

    private void executeScoped(String sql) throws Exception {
        try (var connection = DriverManager.getConnection(scopedUrl(), user, password);
                var statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }

    private void execute(String sql) throws Exception {
        try (var connection = DriverManager.getConnection(url, user, password);
                var statement = connection.createStatement()) {
            statement.execute(sql);
        }
    }
}
