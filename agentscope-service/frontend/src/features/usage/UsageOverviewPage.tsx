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

import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';

import { useControlPlaneScope } from '@/app/ScopeContext';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { formatCost, formatCoverage, fetchUsageAgents, fetchUsageModels, fetchUsageSummary, fetchUsageTimeseries } from './api';

const ranges = { '24h': 24 * 60 * 60 * 1000, '7d': 7 * 24 * 60 * 60 * 1000, '30d': 30 * 24 * 60 * 60 * 1000 };

export default function UsageOverviewPage() {
  const scope = useControlPlaneScope();
  const [range, setRange] = useState<keyof typeof ranges>('24h');
  const params = useMemo(() => {
    const end = new Date();
    const start = new Date(end.getTime() - ranges[range]);
    return { tenant: scope.tenant, namespace: scope.namespace, start: start.toISOString(), end: end.toISOString() };
  }, [range, scope.namespace, scope.tenant]);
  const summary = useQuery({ queryKey: ['usage-summary', params], queryFn: () => fetchUsageSummary(params) });
  const agents = useQuery({ queryKey: ['usage-agents', params], queryFn: () => fetchUsageAgents(params) });
  const models = useQuery({ queryKey: ['usage-models', params], queryFn: () => fetchUsageModels(params) });
  const trend = useQuery({ queryKey: ['usage-trend', params], queryFn: () => fetchUsageTimeseries({ ...params, bucket: range === '24h' ? '1h' : '1d' }) });
  const data = summary.data;
  const maxTokens = Math.max(1, ...(trend.data?.items.map((item) => item.summary.totalTokens) || [1]));

  return <div className="space-y-5 p-6">
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 className="text-2xl font-semibold tracking-tight">Usage & cost</h1>
        <p className="mt-1 text-sm text-muted-foreground">Estimated token cost from reported usage and configured prices. It is not a provider invoice.</p>
      </div>
      <div className="flex gap-2">
        {Object.keys(ranges).map((value) => <Button key={value} size="sm" variant={range === value ? 'default' : 'outline'} onClick={() => setRange(value as keyof typeof ranges)}>{value}</Button>)}
        <Button size="sm" variant="outline" asChild><Link to={scope.scopedPath('/work/model-prices')}>Model prices</Link></Button>
      </div>
    </div>

    {summary.error instanceof Error && <p role="alert" className="text-sm text-destructive">{summary.error.message}</p>}
    <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
      <Metric title="Total tokens" value={data?.totalTokens.toLocaleString() ?? '—'} detail={`${data?.inputTokens.toLocaleString() ?? '—'} in · ${data?.outputTokens.toLocaleString() ?? '—'} out`} />
      <Metric title="Known estimated token cost" value={data ? formatCost(data.costs) : '—'} detail="Grouped by currency; never summed across currencies" />
      <Metric title="Model calls" value={data?.modelCalls.toLocaleString() ?? '—'} detail={`${data?.runningCalls ?? 0} running`} />
      <Metric title="Cost coverage" value={data ? formatCoverage(data) : '—'} detail={data ? `${data.pricedCalls}/${data.finishedCalls} finished calls priced` : 'Loading'} />
    </div>

    {data && <div className="flex flex-wrap gap-4 rounded-lg border bg-muted/30 px-4 py-3 text-xs text-muted-foreground">
      <span>Partial: {data.partialCalls}</span><span>Unpriced: {data.unpricedCalls}</span>
      <span>Usage unavailable: {data.usageUnavailableCalls}</span><span>Invalid usage: {data.usageInvalidCalls}</span>
      <span className="ml-auto">As of {new Date(data.asOf).toLocaleString()}</span>
    </div>}

    <div className="grid gap-5 xl:grid-cols-[1.2fr_1fr]">
      <Card>
          <CardHeader><CardTitle>Top-level agents</CardTitle><CardDescription>Usage includes all descendants and is counted once per model call.</CardDescription></CardHeader>
        <CardContent>
          {agents.isLoading ? <p className="text-sm text-muted-foreground">Loading…</p> : !agents.data?.items.length ? <p className="text-sm text-muted-foreground">No usage in this range.</p> : <div className="overflow-x-auto"><table className="w-full text-sm">
            <thead><tr className="border-b text-left text-xs text-muted-foreground"><th className="py-2">Agent</th><th>Tokens</th><th>Known cost</th><th>Coverage</th></tr></thead>
            <tbody>{agents.data.items.map((agent) => <tr key={agent.agentId} className="border-b last:border-0">
              <td className="py-3 font-medium"><Link className="text-indigo-600 hover:underline" to={scope.scopedPath(`/work/usage/agents/${encodeURIComponent(agent.agentId)}`)}>{agent.agentName || agent.agentId}</Link></td>
              <td>{agent.summary.totalTokens.toLocaleString()}</td><td>{formatCost(agent.summary.costs)}</td><td>{formatCoverage(agent.summary)}</td>
            </tr>)}</tbody>
          </table></div>}
        </CardContent>
      </Card>

      <Card>
        <CardHeader><CardTitle>Token trend</CardTitle><CardDescription>Calls are bucketed by model-call start time in UTC.</CardDescription></CardHeader>
        <CardContent>
          {!trend.data?.items.length ? <p className="text-sm text-muted-foreground">No token samples yet.</p> : <div className="flex h-48 items-end gap-1">
            {trend.data.items.map((point) => <div key={point.bucketStart} className="min-w-0 flex-1 rounded-t bg-indigo-400/80" style={{ height: `${Math.max(2, point.summary.totalTokens / maxTokens * 160)}px` }} title={`${new Date(point.bucketStart).toLocaleString()}: ${point.summary.totalTokens.toLocaleString()} tokens`} />)}
          </div>}
        </CardContent>
      </Card>
    </div>

    <Card>
      <CardHeader><CardTitle>Model distribution</CardTitle><CardDescription>Known estimated cost by currency for the selected range; each currency is shown separately and never summed.</CardDescription></CardHeader>
      <CardContent>
        {models.isLoading ? <p className="text-sm text-muted-foreground">Loading…</p> : !models.data?.items.length ? <p className="text-sm text-muted-foreground">No model usage in this range.</p> : <div className="overflow-x-auto"><table className="w-full text-sm">
          <thead><tr className="border-b text-left text-xs text-muted-foreground"><th className="py-2">Model</th><th>Tokens</th><th>Known estimated cost</th><th>Coverage</th></tr></thead>
          <tbody>{models.data.items.map((item) => {
            const label = item.modelConfigRef || [item.provider, item.model].filter(Boolean).join('/') || '—';
            return <tr key={label} className="border-b last:border-0">
              <td className="py-3 font-medium">{label}</td>
              <td>{item.summary.totalTokens.toLocaleString()}</td>
              <td>{formatCost(item.summary.costs)}</td>
              <td>{formatCoverage(item.summary)}</td>
            </tr>;
          })}</tbody>
        </table></div>}
      </CardContent>
    </Card>
  </div>;
}

function Metric({ title, value, detail }: { title: string; value: string; detail: string }) {
  return <Card><CardHeader className="pb-2"><CardDescription>{title}</CardDescription></CardHeader><CardContent><div className="text-2xl font-semibold tracking-tight">{value}</div><p className="mt-1 text-xs text-muted-foreground">{detail}</p></CardContent></Card>;
}
