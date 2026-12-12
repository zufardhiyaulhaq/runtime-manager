import { defineConfig, devices } from '@playwright/test'

// The browser e2e. The Go subtest TestE2EUI (test/e2e) starts the server and
// runs this with RM_BASE_URL and RM_E2E_CLUSTER set. It is not a Vitest test.
const baseURL = process.env.RM_BASE_URL
if (!baseURL) throw new Error('RM_BASE_URL is not set. Run the e2e with make e2e.')

export default defineConfig({
  testDir: 'e2e',
  // Install and uninstall wait for real ArgoCD syncs.
  timeout: 20 * 60 * 1000,
  expect: { timeout: 15 * 1000 },
  retries: 0,
  workers: 1,
  forbidOnly: !!process.env.CI,
  reporter: [['list'], ['html', { outputFolder: 'e2e-results/report', open: 'never' }]],
  outputDir: 'e2e-results/traces',
  use: {
    baseURL,
    headless: true,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
})
