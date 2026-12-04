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

import { beforeEach, describe, expect, it, vi } from 'vitest';

const apiGet = vi.hoisted(() => vi.fn());
vi.mock('@/lib/apiClient', () => ({ api: { get: apiGet } }));

import {
  fetchAgentUsageTree,
  fetchUsageFacts,
  fetchUsageInvocations,
  fetchUsageModels,
  fetchUsageSessions,
  formatCost,
  formatCoverage,
  type UsageSummary,
} from './api';
import { usageDrilldownParams, type UsageDrilldownState } from './usageModel';

const summary: UsageSummary = {
  asOf: '2026-01-01T00:00:00Z', inputTokens: 100, outputTokens: 50, totalTokens: 150,
  costs: { USD: '2', CNY: '0.5' }, modelCalls: 10, finishedCalls: 10, runningCalls: 0,
  pricedCalls: 8, partialCalls: 1, unpricedCalls: 1, usageUnavailableCalls: 0,
  usageInvalidCalls: 0, costCoverage: 0.8, coverageAvailable: true,
};

function lastRequest(): URL {
  const path = apiGet.mock.calls[apiGet.mock.calls.length - 1][0] as string;
  return new URL(path, 'http://local');
}

describe('usage presentation', () => {
  it('formats every currency without summing them', () => {
    expect(formatCost(summary.costs)).toBe('USD 2 · CNY 0.5');
    expect(formatCost({})).toBe('—');
  });

  it('shows coverage only when a denominator exists', () => {
    expect(formatCoverage(summary)).toBe('80%');
    expect(formatCoverage({ ...summary, coverageAvailable: false, costCoverage: 0 })).toBe('—');
  });
});

describe('usage drill-down API requests', () => {
  beforeEach(() => {
    apiGet.mockClear();
    apiGet.mockResolvedValue({ items: [] });
  });

  it('requests model distribution with the agentId and scope', () => {
    fetchUsageModels({ tenant: 't1', agentId: 'agent-a', scope: 'direct' });
    const url = lastRequest();
    expect(url.pathname).toBe('/api/v1/usage/models');
    expect(url.searchParams.get('tenant')).toBe('t1');
    expect(url.searchParams.get('agentId')).toBe('agent-a');
    expect(url.searchParams.get('scope')).toBe('direct');
  });

  it('passes nodeId for a selected subtree rather than an executionNodeId equality filter', () => {
    fetchUsageModels({ agentId: 'agent-a', scope: 'inclusive', nodeId: 'child' });
    const url = lastRequest();
    expect(url.pathname).toBe('/api/v1/usage/models');
    expect(url.searchParams.get('nodeId')).toBe('child');
    expect(url.searchParams.has('executionNodeId')).toBe(false);
  });

  it('requests sessions and invocations with their drill-down filters', () => {
    fetchUsageSessions({ tenant: 't1', agentId: 'agent-a', scope: 'inclusive', sessionId: 's1' });
    const sessions = lastRequest();
    expect(sessions.pathname).toBe('/api/v1/usage/sessions');
    expect(sessions.searchParams.get('sessionId')).toBe('s1');
    expect(sessions.searchParams.get('agentId')).toBe('agent-a');

    fetchUsageInvocations({ tenant: 't1', agentId: 'agent-a', scope: 'inclusive', invocationId: 'i1' });
    const invocations = lastRequest();
    expect(invocations.pathname).toBe('/api/v1/usage/invocations');
    expect(invocations.searchParams.get('invocationId')).toBe('i1');
    expect(invocations.searchParams.get('scope')).toBe('inclusive');
  });

  it('requests paged facts with the ID cursor and limit', () => {
    fetchUsageFacts({ tenant: 't1', agentId: 'agent-a', scope: 'direct', nodeId: 'child', afterId: '42', limit: '2' });
    const url = lastRequest();
    expect(url.pathname).toBe('/api/v1/usage/facts');
    expect(url.searchParams.get('afterId')).toBe('42');
    expect(url.searchParams.get('limit')).toBe('2');
    expect(url.searchParams.get('nodeId')).toBe('child');
  });

  it('requests the agent tree with nodeId and scope', () => {
    fetchAgentUsageTree('agent a', { tenant: 't1', scope: 'inclusive', nodeId: 'child', limit: '2' });
    const url = lastRequest();
    expect(url.pathname).toBe('/api/v1/usage/agents/agent%20a/tree');
    expect(url.searchParams.get('scope')).toBe('inclusive');
    expect(url.searchParams.get('nodeId')).toBe('child');
    expect(url.searchParams.get('limit')).toBe('2');
  });

  it('sends a root direct request and a child inclusive subtree request', () => {
    const root: UsageDrilldownState = {
      tenant: 't1', namespace: 'ns', agentId: 'agent-a', scope: 'direct',
      nodeId: '', sessionId: '', invocationId: '',
    };
    fetchUsageModels(usageDrilldownParams(root));
    const direct = lastRequest();
    expect(direct.searchParams.get('agentId')).toBe('agent-a');
    expect(direct.searchParams.get('scope')).toBe('direct');
    expect(direct.searchParams.has('nodeId')).toBe(false);

    fetchUsageModels(usageDrilldownParams({ ...root, scope: 'inclusive', nodeId: 'child' }));
    const subtree = lastRequest();
    expect(subtree.searchParams.get('scope')).toBe('inclusive');
    expect(subtree.searchParams.get('nodeId')).toBe('child');
    expect(subtree.searchParams.has('executionNodeId')).toBe(false);
  });
});
