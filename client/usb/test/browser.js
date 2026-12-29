// Chromium for run.py: takes a line of JSON for each step and answers with one.
const { chromium } = require('playwright');
const { mkdtempSync, rmSync } = require('fs');
const { tmpdir } = require('os');
const readline = require('readline');

(async () => {
  const extension = process.argv[2];
  const profile = mkdtempSync(`${tmpdir()}/desk-`);
  const context = await chromium.launchPersistentContext(profile, {
    channel: 'chromium',
    args: [`--disable-extensions-except=${extension}`, `--load-extension=${extension}`, ...process.argv.slice(3)],
  });
  const page = context.pages()[0] || await context.newPage();
  const logs = [];
  page.on('console', (m) => logs.push(m.text()));
  const steps = {
    person: ({ name, url }) => context.addCookies([{ name: 'person', value: name, url }]),
    open: async ({ url }) => { await page.goto('about:blank'); await page.goto(url); },
    usb: () => page.evaluate(() => JSON.parse(document.documentElement.dataset.deskUsb || 'null')),
    text: () => page.evaluate(() => document.body.innerText.slice(0, 1500)),
    click: ({ selector }) => page.click(selector),
    // As a scanner in keyboard mode: down and up of each key, then a pause.
    type: ({ text, pause }) => page.evaluate(async ({ text, pause }) => {
      const canvas = document.querySelector('canvas');
      canvas.focus();
      for (const c of text) {
        for (const kind of ['keydown', 'keyup']) {
          canvas.dispatchEvent(new KeyboardEvent(kind, { key: c, code: `Digit${c}`, bubbles: true, cancelable: true }));
          if (pause) { const end = performance.now() + pause; while (performance.now() < end); }
        }
        if (pause) await new Promise((r) => { const m = new MessageChannel(); m.port1.onmessage = r; m.port2.postMessage(0); });
      }
    }, { text, pause }),
    socket: async ({ path, page: address }) => {
      if (address) await page.goto(address);
      return page.evaluate((to) => new Promise((resolve) => {
        const socket = new WebSocket(to.startsWith('ws') ? to : location.origin.replace(/^http/, 'ws') + to);
        socket.onopen = () => { socket.close(); resolve('open'); };
        socket.onerror = () => resolve('refused');
      }), path);
    },
    ready: () => page.waitForSelector('canvas', { timeout: 20000 }).then(() => true),
    url: () => page.url(),
    picture: ({ path }) => page.screenshot({ path }),
    logs: () => logs.splice(0),
  };
  console.log(JSON.stringify({ ok: 'ready' }));
  for await (const line of readline.createInterface({ input: process.stdin })) {
    const { step, ...rest } = JSON.parse(line);
    try { console.log(JSON.stringify({ ok: await steps[step](rest) ?? null })); }
    catch (e) { console.log(JSON.stringify({ error: String(e) })); }
  }
  await context.close();
  rmSync(profile, { recursive: true, force: true });
})();
