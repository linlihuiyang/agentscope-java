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

import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { useControlPlaneScope } from '@/app/ScopeContext';
import { isAdmin } from '@/lib/auth';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { createModelPrice, fetchModelPrices, type PriceVersion } from './api';

const initialForm = {
  scope: 'tenant' as 'platform' | 'tenant', match: 'provider_model' as 'provider_model' | 'model_config',
  modelConfigRef: '', provider: '', model: '', currency: 'USD', inputRate: '', outputRate: '',
  cachedInputRate: '', cacheCreationRate: '', effectiveFrom: '',
};

export default function ModelPricesPage() {
  const scope = useControlPlaneScope();
  const queryClient = useQueryClient();
  const [form, setForm] = useState(initialForm);
  const prices = useQuery({ queryKey: ['model-prices', scope.tenant], queryFn: () => fetchModelPrices(scope.tenant) });
  const create = useMutation({
    mutationFn: (price: PriceVersion) => createModelPrice(price, scope.tenant),
    onSuccess: async () => {
      setForm(initialForm);
      await queryClient.invalidateQueries({ queryKey: ['model-prices', scope.tenant] });
      await queryClient.invalidateQueries({ queryKey: ['usage-summary'] });
    },
  });
  const admin = isAdmin();

  function update(key: keyof typeof initialForm, value: string) {
    setForm((current) => ({ ...current, [key]: value }));
  }

  function submit() {
    create.mutate({
      scope: form.scope, tenant: form.scope === 'tenant' ? scope.tenant : undefined,
      modelConfigRef: form.match === 'model_config' ? form.modelConfigRef.trim() : undefined,
      provider: form.match === 'provider_model' ? form.provider.trim() : undefined,
      model: form.match === 'provider_model' ? form.model.trim() : undefined,
      currency: form.currency, inputRate: form.inputRate, outputRate: form.outputRate,
      cachedInputRate: form.cachedInputRate || undefined, cacheCreationRate: form.cacheCreationRate || undefined,
      effectiveFrom: form.effectiveFrom ? new Date(form.effectiveFrom).toISOString() : new Date().toISOString(),
    });
  }

  if (!admin) return <div className="p-6"><h1 className="text-2xl font-semibold">Model prices</h1><p className="mt-3 text-sm text-muted-foreground">Only platform or tenant administrators can manage model prices.</p></div>;

  return <div className="space-y-5 p-6">
    <div><h1 className="text-2xl font-semibold">Model prices</h1><p className="mt-1 text-sm text-muted-foreground">Rates are per million tokens. Each save creates an immutable version; existing calls keep their historical price.</p></div>
    <Card>
      <CardHeader><CardTitle>New price version</CardTitle><CardDescription>Exact model configuration prices take precedence over Provider/Model fallback prices. Zero is a valid free price.</CardDescription></CardHeader>
      <CardContent className="space-y-4">
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <label className="text-sm">Scope<select className="mt-1 w-full rounded border bg-white p-2" value={form.scope} onChange={(e) => update('scope', e.target.value)}><option value="tenant">Tenant</option><option value="platform">Platform default</option></select></label>
          <label className="text-sm">Match<select className="mt-1 w-full rounded border bg-white p-2" value={form.match} onChange={(e) => update('match', e.target.value)}><option value="provider_model">Provider + model fallback</option><option value="model_config">Exact model configuration</option></select></label>
          {form.match === 'model_config' ? <label className="text-sm lg:col-span-2">Model config ref<Input className="mt-1" placeholder="default/my-model" value={form.modelConfigRef} onChange={(e) => update('modelConfigRef', e.target.value)} /></label> : <>
            <label className="text-sm">Provider<Input className="mt-1" placeholder="openai" value={form.provider} onChange={(e) => update('provider', e.target.value)} /></label>
            <label className="text-sm">Model<Input className="mt-1" placeholder="gpt-4o" value={form.model} onChange={(e) => update('model', e.target.value)} /></label>
          </>}
          <label className="text-sm">Currency<select className="mt-1 w-full rounded border bg-white p-2" value={form.currency} onChange={(e) => update('currency', e.target.value)}><option>USD</option><option>CNY</option></select></label>
          <label className="text-sm">Effective from (optional)<Input className="mt-1" type="datetime-local" value={form.effectiveFrom} onChange={(e) => update('effectiveFrom', e.target.value)} /></label>
        </div>
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <Rate label="Input rate *" value={form.inputRate} onChange={(value) => update('inputRate', value)} />
          <Rate label="Output rate *" value={form.outputRate} onChange={(value) => update('outputRate', value)} />
          <Rate label="Cached input rate" value={form.cachedInputRate} onChange={(value) => update('cachedInputRate', value)} />
          <Rate label="Cache creation rate" value={form.cacheCreationRate} onChange={(value) => update('cacheCreationRate', value)} />
        </div>
        {create.error instanceof Error && <p role="alert" className="text-sm text-destructive">{create.error.message}</p>}
        <Button disabled={create.isPending || !form.inputRate || !form.outputRate || (form.match === 'model_config' ? !form.modelConfigRef.trim() : !form.provider.trim() || !form.model.trim())} onClick={submit}>{create.isPending ? 'Saving…' : 'Create version'}</Button>
      </CardContent>
    </Card>
    <Card>
      <CardHeader><CardTitle>Price versions</CardTitle><CardDescription>Platform defaults and prices visible to this tenant.</CardDescription></CardHeader>
      <CardContent>{prices.isLoading ? <p>Loading…</p> : !prices.data?.items.length ? <p className="text-sm text-muted-foreground">No prices configured.</p> : <div className="overflow-x-auto"><table className="w-full text-xs">
        <thead><tr className="border-b text-left text-muted-foreground"><th className="py-2">Target</th><th>Scope</th><th>Currency</th><th>Input</th><th>Output</th><th>Cached</th><th>Cache creation</th><th>Effective from</th></tr></thead>
        <tbody>{prices.data.items.map((price) => <tr key={price.id} className="border-b last:border-0">
          <td className="py-3 font-medium">{price.modelConfigRef || `${price.provider}/${price.model}`}</td><td>{price.scope}{price.tenant ? ` · ${price.tenant}` : ''}</td><td>{price.currency}</td><td>{price.inputRate}</td><td>{price.outputRate}</td><td>{price.cachedInputRate || 'input rate'}</td><td>{price.cacheCreationRate || 'input rate'}</td><td>{new Date(price.effectiveFrom).toLocaleString()}</td>
        </tr>)}</tbody>
      </table></div>}</CardContent>
    </Card>
  </div>;
}

function Rate({ label, value, onChange }: { label: string; value: string; onChange: (value: string) => void }) {
  return <label className="text-sm">{label}<Input className="mt-1" type="number" min="0" step="any" placeholder="0" value={value} onChange={(e) => onChange(e.target.value)} /></label>;
}
