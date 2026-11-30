import 'dotenv/config'
import { buildApp } from './app.js'
import { config } from './config.js'
import { listRunnableJobIds, recoverInterruptedJobs } from './database.js'
import { startFreeAutoActiveScheduler } from './free-auto-active.js'
import { enqueueJob } from './job-runner.js'
import { startPlusRateLimitRefreshScheduler } from './plus-rate-limit-refresh.js'
import { startPlusExpiryScheduler, stopPlusExpiryScheduler } from './plus-expiry.js'

import { startPlusUsageAlertsScheduler, stopPlusUsageAlertsScheduler } from './plus-usage-alerts.js'

recoverInterruptedJobs()
const app = await buildApp()
app.addHook('onClose', async () => { stopPlusExpiryScheduler(); await stopPlusUsageAlertsScheduler() })
await app.listen({ host: config.HOST, port: config.PORT })
for (const jobId of listRunnableJobIds()) enqueueJob(jobId)
startFreeAutoActiveScheduler()
startPlusRateLimitRefreshScheduler()
startPlusExpiryScheduler()
startPlusUsageAlertsScheduler()
