/*
 * Copyright 2024-2026 the original author or authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { api } from '@/lib/apiClient';

export interface UsageSummary {
  asOf: string;
  inputTokens: number;
  outputTokens: number;
  totalTokens: number;
  costs: Record<string, string>;
  modelCalls: number;
  finishedCalls: number;
  runningCalls: number;
  pricedCalls: number;
  partialCalls: number;
  unpricedCalls: number;
  usageUnavailableCalls: number;
  usageInvalidCalls: number;
  costCoverage: number;
  coverageAvailable: boolean;
}

export interface AgentUsage {
  agentId: string;
  agentName: string;
  summary: UsageSummary;
}

export interface UsageBucket {
  bucketStart: string;
  summary: UsageSummary;
}

export interface UsageFact {
  id: number;
  tenant: string;
  namespace: string;
  source: string;
  externalFactId: string;
  granularity: 'model_call' | 'attempt' | 'session';
  rootAgentId?: string;
  rootAgentName?: string;
  agentDefinitionRef?: string;
  rootSessionId?: string;
  sessionId?: string;
  invocationId?: string;
  turnId?: string;
  executionNodeId?: string;
  parentExecutionNodeId?: string;
  modelConfigRef?: string;
  provider?: string;
  model?: string;
  startedAt: string;
  endedAt?: string;
  inputTokens?: number;
  outputTokens?: number;
  cachedTokens?: number;
  cacheCreationTokens?: number;
  reasoningTokens?: number;
  reportedFields?: string[];
  callStatus?: string;
  usageStatus: string;
  pricingStatus: 'priced' | 'partial' | 'unpriced' | 'usage_unavailable' | 'usage_invalid';
  priceVersionId?: number;
  priceMatchMethod?: string;
  estimatedCost?: string;
  currency?: string;
  revision: number;
  invalidReason?: string;
}

export interface PriceVersion {
  id?: number;
  scope: 'platform' | 'tenant';
  tenant?: string;
  modelConfigRef?: string;
  provider?: string;
  model?: string;
  currency: string;
  inputRate: string;
  outputRate: string;
  cachedInputRate?: string;
  cacheCreationRate?: string;
  effectiveFrom: string;
  createdBy?: string;
  createdAt?: string;
}

export type UsageScope = 'direct' | 'inclusive';

export interface UsageQueryParams {
  tenant?: string;
  namespace?: string;
  start?: string;
  end?: string;
  agentId?: string;
  rootSessionId?: string;
  sessionId?: string;
  invocationId?: string;
  executionNodeId?: string;
  nodeId?: string;
  scope?: UsageScope;
  modelConfigRef?: string;
  provider?: string;
  model?: string;
  granularity?: string;
  pricingStatus?: string;
  afterId?: string;
  limit?: string;
  bucket?: string;
}

export interface ModelUsage {
  modelConfigRef?: string;
  provider?: string;
  model?: string;
  summary: UsageSummary;
}

export interface SessionUsage {
  sessionId: string;
  summary: UsageSummary;
}

export interface InvocationUsage {
  invocationId: string;
  summary: UsageSummary;
}

export interface ExecutionNodeUsage {
  executionNodeId: string;
  summary: UsageSummary;
}

export interface UsageFactPage {
  items: UsageFact[];
  asOf: string;
  hasMore: boolean;
  nextAfterId: number;
}

export interface AgentUsageTreeResponse extends UsageFactPage {
  directSummary: UsageSummary;
  inclusiveSummary: UsageSummary;
  nodes: ExecutionNodeUsage[];
}

function query(params: UsageQueryParams) {
  const q = new URLSearchParams();
  Object.entries(params).forEach(([key, value]) => {
    if (value !== undefined && value !== '') q.set(key, String(value));
  });
  const text = q.toString();
  return text ? `?${text}` : '';
}

export function fetchUsageSummary(params: UsageQueryParams) {
  return api.get<UsageSummary>(`/api/v1/usage/summary${query(params)}`);
}

export function fetchUsageAgents(params: UsageQueryParams) {
  return api.get<{ items: AgentUsage[] }>(`/api/v1/usage/agents${query(params)}`);
}

export function fetchUsageTimeseries(params: UsageQueryParams) {
  return api.get<{ items: UsageBucket[] }>(`/api/v1/usage/timeseries${query(params)}`);
}

export function fetchUsageModels(params: UsageQueryParams) {
  return api.get<{ items: ModelUsage[] }>(`/api/v1/usage/models${query(params)}`);
}

export function fetchUsageSessions(params: UsageQueryParams) {
  return api.get<{ items: SessionUsage[] }>(`/api/v1/usage/sessions${query(params)}`);
}

export function fetchUsageInvocations(params: UsageQueryParams) {
  return api.get<{ items: InvocationUsage[] }>(`/api/v1/usage/invocations${query(params)}`);
}

export function fetchUsageFacts(params: UsageQueryParams) {
  return api.get<UsageFactPage>(`/api/v1/usage/facts${query(params)}`);
}

export function fetchAgentUsageTree(agentId: string, params: UsageQueryParams) {
  return api.get<AgentUsageTreeResponse>(`/api/v1/usage/agents/${encodeURIComponent(agentId)}/tree${query(params)}`);
}

export function fetchModelPrices(tenant: string) {
  return api.get<{ items: PriceVersion[] }>(`/api/v1/model-prices?tenant=${encodeURIComponent(tenant)}`);
}

export function createModelPrice(price: PriceVersion, tenant: string) {
  return api.post<PriceVersion>(`/api/v1/model-prices?tenant=${encodeURIComponent(tenant)}`, price);
}

export function formatCost(costs: Record<string, string>) {
  const parts = Object.entries(costs).map(([currency, amount]) => `${currency} ${amount}`);
  return parts.length ? parts.join(' · ') : '—';
}

export function formatCoverage(summary: UsageSummary) {
  return summary.coverageAvailable ? `${Math.round(summary.costCoverage * 100)}%` : '—';
}
