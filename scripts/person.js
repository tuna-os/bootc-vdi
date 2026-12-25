// person.js: one person does one thing on the Desktops page of Corral's
// dashboard, in a browser of their own. kind.sh calls it while the image changes.
//
//   node person.js URL WHO get POOL      # get a desktop
//   node person.js URL WHO full POOL     # the pool has no desktop for this person
//   node person.js URL WHO asked VM      # the page says that an update waits
//   node person.js URL WHO update VM     # say yes to the update
//   node person.js URL WHO updating VM   # the page says that it updates, and does not open it
//   node person.js URL WHO look VM       # open the screen, and close the browser
//   node person.js URL WHO start VM      # start the desktop again
//   node person.js URL WHO leave VM      # give the desktop back
//
// It fails, and leaves a picture in $SHOTS, when the page does not let them.
const path = require('path');
const { chromium } = require('playwright');

const [url, who, action, what] = process.argv.slice(2);
const wait = 30_000;

/** Selects a button, and answers yes in the dialog that asks. */
async function sure(page, button, yes) {
  await button.click();
  await page.getByRole('dialog').getByRole('button', { name: yes }).click();
}

/** The page says so in a message, which goes away by itself. */
const says = (page, text) => page.locator('.toast', { hasText: text }).waitFor();

const actions = {
  async get(page, pool) {
    await pool.getByRole('button', { name: 'Get a desktop' }).click();
    await says(page, 'is yours');
  },
  async full(page, pool) {
    const button = pool.getByRole('button', { name: 'Get a desktop' });
    if (!await button.isDisabled()) throw new Error('the page offers a desktop');
  },
  async asked(page, pool, desktop) {
    await desktop.getByRole('button', { name: 'Update' }).waitFor();
  },
  async update(page, pool, desktop) {
    await sure(page, desktop.getByRole('button', { name: 'Update' }), 'Restart and update');
    await says(page, 'updates and restarts');
  },
  async updating(page, pool, desktop) {
    await desktop.getByText('updating while nobody uses it').waitFor();
    for (const name of ['Connect', 'Start']) {
      if (await desktop.getByRole('button', { name }).count()) throw new Error(`the page offers ${name}`);
    }
  },
  async look(page, pool, desktop) {
    const screen = page.waitForEvent('websocket', (ws) => /\/api\/(vnc|rdp)\//.test(ws.url()));
    await desktop.getByRole('button', { name: 'Connect' }).click();
    const socket = await screen;
    await socket.waitForEvent('framereceived').catch(async (e) => {
      // Without a WebSocket, Corral answers in words why it refuses.
      const said = await page.request.get(socket.url().replace(/^ws/, 'http'));
      throw new Error(`${e.message.split('\n')[0]}. Corral says ${said.status()}: ${(await said.text()).trim()}`);
    });
    await page.waitForTimeout(3000);
  },
  async start(page, pool, desktop) {
    await desktop.getByRole('button', { name: 'Start' }).click();
    await desktop.getByRole('button', { name: 'Connect' }).waitFor({ timeout: 120_000 });
  },
  async leave(page, pool, desktop) {
    await sure(page, desktop.getByRole('button', { name: 'Release' }), 'Release');
    await says(page, 'Releasing');
  },
};

async function main() {
  if (!what || !Object.hasOwn(actions, action)) throw new Error('usage: person.js URL WHO get|full|asked|update|updating|look|start|leave NAME');
  const browser = await chromium.launch();
  try {
    // What the proxy in front of Corral sends for a person who signed in.
    const page = await browser.newPage({ extraHTTPHeaders: { 'Tailscale-User-Login': who } });
    page.setDefaultTimeout(wait);
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    try {
      await page.goto(url);
      await page.locator('#tree').getByText('Desktops', { exact: true }).click();
      const row = (table) => page.locator(`${table} tbody tr`)
        .filter({ has: page.locator('td:first-child strong').getByText(what, { exact: true }) });
      const pool = row('#vdi-pools');
      const desktop = row('#vdi-mine');
      await (action === 'get' || action === 'full' ? pool : desktop).waitFor();
      await actions[action](page, pool, desktop);
      if (errors.length) throw new Error(`the page has errors: ${errors.join('; ')}`);
    } catch (e) {
      await page.screenshot({ path: path.join(process.env.SHOTS || '.', `${who}-${action}.png`) }).catch(() => {});
      throw e;
    }
  } finally {
    await browser.close();
  }
}

main().catch((e) => { console.error(`${who || 'person'}: ${action || ''} ${what || ''}: ${e.message}`); process.exit(1); });
