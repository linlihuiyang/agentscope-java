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
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';

import { useControlPlaneScope } from '@/app/ScopeContext';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import {
  fetchAgentUsageTree, fetchUsageFacts, fetchUsageInvocations, fetchUsageModels, fetchUsageSessions,
  formatCost, formatCoverage,
  type UsageFact, type UsageScope, type UsageSummary,
} from './api';
import {
  flattenFactPages, selectedUsageSummary, usageDrilldownKey, usageDrilldownParams, usagePageParams,
  type UsageDrilldownState,
} from './usageModel';

export default function AgentUsageTree() {
  const { agentId = '' } = useParams();
  const scope = useControlPlaneScope();
  const [usageScope, setUsageScope] = useState<UsageScope>('inclusive');
  const [nodeId, setNodeId] = useState('');
  const [sessionId, setSessionId] = useState('');
  const [invocationId, setInvocationId] = useState('');

  // Every aggregation and the fact page share the same server-side filters.
  // Selecting a node sends nodeId (subtree aware) rather than filtering the
  // already loaded facts by executionNodeId equality.
  const state: UsageDrilldownState = {
    tenant: scope.tenant, namespace: scope.namespace, agentId,
    scope: usageScope, nodeId, sessionId, invocationId,
  };

  // Aggregates come from the tree endpoint once for the current selection;
  // limit=1 keeps its fact payload minimal because totals are computed by the
  // server, not from the loaded facts. Facts are paged separately by ID cursor
  // so loading another page never re-runs the aggregations.
  const aggregates = useQuery({
    queryKey: usageDrilldownKey('agent-usage-tree', state),
    queryFn: () => fetchAgentUsageTree(agentId, usagePageParams(state, '0', '1')),
  });
  const factsQuery = useInfiniteQuery({
    queryKey: usageDrilldownKey('agent-usage-facts', state),
    queryFn: ({ pageParam }) => fetchUsageFacts(usagePageParams(state, pageParam, '100')),
    initialPageParam: '0',
    getNextPageParam: (last) => (last.hasMore ? String(last.nextAfterId) : undefined),
  });
  const models = useQuery({
    queryKey: usageDrilldownKey('agent-usage-models', state),
    queryFn: () => fetchUsageModels(usageDrilldownParams(state)),
  });
  const sessions = useQuery({
    queryKey: usageDrilldownKey('agent-usage-sessions', state),
    queryFn: () => fetchUsageSessions(usageDrilldownParams(state)),
  });
  const invocations = useQuery({
    queryKey: usageDrilldownKey('agent-usage-invocations', state),
    queryFn: () => fetchUsageInvocations(usageDrilldownParams(state)),
  });

  const tree = aggregates.data;
  const facts = useMemo(() => flattenFactPages(factsQuery.data?.pages ?? []), [factsQuery.data]);
  const selected = tree ? selectedUsageSummary(tree, usageScope) : undefined;
  const error = aggregates.error ?? factsQuery.error ?? models.error ?? sessions.error ?? invocations.error;

  const modelRows = (models.data?.items || []).map((item) => {
    const label = item.modelConfigRef || [item.provider, item.model].filter(Boolean).join('/') || 'unknown';
    return { key: label, label, summary: item.summary };
  });
  const sessionRows = (sessions.data?.items || []).map((item) => ({ key: item.sessionId, label: item.sessionId, summary: item.summary }));
  const invocationRows = (invocations.data?.items || []).map((item) => ({ key: item.invocationId, label: item.invocationId, summary: item.summary }));

  return <div className="space-y-5 p-6">
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 className="text-2xl font-semibold">Agent execution usage</h1>
        <p className="mt-1 text-sm text-muted-foreground">Direct and inclusive usage for {agentId || 'this agent'}. Known estimated cost is grouped by currency, not a provider invoice.</p>
      </div>
      <Button variant="outline" asChild><Link to={scope.scopedPath('/work/usage')}>Back to overview</Link></Button>
    </div>

    <Card>
      <CardHeader><CardTitle>Statistical scope</CardTitle><CardDescription>Direct counts only the selected root or node; inclusive counts the whole subtree. Selecting a node sends nodeId to the server.</CardDescription></CardHeader>
      <CardContent className="flex flex-wrap items-center gap-2">
        <Button size="sm" variant={usageScope === 'direct' ? 'default' : 'outline'} onClick={() => setUsageScope('direct')}>Direct</Button>
        <Button size="sm" variant={usageScope === 'inclusive' ? 'default' : 'outline'} onClick={() => setUsageScope('inclusive')}>Inclusive</Button>
        <span className="ml-2 text-xs text-muted-foreground">Current view: {usageScope}</span>
        {nodeId && <Button size="sm" variant="outline" onClick={() => setNodeId('')}>Clear node {nodeId}</Button>}
        {sessionId && <Button size="sm" variant="outline" onClick={() => setSessionId('')}>Clear session {sessionId}</Button>}
        {invocationId && <Button size="sm" variant="outline" onClick={() => setInvocationId('')}>Clear invocation {invocationId}</Button>}
      </CardContent>
    </Card>

    {error instanceof Error && <p role="alert" className="text-sm text-destructive">{error.message}</p>}
    <div className="grid gap-3 sm:grid-cols-2">
      <SummaryCard title="Direct usage" description="Selected root or node only; descendants excluded." data={tree?.directSummary} />
      <SummaryCard title="Inclusive / subtree" description="Selected root or node plus all descendants; each fact counted once." data={tree?.inclusiveSummary} />
    </div>
    {selected && <p className="text-xs text-muted-foreground">Current {usageScope} view: {selected.totalTokens.toLocaleString()} tokens · {formatCost(selected.costs)} · coverage {formatCoverage(selected)}</p>}

    <Card>
      <CardHeader><CardTitle>Execution nodes</CardTitle><CardDescription>Node totals come from server aggregation, not from the loaded fact page. Select a node to drill into its subtree.</CardDescription></CardHeader>
      <CardContent className="flex flex-wrap gap-2">
        <Button size="sm" variant={!nodeId ? 'default' : 'outline'} onClick={() => setNodeId('')}>Whole tree</Button>
        {(tree?.nodes || []).map((item) => <Button key={item.executionNodeId} size="sm" variant={nodeId === item.executionNodeId ? 'default' : 'outline'} onClick={() => setNodeId(item.executionNodeId)}>
          {item.executionNodeId} · {item.summary.totalTokens.toLocaleString()} tokens · {formatCost(item.summary.costs)}
        </Button>)}
      </CardContent>
    </Card>

    <Card>
      <CardHeader><CardTitle>Model distribution</CardTitle><CardDescription>Uses the current {usageScope} scope{nodeId ? ` for node ${nodeId}` : ''}; known estimated cost stays grouped by currency.</CardDescription></CardHeader>
      <CardContent><AggregateTable rows={modelRows} empty="No model usage for this selection." /></CardContent>
    </Card>

    <div className="grid gap-5 xl:grid-cols-2">
      <Card>
        <CardHeader><CardTitle>Sessions</CardTitle><CardDescription>Click a session to filter every drill-down request.</CardDescription></CardHeader>
        <CardContent><AggregateTable rows={sessionRows} empty="No sessions for this selection." onSelect={setSessionId} /></CardContent>
      </Card>
      <Card>
        <CardHeader><CardTitle>Invocations</CardTitle><CardDescription>Click an invocation to filter every drill-down request.</CardDescription></CardHeader>
        <CardContent><AggregateTable rows={invocationRows} empty="No invocations for this selection." onSelect={setInvocationId} /></CardContent>
      </Card>
    </div>

    <Card>
      <CardHeader><CardTitle>Usage facts</CardTitle><CardDescription>{factsQuery.data ? `${facts.length} loaded records · As of ${new Date(factsQuery.data.pages[0].asOf).toLocaleString()}${factsQuery.hasNextPage ? ' · more pages available' : ''}` : 'Loading'}</CardDescription></CardHeader>
      <CardContent>
        {factsQuery.isLoading ? <p>Loading…</p> : !facts.length ? <p className="text-sm text-muted-foreground">No usage facts found.</p> : <div className="overflow-x-auto"><table className="w-full text-xs">
          <thead><tr className="border-b text-left text-muted-foreground"><th className="py-2">Started</th><th>Node</th><th>Session / Invocation</th><th>Model</th><th>Input</th><th>Output</th><th>Cost</th><th>Status</th></tr></thead>
          <tbody>{facts.map((fact) => <FactRow key={fact.id} fact={fact} />)}</tbody>
        </table></div>}
        {factsQuery.hasNextPage && <Button className="mt-3" size="sm" variant="outline" disabled={factsQuery.isFetchingNextPage} onClick={() => { void factsQuery.fetchNextPage(); }}>{factsQuery.isFetchingNextPage ? 'Loading…' : 'Load more'}</Button>}
      </CardContent>
    </Card>
  </div>;
}

function SummaryCard({ title, description, data }: { title: string; description: string; data?: UsageSummary }) {
  return <Card>
    <CardHeader className="pb-2"><CardTitle>{title}</CardTitle><CardDescription>{description}</CardDescription></CardHeader>
    <CardContent className="space-y-1.5 text-sm">
      <div><span className="text-muted-foreground">Tokens </span><span className="font-semibold">{data?.totalTokens.toLocaleString() ?? '—'}</span></div>
      <div><span className="text-muted-foreground">Known estimated cost </span>{data ? formatCost(data.costs) : '—'}</div>
      <div><span className="text-muted-foreground">Coverage </span>{data ? formatCoverage(data) : '—'}</div>
      <div><span className="text-muted-foreground">Model calls </span>{data?.modelCalls.toLocaleString() ?? '—'}<span className="text-muted-foreground"> · {data?.runningCalls ?? 0} running</span></div>
      <div className="text-xs text-muted-foreground">Partial {data?.partialCalls ?? 0} · Unpriced {data?.unpricedCalls ?? 0} · Usage unavailable {data?.usageUnavailableCalls ?? 0} · Invalid {data?.usageInvalidCalls ?? 0}</div>
    </CardContent>
  </Card>;
}

function AggregateTable({ rows, empty, onSelect }: {
  rows: { key: string; label: string; summary: UsageSummary }[];
  empty: string;
  onSelect?: (key: string) => void;
}) {
  if (!rows.length) return <p className="text-sm text-muted-foreground">{empty}</p>;
  return <div className="overflow-x-auto"><table className="w-full text-xs">
    <thead><tr className="border-b text-left text-muted-foreground"><th className="py-2">Name</th><th>Tokens</th><th>Known estimated cost</th><th>Coverage</th></tr></thead>
    <tbody>{rows.map((row) => <tr key={row.key} className="border-b last:border-0">
      <td className="py-2 font-medium">{onSelect ? <button type="button" className="text-left text-indigo-600 hover:underline" onClick={() => onSelect(row.key)}>{row.label}</button> : row.label}</td>
      <td>{row.summary.totalTokens.toLocaleString()}</td>
      <td>{formatCost(row.summary.costs)}</td>
      <td>{formatCoverage(row.summary)}</td>
    </tr>)}</tbody>
  </table></div>;
}

function FactRow({ fact }: { fact: UsageFact }) {
  return <tr className="border-b align-top last:border-0">
    <td className="py-3 whitespace-nowrap">{new Date(fact.startedAt).toLocaleString()}</td>
    <td className="font-mono">{fact.executionNodeId || 'unattributed'}<div className="text-muted-foreground">{fact.externalFactId}</div></td>
    <td className="font-mono">{fact.sessionId || '—'}<div className="text-muted-foreground">{fact.invocationId || '—'}</div></td>
    <td>{fact.modelConfigRef || [fact.provider, fact.model].filter(Boolean).join('/') || '—'}</td>
    <td>{fact.inputTokens?.toLocaleString() ?? '?'}</td><td>{fact.outputTokens?.toLocaleString() ?? '?'}</td>
    <td>{fact.estimatedCost !== undefined && fact.currency ? `${fact.currency} ${fact.estimatedCost}` : '—'}</td>
    <td><span>{fact.pricingStatus}</span>{fact.invalidReason && <div className="mt-1 max-w-xs text-destructive">{fact.invalidReason}</div>}<div className="text-muted-foreground">{fact.callStatus || '—'} · {fact.granularity}</div></td>
  </tr>;
}
