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

import { formatCost, formatCoverage, type UsageSummary } from './api';

const summary: UsageSummary = {
  asOf: '2026-01-01T00:00:00Z', inputTokens: 100, outputTokens: 50, totalTokens: 150,
  costs: { USD: '2', CNY: '0.5' }, modelCalls: 10, finishedCalls: 10, runningCalls: 0,
  pricedCalls: 8, partialCalls: 1, unpricedCalls: 1, usageUnavailableCalls: 0,
  usageInvalidCalls: 0, costCoverage: 0.8, coverageAvailable: true,
};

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
