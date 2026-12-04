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

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { StaticRouter } from 'react-router-dom/server';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';

import UsageOverviewPage from './UsageOverviewPage';
import type { UsageSummary } from './api';

const scope = vi.hoisted(() => ({
  tenant: 't1', namespace: 'ns', scopedPath: (path: string) => path,
}));
vi.mock('@/app/ScopeContext', () => ({ useControlPlaneScope: () => scope }));

const summary: UsageSummary = {
  asOf: '2026-03-01T00:00:00Z', inputTokens: 100, outputTokens: 50, totalTokens: 150,
  costs: { USD: '2', CNY: '0.5' }, modelCalls: 10, finishedCalls: 10, runningCalls: 1,
  pricedCalls: 8, partialCalls: 1, unpricedCalls: 1, usageUnavailableCalls: 0,
  usageInvalidCalls: 0, costCoverage: 0.8, coverageAvailable: true,
};

function render(): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const end = new Date();
  const start = new Date(end.getTime() - 24 * 60 * 60 * 1000);
  const params = {
    tenant: scope.tenant, namespace: scope.namespace,
    start: start.toISOString(), end: end.toISOString(),
  };
  client.setQueryData(['usage-summary', params], summary);
  client.setQueryData(['usage-agents', params], { items: [] });
  client.setQueryData(['usage-trend', params], { items: [] });
  client.setQueryData(['usage-models', params], {
    items: [{ provider: 'openai', model: 'gpt-4o', summary }],
  });
  const html = renderToStaticMarkup(
    <StaticRouter location="/work/usage">
      <QueryClientProvider client={client}><UsageOverviewPage /></QueryClientProvider>
    </StaticRouter>,
  );
  client.clear();
  return html;
}

describe('usage overview model distribution', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-03-01T12:00:00Z'));
  });
  afterEach(() => vi.useRealTimers());

  it('shows each model with per-currency known cost and coverage', () => {
    const html = render();
    expect(html).toContain('Model distribution');
    expect(html).toContain('openai/gpt-4o');
    expect(html).toContain('USD 2 · CNY 0.5');
    expect(html).toContain('80%');
  });

  it('never describes known estimated cost as a complete bill', () => {
    const html = render();
    expect(html).toContain('Known estimated token cost');
    expect(html).toContain('not a provider invoice');
  });

  it('keeps running and partial/unpriced diagnostics visible', () => {
    const html = render();
    expect(html).toContain('running');
    expect(html).toContain('Unpriced');
    expect(html).toContain('As of');
  });
});
