/**
 * Predictor Mini App reads prediction data from the bot API. Keep provider text out
 * of innerHTML, bound network requests with timeouts, and show errors or empty
 * states instead of invented figures. Personal requests use Telegram's signed
 * initData.
 */
(() => {
  'use strict';

  const tg = window.Telegram?.WebApp;
  const i18n = window.PredictorI18n;
  const t = (key, ...args) => i18n.t(key, ...args);
  i18n.setLocale(tg?.initDataUnsafe?.user?.language_code || 'RU');

  /** Telegram's own chrome: colours, expansion, and the platform back button. */
  function initTelegram() {
    if (!tg) return;
    try {
      tg.ready();
      tg.expand();
      tg.setHeaderColor?.('#131414');
      tg.setBackgroundColor?.('#131414');
      tg.setBottomBarColor?.('#181A18');
    } catch (_) {
      // An older Telegram client lacks these; the page still works.
    }
  }

  /** haptic fires Telegram's own feedback where available, silently elsewhere. */
  function haptic(kind = 'selection') {
    try {
      if (kind === 'selection') tg?.HapticFeedback?.selectionChanged?.();
      else tg?.HapticFeedback?.impactOccurred?.('light');
    } catch (_) {
      /* not fatal: feedback is a nicety */
    }
  }

  // --- data -----------------------------------------------------------

  /**
   * Three outcomes, not two: calling the winner and calling the exact
   * scoreline are worth different numbers of points, and showing both as
   * a plain tick hides the harder one on the screen that lists it.
   */
  const RESULT_TEXT = { get exact() { return t('ui.exact_score'); }, get correct() { return t('ui.correct'); }, get wrong() { return t('ui.incorrect'); } };

  /** resultOf names which of the three a row is. */
  function resultOf(entry) {
    if (!entry.correct) return 'wrong';
    return entry.predicted && entry.predicted === entry.actual ? 'exact' : 'correct';
  }

  const params = new URLSearchParams(location.search);
  /**
   * The API lives on the same origin in production (Caddy proxies
   * /api/miniapp/*). `?api=` exists so the page can be opened from a
   * laptop against a deployed bot.
   */
  const API_BASE = params.get('api') || '';
  /** Which crest set to ask for; mirrors the chat setting of the same name. */
  /**
   * logoSource is which crests this person asked for, as the dashboard
   * reports it. A personal setting, made in the bot's own DM settings:
   * crests are only ever rendered here, so a chat-wide switch for them was
   * a control nobody could see the effect of. The query parameter is still
   * honoured so the page can be opened against a deployment by hand.
   */
  let logoSource = params.get('logos') === 'hltv' ? 'hltv' : 'provider';

  /**
   * logos maps lowercased team names to cached crest URLs per game. Images stay on
   * the bot's origin; CSP blocks external CDN URLs.
   */
  const logos = new Map();

  /**
   * chips maps team names to light or dark crest backgrounds. The bot measures
   * cached images; unmeasured crests use the neutral fallback.
   */
  const chips = new Map();

  /**
   * fetchJSON bounds requests and returns failures to the caller. Personal requests
   * carry Telegram's signed launch data; there's no separate stored token.
   */
  async function fetchJSON(path, { timeoutMs = 6000, signed = false, method = 'GET', body } = {}) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    const headers = { Accept: 'application/json' };
    if (signed) {
      const initData = tg?.initData || '';
      if (!initData) throw new UnauthenticatedError();
      headers.Authorization = `tma ${initData}`;
    }
    const options = { method, signal: controller.signal, headers };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(body);
    }
    try {
      const response = await fetch(`${API_BASE}${path}`, options);
      if (signed && response.headers.get('Content-Language')) i18n.setLocale(response.headers.get('Content-Language'));
      if (response.status === 401) throw new UnauthenticatedError();
      if (response.status === 403) throw new ForbiddenError(await response.json().catch(() => ({})));
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      return await response.json();
    } finally {
      clearTimeout(timer);
    }
  }

  /** The two refusals the API can return, told apart so the screen can. */
  class UnauthenticatedError extends Error {}
  class ForbiddenError extends Error {
    constructor(body) {
      super('forbidden');
      this.access = body || {};
    }
  }

  /**
   * loadLogos fills the crest map for one game. A failure isn't an error
   * state on screen: the team component falls back to initials, which is
   * what it does for an unranked team anyway.
   */
  async function loadLogos(game) {
    if (!game || logos.has(game)) return;
    logos.set(game, new Map());
    try {
      const body = await fetchJSON(`/api/miniapp/v1/teams?game=${encodeURIComponent(game)}&logos=${logoSource}`);
      const byName = logos.get(game);
      for (const team of body.teams || []) {
        if (!team.name || !team.logo) continue;
        byName.set(team.name.toLowerCase(), team.logo);
        if (team.chip) chips.set(team.name.toLowerCase(), team.chip);
      }
    } catch (error) {
      console.warn('team crests unavailable, falling back to initials', error);
    }
  }

  /**
   * logoFor checks the selected game, then the other loaded games. Mixed-game
   * history rows need the same crest lookup as single-game screens.
   */
  function logoFor(game, teamName) {
    if (!teamName) return '';
    const key = teamName.toLowerCase();
    const own = logos.get(game)?.get(key);
    if (own) return own;
    for (const byName of logos.values()) {
      const found = byName.get(key);
      if (found) return found;
    }
    return '';
  }

  /** initialsOf is the fallback mark: the first letters of a team's words. */
  function initialsOf(name) {
    const words = name.split(/\s+/).filter(Boolean);
    const letters = words.length > 1 ? words.slice(0, 2).map((w) => w[0]) : [name.slice(0, 2)];
    return letters.join('').toUpperCase();
  }

  // --- rendering ------------------------------------------------------
  //
  // Build DOM nodes and use textContent for provider text to keep it out of markup.

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  /**
   * teamMark shows initials until the crest loads, then hides them so letters don't
   * show through transparent parts of the image.
   */
  function teamMark(game, name) {
    const wrap = el('span', 'team-logo');
    const initials = el('b', null, initialsOf(name));
    const url = logoFor(game, name);
    if (url) {
      const img = el('img');
      img.alt = '';
      img.loading = 'lazy';
      img.decoding = 'async';
      const settle = (loaded) => wrap.classList.toggle('has-crest', loaded);
      img.addEventListener('load', () => settle(true));
      // A crest that fails to load leaves the initials in place rather
      // than a broken-image glyph.
      img.addEventListener('error', () => {
        img.remove();
        settle(false);
      });
      const chip = chips.get(name?.toLowerCase?.() || '');
      if (chip) wrap.classList.add('chip-' + chip);
      wrap.append(img);
      // Set last: a cached image can fire load before the handler exists.
      img.src = url;
      // Cached images may have completed before any of this ran.
      if (img.complete && img.naturalWidth > 0) settle(true);
    }
    wrap.append(initials);
    return wrap;
  }

  function matchRow(entry) {
    const row = el('article', 'match-row');
    const main = el('div', 'match-main');
    const teams = el('div', 'match-teams');
    const game = entry.game.toLowerCase();
    teams.append(teamMark(game, entry.first_team), el('strong', null, entry.first_team),
      el('span', 'vs', 'vs'), teamMark(game, entry.second_team), el('strong', null, entry.second_team));
    const meta = el('div', 'match-meta');
    meta.append(el('span', null, entry.event || gameLabel(entry.game)), el('span', null, '·'),
      el('span', null, new Date(entry.played_at).toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' })));
    main.append(teams, meta);

    const result = el('div', `match-result ${entry.correct ? 'correct' : 'wrong'}`);
    result.append(el('strong', null, entry.actual),
      el('span', null, RESULT_TEXT[resultOf(entry)]));
    row.append(main, result);
    return row;
  }

  const setText = (selector, value) => {
    const node = document.querySelector(selector);
    if (node) node.textContent = value;
  };

  // --- the real numbers ------------------------------------------------
  //
  // Everything on these screens is the person's own record, read from the
  // bot's database through a signed launch. Nothing is seeded, modelled or
  // filled in: when a figure can't be loaded — no access yet, no network
  // — the screen says so instead of showing a number that means nothing.

  let dashboard = null;
  /**
   * scope is shared by every screen and request. Empty game means all disciplines;
   * null chat means all chats.
   */
  const scope = { game: '', chat: null };

  /** currentGame is which crest map to look in; the rail's pick, or the
   * only discipline there is. */
  let currentGame = '';

  /** scopeQuery renders the filter as the query string every endpoint
   * reads with the same parser. */
  function scopeQuery(extra = {}) {
    const query = new URLSearchParams();
    if (scope.game) query.set('game', scope.game.toUpperCase());
    if (scope.chat !== null) query.set('chat', String(scope.chat));
    for (const [key, value] of Object.entries(extra)) {
      if (value) query.set(key, value);
    }
    const rendered = query.toString();
    return rendered ? `?${rendered}` : '';
  }

  /**
   * GAME_LABELS names a discipline the way people say it. The API answers
   * with the bot's own codes; nothing else in the app should have to know
   * what those look like.
   */
  const GAME_LABELS = { CS2: 'CS2', DOTA2: 'Dota 2' };
  const gameLabel = (code) => GAME_LABELS[code] || code;

  /** percentText renders a share the way every screen here shows one. */
  const percentText = (value) => `${value}%`;

  /**
   * MIN_SEGMENT_SAMPLE is how many predictions a segment needs before its
   * percentage is worth naming as best or worst. Below it the number is a
   * coin toss with a label on it.
   */
  const MIN_SEGMENT_SAMPLE = 10;

  /**
   * MIN_TEAM_SAMPLE mirrors the API's own threshold for naming a team at
   * all — scoring.InsightsTeamMinPredictions. Stated on screen so an empty
   * table reads as "not enough yet" rather than "this is broken".
   */
  const MIN_TEAM_SAMPLE = 3;

  /** applyDashboard overwrites the headline figures with real ones. */
  function applyDashboard(data) {
    dashboard = data;
    // Applied before any crest is fetched: asking for the wrong source and
    // correcting it afterwards would be two requests and a visible flicker.
    if (data.user?.logo_source === 'hltv' || data.user?.logo_source === 'provider') {
      logoSource = data.user.logo_source;
    }
    const summary = data.summary || {};
    setText('#accuracyValue', summary.accuracy ?? 0);
    setText('#accuracySub', t('ui.correct_out_of_predictions', summary.correct ?? 0, summary.predictions ?? 0));
    setText('#sampleValue', summary.predictions ?? 0);
    setText('#streakValue', data.form?.current_streak ?? 0);
    setText('#bestStreakValue', data.form?.best_streak ?? 0);
    renderFormStrip(data.form?.recent || []);
    // The ring is the number: it used to be drawn at a fixed 82% whatever
    // the figure inside it said.
    const orbit = document.querySelector('#formOrbit');
    if (data.form?.recent?.length) {
      const wins = data.form.recent.filter(Boolean).length;
      const share = Math.round((wins / data.form.recent.length) * 100);
      setText('#formScore', share);
      orbit?.style.setProperty('--form-fill', `${share}%`);
    } else {
      setText('#formScore', '—');
      orbit?.style.setProperty('--form-fill', '0%');
    }
    const trend = data.trend;
    setText('#trendValue', trend
      ? t('ui.pp', trend.delta_pp > 0 ? '↗ +' : trend.delta_pp < 0 ? '↘ −' : '→ ', Math.abs(trend.delta_pp))
      : t('ui.not_enough_data'));
    renderGameRail(data.games || []);
    renderAnalytics(data);
    renderAchievements(data);
    renderProfile(data);
  }

  // --- analytics --------------------------------------------------------

  /**
   * renderAnalytics shows the breakdown for the selected discipline or all
   * disciplines together. The rail must filter the figures as well as the crests.
   */
  function renderAnalytics(data) {
    // The rail's own options, which the API deliberately doesn't narrow.
    const all = [...(data.games || [])].filter((g) => g.predictions > 0);
    const games = scope.game ? all.filter((g) => g.game.toLowerCase() === scope.game) : all;

    setText('#analyticsGameLabel', scope.game && games.length
      ? gameLabel(games[0].game)
      : (all.length ? t('ui.all_games') : '—'));
    setText('#analyticsGameCount', games.length || '—');
    const total = games.reduce((sum, g) => sum + g.predictions, 0);
    setText('#analyticsCoverage', total ? t('ui.predictions', total) : t('ui.no_data'));

    // Comparing disciplines needs two of them. With one — or with one
    // selected — "strongest" and "weakest" name the same thing twice and
    // the pair says nothing at all.
    const comparable = all.length > 1 && !scope.game;
    const overview = document.querySelector('#analyticsOverview');
    if (overview) overview.dataset.comparing = String(comparable);
    if (comparable) {
      // Only worth naming where the sample can support the claim; below
      // that a percentage is a coin toss with a label on it.
      const ranked = games.filter((g) => g.predictions >= MIN_SEGMENT_SAMPLE)
        .sort((a, b) => b.accuracy - a.accuracy);
      const best = ranked[0];
      const worst = ranked.length > 1 ? ranked[ranked.length - 1] : null;
      setText('#analyticsBest', best ? gameLabel(best.game) : '—');
      setText('#analyticsBestNote', best ? t('ui.from', percentText(best.accuracy), best.predictions) : t('ui.needs_predictions', MIN_SEGMENT_SAMPLE));
      setText('#analyticsWorst', worst ? gameLabel(worst.game) : '—');
      setText('#analyticsWorstNote', worst ? t('ui.from', percentText(worst.accuracy), worst.predictions) : t('ui.nothing_to_compare_yet'));
    }

    const gamesRoot = document.querySelector('#analyticsGames');
    if (gamesRoot) {
      gamesRoot.replaceChildren(...games.map(gameSegmentRow));
      if (!games.length) gamesRoot.replaceChildren(emptyLine(t('ui.no_settled_predictions_yet')));
    }

    renderScatter(data.teams || []);
    renderBias(data.bias || []);
    renderCrossGame(all, recentEntries);
    renderTeamTable('#analyticsTeams', data.best_teams || []);
    renderTeamTable('#analyticsWorstTeams', data.worst_teams || []);
    // Two tables with nothing in either is one empty state, not two.
    const teamsEmpty = !(data.best_teams || []).length && !(data.worst_teams || []).length;
    const worstCard = document.querySelector('#worstTeamsCard');
    if (worstCard) worstCard.hidden = teamsEmpty || !(data.worst_teams || []).length;
  }

  /** renderTeamTable draws one end of the team ranking. Both ends use the
   * same row so a team looks the same wherever it turns up. */
  function renderTeamTable(selector, teams) {
    const root = document.querySelector(selector);
    if (!root) return;
    if (!teams.length) {
      root.replaceChildren(emptyLine(t('ui.the_team_will_appear_once_you_have_enough_predictions_for_it_at_least', MIN_TEAM_SAMPLE)));
      return;
    }
    root.replaceChildren(...teams.map((team, index) => {
      const row = el('div', 'team-row' + (team.accuracy < 50 ? ' low' : ''));
      row.append(el('span', 'rank-num', String(index + 1).padStart(2, '0')), teamMark(currentGame, team.team));
      const copy = el('div', 'team-copy');
      copy.append(el('strong', null, team.team), el('small', null, t('ui.predictions', team.predictions)));
      row.append(copy, el('em', null, percentText(team.accuracy)));
      return row;
    }));
  }

  // --- segments ---------------------------------------------------------
  //
  // Four readings that need more than the outcome of each prediction. They
  // come from one endpoint because they come from one read: format and
  // stage, what the wrong calls had in common, the shape of somebody's
  // reading, and how strong the other side was.

  const STAGE_LABELS = { get group() { return t('ui.group_stage'); }, get playoff() { return t('ui.playoffs'); }, get qualifier() { return t('ui.qualifier'); } };
  const MISTAKE_LABELS = {
    get even() { return t('ui.evenly_ranked_match'); },
    get upset_pick() { return t('ui.underdog_pick'); },
    bo1: 'BO1',
    get playoff() { return t('ui.playoffs'); },
    get top_tier() { return t('ui.top_tier_tournament'); },
    get unfamiliar() { return t('ui.team_with_little_prediction_history'); },
  };
  const OPPONENT_LABELS = {
    get heavy_favourite() { return t('ui.strong_favourite'); },
    get favourite() { return t('ui.favourite'); },
    get even() { return t('ui.even'); },
    get underdog() { return t('ui.underdog'); },
    get heavy_underdog() { return t('ui.strong_underdog'); },
  };
  const OPPONENT_ORDER = ['heavy_favourite', 'favourite', 'even', 'underdog', 'heavy_underdog'];
  const AXIS_LABELS = {
    get consistency() { return t('ui.consistency'); },
    get upset_reading() { return t('ui.reading_underdogs'); },
    get big_matches() { return t('ui.big_matches'); },
    get multi_game() { return t('ui.multiple_games'); },
  };

  async function loadSegments() {
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/segments${scopeQuery()}`, { signed: true });
      renderHeatmap(body);
      renderMistakes(body);
      renderOpponents(body);
      renderFingerprint(body);
    } catch (error) {
      if (error instanceof ForbiddenError || error instanceof UnauthenticatedError) return;
      // These four are extra readings of a record the rest of the app
      // already shows, so losing them isn't worth an error banner over
      // the screens that did load.
      console.warn('segments unavailable', error);
    }
  }

  /** renderHeatmap crosses series format with stage. */
  function renderHeatmap(body) {
    const card = document.querySelector('#heatmapCard');
    const root = document.querySelector('#heatmap');
    if (!card || !root) return;
    const cells = body.heatmap || [];
    if (cells.length < 2) {
      card.hidden = true;
      return;
    }
    card.hidden = false;

    const formats = [...new Set(cells.map((c) => c.format))];
    const stages = [...new Set(cells.map((c) => c.stage))];
    const byKey = new Map(cells.map((c) => [c.format + '|' + c.stage, c]));

    const grid = el('div', 'heat-grid');
    grid.style.gridTemplateColumns = `minmax(52px,auto) repeat(${stages.length}, minmax(0,1fr))`;
    grid.append(el('i', 'heat-corner'));
    for (const stage of stages) grid.append(el('span', 'heat-head', STAGE_LABELS[stage] || stage));

    for (const format of formats) {
      grid.append(el('span', 'heat-row-head', format));
      for (const stage of stages) {
        const cell = byKey.get(format + '|' + stage);
        // An empty square says "not enough here" more plainly than a faint
        // one, which reads as a number somebody forgot to finish.
        if (!cell) {
          grid.append(el('i', 'heat-cell empty'));
          continue;
        }
        const box = el('b', 'heat-cell lvl-' + heatLevel(cell.delta_pp), percentText(cell.accuracy));
        box.title = t('ui.from_pp_against_your_average', format, STAGE_LABELS[cell.stage] || cell.stage, cell.accuracy, cell.predictions, cell.delta_pp >= 0 ? '+' : '−', Math.abs(cell.delta_pp));
        grid.append(box);
      }
    }
    root.replaceChildren(grid);
  }

  /** heatLevel maps the distance from somebody's own average onto five
   * shades, so the grid reads as better-or-worse-than-usual rather than as
   * an absolute nobody has a reference for. */
  function heatLevel(delta) {
    if (delta >= 10) return 4;
    if (delta >= 3) return 3;
    if (delta > -3) return 2;
    if (delta > -10) return 1;
    return 0;
  }

  function renderMistakes(body) {
    const card = document.querySelector('#mistakesCard');
    const root = document.querySelector('#mistakes');
    const total = document.querySelector('#mistakeTotal');
    if (!card || !root) return;
    const rows = body.mistakes || [];
    if (rows.length === 0) {
      card.hidden = true;
      return;
    }
    card.hidden = false;
    if (total) {
      total.textContent = `${body.mistake_total} ${plural(body.mistake_total, t('ui.error'), t('ui.errors'), t('ui.errors_2'))}`;
    }
    const widest = Math.max(...rows.map((r) => r.count), 1);
    root.replaceChildren(...rows.map((row) => {
      const line = el('div', 'mistake-row');
      line.append(el('strong', null, MISTAKE_LABELS[row.tag] || row.tag));
      const track = el('div', 'mistake-track');
      const bar = el('i');
      bar.style.width = `${(row.count / widest) * 100}%`;
      track.append(bar);
      line.append(track, el('b', null, String(row.count)));
      return line;
    }));
  }

  function renderOpponents(body) {
    const card = document.querySelector('#opponentsCard');
    const root = document.querySelector('#opponents');
    const coverage = document.querySelector('#opponentCoverage');
    if (!card || !root) return;
    const rows = body.opponents || [];
    if (rows.length < 2) {
      card.hidden = true;
      return;
    }
    card.hidden = false;
    // Said out loud: rankings cover the teams a feed lists, so this is a
    // slice of the record. A chart that quietly answers about a quarter of
    // the data is a chart that misleads.
    if (coverage) {
      coverage.textContent = t('ui.of', body.ranked, body.total);
    }
    const ordered = OPPONENT_ORDER.map((key) => rows.find((r) => r.key === key)).filter(Boolean);
    root.replaceChildren(...ordered.map((row) => {
      const line = el('div', 'opponent-row');
      line.append(el('strong', null, OPPONENT_LABELS[row.key] || row.key));
      const track = el('div', 'opponent-track');
      const bar = el('i', row.accuracy >= 50 ? 'good' : 'poor');
      bar.style.width = `${Math.max(2, row.accuracy)}%`;
      track.append(bar);
      line.append(track, el('b', null, percentText(row.accuracy)), el('small', null, `n=${row.predictions}`));
      return line;
    }));
  }

  function renderFingerprint(body) {
    const card = document.querySelector('#fingerprintCard');
    const root = document.querySelector('#fingerprint');
    if (!card || !root) return;
    const axes = body.fingerprint || [];
    if (!axes.some((a) => a.meaningful)) {
      card.hidden = true;
      return;
    }
    card.hidden = false;
    root.replaceChildren(...axes.map((axis) => {
      const line = el('div', 'axis-row' + (axis.meaningful ? '' : ' is-thin'));
      line.append(el('strong', null, AXIS_LABELS[axis.axis] || axis.axis));
      const track = el('div', 'axis-track');
      const bar = el('i');
      bar.style.width = `${axis.meaningful ? axis.score : 0}%`;
      track.append(bar);
      // A thin axis shows why rather than a number nobody should read.
      line.append(track, el('b', null, axis.meaningful ? String(axis.score) : '—'),
        el('small', null, axis.meaningful ? `n=${axis.sample}` : t('ui.too_little_data')));
      return line;
    }));
  }

  // --- where a percentage is worth believing ---------------------------

  /**
   * renderScatter plots accuracy against prediction count. Show the sample size
   * alongside the percentage so a few lucky picks don't look like a reliable record.
   */
  function renderScatter(teams) {
    const root = document.querySelector('#teamScatter');
    if (!root) return;
    const points = (teams || []).filter((t) => t.predictions > 0);
    if (points.length < MIN_SCATTER_POINTS) {
      root.replaceChildren(emptyLine(t('ui.appears_once_teams_have_enough_prediction_history', MIN_SCATTER_POINTS)));
      return;
    }

    const width = 320;
    const height = 180;
    const pad = { left: 24, right: 10, top: 10, bottom: 20 };
    const maxN = Math.max(...points.map((p) => p.predictions));
    const x = (n) => pad.left + (n / maxN) * (width - pad.left - pad.right);
    const y = (a) => pad.top + ((100 - a) / 100) * (height - pad.top - pad.bottom);

    const ns = 'http://www.w3.org/2000/svg';
    const node = (name, attrs, text) => {
      const n = document.createElementNS(ns, name);
      for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
      if (text !== undefined) n.textContent = text;
      return n;
    };
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('viewBox', `0 0 ${width} ${height}`);
    svg.setAttribute('role', 'img');
    svg.setAttribute('aria-label', t('ui.team_accuracy_against_prediction_count'));

    // The 50% line is the only reference that means anything here: above
    // it a call is better than a coin, below it worse.
    svg.append(node('line', { x1: pad.left, x2: width - pad.right, y1: y(50), y2: y(50), class: 'scatter-mid' }));
    svg.append(node('text', { x: 2, y: y(50) + 3, class: 'scatter-tick' }, '50%'));
    svg.append(node('text', { x: 2, y: y(100) + 8, class: 'scatter-tick' }, '100%'));
    // The reliability threshold: to the right of it a percentage rests on
    // enough matches to be worth quoting.
    if (maxN > MIN_SEGMENT_SAMPLE) {
      svg.append(node('line', {
        x1: x(MIN_SEGMENT_SAMPLE), x2: x(MIN_SEGMENT_SAMPLE), y1: pad.top, y2: height - pad.bottom,
        class: 'scatter-threshold',
      }));
    }

    for (const point of points) {
      const solid = point.predictions >= MIN_SEGMENT_SAMPLE;
      const dot = node('circle', {
        cx: x(point.predictions), cy: y(point.accuracy),
        r: solid ? 5 : 3.5,
        class: 'scatter-dot' + (solid ? '' : ' thin') + (point.accuracy >= 50 ? '' : ' low'),
      });
      dot.append(node('title', {}, t('ui.from_2', point.team, point.accuracy, point.predictions, plural(point.predictions, t('ui.prediction'), t('ui.predictions_2'), t('ui.predictions_2')))));
      svg.append(dot);
    }
    root.replaceChildren(svg);
  }

  const MIN_SCATTER_POINTS = 3;

  /**
   * renderBias draws picks minus wins around a centre line. Keep both directions
   * visible: backing a team too rarely matters as well as backing it too often.
   */
  function renderBias(rows) {
    const card = document.querySelector('#biasCard');
    const root = document.querySelector('#teamBias');
    if (!card || !root) return;
    const entries = rows || [];
    if (entries.length === 0) {
      card.hidden = true;
      return;
    }
    card.hidden = false;
    const widest = Math.max(...entries.map((e) => Math.abs(e.bias_pp)), 1);

    root.replaceChildren(...entries.map((entry) => {
      const row = el('div', 'bias-row');
      const name = el('div', 'bias-name');
      name.append(teamMark(entry.game ? entry.game.toLowerCase() : currentGame, entry.team), el('strong', null, entry.team));

      const track = el('div', 'bias-track');
      const bar = el('i', 'bias-bar ' + (entry.bias_pp >= 0 ? 'over' : 'under'));
      bar.style.width = `${(Math.abs(entry.bias_pp) / widest) * 50}%`;
      track.append(el('i', 'bias-axis'), bar);

      const value = el('div', 'bias-value ' + (entry.bias_pp >= 0 ? 'over' : 'under'));
      value.append(el('b', null, t('ui.pp', entry.bias_pp >= 0 ? '+' : '−', Math.abs(entry.bias_pp))),
        el('small', null, t('ui.you_they', entry.pick_rate, entry.win_rate)));

      row.append(name, track, value);
      row.title = t('ui.picked_in_of_matches_won_your_accuracy_from', entry.team, entry.pick_rate, entry.win_rate, entry.accuracy, entry.matches);
      return row;
    }));
  }

  /**
   * renderCrossGame puts the disciplines side by side.
   *
   * One number per tab answers "how am I doing in this game" and never
   * "in which game am I improving", which is the question somebody with
   * two games has.
   */
  function renderCrossGame(games, entries) {
    const card = document.querySelector('#crossGameCard');
    const root = document.querySelector('#crossGame');
    if (!card || !root) return;
    const played = (games || []).filter((g) => g.predictions > 0);
    if (played.length < 2) {
      card.hidden = true;
      return;
    }
    card.hidden = false;

    root.replaceChildren(...played.map((game) => {
      const cell = el('article', 'multiple');
      cell.append(el('div', 'eyebrow', gameLabel(game.game)));
      cell.append(el('strong', null, percentText(game.accuracy)));

      const recent = (entries || [])
        .filter((e) => e.game === game.game)
        .slice(0, SPARK_LENGTH)
        .reverse();
      cell.append(sparkline(recent));

      const trend = game.trend;
      const delta = trend ? trend.delta_pp : 0;
      cell.append(el('small', trend ? (delta >= 0 ? 'positive-text' : 'negative-text') : 'muted',
        trend ? t('ui.pp', delta >= 0 ? '+' : '−', Math.abs(delta)) : `${game.predictions} ${plural(game.predictions, t('ui.prediction_2'), t('ui.predictions_3'), t('ui.predictions_4'))}`));
      return cell;
    }));
  }

  const SPARK_LENGTH = 12;

  /** sparkline draws a run of results as a shape, not a number. */
  function sparkline(entries) {
    const strip = el('div', 'spark');
    if (entries.length === 0) {
      strip.append(el('i', 'spark-mark empty'));
      return strip;
    }
    strip.append(...entries.map((entry) => el('i', 'spark-mark ' + (entry.correct ? 'won' : 'lost'))));
    return strip;
  }

  /**
   * renderTournaments ranks tournaments by how the person does in them,
   * against their own average rather than against an absolute.
   *
   * 64% means nothing on its own; 64% from somebody who averages 77% is
   * the finding.
   */
  function renderTournaments(entries) {
    const card = document.querySelector('#tournamentCard');
    const root = document.querySelector('#tournamentTable');
    if (!card || !root) return;

    const byEvent = new Map();
    for (const entry of entries || []) {
      if (!entry.event) continue;
      const row = byEvent.get(entry.event) || { event: entry.event, tier: entry.tier || '', total: 0, correct: 0 };
      row.total += 1;
      if (entry.correct) row.correct += 1;
      byEvent.set(entry.event, row);
    }
    const rows = [...byEvent.values()].filter((r) => r.total >= MIN_TOURNAMENT_SAMPLE);
    if (rows.length < 2) {
      card.hidden = true;
      return;
    }
    card.hidden = false;

    const total = entries.length;
    const overall = Math.round((entries.filter((e) => e.correct).length / Math.max(1, total)) * 100);
    for (const row of rows) row.accuracy = Math.round((row.correct / row.total) * 100);
    rows.sort((a, b) => b.accuracy - a.accuracy);

    root.replaceChildren(...rows.map((row) => {
      const line = el('article', 'tournament-row');
      const copy = el('div');
      const title = el('strong', null, row.event);
      copy.append(title);
      copy.append(el('small', null, `${row.total} ${plural(row.total, t('ui.prediction_2'), t('ui.predictions_3'), t('ui.predictions_4'))}${row.tier ? ' · ' + tierLabel(row.tier) : ''}`));
      const delta = row.accuracy - overall;
      line.append(copy, el('b', null, percentText(row.accuracy)),
        el('em', delta >= 0 ? 'positive-text' : 'negative-text', `${delta >= 0 ? '+' : '−'}${Math.abs(delta)}`));
      return line;
    }));
  }

  const MIN_TOURNAMENT_SAMPLE = 4;

  /** tierLabel spells a tier the way the bot does. */
  function tierLabel(tier) {
    const badges = { s: '🌟 S-tier', a: '⭐ A-tier', b: 'B-tier', c: 'C-tier', d: 'D-tier' };
    return badges[String(tier).toLowerCase()] || String(tier).toUpperCase();
  }

  // --- the shape of a record -------------------------------------------
  //
  // Three views of the same settled predictions, each answering something
  // a single percentage can't.
  //
  // All three are built from the history feed the app already loads: no
  // extra request, and nothing here can disagree with the list below it
  // because it is the same list.

  /** ROLLING_WINDOWS are the sizes the chart offers. */
  const ROLLING_WINDOWS = [20, 50, 100];
  let rollingWindow = 20;

  /**
   * renderForm builds the rolling accuracy, streaks and calendar from settled
   * predictions. Reverse the newest-first feed so the charts read chronologically.
   */
  function renderForm(entries) {
    const ordered = [...entries].reverse();
    renderRolling(ordered);
    renderStreakTimeline(ordered);
    renderCalendar(ordered);
    renderTournaments(entries);
    if (dashboard) renderCrossGame(dashboard.games || [], entries);
  }

  /**
   * renderRolling compares accuracy over the last N predictions with the all-time
   * average, showing whether recent results are above or below the person's usual
   * level.
   */
  function renderRolling(ordered) {
    const chart = document.querySelector('#rollingChart');
    const legend = document.querySelector('#rollingLegend');
    const switcher = document.querySelector('#rollingWindow');
    if (!chart || !legend || !switcher) return;

    // A window as long as the whole history draws one point and calls it
    // a trend. Windows that can't produce a readable line are offered but
    // refused, with the reason on them, rather than silently missing.
    const usable = (size) => ordered.length - Math.min(size, ordered.length) + 1 >= MIN_ROLLING_POINTS;
    if (!usable(rollingWindow)) {
      rollingWindow = ROLLING_WINDOWS.filter(usable).pop() || ROLLING_WINDOWS[0];
    }
    switcher.replaceChildren(...ROLLING_WINDOWS.map((size) => {
      const ok = usable(size);
      const button = el('button', 'window-chip' + (size === rollingWindow ? ' active' : ''), String(size));
      button.setAttribute('aria-pressed', String(size === rollingWindow));
      button.disabled = !ok;
      if (!ok) button.title = t('ui.more_predictions_needed_a_window_of_still_covers_your_entire_history', size);
      button.addEventListener('click', () => {
        if (!ok) return;
        rollingWindow = size;
        haptic();
        renderForm(recentEntries);
      });
      return button;
    }));

    // Below the window there is no rolling average yet, only a shorter
    // and shorter prefix — which would draw a wild line out of two
    // predictions and call it form.
    if (ordered.length < MIN_ROLLING_SAMPLE) {
      chart.replaceChildren(emptyLine(t('ui.at_least_settled_predictions_are_needed_for_a_useful_chart', MIN_ROLLING_SAMPLE)));
      legend.replaceChildren();
      return;
    }

    const size = Math.min(rollingWindow, ordered.length);
    const series = [];
    let hits = 0;
    for (let i = 0; i < ordered.length; i += 1) {
      if (ordered[i].correct) hits += 1;
      if (i >= size) {
        if (ordered[i - size].correct) hits -= 1;
      }
      if (i >= size - 1) series.push(Math.round((hits / size) * 100));
    }
    const overall = Math.round((ordered.filter((e) => e.correct).length / ordered.length) * 100);

    chart.replaceChildren(rollingSvg(series, overall));

    const latest = series[series.length - 1];
    const earliest = series[0];
    const delta = latest - earliest;
    legend.replaceChildren(
      legendItem('accent', t('ui.now', latest)),
      legendItem('muted', t('ui.all_time', overall)),
      legendItem(delta >= 0 ? 'up' : 'down',
        t('ui.pp_over', delta >= 0 ? '+' : '−', Math.abs(delta), series.length, plural(series.length, t('ui.prediction_2'), t('ui.predictions_3'), t('ui.predictions_4')))),
    );
  }

  /** MIN_ROLLING_SAMPLE is the shortest history worth drawing a line for. */
  const MIN_ROLLING_SAMPLE = 12;

  /** MIN_ROLLING_POINTS is the fewest points that still read as a line
   * rather than as a dot with an axis around it. */
  const MIN_ROLLING_POINTS = 5;

  /**
   * plural picks the current language's count form. "1 прогнозов" is the kind of wrong that
   * makes a careful screen look machine-made.
   */
  function plural(n, one, few, many) {
    if (i18n.locale === 'EN') return n === 1 ? one : many;
    const mod100 = n % 100;
    if (mod100 >= 11 && mod100 <= 14) return many;
    switch (n % 10) {
      case 1: return one;
      case 2: case 3: case 4: return few;
      default: return many;
    }
  }

  function legendItem(kind, text) {
    const item = el('span', 'legend-item ' + kind);
    item.append(el('i'), el('span', null, text));
    return item;
  }

  /**
   * rollingSvg draws the line. SVG rather than a canvas so it scales with
   * the phone and stays readable when the system font is enlarged.
   */
  function rollingSvg(series, overall) {
    const width = 320;
    const height = 120;
    const pad = 6;
    const lo = Math.max(0, Math.min(...series, overall) - 6);
    const hi = Math.min(100, Math.max(...series, overall) + 6);
    const span = Math.max(1, hi - lo);
    const x = (i) => pad + (i * (width - pad * 2)) / Math.max(1, series.length - 1);
    const y = (v) => height - pad - ((v - lo) / span) * (height - pad * 2);

    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('viewBox', `0 0 ${width} ${height}`);
    svg.setAttribute('preserveAspectRatio', 'none');
    svg.setAttribute('role', 'img');
    svg.setAttribute('aria-label', t('ui.rolling_accuracy_now_on_average', series[series.length - 1], overall));

    const node = (name, attrs) => {
      const n = document.createElementNS('http://www.w3.org/2000/svg', name);
      for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
      return n;
    };

    // The average first, so the line is read against it rather than over it.
    svg.append(node('line', { x1: pad, x2: width - pad, y1: y(overall), y2: y(overall), class: 'rolling-avg' }));

    const points = series.map((v, i) => `${x(i)},${y(v)}`).join(' ');
    svg.append(node('polyline', { points, class: 'rolling-line' }));
    svg.append(node('polygon', {
      points: `${x(0)},${height - pad} ${points} ${x(series.length - 1)},${height - pad}`,
      class: 'rolling-fill',
    }));
    svg.append(node('circle', { cx: x(series.length - 1), cy: y(series[series.length - 1]), r: 3.5, class: 'rolling-head' }));
    return svg;
  }

  /**
   * renderStreakTimeline shows the last results in order, so a run of
   * three and a run of nine don't look like the same "streak: 3".
   */
  function renderStreakTimeline(ordered) {
    const root = document.querySelector('#streakTimeline');
    const summary = document.querySelector('#streakSummary');
    if (!root) return;
    const tail = ordered.slice(-STREAK_TIMELINE_LENGTH);
    if (tail.length === 0) {
      root.replaceChildren(emptyLine(t('ui.your_sequence_of_results_will_appear_here')));
      return;
    }
    root.replaceChildren(...tail.map((entry) => {
      const mark = el('i', 'streak-mark ' + (entry.correct ? 'won' : 'lost'));
      const when = new Date(entry.played_at).toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' });
      mark.title = `${when}: ${entry.first_team} — ${entry.second_team}, ${entry.correct ? t('ui.correct_2') : t('ui.error')}`;
      return mark;
    }));

    let run = 0;
    for (let i = tail.length - 1; i >= 0 && tail[i].correct; i -= 1) run += 1;
    if (summary) summary.textContent = run > 0 ? t('ui.in_a_row', run) : t('ui.streak_ended');
  }

  const STREAK_TIMELINE_LENGTH = 30;

  /**
   * renderCalendar colours each day by how the day went rather than by how
   * much was predicted: a busy bad day and a busy good one are the same
   * square on a contribution graph, and opposite things here.
   */
  function renderCalendar(ordered) {
    const root = document.querySelector('#calendar');
    const summary = document.querySelector('#calendarSummary');
    if (!root) return;
    const byDay = new Map();
    for (const entry of ordered) {
      const day = new Date(entry.played_at);
      if (Number.isNaN(day.getTime())) continue;
      const key = day.toISOString().slice(0, 10);
      const cell = byDay.get(key) || { total: 0, correct: 0 };
      cell.total += 1;
      if (entry.correct) cell.correct += 1;
      byDay.set(key, cell);
    }
    if (byDay.size === 0) {
      root.replaceChildren(emptyLine(t('ui.appears_once_you_have_results_across_several_days')));
      return;
    }

    const days = [];
    const today = new Date();
    for (let back = CALENDAR_DAYS - 1; back >= 0; back -= 1) {
      const day = new Date(today);
      day.setDate(today.getDate() - back);
      const key = day.toISOString().slice(0, 10);
      days.push({ key, day, cell: byDay.get(key) });
    }
    root.replaceChildren(...days.map(({ key, day, cell }) => {
      const square = el('i', 'cal-cell lvl-' + calendarLevel(cell));
      const label = day.toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' });
      square.title = cell
        ? t('ui.of_2', label, cell.correct, cell.total)
        : t('ui.no_predictions', label);
      square.dataset.day = key;
      return square;
    }));
    const active = days.filter((d) => d.cell).length;
    if (summary) {
      summary.textContent = t('ui.with_predictions_in', active, plural(active, t('ui.day'), t('ui.days'), t('ui.days_2')), CALENDAR_DAYS);
    }
  }

  const CALENDAR_DAYS = 70;

  /** calendarLevel maps a day's accuracy to one of four shades; a day with
   * nothing in it is its own, emptiest, shade. */
  function calendarLevel(cell) {
    if (!cell || cell.total === 0) return 'none';
    const share = cell.correct / cell.total;
    if (share >= 0.75) return 3;
    if (share >= 0.5) return 2;
    if (share > 0) return 1;
    return 0;
  }

  // --- active predictions ----------------------------------------------
  //
  // The half of somebody's record that hasn't happened yet: what they
  // have riding right now. This is what the app is opened for on a match
  // day, so it sits above the finished ones rather than behind a tab.

  async function loadActive() {
    const root = document.querySelector('#activeList');
    if (!root) return;
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/active${scopeQuery()}`, { signed: true });
      renderActive(body.entries || []);
      setText('#activeCount', body.count ? `${body.count}` : '');
    } catch (error) {
      if (error instanceof ForbiddenError || error instanceof UnauthenticatedError) return;
      console.warn('active predictions unavailable', error);
      root.replaceChildren(failedLine(describeFailure(error, t('ui.active_predictions')), loadActive));
    }
  }

  function renderActive(entries) {
    const root = document.querySelector('#activeList');
    if (!root) return;
    if (entries.length === 0) {
      root.replaceChildren(emptyLine(t('ui.no_predictions_waiting_for_a_result_answer_a_poll_to_add_one')));
      return;
    }
    root.replaceChildren(...entries.map(activeRow));
  }

  function activeRow(entry) {
    const row = el('article', 'match-row active-row');
    const main = el('div', 'match-main');
    const teams = el('div', 'match-teams');
    const game = entry.game.toLowerCase();
    teams.append(teamMark(game, entry.first_team), el('strong', null, entry.first_team),
      el('span', 'vs', 'vs'), teamMark(game, entry.second_team), el('strong', null, entry.second_team));

    const meta = el('div', 'match-meta');
    meta.append(el('span', null, entry.event || gameLabel(entry.game)), el('span', null, '·'),
      el('span', null, entry.live ? t('ui.live_now') : startsAtText(entry.starts_at)));
    main.append(teams, meta);

    const side = el('div', 'match-result pending');
    side.append(el('strong', null, entry.predicted), el('span', null, t('ui.your_prediction')));
    // The broadcast, when there is one: the single most useful thing to
    // offer somebody looking at a match they have money on.
    if (entry.stream) {
      const watch = el('a', 'stream-link', t('ui.watch'));
      watch.href = entry.stream;
      watch.target = '_blank';
      watch.rel = 'noopener noreferrer';
      side.append(watch);
    }
    row.append(main, side);
    return row;
  }

  /** startsAtText says when, or says that nobody has published a time. */
  function startsAtText(value) {
    if (!value) return t('ui.time_to_be_confirmed');
    const at = new Date(value);
    const today = new Date();
    const sameDay = at.toDateString() === today.toDateString();
    const time = at.toLocaleTimeString(i18n.tag, { hour: '2-digit', minute: '2-digit' });
    if (sameDay) return t('ui.today', time);
    return `${at.toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' })} ${time}`;
  }

  // --- chats -------------------------------------------------------------

  async function loadChats() {
    const root = document.querySelector('#chatStandings');
    if (!root) return;
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/chats${scopeQuery()}`, { signed: true });
      renderChats(body.chats || []);
      renderMedals(body.medals || []);
    } catch (error) {
      if (error instanceof ForbiddenError || error instanceof UnauthenticatedError) return;
      root.replaceChildren(failedLine(describeFailure(error, t('ui.chat_statistics')), loadChats));
    }
  }

  /**
   * renderMedals says what each medal is for. A count of three golds is a
   * number; "1st place, IEM Katowice, in Прогнозы, in March" is the thing
   * the number was standing in for, and it is what somebody actually
   * remembers winning.
   */
  const PLACE_ICON = { 1: '🥇', 2: '🥈', 3: '🥉' };
  const PLACE_NAME = { get 1() { return t('ui.1st_place'); }, get 2() { return t('ui.2nd_place'); }, get 3() { return t('ui.3rd_place'); } };

  function renderMedals(medals) {
    const root = document.querySelector('#medalList');
    if (!root) return;
    if (medals.length === 0) {
      root.replaceChildren(emptyLine(scopeIsNarrowed()
        ? t('ui.no_medals_in_the_selected_game_and_chat_yet')
        : t('ui.medals_appear_when_a_chat_tournament_with_your_predictions_finishes')));
      return;
    }
    root.replaceChildren(...medals.map((medal) => {
      const row = el('article', 'medal-card place-' + medal.place);
      row.append(el('div', 'medal-badge', PLACE_ICON[medal.place] || '🏅'));
      const copy = el('div');
      copy.append(el('strong', null, medal.event),
        el('small', null, `${PLACE_NAME[medal.place] || t('ui.medal_place')} · ${medal.chat} · ${gameLabel(medal.game)}`));
      row.append(copy, el('time', 'medal-when', medalDate(medal.awarded_at)));
      return row;
    }));
  }

  function medalDate(value) {
    const at = new Date(value);
    if (Number.isNaN(at.getTime())) return '';
    return at.toLocaleDateString(i18n.tag, { month: 'short', year: 'numeric' });
  }

  function renderChats(chats) {
    const root = document.querySelector('#chatStandings');
    if (!root) return;
    if (chats.length === 0) {
      chatMedalTotal = 0;
      root.replaceChildren(emptyLine(scopeIsNarrowed()
        ? t('ui.no_settled_predictions_match_this_filter_yet')
        : t('ui.your_chats_appear_here_once_they_have_settled_predictions')));
      return;
    }
    chatMedalTotal = chats.reduce((sum, c) => sum + c.gold + c.silver + c.bronze, 0);
    if (dashboard) renderAchievements(dashboard);
    root.replaceChildren(...chats.map((chat) => {
      const row = el('article', 'chat-row');
      const copy = el('div', 'chat-copy');
      copy.append(el('strong', null, chat.chat),
        el('small', null, t('ui.predictions_points', chat.predictions, percentText(chat.accuracy), chat.points)));
      row.append(copy);
      const medals = el('div', 'medal-row');
      // Only the medals won: a row of zeroes reads as a scoreboard
      // of failures rather than as an empty cabinet.
      for (const [icon, count] of [['🥇', chat.gold], ['🥈', chat.silver], ['🥉', chat.bronze]]) {
        if (count > 0) medals.append(el('span', 'medal', `${icon} ${count}`));
      }
      if (!medals.childNodes.length) medals.append(el('span', 'medal muted', t('ui.no_medals')));
      row.append(medals);
      return row;
    }));
  }

  // --- achievements -----------------------------------------------------
  //
  // Derived from the same figures, with the rule written on each card.
  // Nothing is invented: a badge is a threshold over a number the database
  // holds, and its progress is that number.

  /**
   * ACHIEVEMENTS includes earned and unearned goals, with their rules, so people can
   * see what to aim for next.
   */
  const ACHIEVEMENTS = [
    { get title() { return t('ui.first_prediction'); }, get rule() { return t('ui.make_your_first_settled_prediction'); }, goal: 1, of: (s) => s.summary.predictions },
    { get title() { return t('ui.half_a_hundred'); }, get rule() { return t('ui.50_predictions'); }, goal: 50, of: (s) => s.summary.predictions },
    { get title() { return t('ui.a_hundred_correct'); }, get rule() { return t('ui.100_correct_predictions'); }, goal: 100, of: (s) => s.summary.correct },
    { get title() { return t('ui.sharpshooter'); }, get rule() { return t('ui.25_exact_scores'); }, goal: 25, of: (s) => s.summary.exact },
    { get title() { return t('ui.streak'); }, get rule() { return t('ui.5_correct_in_a_row'); }, goal: 5, of: (s) => s.form.best_streak },
    { get title() { return t('ui.long_streak'); }, get rule() { return t('ui.10_correct_in_a_row'); }, goal: 10, of: (s) => s.form.best_streak },
    { get title() { return t('ui.multigame'); }, get rule() { return t('ui.65_in_two_games_with_25_predictions_each'); }, goal: 2, of: (s) => s.strongGames },
    { get title() { return t('ui.tournament_experience'); }, get rule() { return t('ui.predictions_in_10_tournaments'); }, goal: 10, of: (s) => s.summary.tournaments },
    { get title() { return t('ui.medallist'); }, get rule() { return t('ui.a_medal_place_in_a_chat_tournament'); }, goal: 1, of: (s) => s.medals },
    { get title() { return t('ui.collection'); }, get rule() { return t('ui.5_medal_places'); }, goal: 5, of: (s) => s.medals },
  ];

  /** achievementInputs reduces everything loaded so far to the few numbers
   * the catalogue measures against. */
  function achievementInputs(data) {
    return {
      summary: data.summary || {},
      form: data.form || {},
      strongGames: (data.games || []).filter((g) => g.predictions >= 25 && g.accuracy >= 65).length,
      medals: chatMedalTotal,
    };
  }

  function achievementsFor(data) {
    const inputs = achievementInputs(data);
    return ACHIEVEMENTS.map((item) => ({
      title: item.title,
      rule: item.rule,
      goal: item.goal,
      value: Math.max(0, item.of(inputs) || 0),
    }));
  }

  /**
   * RECENT_ON_DASHBOARD is how much of the feed the overview shows. The
   * whole list lives one tap away on "История"; repeating it here would
   * make the overview a second history screen rather than a summary.
   */
  const RECENT_ON_DASHBOARD = 5;

  /** recentEntries is the unfiltered history feed, kept for the overview. */
  let recentEntries = [];

  /** renderRecent fills the overview's "Завершённые" strip, honouring the
   * discipline chosen in the rail. */
  function renderRecent() {
    const root = document.querySelector('#recentMatches');
    if (!root) return;
    // Already narrowed by the API: this is the same feed the history
    // screen shows, filtered once, on the way here.
    if (recentEntries.length === 0) {
      root.replaceChildren(emptyLine(scopeIsNarrowed()
        ? t('ui.no_settled_predictions_in_the_selected_game_and_chat_yet')
        : t('ui.your_predictions_appear_here_after_the_first_finished_matches')));
      return;
    }
    root.replaceChildren(...recentEntries.slice(0, RECENT_ON_DASHBOARD).map(matchRow));
  }

  /** renderAchievements shows the catalogue in full, earned or not, with
   * the progress towards each entry's own rule. */
  function renderAchievements(data) {
    const list = document.querySelector('#achievementList');
    const summary = document.querySelector('#achievementSummary');
    if (!list || !summary) return;

    const items = achievementsFor(data);
    const earned = items.filter((item) => item.value >= item.goal).length;
    summary.replaceChildren(
      summaryTile(String(earned), t('ui.earned')),
      summaryTile(String(items.length - earned), t('ui.in_progress')),
      summaryTile(percentText(Math.round((earned / items.length) * 100)), t('ui.in_the_catalogue')),
    );

    list.replaceChildren(...items.map((item) => {
      const done = item.value >= item.goal;
      const card = el('article', 'achievement-card' + (done ? ' earned' : ''));
      card.append(el('div', 'achievement-medal', done ? '✓' : `${Math.min(item.value, item.goal)}`));

      const body = el('div');
      const head = el('div', 'achievement-head');
      head.append(el('strong', null, item.title),
        el('span', null, done ? t('ui.earned') : t('ui.of', Math.min(item.value, item.goal), item.goal)));
      const bar = el('div', 'progress');
      const fill = el('i');
      fill.style.width = `${Math.min(100, Math.round((item.value / item.goal) * 100))}%`;
      bar.append(fill);
      body.append(head, el('p', null, item.rule), bar);
      card.append(body);
      return card;
    }));
  }

  function summaryTile(value, label) {
    const tile = el('article');
    tile.append(el('strong', null, value), el('span', null, label));
    return tile;
  }

  // --- profile ----------------------------------------------------------

  function renderProfile(data) {
    const user = data.user || {};
    const summary = data.summary || {};
    setText('#profile-title', user.display_name || '—');
    const initial = (user.display_name || '?').slice(0, 1).toUpperCase();
    setText('#profileAvatar', initial);
    setText('#profilePill', initial);
    setText('#profileSubtitle', summary.predictions
      ? t('ui.predictions_across_tournaments', summary.predictions, summary.tournaments)
      : t('ui.your_profile_appears_after_your_first_predictions'));

    const form = data.form || {};
    const kpis = document.querySelector('#profileKpis');
    if (kpis) {
      kpis.replaceChildren(
        kpiTile(t('ui.total'), String(summary.predictions || 0), t('ui.predictions_4')),
        kpiTile(t('ui.accuracy'), summary.predictions ? percentText(summary.accuracy) : '—', 'all-time'),
        kpiTile(t('ui.points'), String(summary.points || 0), t('ui.all_time_2')),
        kpiTile(t('ui.best_streak'), String(form.best_streak || 0), t('ui.correct_in_a_row')),
      );
    }

    // The recent-form strip and its trend delta are the same read as the
    // dashboard's own "текущая форма" card, just without the big headline
    // number — the profile already has that in the KPI grid above.
    const formBlock = document.querySelector('#profileFormBlock');
    if (formBlock) formBlock.hidden = !(form.recent || []).length;
    renderFormStrip(form.recent || [], '#profileFormStrip');
    const trend = data.trend;
    const trendEl = document.querySelector('#profileTrend');
    if (trendEl) {
      trendEl.textContent = trend
        ? t('ui.pp_over_30_days', trend.delta_pp > 0 ? '↗ +' : trend.delta_pp < 0 ? '↘ −' : '→ ', Math.abs(trend.delta_pp))
        : '';
      trendEl.className = 'delta' + (trend && trend.delta_pp !== 0 ? (trend.delta_pp > 0 ? ' positive' : ' negative') : '');
    }

    const gamesBlock = document.querySelector('#profileGamesBlock');
    const playedGames = (data.games || []).filter((g) => g.predictions > 0);
    if (gamesBlock) gamesBlock.hidden = playedGames.length < 2;
    const gamesRoot = document.querySelector('#profileGames');
    if (gamesRoot) gamesRoot.replaceChildren(...playedGames.map(gameSegmentRow));

    // Both ends of the team ranking, same row shape as analytics — a
    // preview of "who you read well/badly" without leaving the cabinet.
    const teamsBlock = document.querySelector('#profileTeamsBlock');
    const bestTeams = (data.best_teams || []).slice(0, 3);
    if (teamsBlock) teamsBlock.hidden = !bestTeams.length;
    if (bestTeams.length) renderTeamTable('#profileTeams', bestTeams);
  }


  function kpiTile(label, value, note) {
    const tile = el('article');
    tile.append(el('small', null, label), el('strong', null, value), el('span', null, note));
    return tile;
  }

  /** emptyLine is the one shape every empty list here uses. */
  function emptyLine(text) {
    return el('p', 'empty-line', text);
  }

  /**
   * failedLine gives load failures a retry action. Missing access gets its own
   * explanation because another request won't grant permission.
   */
  function failedLine(text, retry) {
    const wrap = el('div', 'load-failed');
    wrap.append(el('p', 'empty-line', text));
    const again = el('button', 'text-action', t('ui.try_again'));
    again.addEventListener('click', () => {
      wrap.replaceChildren(el('p', 'empty-line', t('ui.loading')));
      haptic();
      void retry();
    });
    wrap.append(again);
    return wrap;
  }

  /** describeFailure turns an error into something worth reading. */
  function describeFailure(error, subject) {
    if (error instanceof ForbiddenError) {
      return t('ui.app_access_hasn_t_been_granted_yet_request_it_in_the_bot');
    }
    if (error instanceof UnauthenticatedError) {
      return t('ui.open_the_app_from_the_bot_outside_telegram_it_can_t_verify_who_you_are');
    }
    return t('ui.couldn_t_load_check_your_connection_and_try_again', subject);
  }

  // --- history ----------------------------------------------------------

  /** chatMedalTotal is every medal won across chats, for the catalogue. */
  let chatMedalTotal = 0;

  /**
   * historyResult is the one narrowing this screen owns: correct or
   * wrong. The discipline and the chat are the app's filter and aren't
   * repeated here — the page used to carry its own chips for them right
   * under the bar that already did the same job.
   */
  let historyResult = '';

  // --- results (period/chat) --------------------------------------------
  //
  // The DM's own "период/чат" menu, redrawn as a screen: the same
  // granularities (a month, a year, all time), but with a real delta
  // against the previous window and a per-chat breakdown for that same
  // window, neither of which fits in a Telegram message.

  /** resultsPeriod is the key the API round-trips ("all", "year:2026", …). */
  let resultsPeriod = 'all';

  async function loadResults() {
    const root = document.querySelector('#resultsChats');
    try {
      const data = await fetchJSON(`/api/miniapp/v1/me/results${scopeQuery({ period: resultsPeriod })}`, { signed: true });
      renderResults(data);
    } catch (error) {
      setText('#resultsAccuracy', '—');
      setText('#resultsSub', '');
      setText('#resultsDelta', '—');
      root?.replaceChildren(failedLine(describeFailure(error, t('ui.results')), loadResults));
    }
  }

  /** resultsPeriodOptions builds the switch from what the API says exists,
   * newest first, capped the way the rolling-window switch is: enough to
   * choose from, not a directory. */
  function resultsPeriodOptions(data) {
    const months = (data.available_months || []).slice(0, 3);
    const years = (data.available_years || []).slice(0, 3);
    return [{ key: 'all', get label() { return t('ui.all_time_3'); } }, ...months, ...years];
  }

  function renderResults(data) {
    const switcher = document.querySelector('#resultsPeriodSwitch');
    if (switcher) {
      switcher.replaceChildren(...resultsPeriodOptions(data).map((option) => {
        const active = option.key === resultsPeriod;
        const button = el('button', 'window-chip' + (active ? ' active' : ''), option.label);
        button.setAttribute('aria-pressed', String(active));
        button.addEventListener('click', () => {
          if (resultsPeriod === option.key) return;
          resultsPeriod = option.key;
          haptic();
          void loadResults();
        });
        return button;
      }));
    }

    const summary = data.summary || {};
    const hasData = (summary.predictions || 0) > 0;
    setText('#resultsAccuracy', hasData ? summary.accuracy : '—');
    setText('#resultsSub', hasData ? t('ui.of_correct', summary.correct, summary.predictions) : t('ui.no_settled_predictions_in_this_period'));
    setText('#resultsPoints', hasData ? summary.points : '—');
    setText('#resultsPredictions', hasData ? summary.predictions : '—');
    setText('#resultsAccuracySample', hasData ? t('ui.exact_scores', summary.exact) : t('ui.exact_scores_2'));
    setText('#resultsTournaments', hasData ? summary.tournaments : '—');

    const deltaEl = document.querySelector('#resultsDelta');
    if (deltaEl) {
      if (typeof data.delta_pp === 'number') {
        const sign = data.delta_pp > 0 ? '+' : '';
        deltaEl.textContent = t('ui.pp', sign, data.delta_pp);
        deltaEl.className = 'delta ' + (data.delta_pp > 0 ? 'up' : data.delta_pp < 0 ? 'down' : '');
      } else {
        deltaEl.textContent = '—';
        deltaEl.className = 'delta';
      }
    }

    const chatsRoot = document.querySelector('#resultsChats');
    if (chatsRoot) {
      const chats = data.chats || [];
      chatsRoot.replaceChildren(...chats.map(resultsChatRow));
      if (!chats.length) chatsRoot.replaceChildren(emptyLine(t('ui.no_predictions_in_any_chat_during_this_period_yet')));
    }
  }

  /** resultsChatRow draws one chat's own record for the selected period —
   * the same bar-and-percentage row the discipline breakdown uses, so a
   * magnitude reads the same way everywhere in the app. */
  function resultsChatRow(chat) {
    const row = el('div', 'segment-row' + (chat.accuracy < 50 ? ' is-warning' : ''));
    const copy = el('div', 'segment-copy');
    copy.append(el('strong', null, chat.title), el('small', null, t('ui.predictions_points_2', chat.predictions, chat.points)));
    const meter = el('div', 'segment-meter');
    const fill = el('i');
    fill.style.width = `${Math.max(0, Math.min(100, chat.accuracy))}%`;
    meter.append(fill);
    row.append(copy, meter, el('b', null, percentText(chat.accuracy)));
    return row;
  }

  async function loadHistory() {
    const feed = document.querySelector('#historyFeed');
    if (!feed) return;
    feed.replaceChildren(emptyLine(t('ui.loading')));
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/history${scopeQuery({ result: historyResult })}`, { signed: true });
      renderHistory(body.entries || []);
      // The dashboard's "latest" strip is this same feed under the same
      // filter, so it is filled here rather than fetched a second time.
      // Only when no result narrowing is on: "your last five" must not
      // quietly become "your last five correct ones".
      if (!historyResult) {
        recentEntries = body.entries || [];
        renderRecent();
        renderForm(recentEntries);
      }
    } catch (error) {
      if (error instanceof ForbiddenError) showAccessNotice('forbidden');
      else if (error instanceof UnauthenticatedError) showAccessNotice('unauthenticated');
      feed.replaceChildren(failedLine(describeFailure(error, t('ui.history')), loadHistory));
    }
  }

  function renderHistory(entries) {
    const feed = document.querySelector('#historyFeed');
    if (!feed) return;
    if (entries.length === 0) {
      feed.replaceChildren(emptyLine(t('ui.your_predictions_appear_here_after_the_first_finished_matches')));
      return;
    }
    const nodes = [];
    let lastDay = '';
    for (const entry of entries) {
      const day = new Date(entry.played_at).toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' });
      if (day !== lastDay) {
        nodes.push(el('div', 'date-label', day.toUpperCase()));
        lastDay = day;
      }
      nodes.push(historyCard(entry));
    }
    feed.replaceChildren(...nodes);
  }

  function historyCard(entry) {
    const result = resultOf(entry);
    const card = el('article', `history-card ${entry.correct ? 'correct' : 'wrong'}`);
    const status = el('div', 'history-status');
    const badgeClass = { exact: 'exact', correct: 'success', wrong: 'danger' }[result];
    status.append(
      el('span', 'game-mini', gameLabel(entry.game)),
      el('span', `result-badge ${badgeClass}`, RESULT_TEXT[result]),
      el('small', null, entry.points > 0 ? `+${entry.points}` : '0'),
    );

    // first_team/second_team, exactly as the API names them: reading
    // entry.first here is how this screen rendered blank team names.
    const matchup = el('div', 'matchup');
    const game = entry.game.toLowerCase();
    const left = el('div', 'team-side');
    left.append(teamMark(game, entry.first_team), el('strong', null, entry.first_team));
    const versus = el('div', 'versus');
    versus.append(el('b', null, entry.actual), el('span', null, t('ui.prediction_3', entry.predicted)));
    const right = el('div', 'team-side right');
    right.append(teamMark(game, entry.second_team), el('strong', null, entry.second_team));
    matchup.append(left, versus, right);

    const foot = el('div', 'history-foot');
    const where = entry.chats > 1 ? t('ui.and_more', entry.chat, entry.chats - 1) : entry.chat || '';
    foot.append(el('span', null, entry.event || ''), el('span', null, where));
    card.append(status, matchup, foot);
    return card;
  }

  /**
   * renderFormStrip draws the last results as a row of marks — the form
   * guide a sports page uses, and the one place on this screen where the
   * recent run is visible as a shape rather than a number.
   */
  function renderFormStrip(recent, selector = '#formStrip') {
    const strip = document.querySelector(selector);
    if (!strip) return;
    strip.replaceChildren(...recent.map((won) => {
      const mark = el('i', won ? 'form-mark won' : 'form-mark lost');
      mark.setAttribute('aria-label', won ? t('ui.correct_2') : t('ui.error'));
      return mark;
    }));
  }

  /**
   * gameSegmentRow draws one game's accuracy as a labeled meter — the row
   * shape the analytics screen's per-game breakdown and the profile's
   * compact preview of it both use, so a game looks the same wherever its
   * record turns up.
   */
  function gameSegmentRow(entry) {
    const row = el('div', 'segment-row' + (entry.accuracy < 50 ? ' is-warning' : ''));
    const copy = el('div', 'segment-copy');
    copy.append(el('strong', null, gameLabel(entry.game)), el('small', null, t('ui.predictions', entry.predictions)));
    const meter = el('div', 'segment-meter');
    const fill = el('i');
    fill.style.width = `${Math.max(0, Math.min(100, entry.accuracy))}%`;
    meter.append(fill);
    row.append(copy, meter, el('b', null, percentText(entry.accuracy)));
    return row;
  }

  /**
   * renderFilterBar owns the shared game and chat choices. Hide rows with fewer than
   * two options: they don't offer a choice.
   */
  function renderFilterBar(games, chats) {
    renderGameRail(games);
    renderChatRail(chats);
    const wrap = document.querySelector('#filterBar');
    if (!wrap) return;
    const useful = games.length > 1 || chats.length > 1;
    // Shown once, and then left alone. Every reload of the dashboard used
    // to hide the bar and show it again, and changing a filter reloads the
    // dashboard — so using the filter made the bar blink and the whole
    // page jump under the finger that was still on it.
    if (useful) {
      wrap.hidden = false;
      wrap.dataset.settled = 'true';
    } else if (wrap.dataset.settled !== 'true') {
      wrap.hidden = true;
    }
  }

  /**
   * knownGames remembers every discipline the person plays. Keep the rail stable
   * when a chat filter narrows the current scope, so it doesn't disappear under the
   * tapping finger.
   */
  const knownGames = new Map();

  function renderGameRail(games) {
    const rail = document.querySelector('#gameRail');
    const row = document.querySelector('#gameRailRow');
    if (!rail || !row) return;

    // Remembered by code, refreshed by the current scope: a game keeps its
    // place on the rail, and its percentage is whatever the current filter
    // makes it — or absent, when this chat has no predictions in it.
    for (const game of games) knownGames.set(game.game, game);
    const current = new Map(games.map((g) => [g.game, g]));

    if (knownGames.size < 2) {
      row.hidden = true;
      rail.replaceChildren();
      scope.game = '';
      currentGame = games[0]?.game.toLowerCase() || '';
      if (currentGame) void loadLogos(currentGame);
      return;
    }
    row.hidden = false;

    const options = [{ code: '', get label() { return t('ui.all_games_2'); }, accuracy: null },
      ...[...knownGames.keys()].map((code) => ({
        code: code.toLowerCase(),
        label: gameLabel(code),
        // Null rather than zero: "no predictions here" and "0% here" are
        // different statements and only one of them is true.
        accuracy: current.has(code) ? current.get(code).accuracy : null,
        logo: knownGames.get(code)?.logo || '',
      }))];
    rail.replaceChildren(...options.map((entry) => {
      const chip = el('button', 'game-chip' + (entry.code === scope.game ? ' active' : ''));
      chip.dataset.game = entry.code;
      chip.setAttribute('aria-pressed', String(entry.code === scope.game));
      // The publisher's own logo when it has been mirrored, and the
      // coloured dot when it hasn't: the name is always there either way,
      // because a logo alone is a guess about what somebody recognises.
      const logo = entry.logo ? gameLogoImage(entry.logo, entry.label) : el('i', 'game-dot');
      chip.append(logo, el('span', null, entry.label));
      if (entry.accuracy !== null) chip.append(el('small', null, percentText(entry.accuracy)));
      chip.addEventListener('click', () => setGame(entry.code));
      return chip;
    }));
    // Every game's crests, not just the selected one: the feeds below mix
    // disciplines, and a row from another game would come out bare.
    for (const code of knownGames.keys()) void loadLogos(code.toLowerCase());
  }

  function renderChatRail(chats) {
    const rail = document.querySelector('#chatRail');
    const row = document.querySelector('#chatRailRow');
    if (!rail || !row) return;
    if (chats.length < 2) {
      row.hidden = true;
      rail.replaceChildren();
      scope.chat = null;
      return;
    }
    row.hidden = false;

    const options = [{ id: null, get label() { return t('ui.all_chats'); } },
      ...chats.map((c) => ({ id: c.id, label: c.title, count: c.predictions }))];
    rail.replaceChildren(...options.map((entry) => {
      const active = entry.id === scope.chat;
      const chip = el('button', 'chat-chip' + (active ? ' active' : ''));
      chip.setAttribute('aria-pressed', String(active));
      chip.append(el('span', null, entry.label));
      if (entry.count) chip.append(el('small', null, String(entry.count)));
      chip.addEventListener('click', () => setChat(entry.id));
      return chip;
    }));
  }

  /** gameLogoImage draws a game's own logo, falling back to the dot if it
   * fails to load — the same rule the team crests follow. */
  function gameLogoImage(url, label) {
    const img = el('img', 'game-logo');
    img.alt = '';
    img.decoding = 'async';
    img.addEventListener('error', () => img.replaceWith(el('i', 'game-dot')));
    img.src = url;
    img.title = label;
    return img;
  }

  /** scopeIsNarrowed says whether an empty screen is empty because of the
   * filter — which is a different sentence from "you have no history". */
  function scopeIsNarrowed() {
    return Boolean(scope.game) || scope.chat !== null;
  }

  /** showAccessNotice replaces the screen with why it is empty. */
  function showAccessNotice(kind) {
    const notice = document.querySelector('#accessNotice');
    const shell = document.querySelector('#app');
    if (!notice || !shell) return;
    const messages = {
      get forbidden() { return t('ui.app_access_hasn_t_been_granted_yet_request_it_in_the_bot_s_personal_menu'); },
      get unauthenticated() { return t('ui.open_the_app_from_the_bot_outside_telegram_it_can_t_verify_who_you_are'); },
      get failed() { return t('ui.couldn_t_load_data_try_reopening_the_app'); },
    };
    notice.textContent = messages[kind] || messages.failed;
    notice.hidden = false;
    shell.dataset.state = kind;
  }

  async function loadDashboard() {
    try {
      const data = await fetchJSON(`/api/miniapp/v1/me/dashboard${scopeQuery()}`, { signed: true });
      i18n.setLocale(data.user.locale);
      applyDashboard(data);
      renderFilterBar((data.games || []).filter((g) => g.predictions > 0), data.chats || []);
      void loadHistory();
      void loadActive();
      void loadChats();
      void loadSettings();
      void loadSegments();
      void loadResults();
      const notice = document.querySelector('#accessNotice');
      if (notice) notice.hidden = true;
    } catch (error) {
      if (error instanceof ForbiddenError) showAccessNotice('forbidden');
      else if (error instanceof UnauthenticatedError) showAccessNotice('unauthenticated');
      else {
        console.warn('dashboard unavailable', error);
        showAccessNotice('failed');
      }
    }
  }

  /**
   * setGame and setChat change the one filter and reload everything
   * through it. Reloading rather than re-slicing in the browser: the
   * totals, the streaks and the team tables are all computed over the
   * filtered set, and recomputing half of them here is how two screens
   * start disagreeing.
   */
  async function setGame(game) {
    if (scope.game === game) return;
    scope.game = game;
    currentGame = game || currentGame;
    document.documentElement.dataset.game = game || 'all';
    haptic();
    await refresh();
  }

  async function setChat(chatID) {
    if (scope.chat === chatID) return;
    scope.chat = chatID;
    haptic();
    await refresh();
  }

  /** refresh reloads every screen under the current filter. */
  async function refresh() {
    await loadDashboard();
  }


  // --- settings ---------------------------------------------------------
  //
  // The same settings the bot offers in a private conversation. Two
  // owners, never mixed: what a person sets for themselves, and what a
  // manager sets for one chat. Each control writes immediately — a
  // settings screen with a Save button is a screen you can leave in a
  // state you did not save — and rolls back visibly if the write fails.

  const NOTIFY_LABELS = {
    get recaps() { return t('ui.match_results'); },
    get event_recaps() { return t('ui.tournament_results'); },
    get reminders() { return t('ui.voting_reminders'); },
    get new_events() { return t('ui.new_tournaments'); },
    get event_eve() { return t('ui.tournament_starts_tomorrow'); },
    get event_finished() { return t('ui.tournament_recap'); },
    get digests() { return t('ui.monthly_and_yearly_recaps'); },
    get streams() { return t('ui.stream_link'); },
  };

  const GAME_TOGGLE_LABELS = { CS2: 'CS2', DOTA2: 'Dota 2' };

  let settings = null;

  async function loadSettings() {
    const root = document.querySelector('#personalSettings');
    if (!root) return;
    try {
      settings = await fetchJSON('/api/miniapp/v1/me/settings', { signed: true });
      renderSettings(settings);
    } catch (error) {
      if (error instanceof ForbiddenError) showAccessNotice('forbidden');
      else if (error instanceof UnauthenticatedError) showAccessNotice('unauthenticated');
      root.replaceChildren(failedLine(describeFailure(error, t('ui.settings')), loadSettings));
    }
  }

  function renderSettings(data) {
    const personal = document.querySelector('#personalSettings');
    if (personal) {
      personal.replaceChildren(
        choiceRow(t('ui.language'), data.personal.locale === 'EN' ? 'English' : t('ui.russian'),
          () => patchPersonal({ locale: data.personal.locale === 'EN' ? 'RU' : 'EN' })),
        // The operator chooses one logo source for the whole installation.
        // Show it here as read-only so teams look the same for everyone.
        choiceRow(t('ui.team_logos_cs2'), logoSource === 'hltv' ? 'HLTV' : t('ui.provider'), null,
          t('ui.bot_wide_setting_changed_by_an_operator')),
        choiceRow(t('ui.timezone'), data.personal.timezone || t('ui.same_as_the_chat'), null,
          t('ui.change_in_the_bot_timezone_area_city')),
        choiceRow(t('ui.leaderboard_name'), data.personal.nickname || t('ui.from_telegram'), null,
          t('ui.change_in_the_bot_settings_my_leaderboard_name')),
        ...data.personal.notify.map((entry) => switchRow(entry, (on) =>
          patchPersonal({ notify: { kind: entry.kind, on } }))),
      );
    }

    const block = document.querySelector('#chatSettingsBlock');
    const chats = document.querySelector('#chatSettings');
    const heading = document.querySelector('#chatSettingsHeading');
    if (!block || !chats) return;
    // Nothing to manage isn't an empty section: it is a section that does
    // not belong on this person's screen at all.
    if (!data.chats.length) {
      block.hidden = true;
      return;
    }
    block.hidden = false;

    // The bar at the top narrows this screen too. Somebody who has picked
    // one chat is looking at that chat everywhere else in the app, and a
    // settings list that keeps showing all four is the one place where a
    // tap lands somewhere other than where they are looking.
    const shown = scope.chat === null ? data.chats : data.chats.filter((c) => c.id === scope.chat);
    if (heading) {
      heading.textContent = scope.chat === null
        ? t('ui.chats_you_manage')
        : t('ui.selected_chat');
    }

    // Picked a chat they play in but don't manage: say so, rather than
    // showing an empty block that reads as a loading failure.
    if (shown.length === 0) {
      chats.replaceChildren(emptyLine(t('ui.you_can_t_manage_settings_in_this_chat_clear_the_filter_above_to_see_the')));
      return;
    }
    chats.replaceChildren(...shown.map(chatSettingsCard));
  }

  function chatSettingsCard(chat) {
    const card = el('article', 'settings-card');
    card.append(el('h3', null, chat.title || t('ui.untitled')));

    const patch = (body) => patchChat(chat.id, body);
    card.append(
      choiceRow(t('ui.language'), chat.locale === 'EN' ? 'English' : t('ui.russian'),
        () => patch({ locale: chat.locale === 'EN' ? 'RU' : 'EN' })),
      choiceRow(t('ui.stream_language'), chat.stream_language === 'EN' ? 'English' : t('ui.russian'),
        () => patch({ stream_language: chat.stream_language === 'EN' ? 'RU' : 'EN' })),
      ...(hasCS2(chat) ? [choiceRow(t('ui.team_flags_cs2'), chat.prefer_hltv_flags ? 'HLTV' : t('ui.provider'),
        () => patch({ prefer_hltv_flags: !chat.prefer_hltv_flags }),
        t('ui.other_games_always_use_the_match_provider'))] : []),
      choiceRow(t('ui.default_tournaments'), chat.top_tier_only ? t('ui.top_tier_only') : t('ui.all'),
        () => patch({ top_tier_only: !chat.top_tier_only })),
      choiceRow(t('ui.quiet_hours'), quietText(chat), null, t('ui.change_in_the_bot_settings_quiet_hours')),
      choiceRow(t('ui.timezone'), chat.timezone, null, t('ui.change_in_the_bot_settings_timezone')),
    );

    const leaderboard = el('div', 'setting-row');
    const leaderboardLabel = el('label', null, t('ui.participants_in_match_results'));
    const leaderboardSelect = el('select');
    leaderboardSelect.id = 'leaderboard-size-' + chat.id;
    leaderboardLabel.htmlFor = leaderboardSelect.id;
    for (const size of [5, 10, 15, -1]) {
      const option = el('option', null, size === -1 ? t('ui.all_multiple_messages_in_large_chats') : String(size));
      option.value = String(size);
      option.selected = size === (chat.result_leaderboard_size || 5);
      leaderboardSelect.append(option);
    }
    leaderboardSelect.addEventListener('change', async () => {
      leaderboardSelect.disabled = true;
      try { await patch({ result_leaderboard_size: Number(leaderboardSelect.value) }); }
      catch (_) { leaderboardSelect.value = String(chat.result_leaderboard_size || 5); settingsSaveError(card); }
      finally { leaderboardSelect.disabled = false; }
    });
    leaderboard.append(leaderboardLabel, leaderboardSelect);
    card.append(leaderboard);

    for (const game of chat.games) {
      const label = GAME_TOGGLE_LABELS[game.game] || game.game;
      card.append(switchRow({ kind: game.game, on: game.enabled }, (on) =>
        patch({ game: { game: game.game, enabled: on } }), label));
      // Auto-subscribing to a game the chat doesn't follow is a setting
      // with nothing to act on, so it only appears once the game is on.
      if (game.enabled) {
        card.append(switchRow({ kind: game.game + ':auto', on: game.auto_subscribe }, (on) =>
          patch({ game: { game: game.game, auto_subscribe: on } }), label + t('ui.auto_subscribe_to_top_tier_tournaments')));
      }
    }
    for (const entry of chat.notify) {
      card.append(switchRow(entry, (on) => patch({ notify: { kind: entry.kind, on } })));
    }
    return card;
  }

  /** hasCS2 reports whether a chat follows Counter-Strike, which is the
   * only game HLTV has an answer for. */
  function hasCS2(chat) {
    return (chat.games || []).some((g) => g.game === 'CS2' && g.enabled);
  }

  function quietText(chat) {
    if (chat.quiet_from < 0 || chat.quiet_to < 0) return t('ui.not_set');
    const hhmm = (m) => String(Math.floor(m / 60)).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0');
    return hhmm(chat.quiet_from) + ' — ' + hhmm(chat.quiet_to);
  }

  /** choiceRow is a setting with a value. Without onTap it is read-only and
   * says where it is changed instead of looking broken. */
  function choiceRow(label, value, onTap, hint) {
    const row = el(onTap ? 'button' : 'div', 'setting-row' + (onTap ? '' : ' is-static'));
    const copy = el('div');
    copy.append(el('strong', null, label));
    if (hint) copy.append(el('small', null, hint));
    row.append(copy, el('span', 'setting-value', value));
    if (onTap) {
      row.addEventListener('click', async () => {
        if (row.disabled) return;
        row.disabled = true;
        haptic();
        try { await onTap(); }
        catch (_) { settingsSaveError(row.parentElement); }
        finally { row.disabled = false; }
      });
    }
    return row;
  }

  /** switchRow is a boolean. It flips on screen at once and flips back if
   * the write fails: a control that lies about what was saved is worse
   * than a slow one. */
  function switchRow(entry, write, labelOverride) {
    const row = el('button', 'setting-row setting-toggle' + (entry.on ? ' is-on' : ''));
    row.setAttribute('aria-pressed', String(entry.on));
    row.append(el('strong', null, labelOverride || NOTIFY_LABELS[entry.kind] || entry.kind));
    row.append(el('i', 'setting-switch'));
    row.addEventListener('click', async () => {
      if (row.disabled) return;
      row.disabled = true;
      const next = !row.classList.contains('is-on');
      row.classList.toggle('is-on', next);
      row.setAttribute('aria-pressed', String(next));
      haptic();
      try {
        await write(next);
      } catch (_) {
        row.classList.toggle('is-on', !next);
        row.setAttribute('aria-pressed', String(!next));
        settingsSaveError(row.parentElement);
      } finally { row.disabled = false; }
    });
    return row;
  }

  function settingsSaveError(container) {
    if (!container) return;
    let notice = container.querySelector('.settings-error');
    if (!notice) { notice = el('p', 'settings-error'); notice.setAttribute('role', 'alert'); container.append(notice); }
    notice.textContent = t('ui.couldn_t_save_the_setting_try_again');
  }

  async function patchPersonal(body) {
    settings = await fetchJSON('/api/miniapp/v1/me/settings', { signed: true, method: 'PATCH', body });
    i18n.setLocale(settings.personal.locale);
    renderSettings(settings);
    if (body.locale) await refresh();
  }

  async function patchChat(chatID, body) {
    const updated = await fetchJSON(`/api/miniapp/v1/chats/${chatID}/settings`, { signed: true, method: 'PATCH', body });
    settings.chats = settings.chats.map((c) => (c.id === chatID ? updated : c));
    renderSettings(settings);
  }

  // --- navigation -----------------------------------------------------

  const screens = [...document.querySelectorAll('.screen')];
  const navButtons = [...document.querySelectorAll('.bottom-nav button')];

  /**
   * screenStack tracks the path through nested screens so Back returns to the
   * previous screen. Switching tabs starts a new path.
   */
  const screenStack = [];

  function showScreen(name, { deeper = false, back = false } = {}) {
    const current = screens.find((screen) => screen.classList.contains('is-active'))?.dataset.screen;
    if (deeper && current && current !== name) screenStack.push(current);
    else if (!deeper) screenStack.length = 0;
    for (const screen of screens) {
      const active = screen.dataset.screen === name;
      screen.classList.toggle('is-active', active);
      screen.classList.remove('is-entering', 'from-back');
      if (!active) continue;
      // Re-triggered by hand: a CSS animation doesn't replay because an
      // element went from display:none to block, so without this a screen
      // animates the first time it is opened and snaps in for ever after.
      // Reading offsetWidth forces the reflow that makes the restart take.
      void screen.offsetWidth;
      screen.classList.add('is-entering');
      // Direction carries meaning: going deeper comes in from the right,
      // coming back from the left, the way the screens are stacked in
      // somebody's head. A tab is neither — it is a fresh start — and
      // takes the forward motion without claiming to be one.
      if (back) screen.classList.add('from-back');
    }
    for (const button of navButtons) {
      const active = button.dataset.target === name;
      button.classList.toggle('active', active);
      if (active) button.setAttribute('aria-current', 'page');
      else button.removeAttribute('aria-current');
    }
    const reduceMotion = matchMedia('(prefers-reduced-motion: reduce)').matches;
    window.scrollTo({ top: 0, behavior: reduceMotion ? 'auto' : 'smooth' });
    haptic();
    syncBackButton(name);
  }

  /**
   * Telegram's own back button, rather than a second one drawn in the
   * page: on the home screen it is hidden, everywhere else it returns
   * there, which is what a Mini App user expects it to do.
   */
  function syncBackButton(name) {
    const back = tg?.BackButton;
    if (!back) return;
    try {
      if (name === 'dashboard' && screenStack.length === 0) back.hide();
      else back.show();
    } catch (_) {
      /* older clients have no BackButton */
    }
  }

  // --- filters and sheet ----------------------------------------------

  function initFilters() {
    for (const chip of document.querySelectorAll('.filter-rail .chip')) {
      chip.addEventListener('click', () => {
        for (const other of document.querySelectorAll('.filter-rail .chip')) other.classList.remove('selected');
        chip.classList.add('selected');
      });
    }
  }

  function initSheet() {
    const backdrop = document.querySelector('#sheetBackdrop');
    if (!backdrop) return;
    const open = () => {
      backdrop.hidden = false;
      document.body.style.overflow = 'hidden';
      haptic('impact');
    };
    const close = () => {
      backdrop.hidden = true;
      document.body.style.overflow = '';
    };
    document.querySelector('#filterButton')?.addEventListener('click', open);
    document.querySelector('#closeSheet')?.addEventListener('click', close);
    document.querySelector('#applyFilters')?.addEventListener('click', () => {
      historyResult = document.querySelector('#filterResult')?.value || '';
      void loadHistory();
      close();
    });
    backdrop.addEventListener('click', (event) => {
      if (event.target === backdrop) close();
    });
    // Escape closes it too: the sheet is a dialog, and a dialog that can
    // only be dismissed by tapping exactly the right pixel is a trap.
    document.addEventListener('keydown', (event) => {
      if (event.key === 'Escape' && !backdrop.hidden) close();
    });
  }

  // --- boot -----------------------------------------------------------

  function syncTheme() {
    document.documentElement.dataset.telegramScheme = tg?.colorScheme || 'dark';
  }

  function init() {
    initTelegram();
    syncTheme();
    try {
      tg?.onEvent?.('themeChanged', syncTheme);
    } catch (_) {
      /* nothing to sync on a plain browser */
    }
    try {
      // One step back, to wherever this screen was opened from.
      tg?.BackButton?.onClick?.(() => showScreen(screenStack.pop() || 'dashboard', { back: true }));
    } catch (_) {
      /* older clients have no BackButton */
    }

    for (const button of navButtons) button.addEventListener('click', () => showScreen(button.dataset.target));
    // A link into another screen goes deeper; a tab doesn't.
    for (const button of document.querySelectorAll('[data-go]')) {
      button.addEventListener('click', () => showScreen(button.dataset.go, { deeper: true }));
    }
    document.querySelector('#supportForm').addEventListener('submit', async (event) => {
      event.preventDefault();
      const button = document.querySelector('#supportSubmit');
      const status = document.querySelector('#supportStatus');
      const setStatus = (key) => {
        if (key) status.dataset.i18n = key;
        else status.removeAttribute('data-i18n');
        status.textContent = key ? t(key) : '';
      };
      if (!tg?.initData || typeof tg.openInvoice !== 'function') {
        setStatus('support.telegram_only');
        return;
      }
      const stars = Number(document.querySelector('#supportStars').value);
      if (!Number.isInteger(stars) || stars < 1 || stars > 2500 || button.disabled) return;
      button.disabled = true;
      setStatus('support.creating');
      try {
        const invoice = await fetchJSON('/api/miniapp/v1/me/support/invoice', { signed: true, method: 'POST', body: { stars } });
        setStatus('');
        tg.openInvoice(invoice.url, (result) => {
          setStatus(result === 'paid' ? 'support.paid' : result === 'pending' ? 'support.pending' : result === 'failed' ? 'support.failed' : '');
          button.disabled = false;
        });
      } catch (_) {
        setStatus('support.unavailable');
        button.disabled = false;
      }
    });
    initFilters();
    initSheet();

    void loadDashboard();
    const screen = params.get('screen');
    if (screen) showScreen(screen);
    else syncBackButton('dashboard');
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
