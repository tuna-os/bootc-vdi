// person.js: the person at the desk. Keys are real key presses on the desk PC;
// buttons are pressed through its browser's debugging port.
const { execFileSync } = require('child_process');
const fs = require('fs');
const path = require('path');
const { chromium } = require('playwright');

const sleep = (s) => new Promise((r) => setTimeout(r, s * 1000));
const keys = (...k) => execFileSync('python3', [process.env.MONITOR, process.env.KEYS, ...k.map((x) => `sendkey ${x}`)]);
const marks = path.join(process.env.out, 'marks.txt');
const newest = () => fs.readdirSync(path.join(process.env.out, 'frames')).sort().pop() || '00000.png';
const mark = (what) => {
  console.log(`scene: ${what} (${newest()})`);
  fs.appendFileSync(marks, `${newest()} ${what}\n`);
};
const sh = (script) => execFileSync('bash', ['-c', `set -euo pipefail; ${script}`], { encoding: 'utf8' }).trim();
const holder = (who) => sh(`kubectl -n "$NS" get leases -o json | jq -r '.items[] | select(.spec.holderIdentity == "${who}") | .metadata.name | ltrimstr("corral-vdi-")'`);
const lease = (vm) => JSON.parse(sh(`kubectl -n "$NS" get lease corral-vdi-${vm} -o json`));
const vmStatus = (vm) => sh(`kubectl -n "$NS" get vm ${vm} -o jsonpath='{.status.printableStatus}'`);
const state = (vm) => JSON.parse(sh('corral bootc-vdi -n "$NS" status --json')).desktops.find((d) => d.vm === vm);

async function until(seconds, what, check) {
  const end = Date.now() + seconds * 1000;
  for (;;) {
    try { if (await check()) return; } catch { /* not yet */ }
    if (Date.now() > end) throw new Error(`${what} did not happen in time`);
    await sleep(3);
  }
}

// The browser of the desk PC begins anew after each person, so connect each time.
async function desk() {
  let page;
  await until(300, 'the browser of the desk PC', async () => {
    const browser = await chromium.connectOverCDP('http://127.0.0.1:9222', { timeout: 5000 });
    page = browser.contexts().flatMap((c) => c.pages()).find((p) => p.url().startsWith('http://10.0.2.2'));
    if (!page) await browser.close();
    return !!page;
  });
  page.setDefaultTimeout(60_000);
  return page;
}

async function signIn(page) {
  await page.locator('input[name=who]').waitFor();
  await sleep(4);
  keys('a', 'n', 'a');
  await sleep(3);
  keys('ret');
  await page.locator('#vdi-pools tbody tr').first().waitFor();
}

// back is for after a long wait: the connection to the browser can be gone, and
// the desk PC can have signed Ana out. Ana signs in again then.
async function back() {
  keys('shift');
  const page = await desk();
  await page.locator('input[name=who], #vdi-mine tbody tr').first().waitFor();
  if (await page.locator('input[name=who]').count()) {
    console.log('the desk PC had signed out; Ana signs in again');
    await signIn(page);
  }
  return page;
}

async function main() {
  let page = await desk();
  await page.locator('input[name=who]').waitFor();
  await sleep(6);
  mark('The desk PC asks who is there');
  await signIn(page);
  await sleep(5);
  mark('Ana signs in');

  await page.locator('#vdi-pools tbody tr').first().getByRole('button', { name: 'Get a desktop' }).click();
  const mine = page.locator('#vdi-mine tbody tr').first();
  let vm = '';
  await until(600, 'Ana has a desktop that runs', () => {
    keys('shift');
    vm = holder('ana');
    return vm && vmStatus(vm) === 'Running';
  });
  await mine.getByRole('button', { name: 'Connect' }).waitFor({ timeout: 180_000 });
  await sleep(6);
  mark('Ana gets a desktop from the pool');
  await mine.getByRole('button', { name: 'Connect' }).click();
  await sleep(45);
  keys('shift');
  await sleep(5);
  mark('The screen of the desktop opens');

  // Ana walks away. After a minute the desk PC forgets Ana.
  keys('shift');
  await sleep(90);
  page = await desk();
  await page.locator('input[name=who]').waitFor({ timeout: 180_000 });
  await sleep(4);
  mark('Ana walks away, and the desk PC signs out');
  await until(600, "Ana's desktop stops and stays Ana's", () => vmStatus(vm) === 'Stopped' && lease(vm).spec.holderIdentity === 'ana');

  const version = `${process.env.IMAGE}:v2`;
  sh('fleet v2');
  console.log('the fleet has v2');
  await until(1800, 'the update of the desktop begins', () => (lease(vm).metadata.annotations || {})['corral.dev/vdi-release']?.includes(' bootc-vdi '));
  await signIn(page);
  await sleep(6);
  mark('The fleet has a new image, and the desktop updates while Ana is away');
  await until(1500, "Ana's desktop runs the new image", () => {
    keys('shift');
    const d = state(vm);
    return d.state === 'up to date' && d.image === version && vmStatus(vm) === 'Stopped' && !(lease(vm).metadata.annotations || {})['corral.dev/vdi-release'];
  });
  page = await back();
  let row = page.locator('#vdi-mine tbody tr').first();
  await row.getByRole('button', { name: 'Start' }).waitFor({ timeout: 180_000 });
  keys('shift');
  await sleep(8);
  mark('The update is done');
  await row.getByRole('button', { name: 'Start' }).click();
  await until(600, 'the desktop runs again', () => {
    keys('shift');
    return vmStatus(vm) === 'Running';
  });
  page = await back();
  row = page.locator('#vdi-mine tbody tr').first();
  await row.getByRole('button', { name: 'Connect' }).waitFor({ timeout: 300_000 });
  await sleep(6);
  keys('shift');
  mark('Ana starts the same desktop again, with the new image');
  await row.getByRole('button', { name: 'Connect' }).click();
  await sleep(40);
  keys('shift');
  await sleep(10);
  mark('The screen of the updated desktop');
  process.exit(0);
}

main().catch((e) => {
  console.error(e);
  mark(`failed: ${e.message.split('\n')[0]}`);
  process.exit(1);
});
