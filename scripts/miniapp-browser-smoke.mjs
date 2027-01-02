import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';

const playwright = process.env.MINIAPP_PLAYWRIGHT_PATH
  ? pathToFileURL(process.env.MINIAPP_PLAYWRIGHT_PATH)
  : 'playwright';
const { chromium, webkit } = await import(playwright);
const staticRoot = new URL('../internal/miniapp/static/', import.meta.url);

const browser = process.env.MINIAPP_BROWSER === 'webkit'
  ? await webkit.launch({ executablePath: process.env.MINIAPP_WEBKIT })
  : await chromium.launch({ executablePath: process.env.MINIAPP_CHROMIUM });
try {
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, acceptDownloads: true });
  page.setDefaultTimeout(5000);
  const errors = [];
  const requests = [];
  let releaseDashboard;
  const firstDashboard = new Promise((resolve) => { releaseDashboard = resolve; });
  let firstLoad = true;
  let holdFirstResults = true;
  let showOpenPolls = true;
  const pollDeadline = Date.now() + 1800000;
  let activeDeadline = pollDeadline;
  let scheduleDeadline = pollDeadline;
  let activeRefusal;
  let holdActive;
  let awardsAccess = true;
  let failAnnualRequest = false;
  let failMedalRequest = false;
  let playoffDeadline;
  let comparisonMode = 'retry';
  let finalPosts = 0;
  let savedFinal;
  let finalClosed = false;
  const finalTeams = [{ id: 'a', name: 'Alpha Academy' }, { id: 'b', name: 'Beta Challengers' }, { id: 'c', name: 'Gamma Esports' }];
  let changedSettings = 0;
  let locale = 'EN';
  let failedHistory = false;
  let failFormHistory = false;
  let emptyFormHistory = false;
  let accessRequests = 0;
  let accessStatus = '';
  let approvalRequired = false;
  let chatFailure;
  const dashboardScopes = [];
  let autoSubscribe = true;
  let pollMediaMode;
  const pointsScopes = [{ game: 'DOTA2', mode: 'series' }, { game: 'DOTA2', event: 'cup', name: 'Cup <A>', mode: '' }];
  let oddsPolicy = { enabled: false, mode: 'INFO', rankings: 'BOTH', primary: 'ODDS' };
  let quiet = { quiet_from: 1380, quiet_to: 510, quiet_silent: true };
  const holidayNotify = ['holiday_new_year', 'holiday_christmas', 'holiday_victory_day'].map((kind) => ({ kind, category: 'holidays', on: false }));
  let savedNotify;
  let animationPreviews = 0;
  let rejectGroupSaves = false;
  let personalTimezone = '';
  let adminAllowed = true;
  let wrongGroup = true;
  let singleAdminGroup = false;
  let setupAllowed = true;
  const setupActions = [];
  let failAdminEntry = false;
  let denyAdminAction = false;
  let delayGroupSave;
  let failSummary = false;
  let personalReads = 0;
  let summaryReads = 0;
  let adminActionCount = 0;
  const gameActions = [];
  let delayAdminAction;
  let duelActions = 0;
  let calendarOversize = false;
  let favoriteActions = 0;
  let failedScopedActive = false;
  let cs2LogoCatalogRequests = 0;
  page.on('pageerror', (error) => errors.push(error.message));
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'canShare', { value: ({ files }) => files.length === 1 && files[0].type === 'image/png' });
    Object.defineProperty(navigator, 'share', { value: async (payload) => {
      window.sharedRecord = [Object.keys(payload), payload.files[0].type, payload.files[0].name];
    } });
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: async (value) => {
      if (window.rejectCopy) throw new Error('clipboard unavailable');
      window.copiedInvitation = value;
    } } });
    window.Telegram = { WebApp: {
      initData: 'fixture', ready() {}, expand() {}, colorScheme: 'dark',
      openedPolls: [], openTelegramLink(url) { this.openedPolls.push(url); },
      onEvent(name, callback) { this[name] = callback; },
      BackButton: { show() { this.visible = true; }, hide() { this.visible = false; }, onClick(callback) { this.click = callback; } },
      setHeaderColor(color) { this.headerColor = color; },
    } };
  });
  await page.route('https://telegram.org/**', (route) => route.fulfill({ contentType: 'text/javascript', body: '' }));
  const unexpectedAPIRequests = [];
  await page.route('https://wrong-api.test/**', (route) => {
    unexpectedAPIRequests.push(route.request().url());
    return route.abort();
  });
  await page.route('https://app.test/**', async (route) => {
    const url = new URL(route.request().url());
    const routePath = url.pathname;
    if (routePath.startsWith('/app/')) {
      const file = routePath === '/app/' ? 'index.html' : routePath.slice('/app/'.length);
      const contentType = { html: 'text/html', js: 'text/javascript', css: 'text/css', png: 'image/png', svg: 'image/svg+xml' }[file.split('.').at(-1)];
      return route.fulfill({ contentType, body: await readFile(new URL(file, staticRoot)) });
    }
    requests.push(routePath + url.search);
    if (routePath === '/api/miniapp/v1/matches/card-fixture/card') {
      assert.equal(url.searchParams.get('tz'), 'UTC');
      assert.equal(url.searchParams.get('lang'), 'en');
      if (url.searchParams.get('motion') === '1') {
        animationPreviews++;
        return route.fulfill({ contentType: 'image/gif', body: 'invalid animation' });
      }
      return route.fulfill({ contentType: 'image/png', body: await readFile(new URL('brand.png', staticRoot)) });
    }
    if (route.request().method() === 'PATCH') changedSettings++;
    if (routePath.includes('/me/')) {
      assert.equal(route.request().headers().authorization === 'tma fixture', true);
      assert.equal(url.searchParams.has('init_data'), false);
    }
    if (routePath.endsWith('/teams') && url.searchParams.get('game') === 'cs2') {
      if (!url.searchParams.has('name') && ++cs2LogoCatalogRequests === 1) {
        return route.fulfill({ status: 503 });
      }
      return route.fulfill({ json: { teams: [{ name: 'Alpha', logo: '/app/brand.svg' },
        { name: 'ALPHA', logo: '/app/brand.png', chip: 'dark' }] } });
    }
    if (routePath.endsWith('/active')) {
      if (holdActive) await holdActive;
      if (activeRefusal) return route.fulfill({ status: activeRefusal });
      if (url.searchParams.get('chat') === '-556' && !failedScopedActive) {
        failedScopedActive = true;
        return route.fulfill({ status: 503 });
      }
      const open = { game: 'CS2', first_team: 'Alpha Academy', second_team: 'Beta Challengers',
        scoring: { mode: 'series', series: 'BO3', awards: [3, 1, 0] },
        series: 'BO3', chat: 'Test Chat', event: 'Open Cup', closes_at: new Date(activeDeadline).toISOString(),
        poll_url: 'https://t.me/c/1123456789/17/42' };
      const price_rows = [['2:0', '2.50', '2.20'], ['2:1', '3.50', '3.10'], ['1:2', '4.50', '4.60'], ['0:2', '5.50', '5.60']]
        .map(([score, model, market]) => ({ score, model, market }));
      const prices = { price_rows, price_source: 'Demo <b>line</b> · 18.12 15:00 UTC', model_prices: '2:0 2.50 · 2:1 3.50 · 1:2 4.50 · 0:2 5.50',
        market_prices: 'Demo <b>line</b> · 18.12 15:00 UTC · 2:0 2.20 · 2:1 3.10 · 1:2 4.60 · 0:2 5.60' };
      const unanswered = showOpenPolls ? [{ ...open, ...prices }, { ...open, poll_url: '', series: 'BO2', scoring: { mode: 'series', series: 'BO2', awards: [2, 0] } },
        { ...open, closes_at: new Date(Date.now() - 2000).toISOString() }] : [];
      const voting = showOpenPolls ? [{ ...open, model_prices: prices.model_prices, scoring: undefined, voting_open: true, poll_closed: false,
        starts_at: open.closes_at, predicted: '2:1', ai_state: { status: 'SAVED' }, ai: { score: '1:2', reason: 'Unconfirmed forecast' } },
        { chat: 'Delayed group', game: 'CS2', first_team: 'Dawn', second_team: 'Horizon', event: 'Winter Cup', status: 'NOT_STARTED',
          voting_open: false, poll_closed: false, predicted: '1:2', poll_url: 'https://t.me/c/1123456789/39',
          ai_state: { status: 'RETRY' }, ai: { score: '2:0', reason: 'Not closed' }, consensus: { total: 3, same_score: 2, majority: 'FIRST', votes: 2 } }] : [];
      return route.fulfill({ json: { count: 1 + voting.length, unanswered, entries: [...voting, {
        poll_url: 'https://t.me/c/1123456789/40', voting_open: false, poll_closed: true, closes_at: new Date(Date.now() - 1000).toISOString(),
        scoring: { mode: 'series', series: 'BO5', awards: [5, 3, 1, 0] },
        game: 'CS2', event: 'Active Cup', first_team: 'Alpha', second_team: 'Beta',
        ai: { score: '3:1', reason: 'Причина', reason_en: 'Observed <form> & maps', confidence: 35 },
        predicted: '3:0', consensus: { total: 4, same_score: 1, majority: 'SECOND', votes: 3, agreed: false }, status: 'POSTPONED', starts_at: '2026-12-04T20:00:00Z',
      }] } });
    }
    if (routePath.endsWith('/access')) {
      if (route.request().method() === 'POST') {
        accessRequests++;
        if (accessRequests === 1) return route.fulfill({ status: 503 });
        accessStatus = 'PENDING';
      }
      return route.fulfill({ headers: { 'Content-Language': 'en' }, json: { status: accessStatus } });
    }
    if (routePath.endsWith('/dashboard')) {
      dashboardScopes.push(url.searchParams.get('chat'));
      if (chatFailure && url.searchParams.has('chat')) {
        if (chatFailure === 'denied') return route.fulfill({ status: 403, body: 'unavailable' });
        return route.fulfill({ json: { chats: chatFailure === 'missing' ? [] : null } });
      }
      if (firstLoad) { firstLoad = false; await firstDashboard; }
      if (approvalRequired || url.searchParams.get('chat') === '-555') {
        return route.fulfill({ status: 403, json: { status: accessStatus, operator: false } });
      }
      return route.fulfill({ json: {
        user: { display_name: 'Tester', locale },
        summary: { predictions: 1, accuracy: 100, correct: 1, exact: 1, points: 2, tournaments: 1 },
        form: { recent: [true], current_streak: 1, best_streak: 1, efficiency: { percent: 100, points: 2, possible: 2, predictions: 1 } },
        games: [{ game: 'CS2', predictions: 2, accuracy: 50, recent: [true, false], efficiency: { percent: 0, points: 0, possible: 5, predictions: 2 } },
          { game: 'DOTA2', predictions: url.searchParams.has('game') ? 2 : 0, accuracy: 50, recent: [false, true] }],
        chats: [{ id: -555, title: 'Test Chat', chat: 'Test Chat', predictions: 3 },
          { id: -556, title: 'Other Chat', chat: 'Other Chat', predictions: 2 }],
      } });
    }
    if (routePath.endsWith('/me/favorites')) {
      assert.equal(route.request().method(), 'GET');
      const personal = !url.searchParams.has('chat');
      const back = personal ? 'd:home' : 'd:home:-fg';
      return route.fulfill({ json: { messages: [{ text: personal ? 'Personal list' : 'Visible teams',
        back_callback: back, reply_markup: { inline_keyboard: [[{ text: 'Back', callback_data: back }]] } }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback?.startsWith('fav:')) {
      const action = route.request().postDataJSON();
      favoriteActions++;
      if (action.search) {
        assert.equal(action.search, 'Alpha');
        assert.equal(action.callback, 'fav:list:m:-fg:0');
        return route.fulfill({ json: { messages: [{ text: 'Search results', reply_markup: { inline_keyboard: [
          [{ text: 'Open team', callback_data: 'fav:open:m:-fg:0:fixture' }],
        ] } }] } });
      }
      return route.fulfill({ json: { messages: [{ text: 'Group rank 3' }] } });
    }
    if (routePath.endsWith('/me/progress')) {
      const group = url.searchParams.has('chat');
      const days = Array.from({ length: 70 }, (_, index) => {
        const date = new Date(Date.UTC(2026, 11, 22 - 69 + index)).toISOString().slice(0, 10);
        const played = index % 4 !== 0;
        return { date, predictions: played ? 3 : 0, correct: index === 69 ? 3 : played ? 2 : 0, exact: played ? 1 : 0, points: played ? 3 : 0,
          rank: group && index > 5 ? (index < 30 ? 4 : index > 58 ? 1 : 2) : undefined };
      });
      return route.fulfill({ json: { timezone: 'Europe/Berlin', days: group ? days.slice(-1) : days, records: { predictions: 162, active_days: 54, longest_run: 9, exact_run: 4, best_day: '2026-03-29', best_points: 17 } } });
    }
    if (routePath.endsWith('/me/records')) {
      const image = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg==';
      return route.fulfill({ json: { messages: [{ text: 'My records', record_card: true, image }] } });
    }
    if (routePath.endsWith('/me/league') || routePath.endsWith('/me/weekly')) {
      assert.equal(route.request().method(), 'GET');
      const text = routePath.endsWith('/league') ? 'Bronze · 3/5' : 'Weekly champion · 5/5';
      const back = 'd:profile:-fg';
      return route.fulfill({ json: { messages: [{ text, back_callback: back,
        reply_markup: { inline_keyboard: [[{ text: 'Back', callback_data: back }]] } }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback === 'vs:home:-fg:0!p.0') {
      return route.fulfill({ json: { messages: [{ text: 'Duel history' }] } });
    }
    if (routePath.endsWith('/me/duels')) {
      assert.equal(route.request().method(), 'GET');
      return route.fulfill({ json: { messages: [{ text: 'Friendly cup', reply_markup: { inline_keyboard: [
        [{ text: 'Create invitation', callback_data: 'vs:make:fixture' }],
      ] } }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback === 'vs:make:fixture') {
      duelActions++;
      return route.fulfill({ json: { messages: [{ text: 'Invitation link', back_callback: 'vs:home:-fg:0!p.0', reply_markup: { inline_keyboard: [
        [{ text: 'Back', callback_data: 'vs:home:-fg:0!p.0' }],
        [{ text: 'Copy invitation', copy_text: { text: 'fixture' } }],
      ] } }] } });
    }
    if (routePath.endsWith('/me/admin')) {
      assert.equal(route.request().method(), 'GET');
      if (failAdminEntry && url.searchParams.get('view') === 'entry') return route.fulfill({ status: 503 });
      if (!adminAllowed) return route.fulfill({ json: { messages: [] } });
      return route.fulfill({ json: { messages: [{ text: 'Administration', reply_markup: { inline_keyboard: [
        [{ text: 'Manage groups', callback_data: 'admin:open:groups' }],
        [{ text: 'Personal menu', callback_data: 'd:home' }],
      ] } }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback === 'd:home') {
      assert.deepEqual(route.request().postDataJSON(), { callback: 'd:home' });
      return route.fulfill({ json: { messages: [{ text: 'Personal dashboard' }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback?.includes('ask:')) {
      const action = route.request().postDataJSON();
      setupActions.push(action);
      const review = action.callback.includes('ask:review:');
      const sent = action.callback.includes('ask:send:');
      const selected = action.callback.endsWith(':1');
      const back = sent ? 'c-fg|ask:pick:0' : review ? 'c-fg|ask:pick:1' : 'c-fg|cfg:section:surveys';
      const text = sent ? 'Queued one poll' : review ? 'Scoring options in Other Chat' : 'Select questions';
      const buttons = [];
      if (review) buttons.push([{ text: 'Start poll', style: 'success', callback_data: 'c-fg|ask:send:1:signature' }]);
      else if (!sent) {
        buttons.push([{ text: '✓ Rules', disabled: {} }, { text: 'Details', callback_data: 'c-fg|ask:pick:1:1' }, { text: 'Delivery', callback_data: 'c-fg|ask:pick:1:2' }]);
        buttons.push([{ text: selected ? '✓ Scoring' : '○ Scoring', callback_data: selected ? 'c-fg|ask:pick:0' : 'c-fg|ask:pick:1' }]);
        if (selected) buttons.push([{ text: 'Review selection', callback_data: 'c-fg|ask:review:1', style: 'primary' }]);
      }
      buttons.push([{ text: '← Back', callback_data: back }]);
      return route.fulfill({ json: { messages: [{ text, back_callback: back, reply_markup: { inline_keyboard: buttons } }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback === 'admin:open:groups') {
      return route.fulfill({ json: { messages: [{ text: 'Managed groups', reply_markup: { inline_keyboard: [
        [{ text: 'Other Chat', callback_data: 'admin:group:-fg' }],
      ] } }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback === 'admin:group:-fg') {
      ++adminActionCount;
      if (denyAdminAction) return route.fulfill({ status: denyAdminAction });
      if (delayAdminAction) await delayAdminAction;
      return route.fulfill({ json: { messages: [{ text: 'Managing Other Chat' }] } });
    }
    if (routePath.endsWith('/me/menu') && route.request().postDataJSON().callback?.includes('cfg:games:')) {
      const action = route.request().postDataJSON();
      gameActions.push(action);
      if (action.callback === 'cfg:games:review:DOTA2') {
        return route.fulfill({ json: { messages: [{ text: 'Turn off Dota 2 in Other Chat?', reply_markup: {
          inline_keyboard: [[{ text: 'Request deactivation', callback_data: 'c-fg|cfg:games:off:DOTA2' }]],
        } }] } });
      }
      return route.fulfill({ json: { messages: [{ text: 'Waiting for a second manager' }] } });
    }
    if (routePath === '/api/miniapp/v1/chats/-557/settings') return route.fulfill({ status: 403 });
    if (routePath === '/api/miniapp/v1/chats/-556/settings') {
      if (wrongGroup) return route.fulfill({ json: { id: -557, title: 'Former group' } });
      if (delayGroupSave && route.request().method() === 'PATCH') await delayGroupSave;
      if (rejectGroupSaves && route.request().method() === 'PATCH') return route.fulfill({ status: 403 });
      if (route.request().method() === 'PATCH' && route.request().postDataJSON().poll_media_mode) {
        pollMediaMode = route.request().postDataJSON().poll_media_mode;
      }
      if (route.request().method() === 'PATCH' && route.request().postDataJSON().odds_preset) {
        assert.deepEqual(route.request().postDataJSON(), { odds_preset: 'dual' });
        oddsPolicy = { enabled: true, mode: 'INSTANT', rankings: 'BOTH', primary: 'STANDARD' };
      }
      if (route.request().method() === 'PATCH' && route.request().postDataJSON().odds_policy) {
        oddsPolicy = route.request().postDataJSON().odds_policy;
      }
      if (route.request().method() === 'PATCH' && 'quiet_from' in route.request().postDataJSON()) {
        quiet = { ...quiet, ...route.request().postDataJSON() };
      }
      if (route.request().method() === 'PATCH' && route.request().postDataJSON().notify) {
        savedNotify = route.request().postDataJSON().notify;
        const entry = holidayNotify.find((entry) => entry.kind === savedNotify.kind);
        assert.ok(entry, 'unknown holiday preference'); entry.on = savedNotify.on;
      }
      if (route.request().method() === 'PATCH' && route.request().postDataJSON().points_scope) {
        const scope = route.request().postDataJSON().points_scope;
        assert.deepEqual(scope, { game: 'DOTA2', event: 'cup', mode: scope.mode });
        pointsScopes[1].mode = scope.mode === 'inherit' ? '' : scope.mode;
      }
      return route.fulfill({ json: { id: -556, title: 'Other Chat', locale: 'EN', timezone: 'UTC', notify: [...holidayNotify, { kind: "model_odds", category: "polls", on: false }], can_start_setup: setupAllowed, ...quiet,
        points_scopes: pointsScopes, preview_match_id: 'card-fixture', poll_media_mode: pollMediaMode, odds_policy: oddsPolicy,
        games: [{ game: 'DOTA2', enabled: true, auto_subscribe: autoSubscribe }] } });
    }
    if (routePath.endsWith('/me/settings')) {
      if (route.request().method() === 'PATCH') {
        assert.equal(url.searchParams.get('view'), 'personal');
        personalTimezone = route.request().postDataJSON().timezone;
        return route.fulfill({ json: { locale: 'EN', timezone: personalTimezone, notify: [] } });
      }
      if (url.searchParams.get('view') === 'personal') {
        ++personalReads;
        return route.fulfill({ json: { locale: 'EN', timezone: personalTimezone, notify: [] } });
      }
      assert.equal(url.searchParams.get('view'), 'summary');
      ++summaryReads;
      if (failSummary) return route.fulfill({ status: 503 });
      return route.fulfill({ json: {
        personal: { locale: 'EN', timezone: personalTimezone, notify: [] },
        chats: [{ id: -556, title: 'Other Chat' }, { id: -557, title: 'Former group' }].slice(0, singleAdminGroup ? 1 : 2),
      } });
    }
    if (routePath.endsWith('/results')) {
      const game = url.searchParams.get('game');
      if (!game && holdFirstResults) { holdFirstResults = false; return; }
      return route.fulfill({ json: {
        summary: { predictions: 1, accuracy: 100, correct: 1, exact: 1, points: 2, tournaments: 1 },
        ai_quality: { groups: [{ game: game || 'CS2', format: 'BO3', predictions: 1, exact: 1, correct: 1, scored_polls: 2, points: 5 }] },
        available_months: game === 'DOTA2' ? [{ key: 'month:2026-03', label: 'March 2026' }] : [],
        available_years: [],
      } });
    }
    if (routePath.endsWith('/history') && url.searchParams.has('day')) {
      assert.equal(url.searchParams.get('day'), '2026-12-22');
      return route.fulfill({ json: { entries: [{ game: 'CS2', first_team: 'Alpha', second_team: 'Beta',
        event: 'Calendar Cup', played_at: '2026-12-22T13:00:00Z', actual: '2:0', predicted: '2:0', correct: true, points: 2 }] } });
    }
    if (routePath.endsWith('/history') && ['100', '4'].includes(url.searchParams.get('limit'))) {
      const count = Number(url.searchParams.get('limit'));
      if (failFormHistory) return route.fulfill({ status: 503 });
      if (emptyFormHistory) return route.fulfill({ json: { entries: [] } });
      return route.fulfill({ json: {
        entries: Array.from({ length: count }, (_, index) => ({ game: 'CS2', first_team: 'Alpha', second_team: 'Beta',
          event: 'Analytics Cup', event_id: index < count / 2 ? 'cup-a' : 'cup-b', played_at: new Date(Date.UTC(2026, 11, 3 - index)).toISOString(),
          actual: '2:0', predicted: '2:0', correct: index % 2 === 0, points: 2 })),
        next_cursor: count === 100 ? 'analytics-fixture' : undefined,
      } });
    }
    if (routePath.endsWith('/history') && !url.searchParams.has('limit')) {
      if (!failedHistory) {
        failedHistory = true;
        return route.fulfill({ status: 503 });
      }
      const older = url.searchParams.get('cursor') === 'older-fixture';
      return route.fulfill({ json: {
        entries: [{ game: 'CS2', first_team: 'Alpha', second_team: 'Beta',
          scoring: older ? undefined : { mode: 'distance', series: 'BO3', awards: [2] },
          odds: { pick: "2:1", price_cents: 325, profit_milli: -1000 },
          mixed_scoring: older, chats: older ? 2 : 1, event: older ? 'Older Cup' : 'Recent Cup', played_at: '2026-12-03T20:00:00Z',
          actual: '2:0', predicted: '2:0', correct: true, points: 2 }],
        next_cursor: older ? undefined : 'older-fixture',
      } });
    }
    if (routePath.endsWith('/schedule/ics')) {
      if (!url.searchParams.has('chat')) return;
      if (calendarOversize) return route.fulfill({ status: 422 });
      return route.fulfill({contentType:'text/calendar', body:'BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n'});
    }
    if (routePath.endsWith('/schedule')) {
      const match = { game: 'CS2', event: 'Cup', first_team: 'Alpha', second_team: 'Beta',
        starts_at: new Date(scheduleDeadline).toISOString(), poll_url: 'https://t.me/c/1123456789/17/42' };
      return route.fulfill({ json: { truncated: true, entries: [match,
        { ...match, first_team: 'Late', starts_at: new Date(Date.now() - 1000).toISOString() },
        { ...match, first_team: 'Invalid', poll_url: 'https://example.invalid/' }] } });
    }
    if (routePath.endsWith('/year-election')) {
      const selected = url.searchParams.get('chat') === '-556';
      const year = new Date().getFullYear();
      const explicit = url.searchParams.get('year') === String(year);
      return route.fulfill({ json: { year: explicit ? year : year - 1, stage: selected ? (explicit ? 'closing' : 'runoff') : 'winner',
        candidates: [{user_id: 1, name: 'Same', score: 76}, {user_id: 2, name: 'Same', score: 68}],
        counts: [1, 2], winner_id: 2,
        poll_url: selected ? 'https://t.me/c/1123456789/17/43' : 'https://t.me/c/1123456789/41',
        deadline: new Date(selected ? pollDeadline : Date.now() - 1000).toISOString() } });
    }
    if (routePath.endsWith('/playoffs/pick')) {
      assert.equal(route.request().method(), 'POST');
      assert.equal(url.searchParams.get('event'), 'summer');
      finalPosts++;
      const data = route.request().postDataJSON();
      if (finalPosts === 1) {
        assert.deepEqual(data, { winner: 'a', other: 'b', key: 'preview' });
        savedFinal = { winner: finalTeams[0], other: finalTeams[1] };
        return route.fulfill({ json: { saved: true } });
      }
      assert.deepEqual(data, { winner: 'c', other: 'b', key: 'revised' });
      finalClosed = true;
      return route.fulfill({ status: 409 });
    }
    if (routePath.endsWith('/comparison')) {
      assert.equal(url.searchParams.get('chat'), '-556');
      if (comparisonMode === 'retry') {
        comparisonMode = 'full';
        return route.fulfill({ status: 503 });
      }
      if (comparisonMode === 'empty') return route.fulfill({ json: { total: { eligible: 0 }, groups: [] } });
      const game = url.searchParams.get('game') || 'CS2';
      const other = { correct: 7, exact: 3 };
      const mine = { correct: 8, exact: 5 };
      const model = { count: 15, mine, other };
      const total = {
        eligible: 24,
        shared: { count: 12, mine, ai: other, model: { correct: 6, exact: 4 }, majority_correct: 9 },
        ai: { count: 18, mine: { correct: 12, exact: 6 }, other: { correct: 11, exact: 5 } },
        model, majority: { count: 20, mine_correct: 13, majority_correct: 14 },
        peers: [{ name: 'NorthStar', count: 10, mine, other }, { name: '<img>' + 'LongName'.repeat(9), count: 11, mine, other }],
        quality: { count: 15, outcome_brier: 0.321, score_log_loss: 1.234,
          bins: [{ from: 20, mean: 0.32, hits: 1, count: 5 }, { from: 40, mean: 0.51, hits: 4, count: 10 }] },
      };
      return route.fulfill({ json: { total, groups: [
        { ...total, game, format: 'BO3', eligible: 20 },
        { game, format: 'BO5', eligible: 4, shared: { count: 0 }, ai: { count: 2, mine: { correct: 2, exact: 1 }, other: { correct: 1, exact: 0 } } },
      ] } });
    }
    if (routePath.endsWith('/playoffs')) {
      const events = [{ id: 'cup', name: 'Spring Cup', game: 'CS2' }, { id: 'summer', name: 'Summer Cup', game: 'CS2' }];
      const selected = url.searchParams.get('event') || 'cup';
      const poll = { poll_url: 'https://t.me/c/1123456789/17/42', closes_at: new Date(playoffDeadline || pollDeadline).toISOString() };
      const final = selected !== 'summer' ? undefined : finalClosed
        ? { closed: true, saved: savedFinal, actual: { winner: finalTeams[1], other: finalTeams[0] }, grade: { champion: false, finalists: 2 } }
        : { closed: false, candidates: finalTeams, closes_at: poll.closes_at, key: savedFinal ? 'revised' : 'preview', saved: savedFinal };
      return route.fulfill({ json: { events, selected, final, entries: selected === 'summer' ? [] : [
        { ...poll, closes_at: new Date(Date.now() - 1000).toISOString(), round: 'semifinal', slot: 1, series: 'BO3',
          stage: 'Playoffs', event: 'Cup', first_team: 'Alpha', second_team: 'Beta', predicted: '2:0', actual: '2:0', points: 2, corrected: true },
        { stage: 'Playoffs', round: 'third_place', series: 'BO3', first_team: 'Beta', second_team: 'Delta' },
        { stage: 'Playoffs', series: 'BO1', first_team: 'Gamma', second_team: 'Alpha' },
        { ...poll, round: 'grand_final', series: 'BO5', stage: 'Playoffs', event: 'Cup', first_team: 'Alpha', second_team: 'Gamma', predicted: '3:1' },
      ] } });
    }
    if (routePath.endsWith('/me/chats')) {
      if (failMedalRequest) { failMedalRequest = false; return route.fulfill({ status: 503 }); }
      if (url.searchParams.get('game') === 'DOTA2') return route.fulfill({ json: { chats: [], medals: [] } });
      return route.fulfill({ json: {
        chats: [{ id: -556, chat: 'Other Chat', predictions: 2, points: 3, accuracy: 50, gold: 1, silver: 0, bronze: 0, odds: { balance: 0.64, roi: 32, stakes: 2 } }],
        medals: [{ chat: 'Other Chat', event: 'Medal fixture', game: 'CS2', place: 1, awarded_at: '2026-03-10T00:00:00Z' }],
      } });
    }
    if (routePath.endsWith('/year-awards')) {
      if (failAnnualRequest) { failAnnualRequest = false; return route.fulfill({ status: 503 }); }
      const awards = [{ year: 2025, chat_id: -555, chat_title: 'Other award', votes: 4, poll_url: 'https://example.invalid' },
        { year: 2025, chat_id: -556, chat_title: 'Selected award ' + 'Team'.repeat(22), votes: 3, poll_url: awardsAccess ? 'https://t.me/c/1123456789/17/11' : undefined }];
      const group = url.searchParams.get('chat');
      return route.fulfill({ json: awards.filter((item) => !group || String(item.chat_id) === group) });
    }
    return route.fulfill({ json: { entries: [], chats: [], awards: [], teams: [], games: [] } });
  });
  const earlyActive = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/active'));
  const earlyHistory = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/history'));
  await page.goto('https://app.test/app/?api=https://wrong-api.test');
  await Promise.all([earlyActive, earlyHistory]);
  assert.equal(await page.locator('main').isHidden(), true);
  assert.equal(await page.locator('.active-row').count(), 0);
  releaseDashboard();
  await page.locator('#app[data-state="ready"]').waitFor();
  await page.locator('#activeList').getByText('Postponed · tentative start', { exact: false }).waitFor();
  assert.equal(requests.filter((name) => name.endsWith('/active')).length, 1);
  const simulateResume = async () => {
    const checked = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/dashboard'));
    const previous = requests.filter((name) => name.includes('/me/dashboard')).length;
    await page.evaluate(() => window.Telegram.WebApp.deactivated());
    assert.equal(await page.locator('main').isHidden(), true);
    await page.evaluate(() => {
      window.Telegram.WebApp.activated();
      window.dispatchEvent(new Event('pageshow'));
    });
    await checked;
    await page.locator('#app[data-state="ready"]').waitFor();
    assert.equal(requests.filter((name) => name.includes('/me/dashboard')).length, previous + 1);
  };
  await page.locator('#activeList').getByText('Against the majority · Beta (3/4)', { exact: false }).waitFor();
  assert.equal(await page.locator('#openPollList .unanswered-row').count(), 2);
  assert.deepEqual(await page.locator('#openPollList .unanswered-row').first().locator('.team-logo b').allTextContents(), ['AA', 'BC']);
  assert.equal(await page.locator('#openPollList .unanswered-row').first().getByRole('link').getAttribute('href'), 'https://t.me/c/1123456789/17/42');
  const odds = page.locator('#openPollList .odds-preview');
  assert.equal(await odds.count(), 1);
  await odds.getByText('Match odds').click();
  assert.deepEqual(await odds.locator('thead th').allTextContents(), ['Score','Model','Market']);
  assert.deepEqual(await odds.locator('tbody tr').first().locator('th,td').allTextContents(), ['2:0','2.50','2.20']);
  assert.equal(await odds.getByRole('rowheader').count(), 4);
  assert.ok(await odds.getByText('Demo <b>line</b>', { exact: false }).isVisible());
  assert.equal(await odds.locator('b').count(), 0);
  assert.equal(await page.locator('#activeList .odds-preview p').count(), 1);
  const forecasts = page.locator('#activeList');
  assert.equal(await forecasts.getByText('Unconfirmed forecast').count(), 0);
  await forecasts.getByText('Pick saved', { exact: true }).waitFor();
  const undated = forecasts.locator('.active-row').filter({ hasText: 'Delayed group' });
  await undated.getByText('time to be confirmed', { exact: true }).waitFor();
  assert.equal(await undated.locator('a, .group-choice, .menu-details').count(), 0);
  await undated.getByText('One retry is possible', { exact: false }).waitFor();
  assert.equal(await undated.getByText('Not closed').count(), 0);
  assert.equal(await undated.getByText('1:2', { exact: true }).count(), 1);
  assert.equal(await forecasts.getByText('Voting open').count(), 0);
  await forecasts.getByText('AI forecast saved', { exact: false }).waitFor();
  const forecast = forecasts.getByText('Observed <form> & maps', { exact: true });
  assert.equal(await forecast.isVisible(), false);
  await forecasts.getByText('AI forecast · 3:1', { exact: false }).click();
  await forecast.waitFor();
  await forecasts.getByText('model estimate 35%', { exact: false }).waitFor();
  await page.locator('#openPollList').getByText('BO3 · Points 3 / 1 / 0').click();
  await page.locator('#openPollList').getByText('A wrong outcome earns 0.', { exact: false }).waitFor();
  await page.locator('#activeList').getByText('BO5 · Points 5 / 3 / 1 / 0').click();
  await page.locator('#activeList').getByText('one or two maps off', { exact: false }).waitFor();
  await page.locator('#openPollList .more-polls > summary').click();
  await page.locator('#openPollList').getByText('BO2 · Points 2 / 0').click();
  await page.locator('#openPollList').getByText('Any other score earns 0.', { exact: false }).waitFor();
  await page.locator('#openPollList').getByText('Open the poll in the group').waitFor();
  const checkDeadline = async (link, endpoint) => {
    await link.waitFor();
    const url = await link.getAttribute('href');
    const before = await page.evaluate(() => window.Telegram.WebApp.openedPolls.length);
    const checks = () => requests.filter((path) => path.split('?')[0].endsWith(endpoint)).length;
    const initial = checks();
    await link.click();
    await page.waitForFunction((n) => window.Telegram.WebApp.openedPolls.length > n, before);
    assert.deepEqual(await page.evaluate(() => window.Telegram.WebApp.openedPolls.slice(-1)), [url]);
    assert.equal(checks(), initial + 1, 'one signed check before opening ' + endpoint);
    // Advance only the click handler's clock, as if the webview had paused timers.
    const reloaded = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith(endpoint));
    const prevented = await link.evaluate((node) => {
      const original = Date.now;
      Date.now = () => original() + 7200000;
      try { return !node.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true })); }
      finally { Date.now = original; }
    });
    assert.ok((await reloaded).ok(), endpoint);
    assert.ok(prevented);
    assert.equal(await page.evaluate(() => window.Telegram.WebApp.openedPolls.length), before + 1);
    await link.waitFor();
  };
  const openLink = page.locator('#openPollList a').first();
  const opens = () => page.evaluate(() => window.Telegram.WebApp.openedPolls.length);
  const activeReads = () => requests.filter((path) => path.endsWith('/active')).length;
  const beforeChanges = await opens();
  const beforeChecks = activeReads();
  activeDeadline += 60000;
  await openLink.click();
  await page.locator('#appStatus').getByText('This poll changed.', { exact: false }).waitFor();
  const newTime = await page.locator('#openPollList time').first().getAttribute('datetime');
  assert.equal(Date.parse(newTime), activeDeadline);
  assert.equal(await opens(), beforeChanges);
  assert.equal(activeReads(), beforeChecks + 1);
  for (const status of [503, 403]) {
    const reads = activeReads();
    activeRefusal = status;
    await openLink.click();
    const retry = page.locator('#activeList').getByRole('button', { name: 'Try again' });
    await retry.waitFor();
    assert.equal(activeReads(), reads + 1);
    assert.equal(await page.locator('#openPollList a, #activeList a').count(), 0);
    assert.equal(await opens(), beforeChanges);
    activeRefusal = undefined;
    await retry.click();
    await openLink.waitFor();
  }
  let unblock;
  holdActive = new Promise((resolve) => { unblock = resolve; });
  const held = page.waitForRequest((request) => new URL(request.url()).pathname.endsWith('/active'));
  await openLink.evaluate((node) => { node.click(); node.click(); });
  await held;
  assert.equal(await openLink.getAttribute('aria-busy'), 'true');
  assert.equal(await opens(), beforeChanges);
  const readsWhileBusy = activeReads();
  unblock();
  holdActive = null;
  await page.waitForFunction((n) => window.Telegram.WebApp.openedPolls.length > n, beforeChanges);
  assert.equal(await opens(), beforeChanges + 1);
  assert.equal(activeReads(), readsWhileBusy);
  // A response from a hidden webview must not navigate after resume.
  holdActive = new Promise((resolve) => { unblock = resolve; });
  const pendingLink = page.waitForRequest((request) => new URL(request.url()).pathname.endsWith('/active'));
  await openLink.click();
  await pendingLink;
  await page.evaluate(() => window.Telegram.WebApp.deactivated());
  unblock();
  holdActive = null;
  await page.evaluate(() => window.Telegram.WebApp.activated());
  await page.locator('#app[data-state="ready"]').waitFor();
  await openLink.waitFor();
  assert.equal(await opens(), beforeChanges + 1);
  await checkDeadline(openLink, '/active');
  await checkDeadline(page.locator('#activeList a[href$="/42"]'), '/active');
  const beforeStart = await opens();
  showOpenPolls = false;
  await openLink.click();
  await openLink.waitFor({ state: 'detached' });
  assert.equal(await opens(), beforeStart);
  assert.equal(await page.locator('#activeList a[href$="/42"]').count(), 0);
  await page.locator('#activeList a[href$="/40"]').click();
  assert.equal(await page.evaluate(() => window.Telegram.WebApp.openedPolls.at(-1)), 'https://t.me/c/1123456789/40');
  const alphaCrest = page.locator('#activeList [data-crest-name="Alpha"] img');
  await alphaCrest.waitFor();
  assert.equal(await alphaCrest.getAttribute('src'), '/app/brand.svg');
  const chatScope = page.locator('#chatRail');
  const chooseChat = async (name) => {
    await page.locator('#chatRailRow').click();
    await chatScope.getByRole('button', { name }).click();
    assert.equal(await page.locator('#scopeDialog').isVisible(), false);
    assert.equal(await page.locator('#app').evaluate((node) => node.inert), false);
  };
  await chooseChat('Other Chat');
  const retryActive = page.locator('#activeList').getByRole('button', { name: 'Try again' });
  await retryActive.waitFor();
  assert.equal(await page.locator('#openPolls').isHidden(), true);
  assert.equal(cs2LogoCatalogRequests, 2);
  assert.equal(await page.locator('#activeCount').textContent(), '');
  assert.equal(await page.locator('#activeList .active-row').count(), 0);
  await retryActive.click();
  await page.locator('#activeList .active-row').waitFor();
  assert.equal(await alphaCrest.getAttribute('src'), '/app/brand.svg');
  await chooseChat('All chats');
  assert.ok(!requests.some((value) => /\/me\/(history|segments|settings|results)(?:\?|$)/.test(value) && !value.includes('limit=5')), requests.join('\n'));
  const dotaChip = page.locator('#gameRail button[data-game="dota2"]');
  await page.locator('#gameRailRow').click();
  await dotaChip.waitFor();
  assert.equal(await dotaChip.locator('small').count(), 0);
  assert.ok(await page.locator('#app').evaluate((node) => node.inert));
  await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
  assert.equal(await page.locator('#scopeDialog').isVisible(), false);
  assert.equal(await page.locator('#gameRailRow').getAttribute('aria-expanded'), 'false');
  assert.equal(await page.evaluate(() => document.activeElement.id), 'gameRailRow');
  assert.equal(await page.locator('.screen.is-active').getAttribute('data-screen'), 'dashboard');
  const firstResults = page.waitForRequest((request) => new URL(request.url()).pathname.endsWith('/results'));
  await page.locator('[data-target="results"]').click();
  const oldResults = await firstResults;
  const abortedResults = page.waitForEvent('requestfailed', { predicate: (request) => request === oldResults });
  const newResults = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/results') && new URL(response.url()).searchParams.get('game') === 'DOTA2');
  const dota = page.waitForResponse((response) => response.url().includes('/dashboard?game=DOTA2'));
  await page.locator('#gameRailRow').click();
  await page.locator('#gameRail button').filter({ hasText: 'Dota 2' }).click();
  await dota;
  await abortedResults;
  assert.equal((await newResults).status(), 200);
  const march = page.locator('#resultsPeriodSwitch button').filter({ hasText: 'March 2026' });
  await march.click();
  await march.and(page.locator('[aria-pressed="true"]')).waitFor();
  const comparison = page.locator('#comparisonBody');
  await page.locator('section[data-screen="results"] [data-go="comparison"]').click();
  await comparison.getByRole('button', { name: 'Other Chat' }).waitFor();
  assert.equal(requests.some((path) => path.includes('/me/comparison')), false);
  await comparison.getByRole('button', { name: 'Other Chat' }).click();
  await comparison.getByRole('button', { name: 'Try again' }).click();
  await comparison.getByText('Shared matches 12 of 24').waitFor();
  assert.ok(requests.some((path) => {
    const url = new URL(path, 'https://app.test/');
    return url.pathname.endsWith('/comparison') && url.searchParams.get('period') === 'month:2026-03' && url.searchParams.get('game') === 'DOTA2';
  }));
  assert.equal(await comparison.locator('table').first().getByRole('row').count(), 5);
  assert.match(await comparison.locator('table').first().innerText(), /67%/);
  assert.match(await comparison.locator('.compare-loss').innerText(), /0\.321/);
  assert.equal(await comparison.locator('.compare-bin').count(), 2);
  await comparison.getByLabel('Compare with').selectOption({ index: 4 });
  assert.equal(await comparison.locator('img').count(), 0);
  assert.ok((await comparison.locator('table').last().innerText()).includes('<img>'));
  await comparison.getByLabel('Game and format').selectOption({ index: 2 });
  await comparison.getByText('Too few matches', { exact: false }).waitFor();
  assert.equal(await comparison.locator('.compare-loss').count(), 0);
  assert.equal(await comparison.locator('table').count(), 1);
  comparisonMode = 'empty';
  await simulateResume();
  await comparison.getByText('No settled matches', { exact: false }).waitFor();
  assert.equal(await comparison.locator('table').count(), 0);
  comparisonMode = 'full';
  await chooseChat('All chats');
  await comparison.getByRole('button', { name: 'Other Chat' }).waitFor();
  await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
  await march.and(page.locator('[aria-pressed="true"]')).waitFor();
  assert.equal(await comparison.textContent(), '');
  const resetResults = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname.endsWith('/results') && url.searchParams.get('game') === 'CS2' && url.searchParams.get('period') === 'all';
  });
  await page.locator('#gameRailRow').click();
  await page.locator('#gameRail button[data-game="cs2"]').click();
  assert.equal((await resetResults).status(), 200);
  await march.waitFor({ state: 'detached' });
  await page.locator('#resultsChats summary').click();
  await page.locator('#resultsChats').getByText('Outcome 100% · exact score 100% · points 5').waitFor();
  await page.locator('#resultsChats').getByText('Accuracy counts each match once.', { exact: false }).waitFor();
  failFormHistory = true;
  await page.locator('[data-target="analytics"]').click();
  const timeline = page.locator('#streakTimeline');
  await page.locator('#rollingChart .load-failed').waitFor();
  assert.equal(await timeline.ariaSnapshot(), '', 'failed history must not expose an unnamed graphic');
  failFormHistory = false;
  emptyFormHistory = true;
  await page.locator('#rollingChart').getByRole('button', { name: 'Try again' }).click();
  await timeline.getByText('Your sequence of results will appear here.').waitFor();
  assert.match(await timeline.ariaSnapshot(), /Your sequence of results will appear here/);
  emptyFormHistory = false;
  await page.locator('[data-target="dashboard"]').click();
  await page.locator('[data-target="analytics"]').click();
  await timeline.locator('.streak-mark').first().waitFor();
  assert.match(await timeline.ariaSnapshot(), /correct|error/i);
  const progress = page.locator('#progressBody');
  await progress.getByText('Show all days').waitFor();
  assert.equal(await progress.locator('.cal-cell').count(), 14);
  const calendarViewport = page.viewportSize();
  for (const width of [320, 390, 430]) {
    await page.setViewportSize({ width, height: 720 });
    for (const scale of [100, 135, 200]) {
      const fits = await progress.locator('.cal-cell').last().evaluate((cell, size) => {
        document.documentElement.style.fontSize = size + '%';
        const value = cell.querySelector('small');
        const digits = document.createRange();
        digits.selectNodeContents(value.firstChild);
        const box = cell.getBoundingClientRect();
        return value.firstChild.textContent === '100' && digits.getClientRects().length === 1 &&
          box.width >= 44 && box.height >= 44 && cell.scrollWidth <= cell.clientWidth &&
          cell.parentElement.scrollWidth <= cell.parentElement.clientWidth;
      }, scale);
      assert.ok(fits, 'calendar targets and percentages must fit at ' + width + 'px / ' + scale + '%');
    }
  }
  await page.evaluate(() => document.documentElement.style.removeProperty('font-size'));
  await page.setViewportSize(calendarViewport);
  assert.equal(await progress.locator('svg').count(), 0);
  await progress.getByText('Show all days').click();
  assert.equal(await progress.locator('.cal-cell').count(), 70);
  await progress.getByText('Picks on this day').click();
  await progress.getByText('Calendar Cup', { exact: false }).waitFor();
  await progress.locator('.cal-cell').nth(4).click();
  assert.equal(await progress.locator('.history-card').count(), 0);
  await chooseChat('Other Chat');
  await progress.locator('svg').waitFor();
  assert.equal(await progress.locator('svg').getAttribute('aria-label'), 'Last 1 day · best rank 1 · now 1');
  assert.equal(await progress.locator('.cal-cell[aria-pressed=true]').getAttribute('data-day'), '2026-12-22');
  await chooseChat('All chats');
  await progress.getByText('Select a group above', { exact: false }).waitFor();
  const hundred = page.locator('#rollingWindow').getByRole('button', { name: '100', exact: true });
  await hundred.click();
  await hundred.and(page.locator('[aria-pressed="true"]')).waitFor();
  await page.locator('#rollingChart svg').waitFor();
  await page.locator('#rollingLegend').getByText('100% all time', { exact: true }).waitFor();
  assert.equal(await page.locator('#tournamentTable .tournament-row').count(), 2);
  const dotaForm = page.locator('#crossGame .multiple').filter({ hasText: 'Dota 2' }).locator('.spark-mark');
  assert.deepEqual(await dotaForm.evaluateAll((marks) => marks.map((mark) => mark.classList.contains('won'))), [false, true]);
  assert.ok(requests.some((value) => value.includes('limit=4&cursor=analytics-fixture')), requests.join('\n'));
  await page.locator('[data-target="dashboard"]').click();
  await page.locator('section[data-screen="dashboard"] [data-go="schedule"]').click();
  await page.locator('#scheduleList .schedule-row').filter({ hasText: 'Alpha' }).getByText('Beta', { exact: true }).waitFor();
  await page.getByText('Showing the next 100 matches.', { exact: false }).waitFor();
  const scheduleLinks = page.locator('#scheduleList a');
  assert.equal(await scheduleLinks.count(), 1);
  await checkDeadline(scheduleLinks, '/schedule');
  assert.equal(await page.locator('#scheduleList').getByText('Late', { exact: true }).count(), 0);
  const beforeExpiry = await opens();
  scheduleDeadline = Date.now() + 1500;
  const replacement = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/schedule'));
  await scheduleLinks.click();
  await replacement;
  const expired = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/schedule'));
  await expired;
  await page.locator('#scheduleList').getByText('Showing the next 100 matches.', { exact: false }).waitFor();
  assert.equal(await page.locator('#scheduleList .schedule-row').count(), 0, 'expired starts disappear together');
  assert.equal(await scheduleLinks.count(), 0);
  assert.equal(await opens(), beforeExpiry);
  scheduleDeadline = pollDeadline;
  await page.locator('#chatRailRow').getByText('Personal subscriptions').waitFor();
  const personalExport = page.waitForRequest((request) => new URL(request.url()).pathname.endsWith('/schedule/ics'));
  await page.locator('#exportSchedule').click();
  const staleExport = await personalExport;
  const cancelledExport = page.waitForEvent('requestfailed', { predicate: (request) => request === staleExport });
  await chooseChat('Other Chat');
  await cancelledExport;
  const download = page.waitForEvent('download');
  await page.locator('#exportSchedule').click();
  assert.equal((await download).suggestedFilename(), 'cybersport-predictor.ics');
  await page.locator('section[data-screen="schedule"] [data-go="favorites"]').click();
  const teamsView = page.locator('#favoritesSurface');
  await teamsView.getByText('Visible teams').waitFor();
  await page.locator('#favoriteName').fill('Alpha');
  await page.locator('#favoriteSearch button').click();
  await teamsView.getByText('Open team').click();
  await teamsView.getByText('Group rank 3').waitFor();
  await simulateResume();
  await teamsView.getByText('Visible teams').waitFor();
  assert.equal(favoriteActions, 2);
  await chooseChat('My subscriptions');
  await teamsView.getByText('Personal list').waitFor();
  assert.equal(await page.locator('#favoriteName').inputValue(), '');
  await chooseChat('Other Chat');
  await teamsView.getByText('Visible teams').waitFor();
  await page.locator('#appBack').click();
  await page.locator('#scheduleList .schedule-row').filter({ hasText: 'Alpha' }).getByText('Beta', { exact: true }).waitFor();
  calendarOversize = true;
  await page.locator('#exportSchedule').click();
  await page.getByText('Select a game and export again.', { exact: false }).waitFor();
  await chooseChat('Personal subscriptions');
  await page.locator('[data-target="results"]').click();
  await page.locator('section[data-screen="results"] [data-go="duels"]').click();
  const duels = page.locator('#duelsSurface');
  await duels.getByText('Create invitation').click();
  await duels.getByText('Copy invitation').click();
  await duels.getByText('Link copied').waitFor();
  assert.equal(await page.evaluate(() => window.copiedInvitation), 'fixture');
  await page.evaluate(() => { window.rejectCopy = true; });
  await duels.getByText('Link copied').click();
  await duels.getByText('Select and copy', { exact: false }).waitFor();
  await page.locator('#appBack').click();
  await duels.getByText('Duel history').waitFor();
  assert.equal(duelActions, 1);
  await simulateResume();
  await duels.getByText('Create invitation').waitFor();
  await page.locator('[data-competition="records"]').click();
  await duels.getByText('Share card').waitFor();
  assert.equal(await page.evaluate(() => Boolean(window.sharedRecord)), false);
  await duels.getByText('Share card').click();
  assert.deepEqual(await page.evaluate(() => window.sharedRecord), [['files'], 'image/png', 'predictor-records.png']);
  const png = page.waitForEvent('download');
  await duels.getByText('Save PNG').click();
  assert.equal((await png).suggestedFilename(), 'predictor-records.png');
  await page.locator('[data-competition="league"]').click();
  await duels.getByText('Bronze · 3/5').waitFor();
  await page.locator('[data-competition="weekly"]').click();
  await duels.getByText('Weekly champion · 5/5').waitFor();
  await simulateResume();
  await duels.getByText('Weekly champion · 5/5').waitFor();
  assert.equal(await page.locator('[data-competition="weekly"]').getAttribute('aria-pressed'), 'true');
  assert.equal(duelActions, 1);
  await page.locator('section[data-screen="duels"] [data-go="comparison"]').click();
  await comparison.getByRole('button', { name: 'Other Chat' }).waitFor();
  await page.locator('#appBack').click();
  await duels.getByText('Weekly champion · 5/5').waitFor();
  await duels.locator('.menu-back').click();
  await page.locator('section[data-screen="results"] [data-go="playoffs"]').click();
  const bracket = page.locator('#playoffRounds');
  await bracket.locator('.bracket-heading').getByText('Semifinal').waitFor();
  assert.equal(await bracket.getByRole('link').count(), 0);
  assert.equal(await bracket.locator('.bracket-winner').textContent(), '✓ 2');
  await bracket.getByRole('button', { name: 'Third place' }).click();
  assert.equal(await bracket.locator('.bracket-heading').textContent(), 'Third place');
  await bracket.getByRole('button', { name: 'Round to be confirmed' }).click();
  assert.equal(await bracket.locator('.bracket-match').count(), 1);
  await bracket.getByRole('button', { name: 'Grand final' }).click();
  assert.equal(await bracket.locator('.bracket-heading').count(), 1);
  await simulateResume();
  await bracket.locator('.bracket-heading').getByText('Grand final').waitFor();
  assert.equal(await bracket.locator('.bracket-heading').count(), 1);
  await bracket.locator(':scope > select').selectOption('summer');
  await bracket.getByText('Summer Cup', { exact: true }).waitFor();
  assert.equal(await bracket.locator('.bracket-match').count(), 0);
  const finals = bracket.locator('.final-panel');
  const winner = finals.getByLabel('Champion');
  const runner = finals.getByLabel('Other finalist');
  const saveFinal = finals.getByRole('button', { name: 'Save prediction' });
  assert.equal(await saveFinal.isDisabled(), true);
  await winner.selectOption('a');
  assert.equal(await runner.locator('option[value="a"]').isDisabled(), true);
  await runner.selectOption('b');
  await saveFinal.click();
  await finals.getByText('Prediction saved').waitFor();
  assert.equal(finalPosts, 1);
  await simulateResume();
  await finals.getByText('Edit final prediction').click();
  assert.equal(finalPosts, 1);
  assert.equal(await winner.inputValue(), 'a');
  assert.equal(await saveFinal.isDisabled(), true);
  await winner.selectOption('c');
  await saveFinal.click();
  await finals.getByText('Something changed.', { exact: false }).waitFor();
  await finals.getByText('Missed champion · Finalists · 2 of 2').waitFor();
  assert.equal(await finals.locator('select').count(), 0);
  assert.equal(finalPosts, 2);
  await chooseChat('Other Chat');
  const pickLink = bracket.getByRole('link', { name: 'Change pick' });
  await pickLink.waitFor();
  assert.equal(await bracket.getByRole('link').count(), 1);
  assert.equal(await pickLink.getAttribute('href'), 'https://t.me/c/1123456789/17/42');
  await checkDeadline(pickLink, '/playoffs');
  await bracket.locator(':scope > select').selectOption('summer');
  await bracket.getByText('Summer Cup', { exact: true }).waitFor();
  playoffDeadline = Date.now() + 1200;
  await bracket.locator(':scope > select').selectOption('cup');
  await pickLink.waitFor();
  await pickLink.waitFor({ state: 'detached' });
  await bracket.locator('.bracket-heading').getByText('Grand final').waitFor();
  assert.equal(await bracket.getByRole('link').count(), 0);
  await chooseChat('All chats');
  await page.locator('[data-target="results"]').click();
  await page.locator('section[data-screen="results"] [data-go="history"]').click();
  await page.locator('#historyFeed').getByRole('button', { name: 'Try again' }).click();
  await page.getByText('Recent Cup').waitFor();
  await page.getByRole('button', { name: 'Load older predictions' }).click();
  await page.getByText('Older Cup').waitFor();
  assert.equal(await page.locator('#historyFeed .history-card').count(), 2);
  assert.equal(await page.locator('#historyFeed .date-label').count(), 1);
  await page.locator('#historyFeed .score-details summary').first().click();
  await page.locator('#historyFeed').getByText('BO3 · Maximum 2').waitFor();
  await page.locator('#historyFeed .score-details summary').last().click();
  await page.locator('#historyFeed').getByText('These groups used different rules.', { exact: false }).waitFor();
  assert.equal(await page.locator('#historyFeed .scoring-scale').count(), 1);
  assert.equal(await page.locator('#historyFeed').getByText('Odds · 2:1 × 3.25 → -1.00').count(), 1);
  const scopedChat = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname.endsWith('/dashboard') && url.searchParams.get('chat') === '-556';
  });
  await chooseChat('Other Chat');
  assert.equal((await scopedChat).status(), 200);
  await page.locator('[data-target="dashboard"]').click();
  await page.locator('section[data-screen="dashboard"] [data-go="achievements"]').click();
  const achievements = page.locator('#achievementList');
  const medallist = achievements.locator('.achievement-card.earned').filter({ hasText: 'Medallist' });
  const showAward = async (section) => {
    await page.locator('[data-award="' + section + '"]').click();
    assert.equal(await page.locator('[data-award-panel]:visible').count(), 1);
    assert.equal(await page.locator('[data-award="' + section + '"]').getAttribute('aria-pressed'), 'true');
  };
  await page.locator('.chat-row .odds-return').filter({ hasText: 'Balance +0.64 · ROI +32.0% · settled 2' }).waitFor();
  await page.locator('#medalList').getByText('Medal fixture').waitFor();
  await showAward('goals');
  await achievements.getByText('Selected award', { exact: false }).waitFor();
  assert.doesNotMatch(await achievements.innerText(), /Other award/);
  assert.equal(await medallist.count(), 1);
  assert.equal(await achievements.getByRole('link').count(), 1);
  await page.setViewportSize({ width: 320, height: 844 });
  await page.waitForFunction(() => document.documentElement.scrollWidth <= 320 &&
    [...document.querySelectorAll('.achievement-card,.chat-row,.medal-card')].every((node) => node.scrollWidth <= node.clientWidth + 1));
  await page.setViewportSize({ width: 390, height: 844 });
  await achievements.getByRole('link').click();
  assert.equal(await page.evaluate(() => window.Telegram.WebApp.openedPolls.at(-1)), 'https://t.me/c/1123456789/17/11');
  await showAward('year');
  assert.equal(await page.locator('#gameRailRow').isVisible(), false, 'year voting is group-wide');
  const yearLink = page.locator('#yearElection a');
  await yearLink.waitFor();
  assert.equal(await yearLink.getAttribute('href'), 'https://t.me/c/1123456789/17/43');
  const ballot = page.locator('#yearElection');
  const currentYear = new Date().getFullYear();
  assert.equal(await ballot.locator('select').last().inputValue(), String(currentYear - 1));
  assert.deepEqual(await ballot.locator('.year-candidate b').allTextContents(), ['A · Same', 'B · Same']);
  assert.doesNotMatch(await ballot.innerText(), /1 vote|2 votes|🏆/);
  await checkDeadline(yearLink, '/year-election');
  await ballot.locator('select').last().selectOption(String(currentYear));
  await ballot.getByText('Counting the results').waitFor();
  assert.equal(await yearLink.innerText(), 'Open poll');
  assert.doesNotMatch(await ballot.innerText(), /Voting until|1 vote|2 votes|🏆/);
  await chooseChat('All chats');
  await showAward('goals');
  await achievements.getByText('Other award', { exact: false }).waitFor();
  assert.equal(await achievements.getByRole('link').count(), 1);
  await showAward('year');
  await page.locator('#yearElection select').first().selectOption('-555');
  await page.locator('#yearElection a[href$="/41"]').click();
  assert.match(await ballot.locator('.year-winner').innerText(), /🏆 B · Same/);
  assert.match(await ballot.locator('.year-winner').innerText(), /2 votes/);
  assert.match(await ballot.locator('.year-candidate').innerText(), /1 vote$/);
  assert.equal(await page.evaluate(() => window.Telegram.WebApp.openedPolls.at(-1)), 'https://t.me/c/1123456789/41');
  await chooseChat('Other Chat');
  await page.locator('#yearElection a[href$="/43"]').waitFor();
  await showAward('goals');
  await medallist.waitFor();
  await showAward('medals');
  awardsAccess = false;
  failMedalRequest = true;
  await page.locator('#gameRailRow').click();
  await dotaChip.click();
  await page.locator('#chatStandings').getByRole('button', { name: 'Try again' }).waitFor();
  await showAward('goals');
  await achievements.getByText('Selected award', { exact: false }).waitFor();
  assert.doesNotMatch(await achievements.innerText(), /Other award/);
  assert.equal(await achievements.getByRole('link').count(), 0);
  assert.equal(await page.locator('#medalList .medal-card').count(), 0);
  assert.equal(await medallist.count(), 0);
  await showAward('medals');
  await page.locator('#chatStandings').getByRole('button', { name: 'Try again' }).click();
  await page.locator('#medalList').getByText('No medals in the selected game and chat yet.').waitFor();
  assert.equal(await medallist.count(), 0);
  await page.locator('#gameRailRow').click();
  await page.locator('#gameRail button[data-game="cs2"]').click();
  await showAward('goals');
  await medallist.waitFor();
  assert.equal(await page.locator('#achievementSummary article').count(), 3);
  await page.locator('[data-target="dashboard"]').click();
  awardsAccess = true;
  failAnnualRequest = true;
  await page.locator('section[data-screen="dashboard"] [data-go="achievements"]').click();
  await achievements.getByText('Could not load annual awards.').waitFor();
  await medallist.waitFor();
  assert.equal(await page.locator('#achievementSummary article').count(), 0);
  assert.equal(await achievements.getByRole('link').count(), 0);
  await achievements.getByRole('button', { name: 'Try again' }).click();
  await achievements.getByRole('link').waitFor();
  assert.equal(await page.locator('#achievementSummary article').count(), 3);
  awardsAccess = false;
  await simulateResume();
  await achievements.getByText('Selected award', { exact: false }).waitFor();
  assert.equal(await achievements.getByRole('link').count(), 0);
  await page.locator('[data-target="profile"]').click();
  await page.locator('section[data-screen="profile"] [data-go="settings"]').click();
  await page.locator('#personalSettings').getByText('Language', { exact: true }).waitFor();
  assert.ok(personalReads > 0);
  assert.equal(summaryReads, 0, 'personal settings requested group access');
  assert.equal(await page.locator('#adminChat option').count(), 0);
  await page.locator('[data-setting-key="personal-timezone"]').fill('Europe/Moscow');
  const writes = changedSettings;
  await simulateResume();
  await page.locator('[data-setting-key="personal-timezone"]').waitFor();
  assert.equal(await page.locator('[data-setting-key="personal-timezone"]').inputValue(), 'Europe/Moscow');
  assert.equal(writes, changedSettings);
  const personalSaved = page.waitForResponse((response) =>
    new URL(response.url()).searchParams.get('view') === 'personal' && response.request().method() === 'PATCH');
  await page.locator('form').filter({ has: page.locator('[data-setting-key="personal-timezone"]') }).getByRole('button', { name: 'Save' }).click();
  assert.equal((await personalSaved).status(), 200);
  await page.waitForFunction(() => document.querySelector('[data-setting-key="personal-timezone"]').defaultValue === 'Europe/Moscow');
  assert.equal(await page.locator('#chatSettings').isVisible(), false);
  const picker = page.getByLabel('Theme', { exact: true });
  const colorScheme = () => page.locator('html').evaluate((root) => getComputedStyle(root).colorScheme);
  const telegramScheme = (scheme) => page.evaluate((value) => {
    const webApp = window.Telegram.WebApp;
    webApp.colorScheme = value;
    webApp.themeChanged();
  }, scheme);
  assert.equal(await picker.inputValue(), 'auto');
  assert.equal(await colorScheme(), 'dark');
  await telegramScheme('light');
  assert.equal(await colorScheme(), 'light');
  assert.equal((await page.evaluate(() => window.Telegram.WebApp.headerColor)).toLowerCase(), '#f3f6fa');
  await picker.selectOption('dark');
  await telegramScheme('light');
  assert.equal(await colorScheme(), 'dark');
  assert.equal(await page.evaluate(() => localStorage.getItem('predictor.theme')), 'dark');
  await picker.selectOption('auto');
  assert.equal(await colorScheme(), 'light');
  await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
  await page.locator('[data-screen="profile"].is-active').waitFor();
  failSummary = true;
  await page.getByRole('button', { name: 'Administration', exact: true }).click();
  const summaryRetry = page.locator('#adminSettingsStatus').getByRole('button', { name: 'Try again' });
  await summaryRetry.waitFor();
  assert.equal(await page.locator('#adminSettingsOpen').isVisible(), false);
  failSummary = false;
  await summaryRetry.click();
  await page.locator('#adminSettingsOpen').waitFor();
  await page.getByRole('button', { name: 'Personal menu' }).click();
  await page.locator('[data-screen="menu"].is-active #menuSurface').getByText('Personal dashboard').waitFor();
  assert.equal(await page.locator('#adminSurface').textContent(), '');
  await page.locator('#appBack').click();
  await page.getByRole('button', { name: 'Manage groups' }).click();
  await page.locator('#adminSurface').getByText('Managed groups').waitFor();
  denyAdminAction = 403;
  const adminSurface = page.locator('#adminSurface');
  const adminStatus = page.locator('#adminStatus');
  await adminSurface.getByRole('button', { name: 'Other Chat' }).click();
  await adminStatus.getByText('You do not have permission', { exact: false }).waitFor();
  assert.equal(await adminSurface.textContent(), '', 'denied menu must not retain old group actions');
  assert.equal(await page.locator('#accessNotice').isVisible(), false);
  assert.equal(await adminStatus.getByRole('button').count(), 0, 'use the existing admin home control');
  denyAdminAction = 404;
  await page.locator('#adminHome').click();
  await page.getByRole('button', { name: 'Manage groups' }).click();
  assert.equal(adminActionCount, 1, 'recovery must not replay the denied action');
  await adminSurface.getByRole('button', { name: 'Other Chat' }).click();
  await adminStatus.getByText('You do not have permission', { exact: false }).waitFor();
  assert.equal(await adminSurface.textContent(), '', 'removed group actions still visible');
  assert.equal(adminActionCount, 2);
  denyAdminAction = false;
  await page.locator('#adminHome').click();
  await page.getByRole('button', { name: 'Manage groups' }).click();
  let releaseAdminAction;
  delayAdminAction = new Promise((resolve) => { releaseAdminAction = resolve; });
  const slowRequest = page.waitForRequest((request) => new URL(request.url()).pathname.endsWith('/me/menu') && request.postDataJSON().callback === 'admin:group:-fg');
  await adminSurface.getByRole('button', { name: 'Other Chat' }).click();
  await slowRequest;
  await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
  await page.locator('[data-screen="profile"].is-active').waitFor();
  const delayedResponse = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/me/menu'));
  releaseAdminAction(); delayAdminAction = null;
  await delayedResponse;
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await adminSurface.textContent(), '', 'late response restored the previous admin screen');
  assert.equal(await page.locator('#adminChat option').count(), 0, 'stale group names in picker');
  await page.locator('#adminOpen').click();
  await page.getByRole('button', { name: 'Manage groups' }).waitFor();
  assert.equal(adminActionCount, 3);
  assert.equal(await adminSurface.getAttribute('aria-busy'), null);
  assert.equal(await page.locator('#adminHome').isVisible(), false, 'no duplicate home action on admin landing');
  assert.equal(await page.locator('#adminDirectory').isVisible(), true);
  await page.locator('#adminSettingsOpen').click();
  await page.locator('#adminChat').getByRole('option', { name: 'Other Chat' }).waitFor({ state: 'attached' });
  assert.equal(await page.locator('#adminChat').inputValue(), '');
  await page.locator('#adminChat').selectOption('-556');
  const failedGroup = page.locator('#chatSettings .load-failed button');
  await failedGroup.waitFor();
  assert.equal(await page.locator('#chatSettings .chat-editor').count(), 0);
  wrongGroup = false;
  await failedGroup.click();
  const auto = page.locator('#chatSettings').getByRole('switch', { name: 'Dota 2: auto-subscribe to top-tier tournaments', includeHidden: true });
  await auto.and(page.locator('[aria-checked="true"]')).waitFor({ state: 'attached' });
  const setupEntry = page.getByRole('button', { name: 'Setup polls', exact: true });
  const surveys = page.locator('[data-settings-section="-556:surveys"]');
  await surveys.waitFor();
  assert.deepEqual(await page.locator('.chat-editor > details, .chat-editor > button').evaluateAll(nodes => nodes.map(n => n.dataset.settingsSection || n.textContent)),
    ['-556:games', '-556:polls', '-556:appearance-root', '-556:notify', '-556:surveys', 'Access', '-556:results']);
  await surveys.locator('summary').click();
  const singlePoll = surveys.getByRole('button', { name: 'Single group poll' });
  await singlePoll.waitFor();
  assert.equal(await page.locator('#appStatus:not(.is-error)').isVisible(), false);
  if (process.env.MINIAPP_SURVEY_SCREENSHOT) await page.locator('.chat-editor').screenshot({ path: process.env.MINIAPP_SURVEY_SCREENSHOT });
  await setupEntry.click();
  const reviewSetup = adminSurface.getByRole('button', { name: 'Review selection' });
  const startSetup = adminSurface.getByRole('button', { name: 'Start poll' });
  await adminSurface.getByRole('button', { name: 'Rules', pressed: true }).waitFor();
  assert.equal(await page.locator('#adminDirectory').isVisible(), false, 'group action must hide the general admin intro');
  assert.equal(await page.locator('#adminHome').isVisible(), false, 'Back is already available in the form');
  await adminSurface.getByRole('button', { name: 'Scoring', pressed: false }).press('Enter');
  await reviewSetup.waitFor();
  assert.ok(await adminSurface.getByRole('button', { name: 'Scoring', pressed: true }).evaluate((item) => item === document.activeElement));
  await reviewSetup.click();
  await startSetup.waitFor();
  await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
  await adminSurface.getByRole('button', { name: 'Scoring', pressed: true }).waitFor();
  assert.deepEqual(setupActions, [
    { chat_id: -556, callback: 'ask:pick:0' },
    { callback: 'c-fg|ask:pick:1' }, { callback: 'c-fg|ask:review:1' }, { callback: 'c-fg|ask:pick:1' },
  ], 'system Back must only follow the scoped return action');
  await reviewSetup.click();
  await startSetup.click();
  await adminSurface.getByText('Queued one poll').waitFor();
  assert.equal(await startSetup.count(), 0);
  await page.locator('#appBack').click();
  await adminSurface.getByRole('button', { name: 'Scoring', pressed: false }).waitFor();
  setupAllowed = false;
  await page.locator('#appBack').click();
  await auto.and(page.locator('[aria-checked="true"]')).waitFor({ state: 'attached' });
  await singlePoll.waitFor();
  assert.equal(await setupEntry.count(), 0, 'lost admin permission retained setup polls');
  assert.equal(setupActions.filter((action) => action.callback.includes('ask:send:')).length, 1, 'return repeated a write');
  const gameSettings = page.locator('[data-settings-section="-556:games"]');
  await gameSettings.locator('summary').click();
  const review = gameSettings.getByRole('button', { name: /Dota 2.*Turn off/ });
  const beforeReview = changedSettings;
  await review.click();
  await adminSurface.getByText('Turn off Dota 2 in Other Chat?').waitFor();
  assert.deepEqual(gameActions, [{ chat_id: -556, callback: 'cfg:games:review:DOTA2' }]);
  await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
  await review.waitFor();
  assert.equal(gameActions.length, 1, 'back must not request or repeat a disable');
  await review.click();
  await adminSurface.getByRole('button', { name: 'Request deactivation' }).click();
  await adminSurface.getByText('Waiting for a second manager').waitFor();
  await page.locator('#appBack').click();
  await auto.and(page.locator('[aria-checked="true"]')).waitFor({ state: 'attached' });
  assert.equal(gameActions.length, 3);
  assert.deepEqual(gameActions[2], { callback: 'c-fg|cfg:games:off:DOTA2' });
  assert.equal(changedSettings, beforeReview, 'no PATCH while waiting for approval');
  const pollsSection = page.locator('[data-settings-section="-556:polls"]');
  if (!await pollsSection.evaluate((section) => section.open)) await pollsSection.locator('summary').first().click();
  const scales = pollsSection.locator('[data-settings-section="-556:scales"]');
  await scales.locator('summary').click();
  const cup = scales.locator('#scale--556-cup');
  assert.match(await cup.locator('option:checked').textContent(), /Inherit.*Series/i);
  for (const mode of ['exact', 'inherit']) {
    const saved = page.waitForResponse(r => r.request().method() === 'PATCH' && r.url().endsWith('/chats/-556/settings'));
    await cup.selectOption(mode);
    assert.equal((await saved).status(), 200);
    await page.waitForFunction(value => document.querySelector('#scale--556-cup')?.value === value && !document.querySelector('#scale--556-cup').disabled, mode);
    assert.equal(pointsScopes[0].mode, 'series');
    assert.equal(pointsScopes[1].mode, mode === 'inherit' ? '' : mode);
  }
  await scales.locator('summary').click();
  const cardMode = pollsSection.locator('select[id^="poll-card-mode-"]');
  const cardImage = pollsSection.locator('img.poll-media-preview');
  const saveCard = pollsSection.getByRole('button', { name: 'Save card appearance' });
  assert.equal(await cardMode.inputValue(), 'PHOTO');
  assert.equal(await saveCard.isDisabled(), true);
  await cardImage.waitFor();
  assert.match(await cardImage.getAttribute('src'), /motion=0$/);
  const previewHint = pollsSection.locator('.poll-media-setting .menu-details .field-hint');
  assert.match(await previewHint.textContent(), /include the image/);
  assert.equal(await cardMode.getAttribute('aria-describedby'), null);
  assert.match(await page.locator('[data-i18n="ui.help_change_body"]').textContent(), /retract your vote/i);
  const beforePreview = changedSettings;
  await cardMode.selectOption('ANIMATION');
  assert.match(await cardImage.getAttribute('src'), /motion=0$/);
  const playCard = pollsSection.getByRole('button', { name: 'Play animation' });
  assert.match(await previewHint.textContent(), /try a static card/);
  const playbackHint = pollsSection.getByText(/open animations as files/);
  assert.ok(await playbackHint.isVisible());
  assert.equal(await cardMode.getAttribute('aria-describedby'), await playbackHint.getAttribute('id'));
  assert.equal(animationPreviews, 0);
  const scoring = pollsSection.getByLabel('Group scoring', { exact: true });
  const previousViewport = page.viewportSize();
  for (const width of [320, 360, 390, 412, 430]) {
    await page.setViewportSize({ width, height: 844 });
    assert.ok(await cardImage.evaluate((image) => {
      const preview = image.parentElement;
      const bounds = preview.getBoundingClientRect();
      return preview.scrollWidth <= preview.clientWidth && [image, preview.querySelector('button')].every((item) => {
        const rect = item.getBoundingClientRect();
        return rect.width > 0 && rect.left >= bounds.left && rect.right <= bounds.right;
      });
    }), 'The image and play button must fit the poll preview at ' + width);
    assert.ok(await scoring.evaluate((select) => {
      const rect = select.getBoundingClientRect();
      return rect.height >= 44 && rect.top >= select.labels[0].getBoundingClientRect().bottom;
    }));
  }
  await page.setViewportSize(previousViewport);
  assert.equal(await scoring.locator('option[value="current"]').textContent(), 'Standard scoring');
  assert.match(await pollsSection.innerText(), /5\/3\/1\/0 for BO5.*3\/1\/0 for BO3.*2\/0 for BO2 and BO1/);
  await playCard.click();
  await playCard.waitFor({ state: 'detached' });
  assert.equal(animationPreviews, 1);
  await page.waitForFunction(() => document.querySelector('.poll-media-preview')?.naturalWidth > 0);
  assert.match(await cardImage.getAttribute('src'), /motion=0$/);
  assert.match(await previewHint.textContent(), /animation preview failed/i);
  assert.equal(await cardMode.inputValue(), 'ANIMATION');
  assert.equal(await saveCard.isEnabled(), true);
  assert.ok(await playbackHint.isVisible());
  assert.equal(changedSettings, beforePreview, 'failed preview changed group settings');
  await cardMode.selectOption('NONE');
  assert.ok(await playbackHint.isHidden());
  assert.equal(await cardMode.getAttribute('aria-describedby'), null);
  await cardImage.waitFor({ state: 'detached' });
  assert.match(await previewHint.textContent(), /without an image/);
  await cardMode.selectOption('PHOTO');
  await cardImage.evaluate((image) => { image.src = 'data:image/png;base64,AAAA'; });
  await previewHint.filter({ hasText: 'Preview unavailable' }).waitFor();
  assert.equal(await cardImage.count(), 0);
  await cardMode.selectOption('NONE');
  assert.equal(pollMediaMode, undefined);
  const oddsSection = pollsSection.locator('[data-settings-section="-556:odds"]');
  await oddsSection.locator(':scope > summary').click();
  const oddsMode = oddsSection.locator('select[id^="odds-mode-"]');
  await oddsSection.getByText('Internal odds (experimental)', { exact: false }).waitFor();
  const enableOdds = oddsSection.getByRole('checkbox', { name: 'Internal odds for new tournaments' });
  const saveOdds = oddsSection.locator('button.wide-link');
  assert.equal(await saveOdds.isDisabled(), true);
  await oddsMode.selectOption('LATE');
  await enableOdds.check();
  const saveMode = page.waitForResponse((response) => response.request().method() === 'PATCH' && response.url().endsWith('/chats/-556/settings'));
  await saveCard.click();
  assert.equal((await saveMode).status(), 200);
  await pollsSection.locator('button:disabled').filter({ hasText: 'Save card appearance' }).waitFor({ state: 'attached' });
  assert.equal(pollMediaMode, 'NONE');
  assert.equal(await oddsMode.inputValue(), 'LATE', 'another save must preserve an odds draft');
  assert.equal(await enableOdds.isChecked(), true);
  assert.equal(oddsPolicy.enabled, false, 'a draft was sent early');
  await cardMode.selectOption('PHOTO');
  await saveOdds.click();
  await oddsSection.locator('button.wide-link:disabled').waitFor();
  await page.waitForFunction(() => document.querySelector('[data-setting-key$="-odds-mode"]')?.dataset.savedValue === 'LATE');
  assert.deepEqual(oddsPolicy, { enabled: true, mode: 'LATE', rankings: 'BOTH', primary: 'ODDS' });
  assert.equal(await cardMode.inputValue(), 'PHOTO', 'another save must preserve the proposed card');
  assert.equal(await saveCard.isEnabled(), true);
  await oddsSection.getByText('Presets', { exact: true }).click();
  await oddsSection.locator('.odds-option').filter({ hasText: 'Dual rankings' }).click();
  assert.equal(oddsPolicy.mode, 'LATE');
  assert.match(await oddsSection.locator('details .field-hint').textContent(), /4.20/);
  await oddsSection.locator('.odds-confirm').click();
  await page.waitForFunction(() => document.querySelector('[data-setting-key$="-odds-mode"]')?.dataset.savedValue === 'INSTANT');
  assert.equal(await oddsMode.inputValue(), 'INSTANT');
  await cardMode.selectOption('NONE');
  const notifications = page.locator('[data-settings-section="-556:notify"]');
  if (!await notifications.evaluate((section) => section.open)) await notifications.locator(':scope > summary').click();
  const holidays = page.locator('[data-settings-section="-556:holidays"]');
  await holidays.locator(':scope > summary').click();
  assert.match(await holidays.textContent(), /10:00/);
  const holidaySwitches = holidays.getByRole('switch');
  assert.equal(await holidaySwitches.count(), 3);
  for (const toggle of await holidaySwitches.all()) assert.equal(await toggle.getAttribute('aria-checked'), 'false');
  const newYear = holidays.getByRole('switch', { name: /New Year/ });
  await newYear.click();
  await page.waitForFunction(() => document.querySelector('[data-settings-section="-556:holidays"] [role="switch"]')?.getAttribute('aria-checked') === 'true');
  assert.deepEqual(savedNotify, { kind: 'holiday_new_year', on: true });
  assert.deepEqual(holidayNotify.map((entry) => entry.on), [true, false, false]);
  await newYear.click();
  await page.waitForFunction(() => document.querySelector('[data-settings-section="-556:holidays"] [role="switch"]')?.getAttribute('aria-checked') === 'false');
  assert.deepEqual(holidayNotify.map((entry) => entry.on), [false, false, false]);
  const windowSection = page.locator('[data-settings-section="-556:notify:quiet"]');
  const windowTitle = windowSection.locator(':scope > summary');
  assert.match(await windowTitle.textContent(), /23:00–08:30/);
  await windowTitle.click();
  const form = windowSection.locator('form');
  assert.match(await form.locator('.field-group-label').textContent(), /UTC/);
  const from = form.locator('[data-setting-key$="-quiet-from"]');
  const to = form.locator('[data-setting-key$="-quiet-to"]');
  const saveWindow = form.getByRole('button', { name: 'Save' });
  await from.fill('00:00');
  await to.fill('00:00');
  const previousWrites = changedSettings;
  await saveWindow.click();
  await form.locator('.settings-error').waitFor();
  assert.equal(changedSettings, previousWrites);
  await to.fill('07:00');
  await saveWindow.click();
  await windowTitle.filter({ hasText: '00:00–07:00' }).waitFor();
  assert.equal(await from.inputValue(), '00:00');
  assert.equal(await to.inputValue(), '07:00');
  await page.setViewportSize({ width: 320, height: 844 });
  assert.equal((await from.boundingBox()).y, (await to.boundingBox()).y);
  await page.setViewportSize(previousViewport);
  assert.deepEqual(quiet, { quiet_from: 0, quiet_to: 420, quiet_silent: true });
  assert.equal(await windowSection.getByRole('switch').getAttribute('aria-checked'), 'true');
  await form.getByRole('button', { name: 'Turn off' }).click();
  await windowTitle.filter({ hasText: 'not set' }).waitFor();
  assert.deepEqual(quiet, { quiet_from: -1, quiet_to: -1, quiet_silent: true });
  const timeSection = page.locator('[data-settings-section="-556:time"]');
  await timeSection.locator('summary').click();
  const zone = page.locator('[data-setting-key="chat--556-timezone"]');
  await zone.fill('Europe/Moscow');
  await page.locator('#appBack').click();
  autoSubscribe = false;
  await page.locator('#adminSettingsOpen').click();
  await auto.and(page.locator('[aria-checked="false"]')).waitFor({ state: 'attached' });
  assert.equal(await cardMode.inputValue(), 'NONE');
  assert.equal(await cardImage.count(), 0);
  assert.equal(animationPreviews, 1);
  const forbiddenSettings = page.waitForResponse((response) => new URL(response.url()).pathname === '/api/miniapp/v1/chats/-557/settings');
  await page.locator('#adminChat').selectOption('-557');
  assert.equal((await forbiddenSettings).status(), 403);
  await auto.waitFor({ state: 'detached' });
  assert.equal(await page.locator('#adminChat option[value="-557"]').count(), 0);
  await page.locator('#adminChat').selectOption('-556');
  await zone.waitFor();
  assert.equal(await zone.inputValue(), 'Europe/Moscow');
  await page.locator('[data-settings-section="-556:results"] > summary').click();
  await page.getByRole('button', { name: 'Manage this group' }).click();
  await page.locator('#adminSurface').getByText('Managing Other Chat').waitFor();
  assert.equal(await page.locator('#menuSurface').isVisible(), false);
  await page.locator('#appBack').click();
  await zone.waitFor();
  rejectGroupSaves = true;
  const rejectedSave = page.waitForResponse((response) =>
    new URL(response.url()).pathname === '/api/miniapp/v1/chats/-556/settings' && response.request().method() === 'PATCH');
  await page.locator('form').filter({ has: zone }).getByRole('button', { name: 'Save' }).click();
  assert.equal((await rejectedSave).status(), 403);
  await zone.waitFor({ state: 'detached' });
  assert.equal(await page.locator('#chatSettings').locator('input, select, [role="switch"]').count(), 0);
  const retryGroups = page.locator('#chatSettings').getByRole('button', { name: 'Try again', exact: true });
  await retryGroups.waitFor();
  assert.equal(await page.locator('#adminChat option[value="-556"]').count(), 0);
  const writesAfterDenial = changedSettings;
  rejectGroupSaves = false;
  singleAdminGroup = true;
  await retryGroups.click();
  await page.locator('.chat-editor-title', { hasText: 'Other Chat' }).waitFor();
  assert.equal(await page.locator('#adminChatPicker').isVisible(), false);
  await notifications.waitFor();
  assert.equal(await notifications.evaluate((section) => section.open), false, 'revocation must clear expanded group sections');
  await notifications.locator(':scope > summary').click();
  await timeSection.waitFor();
  assert.equal(await zone.inputValue(), 'UTC', 'revoked draft was restored');
  assert.equal(changedSettings, writesAfterDenial, 'retry repeated the rejected write');
  if (!await timeSection.evaluate((section) => section.open)) await timeSection.locator('summary').click();
  await zone.fill('Europe/London');
  let releaseSave;
  delayGroupSave = new Promise((resolve) => { releaseSave = resolve; });
  const slowPatch = page.waitForRequest((request) => request.method() === 'PATCH');
  await page.locator('form').filter({ has: zone }).getByRole('button', { name: 'Save' }).click();
  await slowPatch;
  await page.locator('[data-target="profile"]').click();
  const savedLater = page.waitForResponse((response) => response.request().method() === 'PATCH');
  releaseSave(); delayGroupSave = null;
  await savedLater;
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await page.locator('#chatSettings').textContent(), '', 'a late save restored old settings');
  assert.equal(await page.locator('#adminChat option').count(), 0);
  assert.equal(changedSettings, writesAfterDenial + 1);
  await page.locator('[data-target="results"]').click();
  failAdminEntry = true;
  await page.locator('[data-target="profile"]').click();
  const entryRetry = page.locator('#adminEntryStatus button');
  await entryRetry.waitFor();
  assert.equal(await page.locator('#adminOpen').isVisible(), false);
  failAdminEntry = false;
  await entryRetry.click();
  await page.locator('#adminOpen').waitFor();
  assert.equal(await page.locator('#adminEntryStatus').textContent(), '');
  await page.locator('[data-target="results"]').click();
  adminAllowed = false;
  const entryChecked = page.waitForResponse((response) => response.url().endsWith('/me/admin?view=entry'));
  await page.locator('[data-target="profile"]').click();
  await entryChecked;
  await page.locator('#adminOpen').waitFor({ state: 'hidden' });
  assert.equal(await entryRetry.count(), 0, 'denied access must not prompt for retry');
  approvalRequired = true;
  await page.reload();
  await page.locator('#app[data-state="forbidden"]').waitFor();
  await page.locator('#accessNotice').getByRole('button', { name: 'Request access' }).waitFor();
  assert.equal(await page.locator('main').isHidden(), true);
  assert.equal(accessRequests, 0);
  approvalRequired = false;
  await page.reload();
  await page.locator('#app[data-state="ready"]').waitFor();
  await page.locator('[data-target="results"]').click();
  await chooseChat('Test Chat');
  await page.locator('#accessNotice').waitFor({state:'visible'});
  const access = page.locator('#accessNotice');
  await access.getByRole('button', { name: 'Request access' }).click();
  await access.getByRole('button', { name: 'Try again' }).click();
  await access.getByText('Your access request has been sent.', { exact: false }).waitFor();
  assert.equal(accessRequests, 2);
  assert.equal(await page.locator('main').textContent(), '');
  assert.equal(await page.locator('#chatRail').textContent(), '');
  assert.equal(await page.locator('#profilePill').textContent(), '');
  assert.equal(await page.locator('#profilePill').getAttribute('data-initial'), null);
  showOpenPolls = true;
  adminAllowed = true;
  for (const language of ['RU', 'EN']) {
    locale = language;
    await page.goto('https://app.test/app/?screen=retired-menu');
    await page.locator('#activeList .active-row').nth(1).waitFor();
    assert.equal(await page.locator('#appStatus').textContent(), language === 'RU'
      ? 'Раздел больше недоступен. Открыта главная.' : 'This section is no longer available. Home is open.');
    const home = page.locator('#app[data-state="ready"]');
    for (const failure of ['temporary', 'missing', 'denied']) {
      if (failure === 'denied') await page.locator('[data-target="results"]').click();
      const before = dashboardScopes.length;
      chatFailure = failure;
      await chooseChat('Other Chat');
      const action = page.locator('#accessNotice button');
      await action.waitFor();
      assert.equal(await page.locator('main').isHidden(), true);
      assert.deepEqual(dashboardScopes.slice(before), ['-556'], 'unexpected change to all chats');
      assert.equal(await page.evaluate(() => window.Telegram.WebApp.BackButton.visible), false);
      await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
      assert.equal(await page.locator('.screen.is-active').getAttribute('data-screen'), failure === 'denied' ? 'results' : 'dashboard');
      const retry = failure === 'temporary';
      assert.equal(await action.textContent(), retry
        ? (language === 'RU' ? 'Попробовать снова' : 'Try again')
        : (language === 'RU' ? 'Все чаты' : 'All chats'));
      chatFailure = undefined;
      await action.click();
      await home.waitFor();
      assert.deepEqual(dashboardScopes.slice(before), ['-556', retry ? '-556' : null]);
      if (failure === 'denied') {
        assert.equal(await page.evaluate(() => window.Telegram.WebApp.BackButton.visible), true);
        await page.evaluate(() => window.Telegram.WebApp.BackButton.click());
      }
      if (retry) {
        await chooseChat(language === 'RU' ? 'Все чаты' : 'All chats');
        await page.locator('#activeList .active-row').nth(1).waitFor();
      }
    }
    await page.locator('#activeList .active-row').nth(1).waitFor();
    assert.equal(await page.locator('html').getAttribute('lang'), language.toLowerCase());
    const preview = page.locator('#openPollList .odds-preview');
    await preview.locator('summary').click();
    assert.deepEqual(await preview.locator('thead th').allTextContents(), language === 'RU'
      ? ['Счёт', 'Модель', 'Рынок'] : ['Score', 'Model', 'Market']);
    const originalViewport = page.viewportSize();
    for (const width of [320, 390, 430]) {
      await page.setViewportSize({ width, height: 720 });
      for (const scale of [100, 135, 200]) {
        const fits = await preview.locator('table').evaluate((table, size) => {
          document.documentElement.style.fontSize = size + '%';
          const cells = [...table.querySelectorAll('th,td')];
          const values = [...table.querySelectorAll('tbody tr:first-child td')];
          const original = values.map((cell) => cell.textContent);
          const readable = () => table.getBoundingClientRect().right <= innerWidth && cells.every((cell) => {
            const text = document.createRange();
            text.selectNodeContents(cell);
            return text.getClientRects().length === 1 && cell.scrollWidth <= cell.clientWidth + 1;
          });
          const normal = readable();
          values.forEach((cell) => { cell.textContent = '1000.00'; });
          const wide = readable();
          values.forEach((cell, index) => { cell.textContent = original[index]; });
          return normal && wide;
        }, scale);
        assert.ok(fits, 'odds must stay readable at ' + language + ' ' + width + 'px / ' + scale + '%');
      }
    }
    await page.evaluate(() => document.documentElement.style.removeProperty('font-size'));
    await page.setViewportSize(originalViewport);
    await preview.locator('summary').click();
    await page.locator('[data-target="results"]').click();
    await page.locator('#resultsSummary').waitFor();
    assert.equal(await page.locator('#resultsPoints').textContent(), '2');
    await page.locator('[data-target="profile"]').click();
    assert.equal(await page.locator('#profileSubtitle').textContent(), language === 'RU' ? '1 прогноз · 1 турнир' : '1 prediction · 1 tournament');
    assert.equal(await page.locator('#profileKpis article:last-child span').textContent(), language === 'RU' ? 'верный исход' : 'correct outcome');
    assert.equal(await page.locator('#profileFormScore').textContent(), language === 'RU' ? 'Верно 1 из 1' : '1 of 1 correct');
    assert.equal(await page.locator('#profileEfficiency').textContent(), language === 'RU' ? 'Эффективность 100% · Очки 2/2 · Прогнозы 1' : 'Efficiency 100% · Points 2/2 · Picks 1');
    assert.equal(await page.locator('#profileFormStrip').textContent(), '✓');
    assert.ok(await page.locator('#profileFormStrip .form-mark').evaluate((mark) => mark.clientWidth <= 32));
    await page.locator('[data-target="dashboard"]').click();
    await page.setViewportSize({ width: 320, height: 720 });
    await page.evaluate(() => {
      const root = document.documentElement;
      root.style.fontSize = '200%';
      root.style.setProperty('--tg-safe-area-inset-bottom', '21px');
      root.style.setProperty('--tg-content-safe-area-inset-bottom', '12px');
    });
    await page.waitForFunction(() => {
      const nav = document.querySelector('.bottom-nav');
      const screen = document.querySelector('.screen.is-active');
      const bottom = screen.getBoundingClientRect().bottom + scrollY;
      return document.documentElement.scrollWidth <= innerWidth &&
        bottom + nav.offsetHeight <= document.documentElement.scrollHeight &&
        parseFloat(getComputedStyle(nav).paddingBottom) >= 33 &&
        [...nav.querySelectorAll('button')].every((item) => item.clientHeight >= 44 && item.scrollWidth <= item.clientWidth + 1);
    });
    await page.evaluate(() => {
      const root = document.documentElement;
      root.style.removeProperty('font-size');
      root.style.removeProperty('--tg-safe-area-inset-bottom');
      root.style.removeProperty('--tg-content-safe-area-inset-bottom');
    });
    await page.evaluate(() => {
      const labels = [...document.querySelectorAll('h1,h2,h3,button,span,strong,p,small,a,input,select,.match-meta')];
      const sizes = labels.map((node) => parseFloat(getComputedStyle(node).fontSize) * 1.35);
      labels.forEach((node, i) => { node.style.fontSize = sizes[i] + 'px'; });
    });
    for (const width of [320, 390, 430]) {
      await page.setViewportSize({ width, height: 844 });
      await telegramScheme(width === 390 ? 'light' : 'dark');
      await page.waitForFunction((width) => window.innerWidth === width &&
        document.documentElement.scrollWidth <= width &&
        [...document.querySelectorAll('.bottom-nav span,.match-meta,.match-teams strong,.quick-metrics small')]
          .every((node) => !node.clientWidth || node.scrollWidth <= node.clientWidth + 1), width);
    }
    await page.setViewportSize({ width: 320, height: 844 });
    await page.locator('[data-target="profile"]').click();
    await page.locator('#adminOpen').click();
    await page.locator('#adminSettingsOpen').waitFor();
    assert.equal(await page.locator('#admin-title').evaluate((heading) => {
      const range = document.createRange();
      range.selectNodeContents(heading);
      return range.getClientRects().length;
    }), 1, 'administration title should fit one line with enlarged text');
    await page.locator('[data-target="analytics"]').click();
    await page.locator('section[data-screen="analytics"] [data-go="comparison"]').click();
    await comparison.getByRole('button', { name: 'Other Chat' }).click();
    await comparison.locator('.compare-loss').waitFor();
    await comparison.locator('select').last().selectOption({ index: 4 });
    await page.evaluate(() => { document.documentElement.style.fontSize = '135%'; });
    for (const width of [320, 390, 430]) {
      await page.setViewportSize({ width, height: 844 });
      await telegramScheme(width === 390 ? 'light' : 'dark');
      await page.waitForFunction(() => document.documentElement.scrollWidth <= window.innerWidth &&
        [...document.querySelectorAll('#comparisonBody :is(table,th,td,button,.compare-bin,.compare-loss,section)')]
          .every((node) => !node.clientWidth || node.scrollWidth <= node.clientWidth + 1));
    }
  }

  const isolation = await page.evaluate(async () => {
    const { fetchJSON, cancelRequest, UnauthenticatedError } = window.PredictorNetwork;
    const original = window.fetch;
    try {
      let reads = 0, release;
      const options = { signed: true, requestKey: 'fixture' };
      const path = '/api/miniapp/v1/me/active?game=CS2&chat=-556';
      window.fetch = async (_, config) => {
        reads++;
        if (config.cache !== 'no-store' || config.redirect !== 'error') throw new Error('unsafe cache');
        return { status: 200, ok: true, headers: new Headers(), json: () => new Promise((resolve) => { release = resolve; }) };
      };
      const first = fetchJSON(path, options);
      const duplicate = fetchJSON(path, options);
      await Promise.resolve();
      const shared = reads === 1 && first === duplicate;
      cancelRequest('fixture');
      release({});
      const cancelled = await first.catch((error) => error.name === 'AbortError');
      const pending = fetchJSON(path, options);
      await Promise.resolve();
      window.Telegram.WebApp.initData = 'replacement';
      release({});
      const changed = await pending.catch((error) => error instanceof UnauthenticatedError);
      return shared && cancelled === true && changed === true && reads === 2;
    } finally { window.fetch = original; }
  });
  assert.equal(isolation, true);
  await page.evaluate(() => { window.Telegram.WebApp.deactivated(); window.Telegram.WebApp.activated(); });
  await page.locator('#app[data-state="unauthenticated"]').waitFor();
  assert.equal(await page.locator('main').textContent(), '');
  assert.deepEqual(unexpectedAPIRequests, []);
  assert.deepEqual(errors, []);
  console.log('Mini App browser smoke passed');
} finally {
  await browser.close();
}
