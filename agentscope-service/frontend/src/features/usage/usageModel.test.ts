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

import { describe, expect, it } from 'vitest';

import type { UsageSummary } from './api';
import {
  flattenFactPages,
  selectedUsageSummary,
  usageDrilldownKey,
  usageDrilldownParams,
  usagePageParams,
  type UsageDrilldownState,
} from './usageModel';
import type { AgentUsageTreeResponse, UsageFact, UsageFactPage } from './api';

const state: UsageDrilldownState = {
  tenant: 't1', namespace: 'ns', agentId: 'agent-a', scope: 'direct',
  nodeId: '', sessionId: '', invocationId: '',
};

function summary(totalTokens: number): UsageSummary {
  return {
    asOf: '2026-03-01T00:00:00Z', inputTokens: 100, outputTokens: 50, totalTokens,
    costs: { USD: '2' }, modelCalls: 4, finishedCalls: 4, runningCalls: 0,
    pricedCalls: 3, partialCalls: 1, unpricedCalls: 0, usageUnavailableCalls: 0,
    usageInvalidCalls: 0, costCoverage: 0.8, coverageAvailable: true,
  };
}

const fact = (id: number): UsageFact => ({ id } as UsageFact);
const page = (items: UsageFact[], nextAfterId = 0): UsageFactPage => ({
  items, hasMore: nextAfterId !== 0, nextAfterId, asOf: '2026-03-01T00:00:00Z',
});

describe('usage drill-down request construction', () => {
  it('keeps the root Agent direct scope without an execution-node equality filter', () => {
    const params = usageDrilldownParams(state);
    expect(params.agentId).toBe('agent-a');
    expect(params.scope).toBe('direct');
    expect(params.nodeId).toBeUndefined();
    expect(params.executionNodeId).toBeUndefined();
  });

  it('passes nodeId for a child subtree instead of filtering facts locally', () => {
    const params = usageDrilldownParams({
      ...state, scope: 'inclusive', nodeId: 'child', sessionId: 's1', invocationId: 'i1',
    });
    expect(params.agentId).toBe('agent-a');
    expect(params.scope).toBe('inclusive');
    expect(params.nodeId).toBe('child');
    expect(params.executionNodeId).toBeUndefined();
    expect(params.sessionId).toBe('s1');
    expect(params.invocationId).toBe('i1');
  });

  it('carries the ID cursor and limit on the paged fact request', () => {
    const params = usagePageParams({ ...state, nodeId: 'child' }, '42', '100');
    expect(params.afterId).toBe('42');
    expect(params.limit).toBe('100');
    expect(params.nodeId).toBe('child');
    expect(params.scope).toBe('direct');
  });

  it('resets loaded facts whenever the scope or a filter changes', () => {
    const base = usageDrilldownKey('agent-usage-tree', state);
    expect(usageDrilldownKey('agent-usage-tree', state)).toEqual(base);
    expect(usageDrilldownKey('agent-usage-tree', { ...state, scope: 'inclusive' })).not.toEqual(base);
    expect(usageDrilldownKey('agent-usage-tree', { ...state, nodeId: 'child' })).not.toEqual(base);
    expect(usageDrilldownKey('agent-usage-tree', { ...state, sessionId: 's1' })).not.toEqual(base);
    expect(usageDrilldownKey('agent-usage-tree', { ...state, invocationId: 'i1' })).not.toEqual(base);
  });
});

describe('usage fact page accumulation', () => {
  it('appends three pages without duplicates or omissions, ordered by ID', () => {
    const pages: UsageFactPage[] = [
      page([fact(3), fact(1), fact(2)], 3),
      page([fact(5), fact(3), fact(4)], 5),
      page([fact(8), fact(6), fact(7)], 6),
    ];
    const merged = flattenFactPages(pages);
    expect(merged.map((item) => item.id)).toEqual([1, 2, 3, 4, 5, 6, 7, 8]);
    expect(new Set(merged.map((item) => item.id)).size).toBe(merged.length);
  });

  it('keeps a single empty page empty', () => {
    expect(flattenFactPages([page([])])).toEqual([]);
  });
});

describe('usage scope summary selection', () => {
  it('uses the direct summary for direct scope and the inclusive summary for subtree scope', () => {
    const tree = {
      directSummary: summary(2), inclusiveSummary: summary(6),
    } as AgentUsageTreeResponse;
    expect(selectedUsageSummary(tree, 'direct').totalTokens).toBe(2);
    expect(selectedUsageSummary(tree, 'inclusive').totalTokens).toBe(6);
  });
});
