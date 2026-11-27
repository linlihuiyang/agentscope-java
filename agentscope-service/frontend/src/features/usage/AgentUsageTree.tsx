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
import { Link, useParams } from 'react-router-dom';

import { useControlPlaneScope } from '@/app/ScopeContext';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { fetchAgentUsageTree, type UsageFact } from './api';

export default function AgentUsageTree() {
  const { agentId = '' } = useParams();
  const scope = useControlPlaneScope();
  const [node, setNode] = useState('');
  const facts = useQuery({
    queryKey: ['agent-usage-tree', scope.tenant, scope.namespace, agentId],
    queryFn: () => fetchAgentUsageTree(agentId, { tenant: scope.tenant, namespace: scope.namespace, limit: '1000' }),
  });
  const nodes = useMemo(() => {
    const result = new Map<string, { id: string; parent?: string; agent?: string; calls: number; tokens: number }>();
    (facts.data?.items || []).forEach((fact) => {
      const id = fact.executionNodeId || 'unattributed';
      const current = result.get(id) || { id, parent: fact.parentExecutionNodeId, agent: fact.agentDefinitionRef, calls: 0, tokens: 0 };
      current.calls += fact.granularity === 'model_call' ? 1 : 0;
      current.tokens += (fact.inputTokens || 0) + (fact.outputTokens || 0);
      result.set(id, current);
    });
    return [...result.values()];
  }, [facts.data]);
  const visible = node ? (facts.data?.items || []).filter((fact) => (fact.executionNodeId || 'unattributed') === node) : facts.data?.items || [];

  return <div className="space-y-5 p-6">
    <div className="flex items-center justify-between gap-3">
      <div><h1 className="text-2xl font-semibold">Agent execution usage</h1><p className="mt-1 text-sm text-muted-foreground">Inspect execution nodes and individual usage facts. Select a node for direct usage only.</p></div>
      <Button variant="outline" asChild><Link to={scope.scopedPath('/work/usage')}>Back to overview</Link></Button>
    </div>
    <Card>
      <CardHeader><CardTitle>Execution nodes</CardTitle><CardDescription>{node ? `Direct usage for ${node}` : 'All descendants'}</CardDescription></CardHeader>
      <CardContent className="flex flex-wrap gap-2">
        <Button size="sm" variant={!node ? 'default' : 'outline'} onClick={() => setNode('')}>Whole tree</Button>
        {nodes.map((item) => <Button key={item.id} size="sm" variant={node === item.id ? 'default' : 'outline'} onClick={() => setNode(item.id)} title={`Parent: ${item.parent || 'root'}`}>
          {item.agent || item.id} · {item.tokens.toLocaleString()} tokens · {item.calls} calls
        </Button>)}
      </CardContent>
    </Card>
    <Card>
      <CardHeader><CardTitle>Usage facts</CardTitle><CardDescription>{facts.data ? `${visible.length} records · as of ${new Date(facts.data.asOf).toLocaleString()}` : 'Loading'}</CardDescription></CardHeader>
      <CardContent>
        {facts.error instanceof Error ? <p role="alert" className="text-sm text-destructive">{facts.error.message}</p> : facts.isLoading ? <p>Loading…</p> : !visible.length ? <p className="text-sm text-muted-foreground">No usage facts found.</p> : <div className="overflow-x-auto"><table className="w-full text-xs">
          <thead><tr className="border-b text-left text-muted-foreground"><th className="py-2">Started</th><th>Node</th><th>Model</th><th>Input</th><th>Output</th><th>Cost</th><th>Status</th></tr></thead>
          <tbody>{visible.map((fact) => <FactRow key={fact.id} fact={fact} />)}</tbody>
        </table></div>}
      </CardContent>
    </Card>
  </div>;
}

function FactRow({ fact }: { fact: UsageFact }) {
  return <tr className="border-b align-top last:border-0">
    <td className="py-3 whitespace-nowrap">{new Date(fact.startedAt).toLocaleString()}</td>
    <td className="font-mono">{fact.executionNodeId || 'unattributed'}<div className="text-muted-foreground">{fact.externalFactId}</div></td>
    <td>{fact.modelConfigRef || [fact.provider, fact.model].filter(Boolean).join('/') || '—'}</td>
    <td>{fact.inputTokens?.toLocaleString() ?? '?'}</td><td>{fact.outputTokens?.toLocaleString() ?? '?'}</td>
    <td>{fact.estimatedCost !== undefined && fact.currency ? `${fact.currency} ${fact.estimatedCost}` : '—'}</td>
    <td><span>{fact.pricingStatus}</span>{fact.invalidReason && <div className="mt-1 max-w-xs text-destructive">{fact.invalidReason}</div>}<div className="text-muted-foreground">{fact.callStatus} · {fact.granularity}</div></td>
  </tr>;
}
