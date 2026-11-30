import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify'
import { z } from 'zod'
import type { PluginRole, SessionInfo, UpstreamUser } from '../shared/types.js'
import { config } from './config.js'
import { audit, createLoginChallenge, createSession, deleteLoginChallenge, getLoginChallenge, getSession, isAgentUser, revokeSession, updateSessionUser, type SessionRecord } from './database.js'
import { upstream, UpstreamError } from './upstream.js'

const loginSchema = z.object({
  email: z.string().email(), password: z.string().min(1),
  turnstile_token: z.string().optional(), tencent_captcha_ticket: z.string().optional(), tencent_captcha_randstr: z.string().optional()
})
const twoFactorSchema = z.object({ challenge_id: z.string().min(20), totp_code: z.string().regex(/^\d{6}$/) })

function cookieOptions() {
  return { path: '/', httpOnly: true, sameSite: 'strict' as const, secure: config.cookieSecure, maxAge: Math.round(config.SESSION_TTL_HOURS * 3600) }
}
function pluginRole(user: UpstreamUser): PluginRole | null {
  if (user.status === 'disabled') return null
  if (user.role === 'admin') return 'admin'
  return isAgentUser(user.id) ? 'agent' : null
}
function assertAuthorized(user: UpstreamUser): PluginRole {
  const role = pluginRole(user)
  if (!role) throw new UpstreamError('仅允许状态正常的管理员或已授权业务代理登录', 403, 'PLUGIN_ACCESS_REQUIRED')
  return role
}
function sessionInfo(user: UpstreamUser): SessionInfo {
  const role = assertAuthorized(user)
  return { authenticated: true, user, plugin_role: role, is_agent: isAgentUser(user.id) }
}
export function currentSession(request: FastifyRequest): SessionRecord | null { return getSession(request.cookies.sid) }
async function verifiedSession(request: FastifyRequest): Promise<SessionRecord | null> {
  const session = currentSession(request)
  if (!session) return null
  try {
    const user = await upstream.currentUser(session.idHash)
    if (user.id !== session.user.id) {
      revokeSession(session.idHash)
      throw new UpstreamError('插件会话身份已变化，请重新登录', 401, 'AUTH_REQUIRED')
    }
    updateSessionUser(session.idHash, user)
    return { ...session, user }
  } catch (error) {
    if (error instanceof UpstreamError && error.status === 401) revokeSession(session.idHash)
    throw error
  }
}
export async function requireSession(request: FastifyRequest, reply: FastifyReply): Promise<FastifyReply | void> {
  const session = await verifiedSession(request)
  if (!session) return reply.code(401).send({ error: { code: 'AUTH_REQUIRED', message: '请先登录' } })
  if (!pluginRole(session.user)) return reply.code(403).send({ error: { code: 'PLUGIN_ACCESS_REQUIRED', message: '当前用户未被授权访问插件' } })
}
export async function requireAdmin(request: FastifyRequest, reply: FastifyReply): Promise<FastifyReply | void> {
  const session = await verifiedSession(request)
  if (!session) return reply.code(401).send({ error: { code: 'AUTH_REQUIRED', message: '请先登录' } })
  if (session.user.role !== 'admin' || session.user.status === 'disabled') return reply.code(403).send({ error: { code: 'ADMIN_REQUIRED', message: '需要管理员权限' } })
}

export async function registerAuthRoutes(app: FastifyInstance): Promise<void> {
  app.get('/api/session/config', async () => {
    const settings = await upstream.publicSettings()
    return {
      turnstile_enabled: settings.turnstile_enabled === true,
      turnstile_site_key: String(settings.turnstile_site_key ?? ''),
      tencent_captcha_enabled: settings.tencent_captcha_enabled === true,
      tencent_captcha_app_id: String(settings.tencent_captcha_app_id ?? ''),
      tencent_captcha_region: String(settings.tencent_captcha_region ?? 'cn'),
      aliyun_captcha_enabled: settings.aliyun_captcha_enabled === true,
      aliyun_captcha_scene_id: String(settings.aliyun_captcha_scene_id ?? ''),
      aliyun_captcha_prefix: String(settings.aliyun_captcha_prefix ?? ''),
      aliyun_captcha_region: String(settings.aliyun_captcha_region ?? 'cn')
    }
  })

  app.post('/api/session/login', { config: { rateLimit: { max: 10, timeWindow: '1 minute' } } }, async (request, reply) => {
    const body = loginSchema.parse(request.body)
    const result = await upstream.login(body)
    if ('temp_token' in result) {
      const challengeId = createLoginChallenge(result.temp_token, result.user_email_masked)
      return { requires_2fa: true, challenge_id: challengeId, user_email_masked: result.user_email_masked }
    }
    const info = sessionInfo(result.user)
    const sid = createSession({ user: result.user, accessToken: result.access_token, refreshToken: result.refresh_token, expiresIn: result.expires_in })
    reply.setCookie('sid', sid, cookieOptions())
    audit(result.user.id, 'session.login')
    return info
  })

  app.post('/api/session/2fa', { config: { rateLimit: { max: 10, timeWindow: '1 minute' } } }, async (request, reply) => {
    const body = twoFactorSchema.parse(request.body)
    const challenge = getLoginChallenge(body.challenge_id)
    if (!challenge) return reply.code(400).send({ error: { code: 'CHALLENGE_EXPIRED', message: '二次验证已过期，请重新登录' } })
    const result = await upstream.login2FA(challenge.tempToken, body.totp_code)
    const info = sessionInfo(result.user)
    deleteLoginChallenge(body.challenge_id)
    const sid = createSession({ user: result.user, accessToken: result.access_token, refreshToken: result.refresh_token, expiresIn: result.expires_in })
    reply.setCookie('sid', sid, cookieOptions())
    audit(result.user.id, 'session.login_2fa')
    return info
  })

  app.get('/api/session/me', async (request) => {
    const session = await verifiedSession(request)
    return session ? sessionInfo(session.user) : { authenticated: false }
  })

  app.post('/api/session/logout', async (request, reply) => {
    const session = currentSession(request)
    if (session) {
      await upstream.logout(session.refreshToken)
      revokeSession(session.idHash)
      audit(session.user.id, 'session.logout')
    }
    reply.clearCookie('sid', { path: '/' })
    return { ok: true }
  })
}
