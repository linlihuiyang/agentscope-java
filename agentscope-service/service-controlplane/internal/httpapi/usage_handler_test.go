// Copyright 2024-2026 the original author or authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	_ "github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store/memory"
)

func usageTestServer(t *testing.T) *Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), store.Config{Driver: store.DriverMemory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	server := NewServer(ServerOptions{Store: st})
	server.router = gin.New()
	server.router.ContextWithFallback = true
	// Usage handler tests exercise parsing, application-service orchestration and
	// response mapping. They deliberately do not opt into the console
	// resource-authority middleware (ctxConsoleAuth): Tenant/Namespace
	// authorization is verified by the namespace_access tests and remains on the
	// production v1 route group. roleSet still needs the admin group below.
	server.router.Use(func(c *gin.Context) {
		c.Set("userId", "admin")
		c.Set("username", "admin")
		c.Set("groups", []string{"admin", "operator"})
		c.Next()
	})
	server.registerRoutes()
	return server
}

func TestModelPriceEndpointsAndSummary(t *testing.T) {
	server := usageTestServer(t)
	body := `{"scope":"tenant","provider":"openai","model":"gpt","currency":"USD","inputRate":"1","outputRate":"2","effectiveFrom":"2026-01-01T00:00:00Z"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/model-prices?tenant=default", strings.NewReader(body))
	req.Header.Set("X-Test-User", "admin")
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create price status=%d body=%s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/model-prices?tenant=default", nil)
	req.Header.Set("X-Test-User", "admin")
	w = httptest.NewRecorder()
	server.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"inputRate":"1"`) {
		t.Fatalf("list prices status=%d body=%s", w.Code, w.Body.String())
	}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/usage/summary?tenant=default&start="+start, nil)
	req.Header.Set("X-Test-User", "admin")
	w = httptest.NewRecorder()
	server.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"coverageAvailable":false`) {
		t.Fatalf("summary status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestModelPriceRejectsNegativeRate(t *testing.T) {
	server := usageTestServer(t)
	body := `{"scope":"platform","provider":"openai","model":"gpt","currency":"USD","inputRate":"-1","outputRate":"2"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/model-prices", strings.NewReader(body))
	req.Header.Set("X-Test-User", "admin")
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("negative price status=%d body=%s", w.Code, w.Body.String())
	}
}
