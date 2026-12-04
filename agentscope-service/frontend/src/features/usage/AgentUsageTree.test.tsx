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

import { describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { StaticRouter } from 'react-router-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Route, Routes } from 'react-router-dom';

import AgentUsageTree from './AgentUsageTree';
import { usageDrilldownKey, type UsageDrilldownState } from './usageModel';
import type { AgentUsageTreeResponse, UsageFact, UsageFactPage, UsageSummary } from './api';

const scope = vi.hoisted(() => ({
  tenant: 't1', namespace: 'ns', scopedPath: (path: string) => path,
}));
vi.mock('@/app/ScopeContext', () => ({ useControlPlaneScope: () => scope }));

const state: UsageDrilldownState = {
  tenant: scope.tenant, namespace: scope.namespace, agentId: 'agent-a',
  scope: 'inclusive', nodeId: '', sessionId: '', invocationId: '',
};

function summary(totalTokens: number, cost: string, coverage: number): UsageSummary {
  return {
    asOf: '2026-03-01T00:00:00Z', inputTokens: 100, outputTokens: 50, totalTokens,
    costs: cost ? { USD: cost } : {}, modelCalls: 4, finishedCalls: 4, runningCalls: 1,
    pricedCalls: 3, partialCalls: 1, unpricedCalls: 0, usageUnavailableCalls: 0,
    usageInvalidCalls: 0, costCoverage: coverage, coverageAvailable: true,
  };
}

const fact = (id: number): UsageFact => ({
  id, externalFactId: `fact-${id}`, startedAt: '2026-03-01T00:00:00Z',
  pricingStatus: 'priced', callStatus: 'completed', granularity: 'model_call',
} as UsageFact);

const page = (items: UsageFact[], hasMore: boolean, nextAfterId: number): UsageFactPage => ({
  items, asOf: '2026-03-01T00:00:00Z', hasMore, nextAfterId,
});

function aggregates(): AgentUsageTreeResponse {
  return {
    items: [], asOf: '2026-03-01T00:00:00Z', hasMore: false, nextAfterId: 0,
    directSummary: summary(2, '1', 0.5),
    inclusiveSummary: summary(6, '2', 0.8),
    nodes: [
      { executionNodeId: 'root', summary: summary(2, '1', 0.5) },
      { executionNodeId: 'child', summary: summary(6, '2', 0.8) },
    ],
  };
}

function render(pages: UsageFactPage[], pageParams: string[]): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(usageDrilldownKey('agent-usage-tree', state), aggregates());
  client.setQueryData(usageDrilldownKey('agent-usage-facts', state), { pages, pageParams });
  client.setQueryData(usageDrilldownKey('agent-usage-models', state), {
    items: [{ provider: 'openai', model: 'gpt-4o', summary: summary(6, '3', 0.8) }],
  });
  client.setQueryData(usageDrilldownKey('agent-usage-sessions', state), {
    items: [{ sessionId: 'session-1', summary: summary(2, '1', 0.5) }],
  });
  client.setQueryData(usageDrilldownKey('agent-usage-invocations', state), {
    items: [{ invocationId: 'invocation-1', summary: summary(2, '1', 0.5) }],
  });
  const html = renderToStaticMarkup(
    <StaticRouter location="/work/usage/agents/agent-a">
      <QueryClientProvider client={client}>
        <Routes><Route path="/work/usage/agents/:agentId" element={<AgentUsageTree />} /></Routes>
      </QueryClientProvider>
    </StaticRouter>,
  );
  client.clear();
  return html;
}

describe('agent usage drill-down', () => {
  it('shows direct and inclusive summaries with per-currency known cost and asOf', () => {
    const html = render([page([fact(1)], false, 0)], ['0']);
    expect(html).toContain('Direct usage');
    expect(html).toContain('Inclusive');
    expect(html).toContain('USD 1');
    expect(html).toContain('USD 2');
    expect(html).toContain('50%');
    expect(html).toContain('80%');
    expect(html).toContain('As of');
    expect(html).toContain('Known estimated cost');
  });

  it('shows model distribution, sessions and invocations from the aggregated endpoints', () => {
    const html = render([page([fact(1)], false, 0)], ['0']);
    expect(html).toContain('Model distribution');
    expect(html).toContain('openai/gpt-4o');
    expect(html).toContain('USD 3');
    expect(html).toContain('Sessions');
    expect(html).toContain('session-1');
    expect(html).toContain('Invocations');
    expect(html).toContain('invocation-1');
  });

  it('appends three fact pages without duplicates or omissions and stops at the last page', () => {
    const html = render([
      page([fact(3), fact(1), fact(2)], true, 3),
      page([fact(5), fact(3), fact(4)], true, 5),
      page([fact(8), fact(6), fact(7)], false, 0),
    ], ['0', '3', '5']);
    const ids = [...html.matchAll(/fact-(\d+)/g)].map((match) => match[1]);
    expect(ids.length).toBe(8);
    expect(new Set(ids).size).toBe(8);
    expect([...ids].sort()).toEqual(['1', '2', '3', '4', '5', '6', '7', '8']);
    expect(html).not.toContain('Load more');
  });

  it('offers to load the next page while more facts exist', () => {
    const html = render([page([fact(1)], true, 2)], ['0']);
    expect(html).toContain('Load more');
  });
});
