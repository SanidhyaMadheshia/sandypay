// Real-browser test of checkout.js: the demo merchant opens the modal, the customer pays
// with a 3DS card (wrong OTP first), and the merchant verifies on its server.
//   node scripts/e2e_checkout.mjs   (needs serve, reconcile, notify, and scripts/demo_merchant.py running)
import { chromium } from 'playwright-core';

const shot = (page, name) => page.screenshot({ path: `docs/screenshots/${name}.png` });
const browser = await chromium.launch({ executablePath: '/usr/bin/google-chrome', headless: true });
const page = await browser.newPage({ viewport: { width: 1100, height: 820 } });
const fail = (msg) => { console.error('FAIL', msg); process.exitCode = 1; };

try {
  await page.goto('http://127.0.0.1:3000');
  await page.click('#buy');
  const frame = page.frameLocator('iframe[title="SandyPay checkout"]');
  await frame.locator('#method').waitFor();
  await shot(page, '11-checkoutjs-modal');

  // Card 3DS inside the modal.
  await frame.locator('#method').selectOption('card');
  await frame.locator('#instrument').fill('tok_3ds');
  await frame.locator('#pay').click();
  await frame.locator('input[name="otp"]').waitFor();

  await frame.locator('input[name="otp"]').fill('000000');
  await frame.locator('button[type="submit"]').click();
  await frame.getByText('attempt(s) left').waitFor();
  console.log('PASS wrong OTP shows retries in the modal');
  await shot(page, '12-checkoutjs-otp-retry');

  await frame.locator('input[name="otp"]').fill('123456');
  await frame.locator('button[type="submit"]').click();

  await page.locator('#log').getByText('SEAT CONFIRMED').waitFor({ timeout: 15000 });
  console.log('PASS onSuccess fired and the merchant server verified the payment');
  const log = await page.locator('#log').textContent();
  if (await page.locator('iframe[title="SandyPay checkout"]').count() !== 0) fail('modal did not close');
  else console.log('PASS modal closed after success');
  await shot(page, '13-checkoutjs-confirmed');
  console.log('--- merchant log ---\n' + log.trim());
} catch (e) {
  fail(e.message);
  await shot(page, 'e2e-failure');
} finally {
  await browser.close();
}