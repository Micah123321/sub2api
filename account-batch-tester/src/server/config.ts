import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { z } from 'zod'
import { DEFAULT_TRIAL_CONCURRENCY, MAX_TRIAL_CONCURRENCY } from '../shared/free-trial.js'

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..')
const developmentSecret = 'development-only-change-me-32-bytes'
const envSchema = z.object({
  NODE_ENV: z.enum(['development', 'test', 'production']).default('development'),
  HOST: z.string().default('127.0.0.1'),
  PORT: z.coerce.number().int().min(1).max(65535).default(3180),
  SUB2API_BASE_URL: z.string().url().default('http://127.0.0.1:8080'),
  XBOARD_REWARDS_TOKEN: z.string().max(512).refine(value => value === '' || (!/\s/.test(value) && /^[A-Za-z0-9._~+/-]{32,}={0,2}$/.test(value)), 'XBOARD_REWARDS_TOKEN must contain at least 32 token characters').default(''),
  XBOARD_REWARDS_ADMIN_API_KEY: z.string().max(4096).refine(value => !/[\s\x00-\x1f\x7f]/.test(value), 'XBOARD_REWARDS_ADMIN_API_KEY must be a single header value').default(''),
  PLUGIN_SECRET: z.string().min(32).default(developmentSecret),
  TRUST_PROXY: z.string().default('false'),
  SQLITE_PATH: z.string().default(path.join(projectRoot, 'data', 'plugin.sqlite')),
  COOKIE_SECURE: z.enum(['true', 'false']).default('false'),
  SESSION_TTL_HOURS: z.coerce.number().positive().default(24),
  UPSTREAM_TIMEOUT_MS: z.coerce.number().int().min(1000).default(30000),
  TEST_TIMEOUT_MS: z.coerce.number().int().min(1000).default(45000),
  MAX_TEST_CONCURRENCY: z.coerce.number().int().min(1).max(50).default(10),
  FREE_AUTO_ACTIVE_ENABLED: z.enum(['true', 'false']).default('true'),
  FREE_AUTO_ACTIVE_INTERVAL_HOURS: z.coerce.number().positive().default(12),
  FREE_AUTO_ACTIVE_COOLDOWN_HOURS: z.coerce.number().positive().default(48),
  FREE_AUTO_ACTIVE_START_DELAY_SECONDS: z.coerce.number().nonnegative().default(60),
  FREE_AUTO_ACTIVE_CONCURRENCY: z.coerce.number().int().min(1).max(10).default(1),
  FREE_AUTO_ACTIVE_MODEL: z.string().min(1).default('gpt-5.6-terra'),
  FREE_AUTO_ACTIVE_CONTEXT_CHARS: z.coerce.number().int().min(1000).max(200000).optional(),
  FREE_AUTO_ACTIVE_CONTEXT_TOKENS: z.coerce.number().int().min(1000).max(200000).optional(),
  PLUS_RATE_LIMIT_REFRESH_ENABLED: z.enum(['true', 'false']).default('true'),
  PLUS_RATE_LIMIT_REFRESH_INTERVAL_HOURS: z.coerce.number().positive().default(2),
  PLUS_RATE_LIMIT_REFRESH_START_DELAY_SECONDS: z.coerce.number().nonnegative().default(120),
  PLUS_RATE_LIMIT_REFRESH_CONCURRENCY: z.coerce.number().int().min(1).max(10).default(1),
  PLUS_RATE_LIMIT_REFRESH_MODEL: z.string().min(1).default('gpt-6-astra'),
  FREE_TRIAL_PYTHON: z.string().min(1).default('python3'),
  FREE_TRIAL_CONCURRENCY: z.coerce.number().int().min(1).max(MAX_TRIAL_CONCURRENCY).default(DEFAULT_TRIAL_CONCURRENCY),
  FREE_TRIAL_MAX_CONCURRENCY: z.coerce.number().int().min(1).max(MAX_TRIAL_CONCURRENCY).default(MAX_TRIAL_CONCURRENCY),
  PLUS_USAGE_ALERTS_ENABLED: z.enum(['true', 'false']).default('true'),
  PLUS_USAGE_ALERTS_INTERVAL_MINUTES: z.coerce.number().min(1).max(1440).default(10),
  PLUS_USAGE_ALERTS_START_DELAY_SECONDS: z.coerce.number().min(0).max(3600).default(30),
  PLUS_EXPIRY_ENABLED: z.enum(['true', 'false']).default('true'),
  PLUS_EXPIRY_INTERVAL_MINUTES: z.coerce.number().positive().default(10),
  PLUS_EXPIRY_START_DELAY_SECONDS: z.coerce.number().nonnegative().default(30),
  PLUS_EXPIRY_FREE_MODELS: z.string().min(1).default('codex-auto-review,gpt-5.4-mini,gpt-5.5,gpt-5.6-luna,gpt-5.6-terra,gpt-6-luna,gpt-reserve').refine(value => value.split(',').every(model => /^[a-z0-9][a-z0-9._-]*$/i.test(model.trim())), 'Free models must be explicit model names')
})

const parsed = envSchema.parse(process.env)
export function validateProductionSecret(nodeEnv: string, secret: string): void {
  if (nodeEnv === 'production' && secret === developmentSecret) throw new Error('PLUGIN_SECRET must be explicitly configured in production')
}
validateProductionSecret(parsed.NODE_ENV, parsed.PLUGIN_SECRET)
const upstreamRoot = parsed.SUB2API_BASE_URL.replace(/\/+$/, '').replace(/\/api\/v1$/, '')
const trustProxy = parsed.TRUST_PROXY === 'false' ? false : parsed.TRUST_PROXY.split(',').map((value) => value.trim()).filter(Boolean)
const freeAutoActiveContextChars = parsed.FREE_AUTO_ACTIVE_CONTEXT_CHARS ?? parsed.FREE_AUTO_ACTIVE_CONTEXT_TOKENS ?? 50000
export const config = {
  ...parsed,
  upstreamApiBase: upstreamRoot + '/api/v1',
  cookieSecure: parsed.COOKIE_SECURE === 'true',
  trustProxy,
  freeAutoActiveEnabled: parsed.FREE_AUTO_ACTIVE_ENABLED === 'true',
  freeAutoActiveIntervalMs: parsed.FREE_AUTO_ACTIVE_INTERVAL_HOURS * 60 * 60 * 1000,
  freeAutoActiveCooldownMs: parsed.FREE_AUTO_ACTIVE_COOLDOWN_HOURS * 60 * 60 * 1000,
  freeAutoActiveStartDelayMs: parsed.FREE_AUTO_ACTIVE_START_DELAY_SECONDS * 1000,
  freeAutoActiveContextChars,
  plusRateLimitRefreshEnabled: parsed.PLUS_RATE_LIMIT_REFRESH_ENABLED === 'true',
  plusRateLimitRefreshIntervalMs: parsed.PLUS_RATE_LIMIT_REFRESH_INTERVAL_HOURS * 60 * 60 * 1000,
  plusRateLimitRefreshStartDelayMs: parsed.PLUS_RATE_LIMIT_REFRESH_START_DELAY_SECONDS * 1000,
  plusUsageAlertsEnabled: parsed.PLUS_USAGE_ALERTS_ENABLED === 'true',
  plusUsageAlertsIntervalMs: parsed.PLUS_USAGE_ALERTS_INTERVAL_MINUTES * 60_000,
  plusUsageAlertsStartDelayMs: parsed.PLUS_USAGE_ALERTS_START_DELAY_SECONDS * 1000,
  plusExpiryEnabled: parsed.PLUS_EXPIRY_ENABLED === 'true',
  plusExpiryIntervalMs: parsed.PLUS_EXPIRY_INTERVAL_MINUTES * 60_000,
  plusExpiryStartDelayMs: parsed.PLUS_EXPIRY_START_DELAY_SECONDS * 1000,
  plusExpiryFreeModels: Array.from(new Set(parsed.PLUS_EXPIRY_FREE_MODELS.split(',').map(model => model.trim()))),
  projectRoot,
  webRoot: path.join(projectRoot, 'dist', 'web')
}
