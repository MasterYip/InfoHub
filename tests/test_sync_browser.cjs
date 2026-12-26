const {test} = require('node:test');
const assert = require('node:assert/strict');
const {chromium} = require('playwright');
const fs = require('node:fs');
const path = require('node:path');

test('background sync preserves navigation, survives reload and reports failure', async () => {
  const browser = await chromium.launch({channel:'msedge', headless:true});
  try {
    const page = await browser.newPage();
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    let state = {status:'idle'}, posts = 0, reject = false;
    const web = path.join(__dirname, '..', 'infohub', 'apps', 'web');
    await page.addInitScript(() => localStorage.setItem('lang','en'));
    await page.route('http://infohub.test/**', async route => {
      const p = new URL(route.request().url()).pathname;
      if (p === '/') return route.fulfill({contentType:'text/html',body:fs.readFileSync(path.join(web,'index.html'))});
      if (p.startsWith('/vendor/')) return route.fulfill({contentType:'text/javascript',body:fs.readFileSync(path.join(web,p))});
      let data = [];
      if (p === '/api/today') data = {todo:{overdue:[],upcoming:[],undated:[]},
        schedule:{now:[],upcoming:[],tbd:[],past:[]}, recent:{days:7,units:[],units_total:0,messages:[],messages_total:0},
        types:{todo:{},schedule:{},recent:{}},scope:'mine',now:Math.floor(Date.now()/1000)};
      if (p === '/api/health') data = {ok:true};
      if (p === '/api/summary') data = {hours:72,needs_you:[],digest:[],counts:[],ignored:[]};
      if (p === '/api/agent-tasks/overview') data = {enabled:false,counts:{},tasks:[],requests:[]};
      await route.fulfill({json:data});
    });
    await page.route('**/api/poll', async route => {
      if (route.request().method() === 'POST') {
        posts++;
        if (reject) return route.fulfill({status:403, json:{error:'Sync disabled'}});
        state = {status:'running'};
      }
      await route.fulfill({status:route.request().method()==='POST' ? 202 : 200, json:state});
    });
    await page.goto('http://infohub.test/');
    await page.locator('#main .lane').first().waitFor();
    await page.locator('#poll').click();
    await page.waitForFunction(()=>document.querySelector('#poll').textContent==='Syncing...');
    assert.equal(await page.locator('#poll').isDisabled(), true);
    for (const name of ['Groups','Today']) {
      await page.locator('#tabs').getByRole('button',{name,exact:true}).click();
      await page.waitForFunction(tab=>document.querySelector('#main').dataset.tab===tab,name.toLowerCase());
    }
    await page.locator('#langSwitch [data-lang=zh]').click();
    assert.equal(await page.locator('#poll').textContent(),'同步中…');
    await page.locator('#langSwitch [data-lang=en]').click();
    await page.reload();
    await page.waitForFunction(()=>document.querySelector('#poll').textContent==='Syncing...');
    assert.equal(posts,1);
    state = {status:'failed',error:'source offline'};
    await page.waitForFunction(()=>document.querySelector('#status').textContent.includes('source offline'));
    assert.equal(await page.locator('#poll').isEnabled(),true);
    await page.locator('#poll').click();
    await page.waitForFunction(()=>document.querySelector('#poll').textContent==='Syncing...');
    state = {status:'completed'};
    await page.waitForFunction(()=>document.querySelector('#status').textContent.includes('sync complete'));
    assert.equal(await page.locator('#poll').isEnabled(),true);
    reject = true;
    await page.locator('#poll').click();
    await page.waitForFunction(()=>document.querySelector('#status').textContent.includes('Sync disabled'));
    assert.equal(await page.locator('#poll').isEnabled(),true);
    assert.deepEqual(errors,[]);
  } finally {
    await browser.close();
  }
});
