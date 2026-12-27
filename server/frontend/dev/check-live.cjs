// Run with Playwright available on NODE_PATH and a live video player URL.
// Delay the transport chunk to force Play to race the initial attachment.
const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')

async function check() {
  const browser = await chromium.launch({ ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : { channel: 'chrome' }), args: ['--mute-audio'] })
  try {
    const page = await browser.newPage()
    await page.route('**/assets/transports-*.js', async route => {
      await new Promise(resolve => setTimeout(resolve, 1200))
      await route.continue()
    })
    await page.goto(process.argv[2], { waitUntil: 'domcontentloaded' })
    await page.getByRole('button', { name: 'Play', exact: true }).first().click()
    await page.waitForFunction(() => {
      const video = document.querySelector('video')
      return video?.readyState >= 3 && video.getVideoPlaybackQuality().totalVideoFrames > 5
    }, null, { timeout: 20000 })
    const sample = () => page.locator('video').evaluate(video => ({
      frames: video.getVideoPlaybackQuality().totalVideoFrames,
      time: video.currentTime,
      width: video.videoWidth,
    }))
    const first = await sample()
    await page.waitForTimeout(15000)
    const last = await sample()
    console.log({ first, last })
    assert(last.width > 0 && last.time - first.time > 12 && last.frames > first.frames)
  } finally {
    await browser.close()
  }
}

check().catch(error => { console.error(error); process.exitCode = 1 })
