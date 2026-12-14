/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { z } from 'zod'

const catalogPrice = z.object({
  modelId: z.string(),
  quoteId: z.string().optional(),
  direction: z.enum(['input', 'output']).optional(),
  params: z.record(z.string(), z.unknown()),
  unit: z.string(),
  procurementCny: z.number().nonnegative(),
  retailCny: z.number().nonnegative(),
  officialCny: z.number().positive(),
  procurementZhe: z.number().nonnegative(),
  retailZhe: z.number().nonnegative().lt(10),
  laneId: z.string().max(500),
  nativeQuantity: z.number().positive().optional(),
  retailTotalCny: z.number().nonnegative().optional(),
  procurementTotalCny: z.number().nonnegative().optional(),
  officialTotalCny: z.number().positive().optional(),
  source: z.string().url().startsWith('https://'),
  officialConditions: z.string().optional(),
  rateVerifiedAt: z.string(),
})

// Snapshot() includes a second, token-only format from the supplemental
// approval. Parse decimal strings strictly for display. Never use these
// display numbers as a quote or a price update.
const decimalAmount = z
  .string()
  .regex(/^(?:0|[1-9]\d*)(?:\.\d+)?$/)
  .transform(Number)
  .pipe(z.number().finite().nonnegative())

const supplementalPrice = catalogPrice
  .pick({
    modelId: true,
    params: true,
    laneId: true,
    source: true,
    officialConditions: true,
  })
  .extend({
    direction: z.enum(['input', 'output']),
    procurementCny: decimalAmount,
    retailCny: decimalAmount,
    officialCny: decimalAmount.pipe(z.number().positive()),
    procurementTotalCny: decimalAmount,
    retailTotalCny: decimalAmount,
    officialTotalCny: decimalAmount.pipe(z.number().positive()),
    officialCheckedAt: z.iso.date(),
    retailPolicy: z.literal('cost_plus_20').optional(),
  })
  .refine(
    (row) =>
      row.procurementCny < row.retailCny &&
      (row.retailCny <= row.officialCny || row.retailPolicy === 'cost_plus_20')
  )
  .transform((row): z.output<typeof catalogPrice> => ({
    ...row,
    unit: 'CNY / million tokens',
    procurementZhe: (row.procurementCny / row.officialCny) * 10,
    retailZhe: (row.retailCny / row.officialCny) * 10,
    rateVerifiedAt: row.officialCheckedAt,
  }))

const catalogModel = z.object({
  id: z.string().max(256).startsWith('ycapi-'),
  upstreamModelId: z.string().min(1).max(250),
  upstreamPublicId: z.string().optional(),
  kind: z.enum(['image', 'video', 'text', 'audio']),
  name: z.string().max(512),
  catalogName: z.string().optional(),
  nameEn: z.string().optional(),
  nameZh: z.string().optional(),
  provider: z.string().max(128),
  description: z.string(),
  descriptionEn: z.string().optional(),
  descriptionZh: z.string().optional(),
  inputHintZh: z.string().optional(),
  catalogBillingMode: z.string().max(128),
  catalogBillingUnit: z.string().max(128),
  iconKey: z.string().optional(),
  tags: z.array(z.string()),
  capabilities: z.array(z.string()),
  maxPromptChars: z.number().nonnegative().optional(),
  paramSchema: z.record(z.string(), z.unknown()),
  linkages: z.array(z.unknown()),
  frameReferenceExclusive: z.boolean().optional(),
  retailOffers: z.array(
    z.object({ id: z.string(), params: z.record(z.string(), z.unknown()) })
  ),
  priceRows: z.array(catalogPrice).optional(),
})

const supplementalTextModel = catalogModel
  .extend({
    kind: z.literal('text'),
    provider: catalogModel.shape.provider.default(''),
    description: catalogModel.shape.description.default(''),
    catalogBillingMode: z.literal('token_metered').default('token_metered'),
    catalogBillingUnit: z.literal('token').default('token'),
    tags: catalogModel.shape.tags.default([]),
    capabilities: catalogModel.shape.capabilities.default([]),
    linkages: catalogModel.shape.linkages.default([]),
    priceRows: z.array(supplementalPrice).length(2),
  })
  .refine(
    (model) =>
      model.priceRows.every((row) => row.modelId === model.upstreamModelId) &&
      new Set(model.priceRows.map((row) => row.direction)).size === 2
  )

export const ycapiModelSchema = z.union([catalogModel, supplementalTextModel])

export const ycapiCatalogSchema = z.object({
  schema: z.literal(1),
  version: z.string(),
  checkedAt: z.string(),
  count: z.number(),
  priceRows: z.number(),
  mode: z.literal('local-preview'),
  generationEnabled: z.literal(false),
  officialUsdCny: z.number().positive(),
  exclusions: z.array(
    z.object({ id: z.string(), upstreamModelId: z.string() })
  ),
  models: z.array(ycapiModelSchema),
})
export type YcapiModel = z.infer<typeof ycapiModelSchema>
export type YcapiCatalog = z.infer<typeof ycapiCatalogSchema>
export type QuotePreview = {
  modelId: string
  specId: string
  retailCny: string
  procurementCny: string
  officialCny: string
  fingerprint: string
  endpoint: string
  upstreamBody: Record<string, unknown>
  generationEnabled: false
  estimated: boolean
}
