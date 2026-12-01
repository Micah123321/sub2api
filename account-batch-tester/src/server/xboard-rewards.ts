import { createHash, timingSafeEqual } from 'node:crypto'
import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify'
import { z } from 'zod'
import { config } from './config.js'
import { UpstreamError, xboardRewardsRequest } from './upstream.js'

export const externalRefSchema = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$/).refine(value => !/\s/.test(value))
export const rewardAmountSchema = z.string().regex(/^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$/).refine(value => {
  if (/\s/.test(value) || !/^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$/.test(value)) return false
  const [whole = '', fraction = ''] = value.split('.')
  const cents = BigInt(whole) * 100n + BigInt(fraction.padEnd(2, '0'))
  return cents > 0n && cents <= 100_000_000n
}, 'amount_usd must be greater than zero and at most 1000000 USD, with at most 2 decimal places')
const issueSchema = z.object({ external_ref: externalRefSchema, amount_usd: rewardAmountSchema }).strict()
const resultSchema = z.object({
  external_ref: externalRefSchema, id: z.number().int().positive().max(Number.MAX_SAFE_INTEGER),
  code: z.string().min(1).max(128), type: z.literal('balance'),
  value: z.number().positive().max(1_000_000), status: z.enum(['unused', 'used', 'expired']),
  expires_at: z.string().datetime({ offset: true }).nullable(), used_at: z.string().datetime({ offset: true }).nullable()
})

async function authenticate(request: FastifyRequest, reply: FastifyReply): Promise<void> {
  reply.header('Cache-Control', 'no-store')
  if (!config.XBOARD_REWARDS_TOKEN || !config.XBOARD_REWARDS_ADMIN_API_KEY) {
    throw new UpstreamError('Xboard rewards integration is not configured', 503, 'XBOARD_REWARDS_UNAVAILABLE')
  }
  const header = request.headers.authorization ?? ''
  const candidate = /^Bearer ([A-Za-z0-9._~+/-]+={0,2})$/i.exec(header)?.[1] ?? ''
  const digest = (value: string) => createHash('sha256').update(value).digest()
  // Hash both values to a fixed length before the constant-time comparison.
  if (!timingSafeEqual(digest(candidate), digest(config.XBOARD_REWARDS_TOKEN))) {
    reply.header('WWW-Authenticate', 'Bearer')
    throw new UpstreamError('Invalid integration credentials', 401, 'XBOARD_REWARDS_AUTH_REQUIRED')
  }
}

async function reward(ref: string, amount?: string, action?: 'expire') {
  const parsed = resultSchema.safeParse(await xboardRewardsRequest<unknown>(ref, amount, action))
  if (!parsed.success || parsed.data.external_ref !== ref || (amount !== undefined && parsed.data.value !== Number(amount)) || (action === 'expire' && parsed.data.status !== 'expired')) {
    throw new UpstreamError('Invalid upstream reward response', 502, 'XBOARD_REWARDS_INVALID_RESPONSE')
  }
  return { code: 0, data: parsed.data }
}

export async function registerXboardRewardsRoutes(app: FastifyInstance): Promise<void> {
  // No request or response payload logging on credential-bearing issuance routes.
  app.post('/api/integrations/xboard/rewards', { bodyLimit: 4096, logLevel: 'silent', onRequest: authenticate }, async request => {
    const input = issueSchema.parse(request.body)
    return reward(input.external_ref, input.amount_usd)
  })
  app.get('/api/integrations/xboard/rewards/:external_ref', { logLevel: 'silent', onRequest: authenticate }, async request => {
    const { external_ref: ref } = z.object({ external_ref: externalRefSchema }).parse(request.params)
    return reward(ref)
  })
  app.post('/api/integrations/xboard/rewards/:external_ref/expire', { bodyLimit: 4096, logLevel: 'silent', onRequest: authenticate }, async request => {
    const { external_ref: ref } = z.object({ external_ref: externalRefSchema }).parse(request.params)
    z.undefined().parse(request.body)
    z.object({}).strict().parse(request.query)
    return reward(ref, undefined, 'expire')
  })
}
