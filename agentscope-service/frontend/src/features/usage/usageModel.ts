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

import type {
  AgentUsageTreeResponse,
  UsageFact,
  UsageFactPage,
  UsageQueryParams,
  UsageScope,
  UsageSummary,
} from './api';

export interface UsageDrilldownState {
  tenant: string;
  namespace: string;
  agentId: string;
  scope: UsageScope;
  nodeId: string;
  sessionId: string;
  invocationId: string;
}

// The drill-down filters are passed to the server for every aggregation. A
// selected node uses nodeId (subtree aware) instead of executionNodeId, which
// only means exact equality on that single node.
export function usageDrilldownParams(state: UsageDrilldownState): UsageQueryParams {
  return {
    tenant: state.tenant,
    namespace: state.namespace,
    agentId: state.agentId,
    scope: state.scope,
    nodeId: state.nodeId || undefined,
    sessionId: state.sessionId || undefined,
    invocationId: state.invocationId || undefined,
  };
}

// Both the tree fact page and /usage/facts use the same ID-cursor filters.
export function usagePageParams(state: UsageDrilldownState, afterId: string, limit = '100'): UsageQueryParams {
  return { ...usageDrilldownParams(state), afterId, limit };
}

// Every filter is part of the query key, so changing the scope or a filter
// produces a fresh infinite query with a reset cursor and no stale loaded facts.
export function usageDrilldownKey(prefix: string, state: UsageDrilldownState) {
  return [
    prefix, state.tenant, state.namespace, state.agentId, state.scope,
    state.nodeId, state.sessionId, state.invocationId,
  ] as const;
}

export function flattenFactPages(pages: UsageFactPage[]): UsageFact[] {
  const seen = new Set<number>();
  const items: UsageFact[] = [];
  for (const page of pages) {
    for (const fact of page.items) {
      if (seen.has(fact.id)) continue;
      seen.add(fact.id);
      items.push(fact);
    }
  }
  return items.sort((a, b) => a.id - b.id);
}

export function selectedUsageSummary(tree: AgentUsageTreeResponse, scope: UsageScope): UsageSummary {
  return scope === 'direct' ? tree.directSummary : tree.inclusiveSummary;
}
