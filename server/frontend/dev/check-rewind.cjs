// Run with Playwright available on NODE_PATH and a live HLS player or embed URL.
const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')

async function check() {
  const browser = await chromium.launch({ ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : { channel: 'chrome' }), args: ['--mute-audio'] })
  try {
    const page = await browser.newPage({ viewport: { width: 320, height: 640 } })
    await page.goto(process.argv[2], { waitUntil: 'domcontentloaded' })
    const button = name => page.getByRole('button', { name, exact: true }).first()
    const video = page.locator('video')
    const time = () => video.evaluate(v => v.currentTime)
    await button('Play').click()
    await page.waitForFunction(() => {
      const v = document.querySelector('video')
      return !v.paused && v.readyState >= 3 && Array.from({ length: v.buffered.length }, (_, i) => i)
        .some(i => v.currentTime - v.buffered.start(i) > 6 && v.currentTime < v.buffered.end(i))
    }, null, { timeout: 35000 })
    await video.hover()
    // Measure the seek at click time, excluding pointer travel and layout waits.
    await page.evaluate(() => {
      const v = document.querySelector('video')
      document.addEventListener('click', () => {
        window.beforeSeek = v.currentTime
        v.addEventListener('seeking', () => { window.afterSeek = v.currentTime }, { once: true })
      }, { capture: true, once: true })
    })
    await button('Rewind 5 seconds').click({ timeout: 3000 })
    await page.waitForFunction(() => window.afterSeek !== undefined, null, { timeout: 3000 })
    const [before, after] = await page.evaluate(() => [window.beforeSeek, window.afterSeek])
    assert(before - after > 4 && before - after < 5.5, JSON.stringify({ before, after }))
    await page.waitForTimeout(3300)
    const resumed = await time()
    assert(resumed > after + 2 && resumed < after + 4.5, JSON.stringify({ after, resumed }))
    await video.hover({ position: { x: 25, y: 50 } })
    await button('Pause').click({ timeout: 3000 })
    const slider = page.getByRole('slider', { name: 'Live timeline' })
    await page.waitForFunction(() => document.querySelector('video').paused)
    const paused = await time()
    await slider.press('Home')
    const oldest = await time()
    assert(oldest < paused && await video.evaluate(v => v.paused), JSON.stringify({ oldest, paused }))
    await button('Jump to live').click()
    await page.waitForFunction(t => {
      const v = document.querySelector('video')
      return !v.paused && v.currentTime > t && v.readyState >= 3
    }, resumed, { timeout: 8000 })
    assert(await button('Fullscreen').evaluate(b => b.getBoundingClientRect().right <= innerWidth))
    console.log({ before, after, resumed, paused, oldest, live: await time() })
  } finally { await browser.close() }
}

check().catch(error => { console.error(error); process.exitCode = 1 })
