import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

// Each isolated test file owns its database; never delete a workspace database.
const testDirectory = fs.mkdtempSync(path.join(os.tmpdir(), 'sub2api-panel-test-'))
process.env.NODE_ENV = 'test'
process.env.SQLITE_PATH = path.join(testDirectory, 'test.sqlite')
process.env.PLUGIN_SECRET = 'test-secret-at-least-thirty-two-characters'
process.env.SUB2API_BASE_URL = 'http://127.0.0.1:1'
process.env.XBOARD_REWARDS_TOKEN = ''
process.env.XBOARD_REWARDS_ADMIN_API_KEY = ''
process.env.FREE_AUTO_ACTIVE_ENABLED = 'false'
process.env.PLUS_RATE_LIMIT_REFRESH_ENABLED = 'false'
process.env.PLUS_USAGE_ALERTS_ENABLED = 'false'
process.env.PLUS_EXPIRY_ENABLED = 'false'

// Tests must explicitly stub outbound HTTP instead of reaching any live service.
globalThis.fetch = async () => { throw new Error('Unmocked network request in isolated test') }
process.env.FREE_TRIAL_PYTHON = path.join(testDirectory, 'disabled-python')
process.env.COOKIE_SECURE = 'false'
process.env.TRUST_PROXY = 'false'
process.env.MAX_TEST_CONCURRENCY = '10'
process.env.FREE_TRIAL_CONCURRENCY = '10'
process.env.FREE_TRIAL_MAX_CONCURRENCY = '50'
