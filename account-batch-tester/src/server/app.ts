import fs from 'node:fs'
import cookie from '@fastify/cookie'
import helmet from '@fastify/helmet'
import rateLimit from '@fastify/rate-limit'
import fastify, { type FastifyInstance } from 'fastify'
import staticPlugin from '@fastify/static'
import { ZodError } from 'zod'
import { config } from './config.js'
import { registerAuthRoutes } from './auth.js'
import { registerAgentRoutes } from './agent-routes.js'
import { registerApiRoutes } from './routes.js'
import { registerPublicPricingRoutes } from './public-pricing.js'
import { registerPublicTransparencyRoutes } from './public-transparency.js'
import { UpstreamError } from './upstream.js'
import { registerXboardRewardsRoutes } from './xboard-rewards.js'

export async function buildApp(): Promise<FastifyInstance> {
  const app = fastify({ routerOptions: { maxParamLength: 200 }, logger: { redact: ['req.headers.authorization', 'req.headers["x-api-key"]'] }, trustProxy: config.trustProxy })
  await app.register(cookie)
  await app.register(rateLimit, { max: 120, timeWindow: '1 minute' })
  // The main console embeds this sidecar from a separate, explicitly trusted origin.
  // CSP enforces the allowlist; SAMEORIGIN would conflict with that embedding.
  await app.register(helmet, { xFrameOptions: false, contentSecurityPolicy: { directives: {
    frameAncestors: ["'self'", 'https://codex.ccbvv.com'],
    defaultSrc: ["'self'"],
    scriptSrc: ["'self'", 'https://challenges.cloudflare.com', 'https://turing.captcha.qcloud.com', 'https://ca.turing.captcha.qcloud.com', 'https://o.alicdn.com'],
    styleSrc: ["'self'", "'unsafe-inline'"], imgSrc: ["'self'", 'data:', 'https:'],
    connectSrc: ["'self'", 'https://challenges.cloudflare.com', 'https://*.captcha.qcloud.com', 'https://*.aliyuncs.com'],
    frameSrc: ["'self'", 'https://challenges.cloudflare.com', 'https://*.captcha.qcloud.com', 'https://*.aliyun.com'],
    ...(config.cookieSecure ? {} : { upgradeInsecureRequests: null })
  } } })
  app.addHook('onRequest', async (request, reply) => {
    if (request.headers['sec-fetch-site'] === 'cross-site' && !['GET', 'HEAD', 'OPTIONS'].includes(request.method)) {
      return reply.code(403).send({ error: { code: 'CROSS_SITE_REJECTED', message: '拒绝跨站请求' } })
    }
  })
  app.setErrorHandler((error, _request, reply) => {
    if (error instanceof ZodError) return reply.code(400).send({ error: { code: 'VALIDATION_ERROR', message: error.issues[0]?.message ?? '请求参数错误' } })
    if (error instanceof UpstreamError) return reply.code(error.status).send({ error: { code: error.code ?? 'UPSTREAM_ERROR', message: error.message } })
    const statusCode = (error as { statusCode?: number }).statusCode
    if (statusCode && statusCode >= 400 && statusCode < 500) return reply.code(statusCode).send({ error: { code: statusCode === 429 ? 'RATE_LIMITED' : 'REQUEST_REJECTED', message: error instanceof Error ? error.message : '请求被拒绝' } })
    app.log.error(error)
    return reply.code(500).send({ error: { code: 'INTERNAL_ERROR', message: '插件服务发生内部错误' } })
  })
  await registerPublicPricingRoutes(app)
  await registerPublicTransparencyRoutes(app)
  await registerAuthRoutes(app)
  await registerApiRoutes(app)
  await registerAgentRoutes(app)
  await registerXboardRewardsRoutes(app)
  app.get('/api/health', async () => ({ ok: true, upstream: config.upstreamApiBase }))
  if (fs.existsSync(config.webRoot)) {
    await app.register(staticPlugin, { root: config.webRoot })
    app.setNotFoundHandler((request, reply) => request.url.startsWith('/api/') ? reply.code(404).send({ error: { code: 'NOT_FOUND', message: '接口不存在' } }) : reply.sendFile('index.html'))
  }
  return app
}
