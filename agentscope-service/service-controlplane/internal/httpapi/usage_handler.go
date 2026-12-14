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
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/usage"
)

const usageMaxLimit = 1000

// usageFilter parses the fixed whitelist of query parameters into a usage
// filter. Every parameter maps to a known store field; unknown parameters are
// ignored. Invalid cursors, limits, scopes and dates return a 400 before any
// repository call.
func usageFilter(c *gin.Context) (store.UsageFactFilter, bool) {
	filter := store.UsageFactFilter{
		Tenant:          c.DefaultQuery("tenant", "default"),
		Namespace:       c.Query("namespace"),
		RootAgentID:     c.Query("agentId"),
		RootSessionID:   c.Query("rootSessionId"),
		SessionID:       c.Query("sessionId"),
		InvocationID:    c.Query("invocationId"),
		ExecutionNodeID: c.Query("executionNodeId"),
		NodeID:          c.Query("nodeId"),
		ModelConfigRef:  c.Query("modelConfigRef"),
		Provider:        c.Query("provider"),
		Model:           c.Query("model"),
		Granularity:     c.Query("granularity"),
		PricingStatus:   c.Query("pricingStatus"),
	}

	if raw := c.Query("scope"); raw != "" {
		if raw != store.UsageScopeDirect && raw != store.UsageScopeInclusive {
			c.JSON(http.StatusBadRequest, ErrorResponse{Error: "scope must be direct or inclusive"})
			return filter, false
		}
		filter.Scope = raw
	}
	if raw := c.Query("start"); raw != "" {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, ErrorResponse{Error: "start must be RFC3339"})
			return filter, false
		}
		filter.Start = &value
	}
	if raw := c.Query("end"); raw != "" {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, ErrorResponse{Error: "end must be RFC3339"})
			return filter, false
		}
		filter.End = &value
	}
	if raw := c.Query("afterId"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			c.JSON(http.StatusBadRequest, ErrorResponse{Error: "afterId must be a non-negative integer"})
			return filter, false
		}
		filter.AfterID = value
	}
	if raw := c.Query("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > usageMaxLimit {
			c.JSON(http.StatusBadRequest, ErrorResponse{Error: "limit must be an integer between 1 and 1000"})
			return filter, false
		}
		filter.Limit = value
	} else {
		filter.Limit = 100
	}
	return filter, true
}

func (s *Server) usageSummary(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := s.usageService().Summary(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *Server) usageAgents(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := s.usageService().Agents(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": result})
}

func (s *Server) usageTimeseries(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	bucket := time.Hour
	switch c.DefaultQuery("bucket", "1h") {
	case "1d":
		bucket = 24 * time.Hour
	case "1m":
		bucket = time.Minute
	}
	result, err := s.usageService().Timeseries(c.Request.Context(), filter, bucket)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"bucket": bucket.String(), "items": result})
}

func (s *Server) usageModels(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := s.usageService().Models(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": result})
}

func (s *Server) usageSessions(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := s.usageService().Sessions(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": result})
}

func (s *Server) usageInvocations(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := s.usageService().Invocations(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": result})
}

func (s *Server) usageFacts(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	page, err := s.usageService().FactPage(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items":       page.Items,
		"asOf":        s.usageService().AsOf(c.Request.Context()),
		"hasMore":     page.HasMore,
		"nextAfterId": page.NextAfterID,
	})
}

func (s *Server) usageAgentTree(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	filter.RootAgentID = c.Param("agentId")
	ctx := c.Request.Context()
	svc := s.usageService()

	// The fact page uses the request filter verbatim (scope, nodeId, cursor,
	// limit). Summaries and node groups strip the cursor so pagination never
	// truncates an aggregate.
	page, err := svc.FactPage(ctx, filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	base := filter
	base.AfterID, base.Limit = 0, 0

	direct := base
	direct.Scope = store.UsageScopeDirect
	directSummary, err := svc.Summary(ctx, direct)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	inclusive := base
	inclusive.Scope = store.UsageScopeInclusive
	inclusiveSummary, err := svc.Summary(ctx, inclusive)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	nodesFilter := base
	if nodesFilter.Scope == "" {
		nodesFilter.Scope = store.UsageScopeInclusive
	}
	nodes, err := svc.ExecutionNodes(ctx, nodesFilter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items":            page.Items,
		"asOf":             directSummary.AsOf,
		"hasMore":          page.HasMore,
		"nextAfterId":      page.NextAfterID,
		"directSummary":    directSummary,
		"inclusiveSummary": inclusiveSummary,
		"nodes":            nodes,
	})
}

func (s *Server) listModelPrices(c *gin.Context) {
	prices, err := s.usageService().ListPriceVersions(c.Request.Context(), c.DefaultQuery("tenant", "default"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": prices})
}

func (s *Server) createModelPrice(c *gin.Context) {
	if !roleSet(c)["admin"] {
		c.JSON(http.StatusForbidden, ErrorResponse{Error: "model price management requires admin"})
		return
	}
	var price store.PriceVersion
	if err := c.ShouldBindJSON(&price); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	if price.Scope == "" {
		price.Scope = "tenant"
	}
	if price.Scope == "tenant" && price.Tenant == "" {
		price.Tenant = c.DefaultQuery("tenant", "default")
	}
	if price.EffectiveFrom.IsZero() {
		price.EffectiveFrom = time.Now().UTC()
	}
	price.ID = 0
	price.CreatedBy = c.GetString("userId")
	price.CreatedAt = time.Now().UTC()
	repriceTenant := c.DefaultQuery("tenant", "default")
	if price.Scope == "platform" {
		repriceTenant = ""
	}
	result, err := s.usageService().CreatePrice(c.Request.Context(), price, repriceTenant)
	if err != nil {
		if errors.Is(err, usage.ErrPriceReprice) {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		} else {
			c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		}
		return
	}
	c.JSON(http.StatusCreated, result)
}

func (s *Server) repriceModelPrices(c *gin.Context) {
	if !roleSet(c)["admin"] {
		c.JSON(http.StatusForbidden, ErrorResponse{Error: "model price management requires admin"})
		return
	}
	// Empty tenant reprices all tenants (matching platform price creation); ?tenant=<id> restricts to one tenant.
	if err := s.usageService().RepriceUnpriced(c.Request.Context(), c.DefaultQuery("tenant", "")); err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
