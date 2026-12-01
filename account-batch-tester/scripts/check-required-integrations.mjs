import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const rules = [
  ['server/app.js', ['registerXboardRewardsRoutes(app)', './xboard-rewards.js', 'registerPublicPricingRoutes(app)', 'registerPublicTransparencyRoutes(app)', 'registerAgentRoutes(app)']],
  ['server/xboard-rewards.js', ['/api/integrations/xboard/rewards', '/api/integrations/xboard/rewards/:external_ref', '/api/integrations/xboard/rewards/:external_ref/expire', 'authenticate']],
  ['server/config.js', ['XBOARD_REWARDS_TOKEN', 'XBOARD_REWARDS_ADMIN_API_KEY']],
  ['server/upstream.js', ['xboardRewardsRequest', '/admin/redeem-codes/external-rewards', 'Idempotency-Key', 'EXTERNAL_REWARD_NOT_FOUND']],
  ['server/index.js', ['startPlusUsageAlertsScheduler', 'startPlusExpiryScheduler']],
  ['server/public-transparency.js', ['registerPublicTransparencyRoutes']],
  ['server/plus-usage-monitor.js', ['listUsageOauthAccounts']],
  ['server/free-trial-scans.js', []]
]
const requiredSources = [
  'src/server/xboard-rewards.ts',
  'tests/xboard-rewards.test.ts',
  'tests/check-xboard-rewards-bundle.mjs',
  'tests/team-capacity.test.ts',
  'tests/team-usage.test.ts',
  'tests/plus-dollar-aggregation.test.ts',
  'tests/plus-usage-scheduling.test.ts',
  'tests/free-trial-persistence.test.ts',
  'tests/job-detail-pagination.test.ts',
  'tests/job-history-pagination.test.ts'
]
for (const file of requiredSources) {
  assert.ok(fs.existsSync(path.join(root, file)), 'Required regression source missing: ' + file)
}
for (const [file, needles] of rules) {
  const full = path.join(root, 'dist', file)
  assert.ok(fs.existsSync(full), 'Required production module missing: ' + file)
  const text = fs.readFileSync(full, 'utf8')
  for (const needle of needles) assert.ok(text.includes(needle), file + ' missing contract: ' + needle)
}
console.log(JSON.stringify({ required_integrations: 'present', checked_modules: rules.length }))
