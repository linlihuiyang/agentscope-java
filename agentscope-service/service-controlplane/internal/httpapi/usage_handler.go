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
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/store"
	"github.com/agentscope-ai/agentscope-java/agentscope-service/service-controlplane/v2/internal/usage"
)

func usageFilter(c *gin.Context) (store.UsageFactFilter, bool) {
	filter := store.UsageFactFilter{
		Tenant: c.DefaultQuery("tenant", "default"), Namespace: c.Query("namespace"),
		RootAgentID: c.Query("agentId"), RootSessionID: c.Query("rootSessionId"),
		ModelConfigRef: c.Query("modelConfigRef"), Provider: c.Query("provider"), Model: c.Query("model"),
		Granularity: c.Query("granularity"), PricingStatus: c.Query("pricingStatus"), Limit: parseLimit(c, 100),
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
	return filter, true
}

func (s *Server) usageSummary(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := usage.NewQuery(s.store.Usage()).Summary(c.Request.Context(), filter)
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
	result, err := usage.NewQuery(s.store.Usage()).Agents(c.Request.Context(), filter)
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
	result, err := usage.NewQuery(s.store.Usage()).Timeseries(c.Request.Context(), filter, bucket)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"bucket": bucket.String(), "items": result})
}

func (s *Server) usageAgentTree(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	filter.RootAgentID = c.Param("agentId")
	result, err := usage.NewQuery(s.store.Usage()).Facts(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": result, "asOf": usage.NewQuery(s.store.Usage()).AsOf(c.Request.Context())})
}

func (s *Server) usageFacts(c *gin.Context) {
	filter, ok := usageFilter(c)
	if !ok {
		return
	}
	result, err := usage.NewQuery(s.store.Usage()).Facts(c.Request.Context(), filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": result, "asOf": usage.NewQuery(s.store.Usage()).AsOf(c.Request.Context())})
}

func (s *Server) listModelPrices(c *gin.Context) {
	prices, err := s.store.Usage().ListPriceVersions(c.Request.Context(), c.DefaultQuery("tenant", "default"))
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
	ledger := usage.NewLedger(s.store.Usage())
	if err := ledger.AddPriceVersion(c.Request.Context(), price); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: err.Error()})
		return
	}
	repriceTenant := c.DefaultQuery("tenant", "default")
	if price.Scope == "platform" {
		repriceTenant = ""
	}
	if err := ledger.RepriceUnpriced(c.Request.Context(), repriceTenant); err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: err.Error()})
		return
	}
	c.JSON(http.StatusCreated, price)
}
