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
  const { cancelRequest, invalidateSession, RequestError, UnauthenticatedError, ForbiddenError } = window.PredictorNetwork;
  async function fetchJSON(path, options) {
    try {
      return await window.PredictorNetwork.fetchJSON(path, options);
    } catch (error) {
      // A chat-level refusal does not revoke the player's personal account.
      if (options?.signed && dashboard && !revoked) {
        if (error instanceof UnauthenticatedError) showAccessNotice('unauthenticated');
        else if (error instanceof ForbiddenError && error.requiresApproval) showAccessNotice('forbidden');
      }
      throw error;
    }
  }
  // The dashboard supplies the logo source used across the deployment.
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
   * loadLogos fills the crest map for one game. A failure isn't an error
   * state on screen: the team component falls back to initials, which is
   * what it does for an unranked team anyway.
   */
  const bulkLogoGames = new Set();
  let logoRevision = 0;

  async function loadLogos(game) {
    if (!game || bulkLogoGames.has(game)) return;
    const source = logoSource;
    const revision = logoRevision;
    bulkLogoGames.add(game);
    try {
      const body = await fetchJSON(`/api/miniapp/v1/teams?game=${encodeURIComponent(game)}&logos=${source}`);
      if (revision !== logoRevision) return;
      saveTeamLogos(game, body.teams || []);
    } catch (error) {
      if (revision !== logoRevision) return;
      bulkLogoGames.delete(game);
    }
  }

  function saveTeamLogos(game, teams) {
    if (!logos.has(game)) logos.set(game, new Map());
    const byName = logos.get(game);
    const seen = new Set();
    for (const team of teams) {
      if (!team.name || !team.logo) continue;
      const name = team.name.toLowerCase();
      if (seen.has(name)) continue;
      seen.add(name);
      byName.set(name, team.logo);
      const key = game + ':' + name;
      if (team.chip) chips.set(key, team.chip);
      else chips.delete(key);
    }
    refreshTeamMarks(game);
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
    if (game) return '';
    for (const byName of logos.values()) {
      const found = byName.get(key);
      if (found) return found;
    }
    return '';
  }

  const namedLogoRequests = new Set();
  const pendingLogoNames = new Map();
  let logoFlushTimer;
  function refreshTeamMarks(game) {
    for (const mark of document.querySelectorAll('[data-crest-game]')) {
      if (mark.dataset.crestGame === game && logoFor(game, mark.dataset.crestName)) {
        mark.replaceWith(teamMark(game, mark.dataset.crestName));
      }
    }
  }
  function queueTeamLogo(game, name) {
    const key = logoSource + ':' + game + ':' + name.toLowerCase();
    if (namedLogoRequests.has(key)) return;
    namedLogoRequests.add(key);
    if (!pendingLogoNames.has(game)) pendingLogoNames.set(game, []);
    pendingLogoNames.get(game).push({name, key});
    if (!logoFlushTimer) logoFlushTimer = setTimeout(flushTeamLogos, 0);
  }
  async function flushTeamLogos() {
    logoFlushTimer = null;
    const batches = [...pendingLogoNames];
    pendingLogoNames.clear();
    const source = logoSource;
    const revision = logoRevision;
    for (const [game, entries] of batches) {
      for (let i = 0; i < entries.length; i += 100) {
        if (revision !== logoRevision) return;
        const batch = entries.slice(i, i + 100).filter(({name}) => !logoFor(game, name));
        if (!batch.length) continue;
        const query = new URLSearchParams({game, logos: source});
        for (const entry of batch) query.append('name', entry.name);
        try {
          const body = await fetchJSON('/api/miniapp/v1/teams?' + query);
          if (revision !== logoRevision) return;
          saveTeamLogos(game, body.teams || []);
        } catch (_) {
          if (revision !== logoRevision) return;
          for (const entry of batch) namedLogoRequests.delete(entry.key);
        }
      }
    }
  }

  /** initialsOf is the fallback mark: the first letters of a team's words. */
  function initialsOf(name) {
    const words = name.split(/\s+/).map((w) => w.match(/[\p{L}\p{Nd}]/gu)).filter(Boolean);
    if (!words.length) return '—';
    const letters = words.length > 1 ? [words[0][0], words[1][0]] : words[0].slice(0, 2);
    return letters.map((c) => [...c.toUpperCase()].length === 1 ? c.toUpperCase() : c).join('');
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
    wrap.setAttribute('aria-hidden', 'true');
    wrap.dataset.crestGame = game; wrap.dataset.crestName = name;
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
      const chip = chips.get(game + ':' + (name?.toLowerCase?.() || ''));
      if (chip) wrap.classList.add('chip-' + chip);
      wrap.append(img);
      // Set last: a cached image can fire load before the handler exists.
      img.src = url;
      // Cached images may have completed before any of this ran.
      if (img.complete && img.naturalWidth > 0) settle(true);
    }
    wrap.append(initials);
    if (!url && game && name) queueTeamLogo(game, name);
    return wrap;
  }

  function addScoring(parent, entry, expanded = false) {
    const rule = entry.scoring;
    if (!rule?.awards?.length) {
      if (entry.mixed_scoring) parent.append(el('p', 'field-hint', t('ui.scoring_mixed')));
      return;
    }
    const distance = rule.mode === 'distance';
    const title = distance ? t('ui.scoring_max', rule.series, rule.awards[0])
      : t('ui.scoring_scale', rule.series, rule.awards.join(' / '));
    const hint = distance ? 'ui.scoring_distance_hint'
      : rule.awards.length === 4 ? 'ui.scoring_maps_hint'
        : rule.awards.length === 3 ? 'ui.scoring_outcome_hint' : 'ui.scoring_exact_hint';
    const body = el('p', 'field-hint', t(hint));
    if (expanded) {
      parent.append(el('p', 'scoring-scale', title), body);
    } else {
      const details = el('details', 'score-details scoring-scale');
      details.append(el('summary', null, title), body);
      parent.append(details);
    }
  }

  function scoreDetails(entry) {
    const details = el('details', 'score-details');
    details.append(el('summary', null, t('ui.score_details')));
    if (entry.settlement_pending) {
      details.append(el('p', null, t('ui.settlement_pending')));
      return details;
    }
    if (entry.odds && entry.chats === 1) {
      const o = entry.odds;
      const profit = (o.profit_milli > 0 ? '+' : '') + (o.profit_milli / 1000).toFixed(2);
      details.append(el('p', null, t('ui.odds_result', o.pick, (o.price_cents / 100).toFixed(2), profit)));
    }
    details.append(el('p', null, t('ui.score_explanation', entry.predicted || '—', entry.actual || '—', entry.points ?? 0)));
    const awardReason = {EXACT_SCORE:'ui.score_reason_exact',OUTCOME:'ui.score_reason_correct',DISTANCE:'ui.score_reason_distance'}[entry.award_kind];
    const reasonKey = awardReason || {exact:'ui.score_reason_exact',correct:'ui.score_reason_correct',wrong:'ui.score_reason_wrong'}[resultOf(entry)];
    details.append(el('p', 'field-hint', t(reasonKey)));
    addScoring(details, entry, true);
    if (entry.recalculated) details.append(el('p', 'field-hint', t('ui.score_recalculated')));
    if (entry.chats > 1) details.append(el('p', 'field-hint', t('ui.score_multiple', entry.chats)));
    return details;
  }

  function teamPair(entry) {
    const teams = el('div', 'match-teams');
    const game = entry.game.toLowerCase();
    for (const name of [entry.first_team, entry.second_team]) {
      const team = el('div', 'fixture-side');
      team.append(teamMark(game, name || ''), el('strong', null, name || '—'));
      teams.append(team);
    }
    return teams;
  }

  function fixtureContext(entry) {
    const meta = el('div', 'match-meta');
    const label = [gameLabel(entry.game), entry.series, entry.event].filter(Boolean).join(' · ');
    meta.append(el('span', null, label));
    if (entry.chat) meta.append(el('span', 'match-chat', entry.chat));
    return meta;
  }

  function resultLine(entry, saved) {
    const side = el('div', 'match-result ' + (saved ? 'pending' : resultOf(entry)));
    side.append(el('span', null, saved ? t('ui.your_prediction') : RESULT_TEXT[resultOf(entry)]));
    side.append(el('strong', null, saved ? entry.predicted : entry.actual));
    return side;
  }

  function matchRow(entry, history = false) {
    const row = el('article', 'match-row settled-row' + (history ? ' history-card' : ''));
    const main = el('div', 'match-main');
    const where = entry.chats > 1 ? t('ui.and_more', entry.chat, entry.chats - 1) : entry.chat;
    const meta = fixtureContext({ ...entry, chat: where });
    if (!history) {
      const date = new Date(entry.played_at).toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' });
      meta.append(el('span', 'played-date', date));
    }
    const summary = el('div', 'match-actions settled-summary');
    const points = entry.points || 0;
    summary.append(el('span', null, t('ui.pick_value', entry.predicted || '—')),
      el('strong', null, entry.settlement_pending ? t('ui.settlement_pending') : t('ui.earned_points', points > 0 ? '+' + points : points)));
    main.append(teamPair(entry), resultLine(entry, false));
    row.append(meta, main, summary);
    if (history) showConsensus(row, entry);
    row.append(scoreDetails(entry));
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
  let dashboardScope = null;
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
    dashboardScope = scopeQuery();
    // Applied before any crest is fetched: asking for the wrong source and
    // correcting it afterwards would be two requests and a visible flicker.
    if (data.user?.logo_source === 'hltv' || data.user?.logo_source === 'provider') {
      if (logoSource !== data.user.logo_source) {
        logoRevision++;
        logos.clear();
        chips.clear();
        bulkLogoGames.clear();
        namedLogoRequests.clear();
        pendingLogoNames.clear();
      }
      logoSource = data.user.logo_source;
    }
    setText('#logoSourceHint', t('ui.help_logos_source', logoSource === 'hltv' ? 'HLTV' : t('ui.provider')));
    const recent = data.form?.recent || [];
    document.querySelector('#dayForm').hidden = !recent.length;
    const wins = recent.filter(Boolean).length;
    setText('#formScore', t('ui.across_picks', wins, recent.length));
    setText('#profileFormScore', t('ui.across_picks', wins, recent.length));
    setText('#streakValue', t('ui.series_now', data.form?.current_streak ?? 0));
    renderFormStrip(recent);
    renderAnalytics(data);
    renderProfile(data);
  }

  // --- analytics --------------------------------------------------------

  /**
   * renderAnalytics shows the breakdown for the selected discipline or all
   * disciplines together. The rail must filter the figures as well as the crests.
   */
  const insightButtons = [...document.querySelectorAll('[data-insight]')];
  let insightSection = 'form';
  const loadedInsights = new Set();

  function selectPanel(group, section) {
    for (const button of document.querySelectorAll('[data-' + group + ']')) {
      button.setAttribute('aria-pressed', String(button.dataset[group] === section));
    }
    for (const panel of document.querySelectorAll('[data-' + group + '-panel]')) panel.hidden = panel.dataset[group + 'Panel'] !== section;
  }

  function showInsights(section) {
    insightSection = section;
    selectPanel('insight', section);
    if (loadedInsights.has(section)) return;
    if (section !== 'teams' && !loadedInsights.has('history')) {
      loadedInsights.add('history');
      void loadOverviewHistory(true);
    }
    loadedInsights.add(section);
    if (section === 'form') void loadProgress();
    if (section === 'games') void loadSegments();
  }

  function resetInsights() {
    loadedInsights.clear();
    for (const id of ['#heatmapCard', '#mistakesCard', '#opponentsCard', '#fingerprintCard', '#tournamentCard']) {
      document.querySelector(id).hidden = true;
    }
    for (const selector of ['#segmentsStatus', '#rollingWindow', '#rollingCaption', '#rollingChart', '#rollingLegend',
      '#rollingTable', '#streakSummary', '#streakTimeline', '#progressBody']) document.querySelector(selector).replaceChildren();
    const timeline = document.querySelector('#streakTimeline');
    timeline.hidden = true;
    timeline.removeAttribute('aria-label');
  }

  function chartTable(caption, columns, rows) {
    const details = el('details', 'score-details chart-data');
    const table = el('table', 'odds-table');
    table.append(el('caption', 'sr-only', caption));
    const header = table.createTHead().insertRow();
    for (const label of columns) {
      const cell = el('th', null, label);
      cell.scope = 'col';
      header.append(cell);
    }
    const body = table.createTBody();
    for (const values of rows) {
      const row = body.insertRow();
      const label = el('th', null, values[0]);
      label.scope = 'row';
      row.append(label, ...values.slice(1).map((value) => el('td', null, value)));
    }
    details.append(el('summary', null, t('ui.trend_detail')), table);
    return details;
  }

  function renderAnalytics(data) {
    // The rail's own options, which the API deliberately doesn't narrow.
    const all = [...(data.games || [])].filter((g) => g.predictions > 0);
    const games = scope.game ? all.filter((g) => g.game.toLowerCase() === scope.game) : all;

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
    renderCrossGame(all);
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
      row.append(el('span', 'rank-num', String(index + 1).padStart(2, '0')), teamMark(team.game ? team.game.toLowerCase() : currentGame, team.team));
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
    const revision = (loadVersions.get('segments') || 0) + 1; loadVersions.set('segments', revision);
    const status = document.querySelector('#segmentsStatus');
    status.replaceChildren(emptyLine(t('ui.loading')));
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/segments${scopeQuery()}`, { signed: true, requestKey: 'segments' });
      if (revision !== loadVersions.get('segments')) return;
      status.replaceChildren();
      renderHeatmap(body);
      renderMistakes(body);
      renderOpponents(body);
      renderFingerprint(body);
    } catch (error) {
      if (revision !== loadVersions.get('segments')) return;
      if (error instanceof ForbiddenError || error instanceof UnauthenticatedError) return;
      status.replaceChildren(failedLine(describeFailure(error, t('ui.analytics_breakdown')), loadSegments));
      for (const id of ['heatmapCard', 'mistakesCard', 'opponentsCard', 'fingerprintCard']) {
        document.querySelector('#' + id).hidden = true;
      }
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
    const values = document.querySelector('#scatterTable');
    values.replaceChildren();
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
    values.append(chartTable(t('ui.accuracy_and_sample_size'), [t('ui.chart_team'), t('ui.chart_counts'), t('ui.accuracy_2')],
      points.map((point) => [point.team, point.predictions, percentText(point.accuracy)])));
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
  function renderCrossGame(games) {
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

      cell.append(sparkline(game.recent || []));

      const trend = game.trend;
      const delta = trend ? trend.delta_pp : 0;
      cell.append(el('small', delta ? (delta >= 0 ? 'positive-text' : 'negative-text') : 'muted',
        delta ? t('ui.pp', delta >= 0 ? '+' : '−', Math.abs(delta)) : `${game.predictions} ${plural(game.predictions, t('ui.prediction_2'), t('ui.predictions_3'), t('ui.predictions_4'))}`));
      return cell;
    }));
  }

  /** sparkline draws a run of results as a shape, not a number. */
  function sparkline(entries) {
    const strip = el('div', 'spark');
    if (entries.length === 0) {
      strip.append(el('i', 'spark-mark empty'));
      return strip;
    }
    strip.append(...entries.map((won) => el('i', 'spark-mark ' + (won ? 'won' : 'lost'))));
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
      const key = entry.event_id || JSON.stringify([entry.game, entry.event]);
      const row = byEvent.get(key) || { event: entry.event, game: entry.game, playedAt: entry.played_at,
        tier: entry.tier || '', total: 0, correct: 0 };
      row.total += 1;
      if (entry.correct) row.correct += 1;
      byEvent.set(key, row);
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

    const titles = new Map();
    for (const row of rows) titles.set(row.event, (titles.get(row.event) || 0) + 1);
    root.replaceChildren(...rows.map((row) => {
      const line = el('article', 'tournament-row');
      const copy = el('div');
      const title = el('strong', null, row.event);
      copy.append(title);
      const details = [`${row.total} ${plural(row.total, t('ui.prediction_2'), t('ui.predictions_3'), t('ui.predictions_4'))}`];
      if (row.tier) details.push(tierLabel(row.tier));
      if (titles.get(row.event) > 1) {
        details.push(gameLabel(row.game), new Date(row.playedAt).toLocaleDateString(i18n.tag, { month: 'short', year: 'numeric' }));
      }
      copy.append(el('small', null, details.join(' · ')));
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
  /** ROLLING_WINDOWS are the sizes the chart offers. */
  const ROLLING_WINDOWS = [20, 50, 100];
  let rollingWindow = 20;

  /**
   * renderForm builds the rolling accuracy and streaks from settled
   * predictions. Reverse the newest-first feed so the charts read chronologically.
   */
  function renderForm(entries) {
    const ordered = [...entries].reverse();
    renderRolling(ordered);
    renderStreakTimeline(ordered);
    renderTournaments(entries);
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
        renderRolling(ordered);
      });
      return button;
    }));

    // Below the window there is no rolling average yet, only a shorter
    // and shorter prefix — which would draw a wild line out of two
    // predictions and call it form.
    const values = document.querySelector('#rollingTable');
    values.replaceChildren();
    switcher.hidden = ordered.length < MIN_ROLLING_SAMPLE;
    setText('#rollingCaption', switcher.hidden ? '' : t('ui.trend_matches', rollingWindow));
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
    const allTime = dashboardScope === scopeQuery() && dashboard?.summary?.predictions > 0
      && Number.isFinite(dashboard.summary.accuracy);
    const overall = allTime ? dashboard.summary.accuracy
      : Math.round((ordered.filter((e) => e.correct).length / ordered.length) * 100);

    chart.replaceChildren(rollingSvg(series, overall));

    const latest = series[series.length - 1];
    const earliest = series[0];
    const delta = latest - earliest;
    values.append(chartTable(t('ui.trend_caption', size), [t('ui.chart_label'), t('ui.accuracy_2')],
      series.map((value, i) => [t('ui.points_range', i + 1, i + size), percentText(value)])));
    legend.replaceChildren(
      legendItem('accent', t('ui.now', latest)),
      legendItem('muted', t(allTime ? 'ui.all_time' : 'ui.history_sample_accuracy', overall)),
      ...(!delta ? [] : [legendItem(delta > 0 ? 'up' : 'down',
        t('ui.pp_over', delta >= 0 ? '+' : '−', Math.abs(delta), series.length, plural(series.length, t('ui.prediction_2'), t('ui.predictions_3'), t('ui.predictions_4'))))]),
    );
  }

  const MIN_ROLLING_POINTS = 5;
  const MIN_ROLLING_SAMPLE = ROLLING_WINDOWS[0] + MIN_ROLLING_POINTS - 1;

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

    const node = svgNode;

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
    root.hidden = false;
    const tail = ordered.slice(-STREAK_TIMELINE_LENGTH);
    if (tail.length === 0) {
      root.setAttribute('aria-label', t('ui.your_sequence_of_results_will_appear_here'));
      root.replaceChildren(emptyLine(t('ui.your_sequence_of_results_will_appear_here')));
      return;
    }
    root.setAttribute('aria-label', tail.map((entry) => t(entry.correct ? 'ui.correct_2' : 'ui.error')).join(', '));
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

  function svgNode(name, attrs) {
    const node = document.createElementNS('http://www.w3.org/2000/svg', name);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    return node;
  }

  function progressDate(value, year = false) {
    return new Date(value + 'T12:00:00Z').toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short', year: year ? 'numeric' : undefined, timeZone: 'UTC' });
  }

  function renderRankChart(root, days, selected) {
    const ranked = days.filter((day) => day.rank > 0);
    root.replaceChildren();
    if (!ranked.length) {
      if (!(Number(scope.chat) < 0)) root.append(el('div', 'progress-info', t('ui.progress_scope')));
      return;
    }
    const best = Math.min(...ranked.map((day) => day.rank));
    const worst = Math.max(...ranked.map((day) => day.rank));
    const summary = t('ui.progress_label', days.length, best, ranked.at(-1).rank, plural(days.length, t('ui.day'), t('ui.days'), t('ui.days_2')));
    root.append(el('h3', 'progress-heading', t('ui.rank_path')), el('p', 'progress-info', summary));
    const svg = svgNode('svg', { viewBox: '0 0 320 88', role: 'img', 'aria-label': summary });
    const x = (i) => 38 + i * 274 / Math.max(1, days.length - 1);
    const y = (v) => worst === best ? 44 : 12 + (v - best) * 64 / (worst - best);
    for (const rank of new Set([best, worst])) {
      const label = svgNode('text', { x: 0, y: y(rank) + 4, class: 'progress-axis' });
      label.textContent = '#' + rank;
      svg.append(label, svgNode('line', { x1: 38, x2: 312, y1: y(rank), y2: y(rank), class: 'rolling-avg' }));
    }
    // Positions change at the end of a day. Do not invent a position before the first pick.
    let path = '';
    days.forEach((day, i) => {
      if (day.rank) path += (path ? ' H' + x(i) + ' V' : 'M' + x(i) + ' ') + y(day.rank);
    });
    svg.append(svgNode('path', { d: path, class: 'rolling-line' }));
    const latest = days.lastIndexOf(ranked.at(-1));
    svg.append(svgNode('circle', { cx: x(latest), cy: y(days[latest].rank), r: 3, class: 'rolling-head' }));
    if (days[selected].rank) {
      svg.append(svgNode('line', { x1: x(selected), x2: x(selected), y1: 4, y2: 84, class: 'rolling-avg' }));
      svg.append(svgNode('circle', { cx: x(selected), cy: y(days[selected].rank), r: 5, class: 'rolling-head' }));
    }
    root.append(svg);
  }

  async function loadDayPicks(day, root, cursor = '') {
    const key = 'progress-picks';
    const version = (loadVersions.get(key) || 0) + 1;
    loadVersions.set(key, version);
    const notice = emptyLine(t('ui.loading'));
    root.querySelector('.history-page-action')?.remove();
    root.append(notice);
    try {
      const query = scopeQuery({ day, limit: 5, cursor });
      const body = await fetchJSON('/api/miniapp/v1/me/history' + query, { signed: true, requestKey: key });
      if (loadVersions.get(key) !== version || !root.isConnected) return;
      notice.remove();
      if (!body.entries?.length && !cursor) root.append(emptyLine(t('ui.no_data')));
      for (const item of body.entries || []) root.append(historyCard(item));
      if (body.next_cursor) {
        const more = el('button', 'text-action history-page-action', t('ui.load_older_predictions'));
        more.addEventListener('click', () => void loadDayPicks(day, root, body.next_cursor));
        root.append(more);
      }
    } catch (error) {
      if (loadVersions.get(key) !== version || !root.isConnected) return;
      const retry = failedLine(describeFailure(error, t('ui.history')), () => loadDayPicks(day, root, cursor));
      retry.classList.add('history-page-action');
      notice.replaceWith(retry);
    }
  }

  function renderCalendar(root, report) {
    const days = report.days || [];
    const records = report.records;
    root.replaceChildren();
    if (!days.length || !records?.predictions) {
      root.append(emptyLine(t('ui.appears_once_you_have_results_across_several_days')));
      return;
    }
    const active = days.filter((day) => day.predictions).length;
    const chart = el('div', 'progress-chart');
    const dates = el('p', 'progress-info');
    const expand = el('button', 'text-action');
    const grid = el('div', 'calendar');
    const detail = el('div', 'progress-detail');
    grid.setAttribute('role', 'group');
    grid.setAttribute('aria-label', t('ui.calendar'));
    const overview = t('ui.with_predictions_in', active, plural(active, t('ui.day'), t('ui.days'), t('ui.days_2')), days.length);
    root.append(el('p', 'progress-info', overview), chart, dates, el('p', 'progress-info', t('ui.progress_hint')), grid, expand, detail);
    const latest = days.findLastIndex((day) => day.predictions);
    let selected = latest < 0 ? days.length - 1 : latest;
    let expanded = selected < days.length - 14;
    const description = (day) => {
      const when = progressDate(day.date);
      const label = day.predictions ? t('ui.progress_day', when, day.correct, day.predictions, day.exact, day.points) : t('ui.no_predictions', when);
      return day.rank ? label + ' · ' + t('ui.rank_tag', day.rank) : label;
    };
    function choose(index) {
      selected = index;
      loadVersions.set('progress-picks', (loadVersions.get('progress-picks') || 0) + 1);
      cancelRequest('progress-picks');
      const day = days[index];
      renderRankChart(chart, days, index);
      for (const cell of grid.children) cell.setAttribute('aria-pressed', String(cell.dataset.day === day.date));
      const info = el('div', null, description(day));
      info.setAttribute('role', 'status');
      detail.replaceChildren(info);
      if (!day.predictions) return;
      const show = el('button', 'wide-link history-page-action', t('ui.progress_open'));
      const list = el('div');
      list.append(show);
      show.addEventListener('click', () => void loadDayPicks(day.date, list));
      detail.append(list);
    }
    function drawDays() {
      const start = expanded ? 0 : Math.max(0, days.length - 14);
      dates.textContent = t('ui.progress_dates', progressDate(days[start].date), progressDate(days.at(-1).date), report.timezone);
      expand.hidden = days.length <= 14;
      expand.textContent = t(expanded ? 'ui.progress_less' : 'ui.progress_all');
      expand.setAttribute('aria-expanded', String(expanded));
      grid.replaceChildren(...days.slice(start).map((day, offset) => {
        const button = el('button', 'cal-cell lvl-' + calendarLevel(day), day.date.slice(-2));
        button.dataset.day = day.date;
        const rate = day.predictions ? String(Math.round(day.correct * 100 / day.predictions)) : '–';
        const value = el('small', null, rate);
        if (day.predictions) value.append(el('span', 'sr-only', '%'));
        const info = el('span', null, description(day));
        info.id = 'day-' + day.date;
        info.hidden = true;
        button.append(' ', value, info);
        button.setAttribute('aria-describedby', info.id);
        button.addEventListener('click', () => choose(start + offset));
        return button;
      }));
      choose(selected < start ? days.length - 1 : selected);
    }
    expand.addEventListener('click', () => { expanded = !expanded; drawDays(); });
    drawDays();
    root.append(el('h3', 'progress-heading', t('ui.progress_overview')),
      el('p', 'progress-info', t('ui.progress_points', records.best_points, progressDate(records.best_day, true))),
      el('p', 'progress-info', t('ui.progress_streak', records.longest_run, records.exact_run)));
    if (Number(scope.chat) < 0) {
      const card = el('button', 'wide-link', t('ui.record_card'));
      card.addEventListener('click', () => { selectCompetition('records'); showScreen('duels', { deeper: true }); });
      root.append(card);
    }
  }

  async function loadProgress() {
    const root = document.querySelector('#progressBody');
    if (!root) return;
    const key = 'progress';
    const version = (loadVersions.get(key) || 0) + 1;
    loadVersions.set(key, version);
    root.replaceChildren(emptyLine(t('ui.loading')));
    try {
      const report = await fetchJSON('/api/miniapp/v1/me/progress' + scopeQuery(), { signed: true, requestKey: key });
      if (version === loadVersions.get(key)) renderCalendar(root, report);
    } catch (error) {
      if (version === loadVersions.get(key)) root.replaceChildren(failedLine(describeFailure(error, t('ui.calendar')), loadProgress));
    }
  }

  /** calendarLevel maps a day's accuracy to one of four shades; a day with
   * nothing in it is its own, emptiest, shade. */
  function calendarLevel(cell) {
    if (!cell || cell.predictions === 0) return 'none';
    const share = cell.correct / cell.predictions;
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

  let lastPollTap = 0;
  function pollLink(url, label, check) {
    if (!/^https:\/\/t\.me\/c\/[1-9]\d*\/(?:[1-9]\d*\/)?[1-9]\d*$/.test(url)) return null;
    const validUntil = check ? Date.parse(check.deadline) : Infinity;
    if (!(validUntil > Date.now())) return null;
    const epoch = screenEpoch;
    const link = el('a', 'stream-link', label);
    link.href = url;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.addEventListener('click', async (event) => {
      if (check || tg?.openTelegramLink) event.preventDefault();
      const current = () => !revoked && !suspended && epoch === screenEpoch && link.isConnected;
      if (!current() || link.hasAttribute('aria-busy')) {
        event.preventDefault();
        return;
      }
      const tap = ++lastPollTap;
      if (check) {
        if (Date.now() >= validUntil) {
          void check.reload();
          return;
        }
        const name = link.getAttribute('aria-label');
        link.setAttribute('aria-busy', 'true');
        link.textContent = t('ui.poll_check');
        if (name) link.setAttribute('aria-label', link.textContent);
        // A reschedule or an early start can invalidate a visible link before its timer.
        const request = check.read();
        try {
          const fresh = await request;
          if (!current() || tap !== lastPollTap) return;
          if (Date.now() >= validUntil || !check.matches(fresh)) {
            announce('ui.poll_changed');
            void check.reload(request);
            return;
          }
        } catch {
          if (current() && tap === lastPollTap) void check.reload(request);
          return;
        } finally {
          link.removeAttribute('aria-busy');
          link.textContent = label;
          if (name) link.setAttribute('aria-label', name);
        }
      }
      try {
        if (tg?.openTelegramLink) tg.openTelegramLink(url);
        else if (check) window.location.assign(url);
      } catch {
        announce('ui.poll_no_link', true);
      }
    });
    return link;
  }

  function matchPoll(entry, read, reload, candidates, field = 'closes_at') {
    const deadline = entry[field];
    return { deadline, read, reload, matches: (body) => candidates(body).some((row) =>
      row.poll_url === entry.poll_url && Date.parse(row[field]) === Date.parse(deadline) &&
      row.first_team === entry.first_team && row.second_team === entry.second_team &&
      row.predicted === entry.predicted && row.status === entry.status && row.series === entry.series) };
  }

  function votingOpen(entry) {
    return entry.voting_open && !entry.poll_closed && !entry.live && Date.parse(entry.closes_at) > Date.now();
  }

  function addOddsPreview(parent, entry) {
    const rows = entry.price_rows;
    if (!rows?.length && !entry.model_prices && !entry.market_prices) return;
    const details = el('details', 'score-details odds-preview');
    details.append(el('summary', null, t('ui.odds_brief')));
    if (rows?.length) {
      const table = el('table', 'odds-table');
      table.setAttribute('aria-label', t('ui.preview_prices'));
      const columns = [['score', 'ui.preview_score'], ['model', 'ui.preview_model'], ['market', 'ui.preview_provider']]
        .filter(([key]) => rows.every((item) => item[key]));
      const header = table.createTHead().insertRow();
      for (const [, label] of columns) {
        const th = el('th', null, t(label));
        th.scope = 'col';
        header.append(th);
      }
      const body = table.createTBody();
      for (const item of rows) {
        const row = body.insertRow();
        for (const [key] of columns) {
          const cell = el(key === 'score' ? 'th' : 'td', null, item[key]);
          if (key === 'score') cell.scope = 'row';
          row.append(cell);
        }
      }
      details.append(table);
      if (entry.price_source) details.append(el('p', 'field-hint', entry.price_source));
    } else {
      if (entry.model_prices) details.append(el('p', 'field-hint', t('ui.preview_model') + ' · ' + entry.model_prices));
      if (entry.market_prices) details.append(el('p', 'field-hint', t('ui.preview_provider') + ' · ' + entry.market_prices));
    }
    parent.append(details);
  }

  function unansweredRow(entry) {
    const row = el('article', 'match-row unanswered-row');
    const main = el('div', 'match-main');
    main.append(teamPair(entry));
    const actions = el('div', 'match-actions');
    const date = new Date(entry.closes_at);
    const clock = date.toLocaleString(i18n.tag, { day: 'numeric', month: 'short',
      hour: '2-digit', minute: '2-digit', timeZoneName: 'short' });
    const deadline = el('time', null, t('ui.poll_deadline', clock));
    deadline.dateTime = date.toISOString();
    actions.append(deadline);
    const link = pollLink(entry.poll_url, t('ui.vote'),
      matchPoll(entry, activeRequest, loadActive, (body) => body.unanswered || []));
    if (link) {
      link.setAttribute('aria-label', t('ui.poll_match', entry.first_team, entry.second_team, entry.chat));
      actions.append(link);
    } else {
      actions.append(el('span', 'field-hint', t('ui.poll_no_link')));
    }
    row.append(fixtureContext(entry), main, actions);
    const facts = el('div', 'match-facts');
    addScoring(facts, entry);
    addOddsPreview(facts, entry);
    if (facts.childElementCount) row.append(facts);
    return row;
  }

  function renderDayNote(unanswered, entries) {
    const note = document.querySelector('#dayNote');
    note.replaceChildren();
    note.hidden = true;
    if (unanswered) return;
    if (entries.length) {
      if (entries.some(votingOpen)) {
        note.hidden = false;
        note.className = 'day-complete';
        note.append(el('span', null, t('ui.all_answered')));
      }
      return;
    }
    const scoped = scopeIsNarrowed();
    const newcomer = !dashboard.summary?.predictions && !scoped;
    note.className = 'day-empty';
    note.hidden = false;
    note.append(el('h2', null, t('ui.upcoming_empty')));
    note.append(el('p', null, t(scoped ? 'ui.upcoming_clear' : newcomer ? 'ui.upcoming_new' : 'ui.upcoming_browse')));
    const action = el('button', 'text-action', t(scoped ? 'ui.scope_reset' : newcomer ? 'ui.daily_help' : 'ui.next_matches'));
    action.addEventListener('click', () => scoped ? setScope('', null) : showScreen(newcomer ? 'help' : 'schedule', { deeper: true }));
    note.append(action);
  }

  let deadlineTimer;
  function clearUnanswered() {
    clearTimeout(deadlineTimer);
    const note = document.querySelector('#dayNote');
    note.hidden = true;
    note.replaceChildren();
    document.querySelector('#openPolls').hidden = true;
    document.querySelector('#openPollList').replaceChildren();
    setText('#openPollCount', '');
  }

  function renderUnanswered(body) {
    const now = Date.now();
    const polls = (body.unanswered || []).filter((entry) => Date.parse(entry.closes_at) > now)
      .sort((a, b) => Date.parse(a.closes_at) - Date.parse(b.closes_at));
    renderDayNote(polls.length, body.entries || []);
    if (polls.length) {
      const list = document.querySelector('#openPollList');
      list.replaceChildren(unansweredRow(polls[0]));
      if (polls.length > 1) {
        const more = el('details', 'more-polls');
        const rest = el('div', 'match-list');
        rest.append(...polls.slice(1).map(unansweredRow));
        const summary = el('summary', null, t('ui.poll_more', polls.length - 1));
        more.addEventListener('toggle', () => {
          summary.textContent = more.open ? t('ui.poll_fewer') : t('ui.poll_more', polls.length - 1);
        });
        more.append(summary, rest);
        list.append(more);
      }
      setText('#openPollCount', polls.length);
      document.querySelector('#openPolls').hidden = false;
    }
    const next = Math.min(...polls.concat((body.entries || []).filter(votingOpen)).map((row) => Date.parse(row.closes_at)));
    if (Number.isFinite(next)) {
      deadlineTimer = setTimeout(() => {
        if (!revoked && !suspended && activeScreen() === 'dashboard') void loadActive();
      }, Math.min(2147483647, Math.max(50, next - Date.now() + 50)));
    }
  }

  async function loadActive(preview) {
    const revision = (loadVersions.get('active') || 0) + 1; loadVersions.set('active', revision);
    const root = document.querySelector('#activeList');
    if (!root) return;
    clearUnanswered();
    root.closest('section').hidden = false;
    root.replaceChildren(emptyLine(t('ui.loading')));
    setText('#activeCount', '');
    try {
      const body = await (preview || activeRequest());
      if (revision !== loadVersions.get('active')) return;
      renderUnanswered(body);
      renderActive(body.entries || []);
      setText('#activeCount', body.count ? `${body.count}` : '');
    } catch (error) {
      if (revision !== loadVersions.get('active')) return;
      root.replaceChildren(failedLine(describeFailure(error, t('ui.active_predictions')), loadActive));
    }
  }

  function renderActive(entries) {
    const root = document.querySelector('#activeList');
    if (!root) return;
    if (entries.length === 0) {
      root.closest('section').hidden = true;
      root.replaceChildren();
      return;
    }
    const groups = [[], [], []];
    for (const entry of entries) groups[votingOpen(entry) ? 0 : entry.live ? 2 : 1].push(entry);
    groups[0].sort((a, b) => Date.parse(a.closes_at) - Date.parse(b.closes_at));
    const nodes = [];
    groups.forEach((items, i) => { if (items.length) nodes.push(el('h3', 'date-label', t(['ui.voting_open','ui.starting_soon','ui.match_live'][i])), ...items.map(activeRow)); });
    root.replaceChildren(...nodes);
  }

  function aiForecastDetails(forecast) {
    const details = el('details', 'menu-details');
    details.append(el('summary', null, t('ui.ai_forecast', forecast.score)));
    const reason = i18n.locale === 'EN' && forecast.reason_en ? forecast.reason_en : forecast.reason;
    details.append(el('p', null, reason));
    if (forecast.predicted_at) details.append(el('p', 'field-hint', t('ui.ai_forecast_timestamp', new Date(forecast.predicted_at).toLocaleString(i18n.tag))));
    if (forecast.confidence !== undefined && forecast.confidence !== null) {
      details.append(el('p', 'field-hint', t('ui.ai_confidence', forecast.confidence)));
    }
    return details;
  }

  function showConsensus(parent, entry) {
    const group = entry.consensus;
    if (!group || group.total < 2 || entry.voting_open || entry.chats > 1) return;
    const side = { FIRST: entry.first_team, SECOND: entry.second_team, DRAW: t('ui.draw_result') }[group.majority];
    const label = side ? t(group.agreed ? 'ui.with_group' : 'ui.against_group', side, group.votes, group.total) : t('ui.no_majority');
    parent.append(el('p', 'field-hint group-choice', label + ' · ' + t('ui.same_score', group.same_score, group.total)));
  }

  function activeRow(entry) {
    const row = el('article', 'match-row active-row');
    const main = el('div', 'match-main');
    main.append(teamPair(entry), resultLine(entry, true));
    row.append(fixtureContext(entry), main);

    const closed = entry.poll_closed === true && !entry.voting_open;
    const actions = el('div', 'match-actions');
    actions.append(el('span', null, entry.live ? t('ui.live_now') : matchStartText(entry)));
    const poll = votingOpen(entry)
      ? pollLink(entry.poll_url, t('ui.change_pick'),
        matchPoll(entry, activeRequest, loadActive, (body) => (body.entries || []).filter(votingOpen)))
      : closed ? pollLink(entry.poll_url, t('ui.open_poll')) : null;
    if (poll) {
      poll.setAttribute('aria-label', t('ui.open_match_link', poll.textContent, entry.first_team, entry.second_team, entry.chat));
      actions.append(poll);
    }
    if (entry.stream) {
      const watch = el('a', 'stream-link', t('ui.watch'));
      watch.href = entry.stream;
      watch.target = '_blank';
      watch.rel = 'noopener noreferrer';
      actions.append(watch);
    }
    row.append(actions);
    const facts = el('div', 'match-facts');
    addScoring(facts, entry);
    addOddsPreview(facts, entry);
    if (closed) showConsensus(facts, entry);
    if (closed && entry.ai && (!entry.ai_state || entry.ai_state.status === 'SAVED')) facts.append(aiForecastDetails(entry.ai));
    else if (entry.ai_state && entry.ai_state.status !== 'DISABLED') {
      const stateKeys = {RETRY:'ui.ai_retry',PAUSED:'ui.ai_paused',SAVED:'ui.ai_saved',REQUESTED:'ui.ai_requested',FAILED:'ui.ai_failed',STALE:'ui.ai_stale',INTERRUPTED:'ui.ai_interrupted',INSUFFICIENT:'ui.ai_insufficient',WAITING:'ui.ai_waiting',UNAVAILABLE:'ui.ai_unavailable',QUOTA:'ui.ai_quota',PENDING:'ui.ai_pending'};
      facts.append(el('p', 'field-hint', t(stateKeys[entry.ai_state.status] || 'ui.ai_unavailable')));
    }
    if (facts.childElementCount) row.append(facts);
    return row;
  }

  function matchStartText(entry) {
    const starts = startsAtText(entry.starts_at);
    return entry.status === 'POSTPONED' ? t('ui.schedule_tentative', starts) : starts;
  }

  /** startsAtText says when, or says that nobody has published a time. */
  function startsAtText(value) {
    if (!value) return t('ui.time_to_be_confirmed');
    const at = new Date(value);
    if (!Number.isFinite(at.getTime())) return t('ui.time_to_be_confirmed');
    const today = new Date();
    const sameDay = at.toDateString() === today.toDateString();
    const time = at.toLocaleTimeString(i18n.tag, { hour: '2-digit', minute: '2-digit' });
    if (sameDay) return t('ui.today', time);
    return `${at.toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short' })} ${time}`;
  }

  // --- chats -------------------------------------------------------------

  let chatMedalTotal = null;

  async function loadChats() {
    const revision = (loadVersions.get('chats') || 0) + 1; loadVersions.set('chats', revision);
    const root = document.querySelector('#chatStandings');
    const medals = document.querySelector('#medalList');
    if (!root || !medals) return;
    root.replaceChildren(emptyLine(t('ui.loading')));
    medals.closest('section').hidden = false;
    medals.replaceChildren(emptyLine(t('ui.loading')));
    if (dashboard) renderAchievements(dashboard);
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/chats${scopeQuery()}`, { signed: true, requestKey: 'chats' });
      if (revision !== loadVersions.get('chats')) return;
      if (!Array.isArray(body.chats) || !Array.isArray(body.medals)) throw new Error('invalid chat statistics');
      chatMedalTotal = body.medals.length;
      renderChats(body.chats);
      renderMedals(body.medals);
      if (dashboard) renderAchievements(dashboard);
    } catch (error) {
      if (revision !== loadVersions.get('chats')) return;
      if (revoked || suspended) return;
      medals.closest('section').hidden = true;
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
      root.replaceChildren(emptyLine(scopeIsNarrowed()
        ? t('ui.no_settled_predictions_match_this_filter_yet')
        : t('ui.your_chats_appear_here_once_they_have_settled_predictions')));
      return;
    }
    root.replaceChildren(...chats.map((chat) => {
      const row = el('article', 'chat-row');
      const copy = el('div', 'chat-copy');
      copy.append(el('strong', null, chat.chat),
        el('small', null, t('ui.predictions_points', chat.predictions, percentText(chat.accuracy), chat.points)));
      appendOddsReturn(copy, chat.odds);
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

  function showYearBallot(body, data) {
    const stageKeys = {
      qualifying: 'ui.year_stage_qualifying', prepared: 'ui.year_stage_prepared',
      voting: 'ui.year_stage_voting', runoff: 'ui.year_stage_runoff', winner: 'ui.year_stage_winner',
      no_winner: 'ui.year_stage_no_winner', insufficient: 'ui.year_stage_insufficient',
      closing: 'ui.year_stage_closing', disabled: 'ui.year_stage_disabled',
    };
    const until = Date.parse(data.deadline);
    const scheduled = ['voting', 'runoff'].includes(data.stage);
    const voting = scheduled && until > Date.now();
    const stage = scheduled && !voting ? 'closing' : data.stage;
    const results = ['winner', 'no_winner'].includes(stage);
    const labelled = ['prepared', 'voting', 'runoff', 'closing', 'winner', 'no_winner'].includes(stage);
    body.replaceChildren(el('h3', null, t(stageKeys[stage] || stageKeys.qualifying)));
    if (voting) {
      body.append(el('p', 'field-hint', t('ui.year_deadline', new Date(until).toLocaleString(i18n.tag))));
      annualTimer = setTimeout(() => {
        if (!revoked && !suspended && body.isConnected && activeScreen() === 'achievements') void renderYearElection();
      }, Math.min(2147483647, Math.max(50, until - Date.now() + 50)));
    }
    if (stage === 'qualifying') {
      body.append(el('p', null, i18n.yearEligibility(data)));
    }
    for (const [i, candidate] of (data.candidates || []).entries()) {
      const winner = stage === 'winner' && data.winner_id != null && candidate.user_id === data.winner_id;
      const label = labelled ? String.fromCharCode(65 + i) : i + 1;
      const count = data.counts?.[i];
      const votes = results && Number.isInteger(count) && count >= 0 ? ' · ' + t('ui.year_votes', count) : '';
      const row = el('p', winner ? 'year-winner' : 'year-candidate');
      row.append(el('b', null, (winner ? '🏆 ' : '') + label + ' · ' + candidate.name),
        el('span', null, Math.round(candidate.score) + '/100' + votes));
      body.append(row);
    }
    const link = voting
      ? pollLink(data.poll_url, t('ui.vote'), {
        deadline: data.deadline, read: yearElectionRequest, reload: renderYearElection,
        matches: (fresh) => fresh.poll_url === data.poll_url && fresh.stage === data.stage &&
          fresh.year === data.year && Date.parse(fresh.deadline) === until,
      })
      : results || stage === 'closing' ? pollLink(data.poll_url, t(results ? 'ui.view_results' : 'ui.open_poll')) : null;
    if (link) {
      link.className = 'wide-link';
      body.append(link);
    }
    const rules = el('details', 'score-details');
    rules.append(el('summary', null, t('ui.award_rules')), el('p', null, t('ui.year_rules')));
    body.append(rules);
  }

  function yearElectionRequest() {
    const query = new URLSearchParams({chat: annualChat});
    if (annualYear) query.set('year', annualYear);
    return fetchJSON('/api/miniapp/v1/me/year-election?' + query, {signed: true, requestKey: 'year-election'});
  }

  async function renderYearElection(preview) {
    clearTimeout(annualTimer);
    const revision = ++annualRevision;
    const root = document.querySelector('#yearElection');
    if (!root) return;
    const groups = annualChats.filter((chat) => scope.chat === null || scope.chat === chat.id);
    if (!groups.length) { root.replaceChildren(emptyLine(t('ui.year_no_chats'))); return; }
    if (!groups.some((chat) => String(chat.id) === String(annualChat))) {
      annualChat = groups[0].id;
      annualYear = null;
    }
    const controls = el('div', 'year-controls');
    const group = el('select');
    group.setAttribute('aria-label', t('ui.chat'));
    for (const chat of groups) {
      const option = el('option', null, chat.title);
      option.value = chat.id;
      option.selected = String(chat.id) === String(annualChat);
      group.append(option);
    }
    const year = el('select');
    year.setAttribute('aria-label', t('ui.year_label'));
    const current = new Date().getFullYear();
    for (const value of [current, current - 1]) {
      const option = el('option', null, String(value));
      option.value = value;
      option.selected = value === annualYear;
      year.append(option);
    }
    group.addEventListener('change', () => { annualChat = group.value; annualYear = null; void renderYearElection(); });
    year.addEventListener('change', () => { annualYear = Number(year.value); void renderYearElection(); });
    if (groups.length > 1) controls.append(group);
    else controls.append(el('strong', 'year-chat', groups[0].title));
    controls.append(year);
    const body = el('div');
    body.append(emptyLine(t('ui.loading_menu')));
    root.replaceChildren(controls, body);
    try {
      const data = await (preview || yearElectionRequest());
      if (revision !== annualRevision) return;
      if (data.year) year.value = String(data.year);
      showYearBallot(body, data);
    } catch (error) {
      if (revision === annualRevision) body.replaceChildren(failedLine(describeFailure(error, t('ui.player_of_year')), renderYearElection));
    }
  }

  let annualChats = [];
  let annualYear = null;
  let annualChat = null;
  let annualTimer;
  let annualRevision = 0;
  let yearAwards = null;
  let yearAwardsBusy = false;
  let yearAwardsError = false;
  async function loadYearAwards() {
    if (yearAwardsBusy) return;
    yearAwardsBusy = true;
    const revision = (loadVersions.get('year-awards') || 0) + 1;
    loadVersions.set('year-awards', revision);
    try {
      const filter = scope.chat === null ? '' : '?chat=' + encodeURIComponent(scope.chat);
      const response = await fetchJSON('/api/miniapp/v1/me/year-awards' + filter, {signed: true, requestKey: 'year-awards'});
      if (revision !== loadVersions.get('year-awards')) return;
      if (!Array.isArray(response)) throw new Error('invalid awards response');
      yearAwards = response.filter((award) => scope.chat === null || award.chat_id === scope.chat);
      yearAwardsError = false;
    } catch (_) {
      if (revision === loadVersions.get('year-awards')) yearAwardsError = true;
    } finally {
      if (revision === loadVersions.get('year-awards')) {
        yearAwardsBusy = false;
        if (dashboard) renderAchievements(dashboard);
      }
    }
  }

  function achievementsFor(data) {
    const inputs = achievementInputs(data);
    return (yearAwards || []).map((award) => ({
      title: t('ui.year_award', award.year), rule: award.chat_title + ' · ' + t('ui.year_votes', award.votes || 0), goal: 1, value: 1, url: award.poll_url,
    })).concat(ACHIEVEMENTS.flatMap((item) => {
      const value = item.of(inputs);
      if (value === null) return [];
      return [{ title: item.title, rule: item.rule, goal: item.goal, value: Math.max(0, value || 0) }];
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
    root.replaceChildren(...recentEntries.slice(0, RECENT_ON_DASHBOARD).map((entry) => matchRow(entry)));
  }

  /** renderAchievements shows the catalogue in full, earned or not, with
   * the progress towards each entry's own rule. */
  function renderAchievements(data) {
    const list = document.querySelector('#achievementList');
    const summary = document.querySelector('#achievementSummary');
    if (!list || !summary || dashboardScope !== scopeQuery()) return;

    const items = achievementsFor(data);
    const earned = items.filter((item) => item.value >= item.goal).length;
    // The total needs both the medal count and the annual awards.
    if (chatMedalTotal === null || yearAwards === null) summary.replaceChildren();
    else summary.replaceChildren(
      summaryTile(String(earned), t('ui.earned')),
      summaryTile(String(items.length - earned), t('ui.in_progress')),
      summaryTile(percentText(Math.round((earned / items.length) * 100)), t('ui.in_the_catalogue')),
    );

    const cards = items.map((item) => {
      const done = item.value >= item.goal;
      const card = el('article', 'achievement-card' + (done ? ' earned' : ''));
      const badge = el('div', 'achievement-medal', done ? '✓' : String(Math.min(item.value, item.goal)));
      badge.setAttribute('aria-hidden', 'true');
      card.append(badge);

      const body = el('div');
      const head = el('div', 'achievement-head');
      head.append(el('strong', null, item.title),
        el('span', null, done ? t('ui.earned') : t('ui.of', Math.min(item.value, item.goal), item.goal)));
      const bar = el('div', 'progress');
      const fill = el('i');
      fill.style.width = `${Math.min(100, Math.round((item.value / item.goal) * 100))}%`;
      bar.append(fill);
      body.append(head, el('p', null, item.rule), bar);
      const link = item.url && pollLink(item.url, t('ui.view_results'));
      if (link) body.append(link);
      card.append(body);
      return {card, done, item};
    });
    const earnedCards = cards.filter((c) => c.done);
    const goals = cards.filter((c) => !c.done).sort((a,b) => b.item.value/b.item.goal - a.item.value/a.item.goal);
    const group = (title, items) => items.length ? [el('h3', 'date-label', t(title)), ...items.map((item) => item.card)] : [];
    list.replaceChildren(...group('ui.next_goals', goals), ...group('ui.awards_earned', earnedCards));
    if (yearAwardsError) list.prepend(failedLine(t('ui.year_awards_failed'), loadYearAwards));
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
    const initial = [...(user.display_name || '?')][0].toLocaleUpperCase(i18n.tag);
    setText('#profileAvatar', initial);
    document.querySelector('#profilePill').dataset.initial = initial;
    setText('#profileSubtitle', summary.predictions
      ? t('ui.predictions_across_tournaments', summary.predictions, summary.tournaments)
      : t('ui.your_profile_appears_after_your_first_predictions'));

    const form = data.form || {};
    const best = form.best_streak ?? 0;
    const kpis = document.querySelector('#profileKpis');
    if (kpis) {
      kpis.hidden = !summary.predictions;
      kpis.closest('section').hidden = kpis.hidden;
      kpis.replaceChildren(
        kpiTile(t('ui.predictions_5'), String(summary.predictions || 0), t('ui.all_time_2')),
        kpiTile(t('ui.accuracy'), summary.predictions ? percentText(summary.accuracy) : '—', t('ui.all_time_2')),
        kpiTile(t('ui.points'), String(summary.points || 0), t('ui.all_time_2')),
        kpiTile(t('ui.best_streak'), String(best),
          plural(best, t('ui.streak_outcomes_one'), t('ui.streak_outcomes_few'), t('ui.streak_outcomes_many'))),
      );
    }

    const formBlock = document.querySelector('#profileFormBlock');
    if (formBlock) formBlock.hidden = !(form.recent || []).length;
    renderFormStrip(form.recent || [], '#profileFormStrip');
    const efficiency = document.querySelector('#profileEfficiency');
    if (efficiency) {
      efficiency.textContent = efficiencyText(form.efficiency);
      efficiency.hidden = !efficiency.textContent;
    }
    const trend = data.trend;
    const trendEl = document.querySelector('#profileTrend');
    if (trendEl) {
      trendEl.hidden = !trend?.delta_pp;
      trendEl.textContent = trend?.delta_pp
        ? t('ui.pp_over_30_days', trend.delta_pp > 0 ? '↗ +' : '↘ −', Math.abs(trend.delta_pp))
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
      return error.requiresApproval ? t('ui.access_required') : t('ui.permission_changed');
    }
    if (error instanceof UnauthenticatedError) {
      return t('ui.open_the_app_from_the_bot_outside_telegram_it_can_t_verify_who_you_are');
    }
    if (error instanceof RequestError && error.status === 400) return t('ui.validation_failed');
    if (error instanceof RequestError && error.status === 429) return t('ui.rate_limited');
    return t('ui.couldn_t_load_check_your_connection_and_try_again', subject);
  }

  // --- history ----------------------------------------------------------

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
  const loadVersions = new Map();

  let resultsPeriod = 'all';

  function comparisonPicker(label, options, change) {
    const field = el('label', 'compare-picker', label);
    const select = el('select');
    options.forEach((name, i) => {
      const option = el('option', null, name);
      option.value = String(i);
      select.append(option);
    });
    select.addEventListener('change', () => { haptic(); change(select.selectedIndex); });
    field.append(select);
    return field;
  }

  function comparisonBar(share) {
    const bar = el('span', 'segment-meter');
    bar.setAttribute('aria-hidden', 'true');
    const fill = el('i');
    fill.style.width = percentText(share * 100);
    bar.append(fill);
    return bar;
  }

  function comparisonSample(count, total, key = 'ui.compare_coverage') {
    const sample = el('div', 'compare-sample');
    sample.append(el('span', null, t(key, count, total)), comparisonBar(count / total));
    if (count > 0 && count < MIN_SEGMENT_SAMPLE) sample.append(el('small', null, t('ui.compare_small')));
    return sample;
  }

  function comparisonTable(count, entries) {
    const table = el('table', 'compare-table');
    const header = table.createTHead().insertRow();
    for (const key of ['ui.compare_picker', 'ui.compare_outcome', 'ui.compare_score']) {
      const th = el('th', null, t(key));
      th.scope = 'col';
      header.append(th);
    }
    const body = table.createTBody();
    for (const [label, hits] of entries) {
      const row = body.insertRow();
      const th = el('th', null, label);
      th.scope = 'row';
      th.dir = 'auto';
      row.append(th);
      for (const value of [hits.correct, hits.exact]) {
        const cell = row.insertCell();
        if (value === undefined) { cell.textContent = '—'; continue; }
        cell.append(percentText(Math.round(100 * value / count)), el('small', null, t('ui.compare_matched', value, count)));
      }
    }
    return table;
  }

  function comparisonBlock(key) {
    const card = el('section', 'glass-card compare-block');
    card.append(el('h2', null, t(key)));
    return card;
  }

  function comparePairs(group) {
    const card = comparisonBlock('ui.compare_head_to_head');
    const pairs = [];
    for (const [label, peer] of [[t('ui.compare_ai'), group.ai], [t('ui.compare_model'), group.model]]) {
      if (peer?.count) pairs.push({ label, ...peer });
    }
    const majority = group.majority;
    if (majority?.count) pairs.push({ label: t('ui.compare_majority'), count: majority.count,
      mine: { correct: majority.mine_correct }, other: { correct: majority.majority_correct } });
    (group.peers || []).forEach((peer, i) => pairs.push({
      label: peer.name ? t('ui.compare_player', peer.name) : t('ui.compare_peer', i + 1), ...peer,
    }));
    if (!pairs.length) {
      card.append(el('p', 'progress-info', t('ui.compare_no_peers')));
      return card;
    }
    const detail = el('div', 'compare-block');
    detail.setAttribute('aria-live', 'polite');
    const show = (i) => {
      const pair = pairs[i];
      detail.replaceChildren(comparisonSample(pair.count, group.eligible), comparisonTable(pair.count, [
        [t('ui.compare_mine'), pair.mine], [pair.label, pair.other],
      ]));
    };
    if (pairs.length > 1) card.append(comparisonPicker(t('ui.compare_who'), pairs.map((p) => p.label), show));
    card.append(detail);
    show(0);
    return card;
  }

  function compareQuality(group) {
    const card = comparisonBlock('ui.compare_quality');
    const q = group.quality;
    if (!q?.count) {
      card.append(el('p', 'progress-info', t('ui.compare_quality_none')));
      return card;
    }
    const metrics = el('div', 'compare-loss');
    const number = new Intl.NumberFormat(i18n.locale.toLowerCase(), { minimumFractionDigits: 3, maximumFractionDigits: 3 });
    for (const [name, value] of [['Brier', q.outcome_brier], ['Log Loss', q.score_log_loss]]) {
      const stat = el('div', null, name);
      stat.append(el('strong', null, number.format(value)));
      metrics.append(stat);
    }
    card.append(comparisonSample(q.count, group.eligible, 'ui.compare_distributions'), metrics, el('p', 'progress-info', t('ui.compare_errors')));
    if (q.bins?.length) card.append(el('strong', null, t('ui.compare_calibration')));
    for (const bin of q.bins || []) {
      const bucket = el('div', 'compare-bin');
      bucket.append(el('b', null, t('ui.compare_bucket', bin.from, bin.from + 20, bin.count)));
      for (const [label, probability] of [['ui.compare_expected', bin.mean], ['ui.compare_observed', bin.hits / bin.count]]) {
        const line = el('div', null, t(label));
        line.append(el('span', null, percentText(Math.round(100 * probability))), comparisonBar(probability));
        bucket.append(line);
      }
      card.append(bucket);
    }
    return card;
  }

  function renderComparison(root, report) {
    if (!report.total?.eligible) {
      root.replaceChildren(emptyLine(t('ui.compare_empty')));
      return;
    }
    const segments = report.groups || [];
    const panel = el('div', 'compare-block');
    const show = (group) => {
      const common = comparisonBlock('ui.compare_base');
      const s = group.shared;
      common.append(comparisonSample(s.count, group.eligible));
      if (s.count) {
        common.append(comparisonTable(s.count, [
          [t('ui.compare_mine'), s.mine], [t('ui.compare_majority'), { correct: s.majority_correct }],
          [t('ui.compare_ai'), s.ai], [t('ui.compare_model'), s.model],
        ]));
      } else common.append(el('p', 'progress-info', t('ui.compare_no_shared')));
      const rules = el('details', 'compare-method');
      rules.append(el('summary', null, t('ui.compare_about')), el('p', 'progress-info', t('ui.compare_rules')),
        el('p', 'progress-info', t('ui.compare_method')));
      common.append(rules);
      panel.replaceChildren(common, comparePairs(group), compareQuality(group));
    };
    root.replaceChildren();
    const labels = segments.map((g) => {
      const name = gameLabel(g.game) + ' · ' + g.format;
      return g.format_kind === 'FIXED_MAPS' && segments.some((other) =>
        other.game === g.game && other.format === g.format && other.format_kind !== g.format_kind)
        ? t('ui.compare_fixed', name) : name;
    });
    if (labels.length > 1) {
      root.append(comparisonPicker(t('ui.compare_format'), [t('ui.compare_all'), ...labels],
        (i) => show(i ? segments[i - 1] : report.total)));
    } else if (labels.length) root.append(el('div', 'eyebrow', labels[0]));
    root.append(panel);
    show(report.total);
  }

  async function loadComparison() {
    const root = document.querySelector('#comparisonBody');
    const key = 'comparison';
    const version = (loadVersions.get(key) || 0) + 1;
    loadVersions.set(key, version);
    if (!(scope.chat < 0)) {
      const groups = (dashboard?.chats || []).filter((c) => c.id < 0);
      root.replaceChildren(el('p', 'progress-info', t(groups.length ? 'ui.compare_scope' : 'ui.compare_none')));
      for (const group of groups) {
        const choose = el('button', 'wide-link', group.title);
        choose.addEventListener('click', () => setChat(group.id));
        root.append(choose);
      }
      return;
    }
    let label = t('ui.all_time_3');
    if (resultsPeriod.startsWith('year:')) label = resultsPeriod.slice(5);
    if (resultsPeriod.startsWith('month:')) {
      const first = new Date(resultsPeriod.slice(6) + '-01T00:00:00Z');
      label = first.toLocaleDateString(i18n.locale.toLowerCase(), { month: 'long', year: 'numeric', timeZone: 'UTC' });
    }
    const period = el('div', 'compare-period', t('ui.compare_period', label));
    if (resultsPeriod !== 'all') {
      const reset = el('button', 'text-action', t('ui.all_time_3'));
      reset.addEventListener('click', () => { resultsPeriod = 'all'; void loadComparison(); });
      period.append(reset);
    }
    const body = el('div', 'compare-block');
    body.append(emptyLine(t('ui.loading')));
    root.replaceChildren(period, body);
    try {
      const path = '/api/miniapp/v1/me/comparison' + scopeQuery({ period: resultsPeriod });
      const report = await fetchJSON(path, { signed: true, requestKey: key });
      if (version === loadVersions.get(key)) renderComparison(body, report);
    } catch (error) {
      if (version === loadVersions.get(key)) body.replaceChildren(failedLine(describeFailure(error, t('ui.compare')), loadComparison));
    }
  }

  function clearResults() {
    document.querySelector('#resultsSummary').hidden = true;
    document.querySelector('#resultsBreakdown').hidden = true;
    document.querySelector('#resultsChats').replaceChildren();
    setText('#resultsAI', '');
    document.querySelector('#resultsStatus').replaceChildren(emptyLine(t('ui.results_pending')));
  }

  async function loadResults() {
    const revision = (loadVersions.get('results') || 0) + 1; loadVersions.set('results', revision);
    clearResults();
    try {
      const data = await fetchJSON(`/api/miniapp/v1/me/results${scopeQuery({ period: resultsPeriod })}`, { signed: true, requestKey: 'results' });
      if (revision !== loadVersions.get('results')) return;
      if (resultsPeriod !== 'all' && Array.isArray(data.available_months) && Array.isArray(data.available_years) &&
          !data.available_months.concat(data.available_years).some((option) => option.key === resultsPeriod)) {
        resultsPeriod = 'all';
        return loadResults();
      }
      renderResults(data);
    } catch (error) {
      if (revision !== loadVersions.get('results')) return;
      document.querySelector('#resultsStatus').replaceChildren(failedLine(describeFailure(error, t('ui.results')), loadResults));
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
      const options = resultsPeriodOptions(data);
      switcher.hidden = options.length < 2;
      switcher.replaceChildren(...options.map((option) => {
        const active = option.key === resultsPeriod;
        const button = el('button', 'window-chip' + (active ? ' active' : ''), option.label);
        button.setAttribute('aria-pressed', String(active));
        button.addEventListener('click', () => {
          if (resultsPeriod === option.key) return;
          resultsPeriod = option.key;
          for (const chip of switcher.children) {
            chip.classList.toggle('active', chip === button);
            chip.setAttribute('aria-pressed', String(chip === button));
          }
          haptic();
          void loadResults();
        });
        return button;
      }));
    }

    const summary = data.summary || {};
    const hasData = (summary.predictions || 0) > 0;
    const card = document.querySelector('#resultsSummary');
    const status = document.querySelector('#resultsStatus');
    status.replaceChildren();
    card.hidden = !hasData;
    if (!hasData) {
      const note = emptyLine(t('ui.no_settled_predictions_in_this_period'));
      status.append(note);
    }
    const accuracy = Number.isFinite(summary.accuracy) ? summary.accuracy : null;
    setText('#resultsAccuracy', accuracy === null ? '—' : percentText(accuracy));
    const meter = card.querySelector('.result-meter');
    meter.hidden = accuracy === null;
    meter.firstElementChild.style.width = percentText(Math.min(100, Math.max(0, accuracy || 0)));
    setText('#resultsSub', summary.correct == null ? '' : t('ui.across_picks', summary.correct, summary.predictions));
    setText('#resultsPoints', summary.points ?? '—');
    setText('#resultsPredictions', summary.predictions ?? '—');
    setText('#resultsAccuracySample', summary.exact == null ? '' : t('ui.exact_scores', summary.exact));
    setText('#resultsTournaments', summary.tournaments ?? '—');
    const aiRoot = document.querySelector('#resultsAI');
    if (aiRoot) {
      aiRoot.hidden = !summary.ai;
      aiRoot.textContent = aiComparisonText(summary.ai);
      aiRoot.title = t('ui.ai_hint');
    }

    const deltaEl = document.querySelector('#resultsDelta');
    if (deltaEl) {
      deltaEl.parentElement.hidden = !Number.isFinite(data.delta_pp) || data.delta_pp === 0;
      if (Number.isFinite(data.delta_pp)) {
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
      document.querySelector('#resultsBreakdown').hidden = !chats.length && !summary.ai && !data.ai_quality?.groups?.length;
      chatsRoot.replaceChildren(...chats.map(resultsChatRow));
      if (data.ai_quality?.groups?.length) chatsRoot.append(aiQualityDetails(data.ai_quality));
    }
  }

  function aiQualityDetails(quality) {
    const details = el('details', 'menu-details');
    details.append(el('summary', null, t('ui.ai_quality')));
    const sample = quality.groups.reduce((total, group) => total + group.predictions, 0);
    details.append(el('p', 'field-hint', t('ui.ai_quality_sample', sample)));
    if (sample < 20) details.append(el('p', 'field-hint', t('ui.ai_quality_small')));
    for (const group of quality.groups) {
      const accuracy = Math.round(group.correct * 100 / group.predictions);
      const exact = Math.round(group.exact * 100 / group.predictions);
      details.append(el('p', null, `${gameLabel(group.game)} · ${group.format} · n=${group.predictions}`),
        el('p', 'field-hint', t('ui.ai_quality_rates', accuracy, exact, group.points)));
      if (group.scored_polls > group.predictions) {
        details.append(el('p', 'field-hint', t('ui.ai_multiple_polls', group.scored_polls)));
      }
    }
    const horizonLabels = {under_15m: 'ui.ai_horizon_under_15m', '15m_1h': 'ui.ai_horizon_15m_1h', '1h_plus': 'ui.ai_horizon_1h_plus'};
    for (const horizon of quality.horizons || []) {
      const label = horizonLabels[horizon.window];
      if (!horizon.count || !label) continue;
      details.append(el('p', 'field-hint', t('ui.ai_horizon_result', t(label), horizon.count, Math.round(horizon.exact * 100 / horizon.count))));
    }
    for (const bin of quality.confidence || []) {
      details.append(el('p', 'field-hint', t('ui.ai_quality_bin', bin.from, bin.to, bin.count, Math.round(bin.exact * 100 / bin.count))));
    }
    return details;
  }

  function aiComparisonText(comparison) {
    if (!comparison) return '';
    const difference = comparison.common ? `${comparison.delta >= 0 ? '+' : ''}${comparison.delta}` : '—';
    return t('ui.ai_comparison', difference, comparison.common);
  }

  /** resultsChatRow draws one chat's own record for the selected period —
   * the same bar-and-percentage row the discipline breakdown uses, so a
   * magnitude reads the same way everywhere in the app. */
  function appendOddsReturn(copy, odds) {
    if (!odds || !(odds.stakes > 0) || !Number.isFinite(odds.balance) || !Number.isFinite(odds.roi)) return;
    const value = (n, digits) => n.toLocaleString(i18n.tag, {
      signDisplay: 'exceptZero', minimumFractionDigits: digits, maximumFractionDigits: digits,
    });
    copy.append(el('small', 'odds-return', t('ui.odds_return', value(odds.balance, 2), value(odds.roi, 1), odds.stakes)));
  }

  function resultsChatRow(chat) {
    const row = el('div', 'segment-row' + (chat.accuracy < 50 ? ' is-warning' : ''));
    const copy = el('div', 'segment-copy');
    copy.append(el('strong', null, chat.title), el('small', null, t('ui.predictions_points_2', chat.predictions, chat.points)));
    appendOddsReturn(copy, chat.odds);
    if (chat.ai) {
      const comparison = el('small', null, aiComparisonText(chat.ai));
      comparison.title = t('ui.ai_hint');
      copy.append(comparison);
    }
    const meter = el('div', 'segment-meter');
    const fill = el('i');
    fill.style.width = `${Math.max(0, Math.min(100, chat.accuracy))}%`;
    meter.append(fill);
    row.append(copy, meter, el('b', null, percentText(chat.accuracy)));
    return row;
  }

  async function loadOverviewHistory(showForm = false, preview) {
    const key = showForm ? 'form-history' : 'recent-history';
    const revision = (loadVersions.get(key) || 0) + 1;
    loadVersions.set(key, revision);
    const maxWindow = Math.max(...ROLLING_WINDOWS);
    const query = scopeQuery({ limit: showForm ? maxWindow : RECENT_ON_DASHBOARD });
    const target = document.querySelector(showForm ? '#rollingChart' : '#recentMatches');
    target.replaceChildren(emptyLine(t('ui.loading')));
    try {
      const body = await (preview || historyRequest(query, key));
      if (revision !== loadVersions.get(key)) return;
      if (showForm) {
        const entries = body.entries || [];
        const missing = maxWindow + MIN_ROLLING_POINTS - 1 - entries.length;
        if (body.next_cursor && missing > 0) {
          const olderQuery = scopeQuery({ limit: missing, cursor: body.next_cursor });
          try {
            const older = await fetchJSON('/api/miniapp/v1/me/history' + olderQuery, { signed: true, requestKey: key });
            if (revision !== loadVersions.get(key)) return;
            entries.push(...(older.entries || []));
          } catch (_) {
            if (revision !== loadVersions.get(key)) return;
          }
        }
        renderForm(entries);
      } else {
        recentEntries = body.entries || [];
        renderRecent();
      }
    } catch (error) {
      if (revision !== loadVersions.get(key) || error instanceof ForbiddenError || error instanceof UnauthenticatedError) return;
      const root = document.querySelector(showForm ? '#rollingChart' : '#recentMatches');
      root?.replaceChildren(failedLine(describeFailure(error, t('ui.history_2')), () => loadOverviewHistory(showForm)));
    }
  }

  async function loadHistory(cursor = '') {
    const revision = (loadVersions.get('history') || 0) + 1; loadVersions.set('history', revision);
    const feed = document.querySelector('#historyFeed');
    if (!feed) return;
    if (!cursor) {
      feed.replaceChildren();
      delete feed.dataset.lastDay;
    } else {
      feed.querySelector('.history-page-action')?.remove();
    }
    const loading = emptyLine(t('ui.loading'));
    feed.append(loading);
    try {
      const body = await fetchJSON(`/api/miniapp/v1/me/history${scopeQuery({ result: historyResult, cursor })}`, { signed: true, requestKey: 'history' });
      if (revision !== loadVersions.get('history')) return;
      loading.remove();
      renderHistory(body.entries || [], cursor !== '');
      if (body.next_cursor) {
        const more = el('button', 'text-action history-page-action', t('ui.load_older_predictions'));
        more.addEventListener('click', () => void loadHistory(body.next_cursor));
        feed.append(more);
      }
    } catch (error) {
      if (revision !== loadVersions.get('history')) return;
      const retry = failedLine(describeFailure(error, t('ui.history')), () => loadHistory(cursor));
      retry.classList.add('history-page-action');
      loading.replaceWith(retry);
    }
  }

  function renderHistory(entries, append = false) {
    const feed = document.querySelector('#historyFeed');
    if (!feed) return;
    if (!append && entries.length === 0) {
      feed.replaceChildren(emptyLine(t(historyResult ? 'ui.filter_empty' : scopeIsNarrowed()
        ? 'ui.none_for_scope' : 'ui.your_predictions_appear_here_after_the_first_finished_matches')));
      if (historyResult) {
        const clear = el('button', 'text-action', t('ui.simple_reset'));
        clear.addEventListener('click', () => { historyResult = ''; updateHistoryFilter(); void loadHistory(); });
        feed.append(clear);
      }
      return;
    }
    const nodes = [];
    let lastDay = feed.dataset.lastDay || '';
    for (const entry of entries) {
      const played = new Date(entry.played_at);
      const year = played.getFullYear() === new Date().getFullYear() ? undefined : 'numeric';
      const day = played.toLocaleDateString(i18n.tag, { day: '2-digit', month: 'short', year });
      if (day !== lastDay) {
        nodes.push(el('h2', 'date-label', day));
        lastDay = day;
      }
      nodes.push(historyCard(entry));
    }
    feed.dataset.lastDay = lastDay;
    if (append) feed.append(...nodes);
    else feed.replaceChildren(...nodes);
  }

  function historyCard(entry) {
    return matchRow(entry, true);
  }

  /**
   * renderFormStrip draws the last results as a row of marks — the form
   * guide a sports page uses, and the one place on this screen where the
   * recent run is visible as a shape rather than a number.
   */
  function renderFormStrip(recent, selector = '#formStrip') {
    const strip = document.querySelector(selector);
    if (!strip) return;
    strip.setAttribute('aria-label', t('ui.recent_results') + ' · ' + recent.map((won) => t(won ? 'ui.correct_2' : 'ui.error')).join(', '));
    strip.replaceChildren(...recent.map((won) => {
      const mark = el('i', won ? 'form-mark won' : 'form-mark lost', won ? '✓' : '×');
      mark.setAttribute('aria-hidden', 'true');
      return mark;
    }));
  }

  /**
   * gameSegmentRow draws one game's accuracy as a labeled meter — the row
   * shape the analytics screen's per-game breakdown and the profile's
   * compact preview of it both use, so a game looks the same wherever its
   * record turns up.
   */
  function efficiencyText(value) {
    return value?.possible > 0 ? t('ui.efficiency', value.percent, value.points, value.possible, value.predictions) : '';
  }

  function gameSegmentRow(entry) {
    const row = el('div', 'segment-row' + (entry.accuracy < 50 ? ' is-warning' : ''));
    const copy = el('div', 'segment-copy');
    copy.append(el('strong', null, gameLabel(entry.game)), el('small', null, t('ui.predictions', entry.predictions)));
    const meter = el('div', 'segment-meter');
    const fill = el('i');
    fill.style.width = `${Math.max(0, Math.min(100, entry.accuracy))}%`;
    meter.append(fill);
    row.append(copy, meter, el('b', null, percentText(entry.accuracy)));
    const efficiency = efficiencyText(entry.efficiency);
    if (efficiency) {
      const note = el('small', 'muted', efficiency);
      note.style.gridColumn = '1 / -1';
      row.append(note);
    }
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
    updateContextFilters();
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
        accuracy: current.get(code)?.predictions > 0 ? current.get(code).accuracy : null,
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
      if (entry.accuracy !== null) chip.append(el('small', null, t('ui.scope_stats', percentText(entry.accuracy))));
      chip.addEventListener('click', () => setGame(entry.code));
      return chip;
    }));
    // Every game's crests, not just the selected one: the feeds below mix
    // disciplines, and a row from another game would come out bare.
    for (const code of knownGames.keys()) void loadLogos(code.toLowerCase());
  }

  function renderChatRail(chats) {
    annualChats = chats.filter((chat) => Number(chat.id) < 0 && chat.predictions > 0);
    const rail = document.querySelector('#chatRail');
    const row = document.querySelector('#chatRailRow');
    if (!rail || !row) return;
    if (chats.length === 0) {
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
      chip.setAttribute('aria-pressed', String(active)); chip.dataset.chatId = entry.id === null ? '' : String(entry.id);
      chip.append(el('span', null, entry.label));
      if (entry.count) chip.append(el('small', null, t('ui.predictions', entry.count)));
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

  let accessLookup;
  async function readAccess(method = 'GET') {
    if (accessLookup) return accessLookup;
    const notice = document.querySelector('#accessNotice');
    accessLookup = (async () => {
      try {
        const body = await fetchJSON('/api/miniapp/v1/me/access', { signed: true, method });
        if (body.status === 'GRANTED' || body.operator) {
          if (revoked) window.location.reload();
          else await loadDashboard();
          return;
        }
        notice.replaceChildren(el('p', null, t(body.status === 'PENDING' ? 'ui.access_pending' : body.status === 'DENIED' ? 'ui.access_denied' : 'ui.access_required')));
        const actions = el('div', 'form-actions');
        if (body.status !== 'PENDING' && body.status !== 'DENIED') {
          const request = el('button', 'menu-action', t('ui.access_request'));
          request.addEventListener('click', () => { void readAccess('POST'); }); actions.append(request);
        }
        const check = el('button', 'text-action', t('ui.access_check'));
        check.addEventListener('click', () => { void readAccess(); }); actions.append(check); notice.append(actions);
      } catch (error) {
        notice.replaceChildren(failedLine(describeFailure(error, t('ui.menu_title')), () => readAccess(method)));
      }
    })();
    try { await accessLookup; } finally { accessLookup = null; }
  }

  function showPersonalContent(visible) {
    for (const element of document.querySelectorAll('main, .bottom-nav, .header-actions')) element.hidden = !visible;
    if (visible) syncBackButton(activeScreen());
    else {
      document.querySelector('#appBack').hidden = true;
      document.querySelector('#appStatus').hidden = true;
      try { tg?.BackButton?.hide?.(); } catch (_) { /* Optional on older clients. */ }
    }
  }

  let revoked = false;
  function clearPersonalContent() {
    revoked = true;
    invalidateSession();
    cancelScreenReads();
    dashboard = dashboardScope = settings = adminChatID = annualChat = null;
    recentEntries = []; annualChats = [];
    settingDrafts.clear(); expandedSettings.clear(); screenStack.length = 0;
    delete document.querySelector('#profilePill').dataset.initial;
    for (const selector of ['main', '#chatRail', '#gameRail', '#profilePill', '#appStatus', '#chatRailRow span', '#gameRailRow span']) {
      document.querySelector(selector)?.replaceChildren();
    }
  }

  function showAccessNotice(kind) {
    const notice = document.querySelector('#accessNotice');
    const shell = document.querySelector('#app'); if (!notice || !shell) return;
    closeSheet(false);
    showPersonalContent(false);
    if (kind !== 'failed' && kind !== 'chat-unavailable' && dashboard && !revoked) clearPersonalContent();
    else cancelScreenReads();
    shell.dataset.state = kind; notice.hidden = false;
    if (kind === 'forbidden') {
      const check = el('button', 'text-action', t('ui.access_check'));
      check.addEventListener('click', () => { void readAccess(); });
      notice.replaceChildren(el('p', null, t('ui.access_required')), check);
      void readAccess();
    } else if (kind === 'unauthenticated') {
      notice.replaceChildren(el('p', null, t('ui.open_the_app_from_the_bot_outside_telegram_it_can_t_verify_who_you_are')));
    } else if (kind === 'chat-unavailable') {
      const all = el('button', 'text-action', t('ui.all_chats'));
      all.addEventListener('click', () => {
        all.disabled = true;
        void setChat(null);
      });
      notice.replaceChildren(el('p', null, t('ui.chat_unavailable')), all);
    } else notice.replaceChildren(failedLine(t('ui.load_failed'), loadDashboard));
    updateContextFilters();
  }

  let playoffTimer;
  let playoffEvent = '';
  let playoffGroup = '';
  let playoffRound = '';

  function roundName(code, fallback) {
    const bracket = code?.match(/^(upper|lower)_(.+)$/);
    const key = bracket ? bracket[2] : code;
    const number = key?.match(/^round_(of_)?(\d+)$/);
    let name = !code && /^playoffs?$/i.test(fallback?.trim()) ? t('ui.round_unknown') : (fallback || t('ui.playoffs'));
    if (number) name = t(number[1] ? 'ui.round_of' : 'ui.round_number', number[2]);
    else {
      const labels = new Map([
        ['quarterfinal', 'ui.round_quarterfinal'], ['semifinal', 'ui.round_semifinal'],
        ['grand_final', 'ui.round_grand_final'], ['final', 'ui.round_final'], ['third_place', 'ui.round_third_place'],
        ['fifth_place', 'ui.round_fifth_place'], ['sixth_place', 'ui.round_sixth_place'],
        ['fifth_sixth_place', 'ui.round_fifth_sixth_place'],
      ]);
      if (labels.has(key)) name = t(labels.get(key));
    }
    return bracket ? t(bracket[1] === 'upper' ? 'ui.bracket_upper' : 'ui.bracket_lower', name) : name;
  }

  function knockoutCard(match, game) {
    const card = el('article', 'bracket-match');
    const header = [match.slot && '#' + match.slot, match.series, startsAtText(match.starts_at)].filter(Boolean);
    card.append(el('div', 'bracket-meta', header.join(' · ')));
    const score = match.actual?.split(':').map(Number);
    [match.first_team, match.second_team].forEach((team, index) => {
      const row = el('div', 'bracket-side');
      if (team) row.append(teamMark(game.toLowerCase(), team));
      else row.append(el('span', 'team-logo missing', '?'));
      row.append(el('strong', null, team || t('ui.bracket_pending')));
      if (score?.length === 2) {
        const win = score[index] > score[1 - index];
        row.append(el('b', win ? 'bracket-winner' : '', (win ? '✓ ' : '') + score[index]));
      }
      card.append(row);
    });
    const details = [];
    if (match.predicted) details.push(t('ui.prediction_3', match.predicted));
    if (match.points != null) details.push(t('ui.playoffs_points', match.points));
    if (details.length) card.append(el('p', 'bracket-summary', details.join(' · ')));
    if (match.corrected) card.append(el('p', 'field-hint', t('ui.score_recalculated')));
    if (scope.chat < 0 && match.first_team && match.second_team && !match.actual) {
      const link = pollLink(match.poll_url, t(match.predicted ? 'ui.change_pick' : 'ui.vote'),
        matchPoll(match, playoffRequest, (preview) => loadPlayoffs('', preview),
          (body) => (body.entries || []).filter((row) => !row.actual)));
      if (link) card.append(link);
    }
    return card;
  }

  function finalEntry(game, team, label) {
    const row = el('div', 'final-entry');
    row.append(teamMark(game.toLowerCase(), team.name));
    const meta = el('div');
    meta.append(el('span', 'bracket-meta', label), el('strong', null, team.name));
    row.append(meta);
    return row;
  }

  function finalForm(pick, eventID) {
    const form = el('form', 'final-form');
    function selector(title, prefill) {
      const field = el('label', 'final-label', title);
      const select = el('select', 'bracket-picker');
      select.required = true;
      select.append(new Option(t('ui.finals_team'), ''));
      for (const team of pick.candidates) select.append(new Option(team.name, team.id));
      if (prefill && pick.candidates.some((team) => team.id === prefill.id)) select.value = prefill.id;
      field.append(select);
      form.append(field);
      return select;
    }
    const winner = selector(t('ui.finals_champion'), pick.saved?.winner);
    const other = selector(t('ui.finals_runner'), pick.saved?.other);
    const save = el('button', 'primary-button', t('ui.finals_save'));
    save.type = 'submit';
    form.append(save);
    let pending = false;
    const valid = () => winner.value && other.value && winner.value !== other.value
      && (winner.value !== pick.saved?.winner.id || other.value !== pick.saved?.other.id);
    function refresh() {
      if (winner.value && other.value === winner.value) other.value = '';
      for (const option of other.options) option.disabled = !!option.value && option.value === winner.value;
      save.disabled = pending || !valid();
    }
    winner.addEventListener('change', refresh);
    other.addEventListener('change', refresh);
    refresh();
    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      if (pending || !valid() || !form.isConnected) return;
      if (Date.parse(pick.closes_at) <= Date.now()) { void loadPlayoffs(); return; }
      const body = { winner: winner.value, other: other.value, key: pick.key };
      pending = true;
      save.textContent = t('ui.saving');
      save.disabled = winner.disabled = other.disabled = true;
      const revision = loadVersions.get('playoffs');
      let notice;
      try {
        const path = '/api/miniapp/v1/me/playoffs/pick' + scopeQuery({ event: eventID });
        const response = await fetchJSON(path, { signed: true, method: 'POST', body });
        notice = t(response.saved ? 'ui.finals_saved' : 'ui.finals_unverified');
      } catch (error) {
        notice = t(error.status === 409 ? 'ui.finals_refresh' : 'ui.finals_unverified');
      }
      if (!revoked && !suspended && form.isConnected && revision === loadVersions.get('playoffs')) void loadPlayoffs(notice);
    });
    return form;
  }

  function finalPanel(pick, eventID, game, notice) {
    const panel = el('section', 'final-panel');
    panel.append(el('h3', 'final-heading', t('ui.finals_title')));
    if (typeof notice === 'string' && notice) {
      const line = el('p', 'final-notice', notice);
      line.setAttribute('role', 'status');
      panel.append(line);
    }
    if (pick.saved) {
      panel.append(finalEntry(game, pick.saved.winner, t('ui.finals_champion')),
        finalEntry(game, pick.saved.other, t('ui.finals_runner')));
    }
    if (pick.actual) panel.append(el('p', 'progress-info', t('ui.finals_result', pick.actual.winner.name, pick.actual.other.name)));
    if (pick.late) panel.append(el('p', 'progress-info', t('ui.finals_late')));
    else if (pick.grade) {
      const result = t(pick.grade.champion ? 'ui.finals_right' : 'ui.finals_wrong');
      panel.append(el('strong', 'final-verdict', result + ' · ' + t('ui.finals_count', pick.grade.finalists)));
    }
    const before = Date.parse(pick.closes_at) > Date.now();
    if (before && pick.key && !pick.closed && pick.candidates?.length >= 2) {
      panel.append(el('strong', 'final-until', t('ui.finals_until', startsAtText(pick.closes_at))));
      const form = finalForm(pick, eventID);
      if (pick.saved) {
        const edit = el('details', 'final-edit');
        edit.append(el('summary', null, t('ui.finals_change')), form);
        panel.append(edit);
      } else panel.append(form);
    } else if (!pick.actual && !pick.late) {
      const ended = pick.closed || (pick.closes_at && !before);
      panel.append(el('p', 'progress-info', t(ended ? 'ui.finals_closed' : 'ui.finals_unavailable')));
    }
    if (pick.saved || pick.key) panel.append(el('p', 'progress-info', t('ui.finals_info')));
    return panel;
  }

  function renderPlayoffs(root, body, notice) {
    const events = body.events || [];
    const matches = body.entries || [];
    playoffEvent = body.selected || '';
    const current = events.find((entry) => entry.id === playoffEvent);
    const game = current?.game || currentGame || 'CS2';
    root.replaceChildren();
    if (events.length) {
      const picker = el('select', 'bracket-picker');
      picker.setAttribute('aria-label', t('ui.bracket_tournament'));
      if (!current) picker.append(new Option(t('ui.bracket_tournament'), ''));
      for (const event of events) picker.append(new Option(gameLabel(event.game) + ' · ' + event.name, event.id));
      picker.value = playoffEvent;
      picker.addEventListener('change', () => {
        playoffEvent = picker.value;
        playoffRound = '';
        void loadPlayoffs();
      });
      root.append(picker, el('h2', 'bracket-title', current?.name || t('ui.bracket_tournament')));
    } else if (matches.length) root.append(el('h2', 'bracket-title', matches[0].event));
    const deadlines = matches.map((m) => Date.parse(m.closes_at));
    if (body.final?.key) deadlines.push(Date.parse(body.final.closes_at));
    const next = Math.min(...deadlines.filter((ts) => ts > Date.now()));
    if (Number.isFinite(next)) playoffTimer = setTimeout(() => {
      if (!revoked && !suspended && activeScreen() === 'playoffs') void loadPlayoffs();
    }, Math.min(2147483647, Math.max(50, next - Date.now() + 50)));
    if (current && body.final && (body.final.saved || !body.final.closed || notice)) {
      root.append(finalPanel(body.final, playoffEvent, game, notice));
    }
    if (!matches.length) {
      root.append(emptyLine(t(current ? 'ui.bracket_no_rounds' : 'ui.playoffs_empty')));
      return;
    }
    if (!(scope.chat < 0)) root.append(el('p', 'progress-info', t('ui.bracket_group')));
    const rounds = new Map();
    for (const match of matches) {
      const key = match.round || match.stage;
      if (!rounds.has(key)) rounds.set(key, { name: roundName(match.round, match.stage), entries: [] });
      rounds.get(key).entries.push(match);
    }
    if (!rounds.has(playoffRound)) playoffRound = '';
    const nav = el('div', 'bracket-switch');
    nav.setAttribute('role', 'group');
    nav.setAttribute('aria-label', t('ui.playoff_rounds'));
    const draw = () => {
      const sections = [];
      for (const [key, round] of rounds) {
        if (playoffRound && playoffRound !== key) continue;
        const section = el('section', 'bracket-stage');
        section.append(el('h3', 'bracket-heading', round.name));
        for (const match of round.entries) section.append(knockoutCard(match, game));
        sections.push(section);
      }
      for (const item of nav.children) item.setAttribute('aria-pressed', String(playoffRound === item.dataset.round));
      list.replaceChildren(...sections);
    };
    const list = el('div', 'bracket');
    if (rounds.size > 1) {
      for (const [key, round] of [['', { name: t('ui.bracket_all') }], ...rounds]) {
        const button = el('button', null, round.name);
        button.dataset.round = key;
        button.addEventListener('click', () => { playoffRound = key; draw(); });
        nav.append(button);
      }
      root.append(nav);
    }
    root.append(list);
    draw();

  }

  function playoffRequest() {
    const path = '/api/miniapp/v1/me/playoffs' + scopeQuery({ event: playoffEvent });
    return fetchJSON(path, { signed: true, requestKey: 'playoffs' });
  }

  async function loadPlayoffs(notice = '', preview) {
    const root = document.querySelector('#playoffRounds');
    const revision = (loadVersions.get('playoffs') || 0) + 1;
    loadVersions.set('playoffs', revision);
    clearTimeout(playoffTimer);
    if (scopeQuery() !== playoffGroup) {
      playoffGroup = scopeQuery();
      playoffEvent = playoffRound = '';
    }
    root.replaceChildren(emptyLine(t('ui.loading')));
    try {
      const body = await (preview || playoffRequest());
      if (revision !== loadVersions.get('playoffs')) return;
      renderPlayoffs(root, body, notice);
    } catch (error) {
      if (revision === loadVersions.get('playoffs')) root.replaceChildren(failedLine(describeFailure(error, t('ui.playoff_rounds')), loadPlayoffs));
    }
  }

  let scheduleTimer;
  function scheduleRequest() {
    return fetchJSON('/api/miniapp/v1/me/schedule' + scopeQuery(), { signed: true, requestKey: 'schedule' });
  }

  async function loadSchedule(preview) {
    clearTimeout(scheduleTimer);
    const root = document.querySelector('#scheduleList');
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    setText('#scheduleZone', zone ? t('ui.clock_zone', zone) : '');
    const revision = (loadVersions.get('schedule') || 0) + 1;
    loadVersions.set('schedule', revision);
    root.replaceChildren(emptyLine(t('ui.loading')));
    try {
      const body = await (preview || scheduleRequest());
      if (revision !== loadVersions.get('schedule')) return;
      const rows = [];
      let day = '';
      let next = Infinity;
      const now = Date.now();
      for (const entry of body.entries) {
        const starts = Date.parse(entry.starts_at);
        if (starts <= now) continue;
        const date = new Date(starts);
        if (Number.isFinite(starts)) next = Math.min(next, starts);
        if (Number.isFinite(starts) && date.toDateString() !== day) {
          day = date.toDateString();
          rows.push(el('h2', 'schedule-label', date.toLocaleDateString(i18n.tag, { weekday: 'long', month: 'long', day: 'numeric' })));
        }
        const row = el('article', 'match-row schedule-row');
        const main = el('div', 'match-main');
        const when = el('div', 'schedule-time');
        const time = Number.isFinite(starts) ? date.toLocaleTimeString(i18n.tag, { hour: '2-digit', minute: '2-digit' }) : t('ui.time_to_be_confirmed');
        when.append(el('strong', null, time));
        if (entry.status === 'POSTPONED') when.append(el('span', null, t('ui.rescheduled')));
        main.append(teamPair(entry), when);
        row.append(fixtureContext(entry), main);
        const link = pollLink(entry.poll_url, t('ui.open_poll'),
          matchPoll(entry, scheduleRequest, loadSchedule, (data) => data.entries, 'starts_at'));
        if (link) {
          link.setAttribute('aria-label', t('ui.open_match_link', link.textContent, entry.first_team, entry.second_team, entry.event));
          row.append(link);
        }
        rows.push(row);
      }
      if (Number.isFinite(next)) scheduleTimer = setTimeout(() => {
        if (!revoked && !suspended && activeScreen() === 'schedule' && revision === loadVersions.get('schedule')) void loadSchedule();
      }, Math.min(2147483647, Math.max(50, next - Date.now() + 50)));
      if (body.truncated) rows.push(emptyLine(t('ui.schedule_preview_limit')));
      root.replaceChildren(...(rows.length ? rows : [emptyLine(t('ui.schedule_empty'))]));
    } catch (error) {
      if (revision === loadVersions.get('schedule')) root.replaceChildren(failedLine(describeFailure(error, t('ui.personal_schedule')), loadSchedule));
    }
  }

  async function downloadSchedule() {
    const revision = refreshRevision;
    const button = document.querySelector('#exportSchedule');
    button.disabled = true;
    try {
      const data = await fetchJSON('/api/miniapp/v1/me/schedule/ics' + scopeQuery(), { signed: true, download: true, requestKey: 'schedule-export' });
      if (revision !== refreshRevision) return;
      const url = URL.createObjectURL(data);
      const link = el('a');
      link.href = url;
      link.download = 'cybersport-predictor.ics';
      document.body.append(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (error) {
      if (revision !== refreshRevision) return;
      if (error instanceof RequestError && error.status === 422) {
        document.querySelector('#scheduleList').prepend(emptyLine(t('ui.schedule_export_limit')));
      } else {
        document.querySelector('#scheduleList').prepend(failedLine(describeFailure(error, t('ui.schedule_export')), downloadSchedule));
      }
    } finally {
      button.disabled = false;
    }
  }

  function activeRequest() {
    return fetchJSON('/api/miniapp/v1/me/active' + scopeQuery(), { signed: true, requestKey: 'active' });
  }

  function historyRequest(query, key) {
    return fetchJSON('/api/miniapp/v1/me/history' + query, { signed: true, requestKey: key });
  }

  function dashboardPreview() {
    const active = activeRequest();
    const history = historyRequest(scopeQuery({ limit: RECENT_ON_DASHBOARD }), 'recent-history');
    // Keep early failures for each section's retry button after the dashboard is verified.
    void Promise.allSettled([active, history]);
    return { active, history };
  }

  function loadScreenData(name, { revalidateSettings = false, preview, menuAction } = {}) {
    switch (name) {
      case 'dashboard': void loadActive(preview?.active); void loadOverviewHistory(false, preview?.history); break;
      case 'schedule': void loadSchedule(); break;
      case 'favorites': void loadMenu({}, 'favorites'); break;
      case 'duels': void loadMenu({}, 'duels'); break;
      case 'playoffs': void loadPlayoffs(); break;
      case 'comparison': void loadComparison(); break;
      case 'analytics': showInsights(insightSection); break;
      case 'history': void loadHistory(); break;
      case 'results': void loadResults(); break;
      case 'achievements': void loadChats(); void loadYearAwards(); void renderYearElection(); break;
      case 'profile': void loadAdminEntry(); break;
      case 'admin':
        void loadMenu(menuAction, 'admin', Boolean(menuAction));
        if (!menuAction) void loadSettings();
        break;
      case 'admin-settings': void loadSettings(); break;
      case 'menu':
        if (menuAction) openBotMenu(menuAction);
        else showDirectory();
        break;
      case 'settings':
        if (settings) renderSettings(settings);
        if (!settings || revalidateSettings) void loadSettings();
        break;
    }
  }

  async function loadDashboard() {
    const revision = (loadVersions.get('dashboard') || 0) + 1; loadVersions.set('dashboard', revision);
    try {
      const pending = fetchJSON(`/api/miniapp/v1/me/dashboard${scopeQuery()}`, { signed: true, requestKey: 'dashboard' });
      const epoch = screenEpoch;
      const preview = activeScreen() === 'dashboard' ? dashboardPreview() : undefined;
      const data = await pending;
      if (revision !== loadVersions.get('dashboard') || suspended || revoked) return;
      if (scope.chat !== null) {
        // A missing list means the lookup failed. An empty list is authoritative.
        if (!Array.isArray(data.chats)) return showAccessNotice('failed');
        if (!data.chats.some((chat) => chat.id === scope.chat)) return showAccessNotice('chat-unavailable');
      }
      closeSheet(false);
      i18n.setLocale(data.user.locale);
      updateHistoryFilter();
      renderFilterBar(data.games || [], data.chats || []);
      applyDashboard(data);
      loadScreenData(activeScreen(), { preview: epoch === screenEpoch ? preview : undefined, revalidateSettings: revalidating });
      revalidating = false;
      const notice = document.querySelector('#accessNotice');
      if (notice) notice.hidden = true;
      showPersonalContent(true);
      document.querySelector('#app').dataset.state = 'ready'; updateContextFilters();
      if (unavailableLaunch) {
        unavailableLaunch = false;
        announce('ui.section_unavailable');
      }
    } catch (error) {
      if (revision !== loadVersions.get('dashboard')) return;
      if (error instanceof ForbiddenError && error.requiresApproval) showAccessNotice('forbidden');
      else if (error instanceof UnauthenticatedError) showAccessNotice('unauthenticated');
      else if (error instanceof ForbiddenError && scope.chat !== null) showAccessNotice('chat-unavailable');
      else showAccessNotice('failed');
    }
  }

  /**
   * setGame and setChat change the one filter and reload everything
   * through it. Reloading rather than re-slicing in the browser: the
   * totals, the streaks and the team tables are all computed over the
   * filtered set, and recomputing half of them here is how two screens
   * start disagreeing.
   */
  function setGame(game) {
    return setScope(game, scope.chat);
  }

  function setChat(chat) {
    return setScope(scope.game, chat);
  }

  async function setScope(game, chat) {
    closeSheet();
    if (scope.game === game && scope.chat === chat) return;
    scope.game = game;
    scope.chat = chat;
    currentGame = game || currentGame;
    document.documentElement.dataset.game = game || 'all';
    for (const chip of document.querySelectorAll('#gameRail button, #chatRail button')) {
      const selected = chip.dataset.game !== undefined ? chip.dataset.game === game : chip.dataset.chatId === String(chat ?? '');
      chip.classList.toggle('active', selected);
      chip.setAttribute('aria-pressed', String(selected));
    }
    updateContextFilters();
    haptic();
    await refresh();
  }

  let screenEpoch = 0;
  function cancelScreenReads({ keepDashboard = false, keepSettings = false } = {}) {
    ++screenEpoch;
    clearUnanswered();
    clearTimeout(scheduleTimer);
    clearTimeout(playoffTimer);
    document.querySelector('#playoffRounds')?.replaceChildren();
    resetInsights();
    clearResults();
    document.querySelector('#resultsPeriodSwitch').replaceChildren();
    document.querySelector('#comparisonBody')?.replaceChildren();
    invalidateGroupMenus();
    for (const [key, version] of loadVersions) {
      if ((key === 'settings' && keepSettings) || (key === 'dashboard' && keepDashboard)) continue;
      loadVersions.set(key, version + 1);
      cancelRequest(key);
    }
    for (const key of ['active', 'recent-history', 'admin-entry', 'year-election', 'year-awards']) cancelRequest(key);
    ++annualRevision;
    clearTimeout(annualTimer);
    yearAwardsBusy = false;
    yearAwardsError = false;
    yearAwards = null;
    chatMedalTotal = null;
    for (const selector of ['#achievementList', '#achievementSummary', '#medalList', '#chatStandings', '#yearElection']) {
      document.querySelector(selector)?.replaceChildren();
    }
    if (!keepSettings) {
      ++adminChatRevision;
      cancelRequest('admin-chat-settings');
    }
  }

  let suspended = false;
  let revalidating = false;
  function suspend() {
    if (suspended || revoked || !loadVersions.has('dashboard')) return;
    if (['unauthenticated', 'forbidden'].includes(document.querySelector('#app').dataset.state)) return;
    suspended = true;
    closeSheet(false);
    rememberSettingsUI();
    cancelScreenReads();
    ++refreshRevision;
    cancelRequest('schedule-export');
    showPersonalContent(false);
    document.querySelector('#app').dataset.state = 'checking';
    const notice = document.querySelector('#accessNotice');
    notice.replaceChildren(emptyLine(t('ui.loading'))); notice.hidden = false;
    updateContextFilters();
  }

  function resume() {
    if (!suspended || document.hidden || revoked) return;
    suspended = false;
    revalidating = true;
    settings = null;
    for (const selector of ['#adminSurface', '#favoritesSurface', '#favoritesStatus', '#duelsSurface', '#duelsStatus', '#menuSurface', '#menuStatus', '#adminStatus', '#adminChat', '#chatSettings', '#personalSettings', '#yearElection']) {
      document.querySelector(selector)?.replaceChildren();
    }
    document.querySelector('#adminOpen').hidden = true;
    document.querySelector('#adminSettingsOpen').hidden = true;
    void refresh();
  }

  let refreshRevision = 0;
  /** Refresh invalidates requests from the previous filter before loading the new dashboard. */
  async function refresh() {
    const revision = ++refreshRevision;
    cancelRequest('schedule-export');
    recentEntries = [];
    for (const selector of ['#scheduleList', '#historyFeed', '#activeList', '#recentMatches', '#rollingChart', '#playoffRounds']) {
      document.querySelector(selector)?.replaceChildren(emptyLine(t('ui.loading')));
    }
    setText('#activeCount', '');
    cancelScreenReads({ keepSettings: !revalidating });
    const filters = document.querySelector('#filterBar');
    filters?.setAttribute('aria-busy', 'true');
    try {
      await loadDashboard();
    } finally {
      if (revision === refreshRevision) filters?.removeAttribute('aria-busy');
    }
  }



  let statusTimer;
  function announce(key, error = false) {
    const notice = document.querySelector('#appStatus');
    if (!notice) return;
    clearTimeout(statusTimer);
    notice.textContent = t(key);
    notice.hidden = false;
    notice.classList.toggle('is-error', error);
    statusTimer = setTimeout(() => { notice.hidden = true; }, error ? 8000 : 4000);
  }

  function fieldError(form, message) {
    let notice = form.querySelector('.settings-error');
    if (!notice) { notice = el('p', 'settings-error'); notice.setAttribute('role', 'alert'); form.append(notice); }
    notice.textContent = message;
  }

  function configureInput(field, key, value) {
    field.id = 'setting-' + key;
    field.dataset.settingKey = key;
    field.defaultValue = String(value ?? '');
    field.value = field.defaultValue;
    field.autocomplete = 'off';
  }

  function bindSettingForm(form, fields, submit, save, validate = () => '') {
    const update = () => {
      submit.disabled = fields.every((field) => field.value === field.defaultValue);
      form.classList.toggle('is-dirty', !submit.disabled);
      for (const field of fields) { field.setCustomValidity(''); field.removeAttribute('aria-invalid'); }
      form.querySelector('.settings-error')?.remove();
    };
    fields.forEach((field) => field.addEventListener('input', update));
    update();
    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      if (form.getAttribute('aria-busy') === 'true' || submit.disabled) return;
      const problem = validate();
      if (problem) { fieldError(form, problem); fields[0].setAttribute('aria-invalid', 'true'); fields[0].focus(); return; }
      if (!form.reportValidity()) return;
      const controls = [...form.querySelectorAll('input, button')];
      const disabled = controls.map((control) => control.disabled);
      controls.forEach((control) => { control.disabled = true; });
      form.setAttribute('aria-busy', 'true');
      submit.textContent = t('ui.saving');
      try {
        await save();
        fields.forEach((field) => { field.defaultValue = field.value; });
        announce('ui.saved');
      } catch (error) {
        fieldError(form, saveFailureText(error));
      } finally {
        form.removeAttribute('aria-busy'); submit.textContent = t('ui.save');
        controls.forEach((control, i) => { control.disabled = disabled[i]; });
        submit.disabled = fields.every((field) => field.value === field.defaultValue);
        form.classList.toggle('is-dirty', !submit.disabled);
        if (document.activeElement === document.body && activeScreen() === 'settings') {
          const key = fields[0].dataset.settingKey; [...document.querySelectorAll('[data-setting-key]')].find((field) => field.dataset.settingKey === key)?.focus({ preventScroll: true });
        }
      }
    });
  }

  function validZone(zone) {
    if (!zone.trim()) return true;
    try { new Intl.DateTimeFormat(i18n.tag, { timeZone: zone.trim() }).format(); return true; }
    catch (_) { return false; }
  }

  function editableSetting(label, value, save, type = 'text', options = {}) {
    const row = el('form', 'setting-row setting-form');
    const field = el('input'); field.type = type;
    configureInput(field, options.key || label, value);
    const caption = el('label', null, label); caption.htmlFor = field.id;
    field.required = !!options.required;
    if (options.placeholder) field.placeholder = options.placeholder;
    if (options.maxLength) field.maxLength = options.maxLength;
    if (type === 'number') { field.min = '0'; field.step = '1'; field.inputMode = 'numeric'; }
    const submit = el('button', 'menu-action', t('ui.save')); submit.type = 'submit';
    submit.dataset.settingsControl = 'save:' + (options.key || label);
    row.append(caption, field, submit);
    if (options.hint) {
      const hint = el('p', 'field-hint', options.hint); hint.id = field.id + '-hint';
      field.setAttribute('aria-describedby', hint.id); row.append(hint);
    }
    if (options.deviceZone) {
      const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
      if (zone && validZone(zone)) {
        const useZone = el('button', 'text-action use-zone', t('ui.device_zone', zone));
        useZone.type = 'button';
        useZone.addEventListener('click', () => {
          field.value = zone;
          field.dispatchEvent(new Event('input'));
          field.focus({ preventScroll: true });
        });
        row.append(useZone);
      }
    }
    bindSettingForm(row, [field], submit, () => save(field.value.trim()), options.validate ? () => options.validate(field.value) : undefined);
    return row;
  }

  function quietTime(minute) {
    if (!Number.isInteger(minute) || minute < 0 || minute >= 1440) return '';
    return String(Math.floor(minute / 60)).padStart(2, '0') + ':' + String(minute % 60).padStart(2, '0');
  }

  function quietSetting(chat, patch) {
    const row = el('form', 'setting-row setting-form quiet-setting');
    row.setAttribute('aria-label', t('ui.quiet_hours'));
    row.append(el('strong', 'field-group-label', [t('ui.quiet_hours'), chat.timezone].filter(Boolean).join(' · ')));
    const fields = ['from', 'to'].map((bound, index) => {
      const field = el('input'); field.type = 'time';
      const minute = index ? chat.quiet_to : chat.quiet_from;
      configureInput(field, 'chat-' + chat.id + '-quiet-' + bound, quietTime(minute));
      const wrap = el('div', 'field-control');
      const label = el('label', null, t(index ? 'ui.quiet_end' : 'ui.quiet_start')); label.htmlFor = field.id;
      wrap.append(label, field); row.append(wrap); return field;
    });
    const hint = el('p', 'field-hint', t('ui.quiet_hint')); row.append(hint);
    const actions = el('div', 'form-actions');
    const submit = el('button', 'menu-action', t('ui.save')); submit.type = 'submit';
    const clear = el('button', 'menu-action', t('ui.clear')); clear.type = 'button';
    submit.dataset.settingsControl = 'quiet-save:' + chat.id; clear.dataset.settingsControl = 'quiet-clear:' + chat.id;
    clear.disabled = fields.every((field) => !field.value);
    clear.addEventListener('click', () => { fields.forEach((field) => { field.value = ''; field.dispatchEvent(new Event('input')); }); row.requestSubmit(); });
    actions.append(submit, clear); row.append(actions);
    const minute = (field) => field.value ? field.value.split(':').reduce((h, m) => Number(h) * 60 + Number(m)) : -1;
    bindSettingForm(row, fields, submit, () => patch({ quiet_from: minute(fields[0]), quiet_to: minute(fields[1]) }), () => {
      if (Boolean(fields[0].value) !== Boolean(fields[1].value)) return t('ui.quiet_pair');
      if (fields[0].value && fields[0].value === fields[1].value) return t('ui.quiet_different');
      return '';
    });
    return row;
  }

  function settingsSection(title, controls, key, open = true) {
    const section = el('details', 'settings-section'); section.open = open; section.dataset.settingsSection = key;
    section.append(el('summary', null, title));
    const body = el('div', 'settings-section-body'); body.append(...controls.filter(Boolean)); section.append(body);
    return section;
  }

  const settingDrafts = new Map();
  const expandedSettings = new Map();

  function fieldValue(field) {
    return field.type === 'checkbox' ? String(field.checked) : field.value;
  }

  function trackChoice(chat, field, key) {
    field.dataset.settingKey = 'chat-' + chat.id + '-' + key;
    field.dataset.savedValue = fieldValue(field);
  }

  function rememberSettingsUI() {
    const fields = [...document.querySelectorAll('[data-setting-key]')];
    for (const field of fields) {
      const value = fieldValue(field);
      if (value !== (field.dataset.savedValue ?? field.defaultValue)) settingDrafts.set(field.dataset.settingKey, value);
      else settingDrafts.delete(field.dataset.settingKey);
    }
    for (const section of document.querySelectorAll('[data-settings-section]')) {
      expandedSettings.set(section.dataset.settingsSection, section.open);
    }
    return {
      drafts: [...settingDrafts].map(([key, value]) => ({ key, value })),
      focus: document.activeElement?.dataset.settingKey,
      control: document.activeElement?.dataset.settingsControl,
      selection: [document.activeElement?.selectionStart, document.activeElement?.selectionEnd],
    };
  }

  function restoreSettingsUI(state) {
    const fields = [...document.querySelectorAll('[data-setting-key]')];
    for (const draft of state.drafts) {
      const field = fields.find((entry) => entry.dataset.settingKey === draft.key);
      if (!field) continue;
      const saved = fieldValue(field) === draft.value.trim() || field.type === 'number' && field.value !== '' && Number(field.value) === Number(draft.value);
      if (saved) settingDrafts.delete(draft.key);
      else {
        if (field.type === 'checkbox') field.checked = draft.value === 'true';
        else field.value = draft.value;
        field.dispatchEvent(new Event(field.dataset.savedValue != null ? 'change' : 'input'));
      }
    }
    for (const section of document.querySelectorAll('[data-settings-section]')) {
      if (expandedSettings.has(section.dataset.settingsSection)) section.open = expandedSettings.get(section.dataset.settingsSection);
    }
    for (const owner of [document.querySelector('#personalSettings'), ...document.querySelectorAll('#chatSettings .chat-editor')]) {
      if (!owner) continue;
      for (const button of owner.querySelectorAll('button, select')) {
        if (!button.dataset.settingsControl) button.dataset.settingsControl = (owner.dataset.owner || 'personal') + ':' + (button.id || button.getAttribute('aria-label') || button.querySelector('strong')?.textContent || button.textContent);
      }
    }
    const focused = fields.find((field) => field.dataset.settingKey === state.focus) || [...document.querySelectorAll('[data-settings-control]')].find((entry) => entry.dataset.settingsControl === state.control);
    if (focused && !focused.closest('.screen')?.hidden && focused.closest('.screen')?.classList.contains('is-active')) {
      focused.focus({ preventScroll: true });
      if (state.focus && state.selection[0] != null && focused.type === 'text') focused.setSelectionRange(...state.selection);
    }
  }

  function safeMenuText(html) {
    const root = el('div', 'menu-copy');
    const parsed = new DOMParser().parseFromString(html || '', 'text/html');
    const walk = (node, parent) => {
      if (node.nodeType === 3) { parent.append(document.createTextNode(node.textContent)); return; }
      if (node.nodeType !== 1) return;
      if (node.tagName === 'TG-TIME') {
        const at = Number(node.getAttribute('unix')); const time = el('time', null, Number.isFinite(at) ? new Date(at * 1000).toLocaleString(i18n.tag) : node.textContent); parent.append(time); return;
      }
      const allowed = { B: 'strong', STRONG: 'strong', I: 'em', EM: 'em', CODE: 'code', PRE: 'pre', BLOCKQUOTE: 'blockquote', A: 'a' };
      const tag = allowed[node.tagName]; const child = tag ? el(tag) : parent;
      if (tag === 'a') {
        const href = node.getAttribute('href') || '';
        if (/^(https?:\/\/|tg:\/\/)/i.test(href)) { child.href = href; child.rel = 'noopener noreferrer'; child.target = '_blank'; }
      }
      if (child !== parent) parent.append(child);
      for (const part of node.childNodes) walk(part, child);
    };
    for (const node of parsed.body.childNodes) walk(node, root);
    return root;
  }

  function richMenuText(value) {
    if (typeof value === 'string') return value;
    if (value?.type === 'custom_emoji') return value.alternative_text || '';
    if (Array.isArray(value)) return value.map(richMenuText).join('');
    return value ? richMenuText(value.text) : '';
  }

  function richMenuBlock(block) {
    if (block.type === 'table') {
      const wrapper = el('div', 'menu-table-scroll'); wrapper.tabIndex = 0; wrapper.setAttribute('role', 'region'); wrapper.setAttribute('aria-label', t('ui.menu_table_hint'));
      const table = el('table', 'menu-table');
      table.append(el('caption', 'sr-only', richMenuText(block.caption) || t('ui.results')));
      const head = el('thead'), body = el('tbody');
      for (const cells of block.cells || []) {
        const row = el('tr'); const header = cells.every((cell) => cell.is_header);
        for (const cell of cells) {
          const cellNode = el(cell.is_header ? 'th' : 'td', null, richMenuText(cell.text));
          if (cell.is_header) cellNode.scope = header ? 'col' : 'row';
          if (['left', 'center', 'right'].includes(cell.align)) cellNode.style.textAlign = cell.align;
          if (Number.isInteger(cell.colspan) && cell.colspan > 1 && cell.colspan <= 20) cellNode.colSpan = cell.colspan;
          if (Number.isInteger(cell.rowspan) && cell.rowspan > 1 && cell.rowspan <= 100) cellNode.rowSpan = cell.rowspan;
          row.append(cellNode);
        }
        (header ? head : body).append(row);
      }
      table.append(head, body); wrapper.append(table);
      const blockNode = el('div', 'menu-table-block'); const hint = el('p', 'field-hint', t('ui.menu_table_hint')); hint.hidden = true; hint.dataset.tableHint = 'true'; blockNode.append(wrapper, hint); return blockNode;
    }
    if (block.type === 'details') {
      const details = el('details', 'menu-details'); details.open = !!block.is_open; details.append(el('summary', null, richMenuText(block.summary)));
      for (const child of block.blocks || []) details.append(richMenuBlock(child)); return details;
    }
    return el('p', 'menu-copy', richMenuText(block.text));
  }

  function updateTableHints() {
    for (const wrapper of document.querySelectorAll('.menu-table-scroll')) {
      const hint = wrapper.nextElementSibling; if (hint?.dataset.tableHint) hint.hidden = wrapper.scrollWidth <= wrapper.clientWidth;
    }
  }

  function openMenuLink(href) {
    if (!/^https:\/\//i.test(href)) return;
    if (/^https:\/\/t\.me\//i.test(href) && tg?.openTelegramLink) tg.openTelegramLink(href);
    else window.open(href, '_blank', 'noopener,noreferrer');
  }

  function recordActions(card, image) {
    if (!/^data:image\/png;base64,[A-Za-z0-9+/]+=*$/.test(image)) return;
    const save = el('a', 'wide-link', t('ui.record_save'));
    save.href = image;
    save.download = 'predictor-records.png';
    if (navigator.share && navigator.canShare) {
      try {
        const bytes = Uint8Array.from(atob(image.split(',')[1]), (value) => value.charCodeAt(0));
        const file = new File([bytes], save.download, { type: 'image/png' });
        const payload = { files: [file] };
        if (navigator.canShare(payload)) {
          const share = el('button', 'wide-link', t('ui.record_export'));
          share.addEventListener('click', async () => {
            try {
              await navigator.share(payload);
            } catch (error) {
              if (error?.name !== 'AbortError') share.replaceWith(el('p', 'progress-info', t('ui.record_error')));
            }
          });
          card.append(share);
        }
      } catch (_) { /* A local PNG still works without file sharing. */ }
    }
    card.append(save);
  }

  function cardPreview(className, alt, still, animation, onPreviewError) {
    const image = el('img', className);
    image.alt = alt;
    const play = animation && el('button', 'wide-link', t('ui.play_card_animation'));
    if (play) {
      play.type = 'button';
      play.addEventListener('click', () => {
        image.src = still;
        requestAnimationFrame(() => { if (image.isConnected) image.src = animation; });
      });
    }
    image.addEventListener('error', () => {
      if (play) play.remove();
      if (animation && image.getAttribute('src') === animation) {
        image.src = still;
        onPreviewError?.('animation');
      } else {
        image.remove();
        onPreviewError?.('image');
      }
    });
    image.src = still;
    return { image, play };
  }

  function menuRoute(item) {
    return item.callback_data?.split('|').pop() || '';
  }

  function presentMenuButton(button, item, categories) {
    const route = menuRoute(item);
    const label = item.text || '';
    if (categories) {
      button.setAttribute('aria-pressed', String(Boolean(item.disabled)));
      button.textContent = label.replace(/^✓\s+/, '');
    } else if (route.startsWith('ask:pick:') && /^[✓○]\s/.test(label)) {
      button.setAttribute('aria-pressed', String(label.startsWith('✓')));
      button.textContent = label.slice(2);
    }
    if (['danger', 'success', 'primary'].includes(item.style)) button.dataset.style = item.style;
  }

  function menuMessage(message, surface) {
    const card = el('article', 'settings-card menu-card');
    if (message.rich_message?.blocks) for (const block of message.rich_message.blocks) card.append(richMenuBlock(block));
    else if (message.text) card.append(safeMenuText(message.text));
    if (message.image) {
      const { image, play } = cardPreview('menu-chart', t('ui.menu_chart'), message.image, message.animation);
      if (surface === 'duels') card.prepend(image); else card.append(image);
      if (message.record_card) recordActions(card, message.image);
      if (play) card.append(play);
    }
    for (const buttons of message.reply_markup?.inline_keyboard || []) {
      if (surface === 'duels' && buttons.some((item) => item.callback_data?.startsWith('cup:month:'))
          && buttons.some((item) => item.callback_data?.startsWith('cup:week:'))) continue;
      const categories = buttons.length === 3 && buttons.some((item) => item.disabled) &&
        buttons.some((item) => /^(?:ask:pick:|cfg:survey(?::list:|$))/.test(menuRoute(item)));
      const row = el('div', 'menu-actions');
      if (categories) {
        row.classList.add('menu-categories');
        row.setAttribute('role', 'group');
        row.setAttribute('aria-label', t('ui.setup_tab_picker'));
      }
      for (const item of buttons) {
        if (item.web_app?.url) continue;
        const button = el('button', 'menu-action', item.text);
        button.disabled = Boolean(item.disabled);
        if (item.callback_data) button.dataset.menuAction = item.callback_data;
        const back = message.back_callback && item.callback_data === message.back_callback;
        if (back) button.classList.add('menu-back');
        presentMenuButton(button, item, categories);
        if (item.callback_data) button.addEventListener('click', () => {
          if (back && atEmbeddedRoot(surface, item.callback_data)) { goBack(); return; }
          const action = { callback: item.callback_data };
          if (item.callback_data === 'admin:open' && surface === 'admin') loadScreenData('admin');
          else if (item.callback_data === 'admin:open' && surface === 'menu') showScreen('admin', { deeper: true });
          else if (item.callback_data === 'd:home' && surface !== 'menu') showScreen('menu', { deeper: true, menuAction: action });
          else void loadMenu(action, surface);
        });
        else if (item.copy_text?.text) button.addEventListener('click', async () => {
          try {
            await navigator.clipboard.writeText(item.copy_text.text);
            button.textContent = t('ui.copied');
          } catch (_) {
            button.textContent = t('ui.copy_manual');
          }
        });
        else if (item.url) button.addEventListener('click', () => openMenuLink(item.url));
        else button.disabled = true;
        row.append(button);
      }
      if (row.childElementCount) card.append(row);
    }
    if (message.topic_binding || message.reply_markup?.force_reply) {
      const form = el('form', 'menu-input-form'); const input = el('input'); input.required = true;
      const topic = !!message.topic_binding;
      const label = el('label', null, t(topic ? 'ui.prediction_topic' : 'ui.form_response'));
      input.id = surface + (topic ? '-topic-input' : '-reply-input'); label.htmlFor = input.id;
      if (topic) { input.type = 'number'; input.min = '0'; input.step = '1'; input.inputMode = 'numeric'; }
      else input.maxLength = 4000;
      const send = el('button', 'menu-action', t(topic ? 'ui.save' : 'ui.menu_send')); send.type = 'submit';
      form.append(label, input, send);
      form.addEventListener('submit', (event) => {
        event.preventDefault(); if (!form.reportValidity()) return;
        if (topic && !Number.isSafeInteger(Number(input.value))) { input.setCustomValidity(t('ui.topic_invalid')); input.reportValidity(); return; }
        void loadMenu(topic
          ? { chat_id: message.chat_context, event_id: message.topic_event_id, topic_id: Number(input.value) }
          : { text: input.value, prompt: message.text || '', chat_id: message.chat_context }, surface);
      });
      input.addEventListener('input', () => input.setCustomValidity(''));
      card.append(form);
    }
    return card;
  }

  const competitionChoices = document.querySelectorAll('[data-competition]');
  let competitionSection = 'duels';
  function selectCompetition(section) {
    competitionSection = section;
    for (const tab of competitionChoices) tab.setAttribute('aria-pressed', String(tab.dataset.competition === section));
  }

  // Only follow the return action supplied with the current screen. Never replay a previous request.
  const menuEntryBack = new Map();
  function atEmbeddedRoot(surface, callback) {
    return callback && callback === menuEntryBack.get(surface);
  }

  function returnInMenu(surface) {
    const back = document.querySelector('#' + surface + 'Surface .menu-back');
    if (!back || back.disabled || atEmbeddedRoot(surface, back.dataset.menuAction)) return false;
    back.click();
    return true;
  }

  const menuBusy = new Map();
  let menuEpoch = 0;

  function invalidateGroupMenus() {
    const current = activeScreen();
    for (const surface of ['favorites', 'duels', 'admin', 'menu']) {
      if (surface === current && (current === 'menu' || current === 'admin') && !suspended && !revoked) continue;
      cancelRequest('landing-' + surface);
      const home = document.querySelector('#' + surface + 'Home');
      if (home) home.disabled = false;
      menuBusy.delete(surface);
      menuEntryBack.delete(surface);
      const root = document.querySelector('#' + surface + 'Surface');
      root?.removeAttribute('aria-busy');
      root?.replaceChildren();
      document.querySelector('#' + surface + 'Status')?.replaceChildren();
    }
    if (current !== 'admin-settings' || suspended || revoked) {
      rememberSettingsUI();
      document.querySelector('#adminChat')?.replaceChildren();
      const root = document.querySelector('#chatSettings');
      root?.removeAttribute('aria-busy');
      root?.replaceChildren();
      const picker = document.querySelector('#adminChatPicker');
      if (picker) picker.hidden = true;
    }
    document.querySelector('#adminEntryStatus')?.replaceChildren();
    document.querySelector('#menuEntryStatus')?.replaceChildren();
    document.querySelector('#adminSettingsStatus')?.replaceChildren();
    for (const button of document.querySelectorAll('#adminOpen, #menuAdmin, #adminSettingsOpen')) button.hidden = true;
    const form = document.querySelector('#favoriteSearch');
    form?.reset();
    for (const field of document.querySelectorAll('#favoritesHome, #favoriteSearch input, #favoriteSearch button, #duelsHome, [data-competition]')) field.disabled = false;
  }

  async function loadAdminEntry() {
    const screen = activeScreen();
    const epoch = screenEpoch;
    const profile = screen === 'profile';
    const current = () => epoch === screenEpoch && activeScreen() === screen && !suspended && !revoked;
    const entry = document.querySelector(profile ? '#adminOpen' : '#menuAdmin');
    const status = document.querySelector(profile ? '#adminEntryStatus' : '#menuEntryStatus');
    try {
      const view = await fetchJSON('/api/miniapp/v1/me/admin?view=entry', { signed: true, requestKey: 'admin-entry' });
      if (!current()) return;
      status.replaceChildren();
      entry.hidden = !view.messages?.length;
    } catch (error) {
      if (!current()) return;
      entry.hidden = true;
      status.replaceChildren();
      if (unavailableGroup(error) || error instanceof UnauthenticatedError) return;
      status.append(failedLine(describeFailure(error, t('ui.admin_title')), loadAdminEntry));
    }
  }

  function showDirectory() {
    const directory = document.querySelector('#menuDirectory');
    menuBusy.delete('menu');
    menuEntryBack.delete('menu');
    const root = document.querySelector('#menuSurface');
    root.removeAttribute('aria-busy');
    root.replaceChildren();
    const status = document.querySelector('#menuStatus');
    status.hidden = true;
    status.replaceChildren();
    directory.hidden = false;
    const home = document.querySelector('#menuHome');
    home.hidden = true;
    home.disabled = false;
    void loadAdminEntry();
    syncBackButton('menu');
  }

  function openBotMenu(action) {
    document.querySelector('#menuDirectory').hidden = true;
    document.querySelector('#menuHome').hidden = false;
    syncBackButton('menu');
    void loadMenu(action, 'menu', true);
  }

  async function loadMenu(action = {}, surface = 'menu', entry = false) {
    const isAdmin = surface === 'admin';
    const isDuels = surface === 'duels';
    const isTeams = surface === 'favorites';
    const targets = {
      admin: ['#adminSurface', '#adminStatus', '#adminHome'],
      favorites: ['#favoritesSurface', '#favoritesStatus', '#favoritesHome'],
      duels: ['#duelsSurface', '#duelsStatus', '#duelsHome'],
      menu: ['#menuSurface', '#menuStatus', '#menuHome'],
    };
    const [root, notice, home] = targets[surface].map((selector) => document.querySelector(selector));
    if (!root || menuBusy.has(surface)) return;
    const generation = ++menuEpoch;
    menuBusy.set(surface, generation); root.setAttribute('aria-busy', 'true');
    notice.classList.remove('is-error'); notice.textContent = t('ui.loading_menu'); notice.hidden = false;
    const focusedControl = document.activeElement; const focusAction = focusedControl?.dataset.menuAction;
    const controls = [home, ...(isTeams ? document.querySelectorAll('#favoriteSearch input, #favoriteSearch button') : []), ...(isDuels ? competitionChoices : []), ...root.querySelectorAll('button, input')].filter(Boolean);
    const disabled = controls.map((control) => control.disabled);
    controls.forEach((control) => { control.disabled = true; });
    const previousHeading = root.querySelector('.menu-copy')?.textContent;
    const landing = (isAdmin || isDuels || isTeams) && !Object.keys(action).length;
    const selection = root.contains(focusedControl) && focusedControl.matches('.menu-action[aria-pressed]') ? {
      label: focusedControl.textContent,
      category: !!focusedControl.closest('.menu-categories'),
      top: focusedControl.getBoundingClientRect().top,
    } : null;
    if (isAdmin) {
      document.querySelector('#adminDirectory').hidden = !landing;
      home.hidden = true;
    }
    try {
      const chat = (isDuels || isTeams) && Number(scope.chat) < 0 ? '?chat=' + encodeURIComponent(scope.chat) : '';
      const section = isDuels ? competitionSection : surface;
      const view = landing
        ? await fetchJSON('/api/miniapp/v1/me/' + section + chat, { signed: true, requestKey: 'landing-' + surface })
        : await fetchJSON('/api/miniapp/v1/me/menu', { signed: true, method: 'POST', body: action });
      if (generation !== menuBusy.get(surface) || revoked) return;
      if (isDuels && action.callback) {
        if (/^(vs:|duel:(accept|revoke):)/.test(action.callback)) selectCompetition('duels');
        if (action.callback.startsWith('cup:records:')) selectCompetition('records');
        if (action.callback.startsWith('cup:month:')) selectCompetition('league');
        if (action.callback.startsWith('cup:week:')) selectCompetition('weekly');
      }
      const cards = [], messages = [];
      for (const message of view.messages || []) {
        if (message.callback_query_id) { if (message.text) messages.push(message.text); continue; }
        const card = menuMessage(message, surface);
        if (isAdmin && landing && card.querySelector('.menu-actions')) {
          card.querySelector('.menu-copy')?.remove();
          card.classList.add('admin-links');
        }
        if (card.childNodes.length) cards.push(card);
      }
      if (entry || landing) menuEntryBack.delete(surface);
      if (cards.length && (entry || (landing && (isTeams || isDuels)))) {
        const initialReturn = view.messages?.find((item) => item.back_callback)?.back_callback;
        if (initialReturn) menuEntryBack.set(surface, initialReturn);
      }
      if (cards.length) {
        root.replaceChildren(...cards);
        requestAnimationFrame(updateTableHints);
      }
      else if (landing || !root.childNodes.length) root.replaceChildren(emptyLine(t(isAdmin ? 'ui.admin_empty' : 'ui.menu_empty')));
      notice.textContent = messages.join('\n'); notice.hidden = !messages.length;
      if (cards.length && activeScreen() === surface) {
        const input = root.querySelector('input');
        const pressed = selection && [...root.querySelectorAll('.menu-action[aria-pressed]')].find((item) =>
          item.textContent === selection.label && Boolean(item.closest('.menu-categories')) === selection.category);
        if (pressed) {
          const focus = pressed.disabled ? pressed.closest('.menu-categories') : pressed;
          if (focus) {
            if (focus !== pressed) focus.tabIndex = -1;
            focus.focus({ preventScroll: true });
            window.scrollBy({ top: pressed.getBoundingClientRect().top - selection.top, behavior: 'instant' });
          }
        } else if (previousHeading !== root.querySelector('.menu-copy')?.textContent) {
          window.scrollTo({ top: 0, behavior: 'auto' });
          if (action.callback || action.text) {
            const focus = input || root;
            if (focus === root) focus.tabIndex = -1;
            focus.focus({ preventScroll: true });
          }
        }
      }
    } catch (error) {
      if (generation !== menuBusy.get(surface) || revoked) return;
      if (unavailableGroup(error)) root.replaceChildren();
      notice.classList.add('is-error');
      notice.textContent = unavailableGroup(error) ? t('ui.permission_changed')
        : error instanceof RequestError && error.status < 500 ? describeFailure(error, t('ui.menu_title')) : t('ui.menu_failed');
      notice.hidden = false;
    } finally {
      const owns = menuBusy.get(surface) === generation;
      if (owns) {
        if (isAdmin) home.hidden = (landing && !notice.classList.contains('is-error')) || Boolean(root.querySelector('.menu-back'));
        menuBusy.delete(surface); root.removeAttribute('aria-busy');
        controls.forEach((control, i) => { if (control.isConnected) control.disabled = disabled[i]; });
      }
      if (owns && document.activeElement === document.body && activeScreen() === surface) {
        const focus = focusedControl?.isConnected ? focusedControl : [...root.querySelectorAll('[data-menu-action]')].find((button) => button.dataset.menuAction === focusAction);
        if (focus && !focus.disabled) focus.focus({ preventScroll: true });
      }
    }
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
    get pin_polls() { return t('ui.pin_polls'); },
    get hide_poll_results() { return t('ui.hide_poll_results'); },
    get market_odds() { return t('ui.market_odds'); },
    get market_late() { return t('ui.market_late'); },
    get model_odds() { return t('ui.model_odds'); },
    get ai_participant() { return t('ui.ai_participant'); },
    get odds_info() { return t('ui.odds_info'); },
    get odds_missing() { return t('ui.odds_missing'); },
    get poll_media() { return t('ui.poll_media'); },
 get widgets() { return t('ui.widgets'); },
 get visual_cards() { return t('ui.visual_cards'); },
 get widget_motion() { return t('ui.widget_motion'); },
 get player_of_year() { return t('ui.player_of_year'); },
    get milestones() { return t('ui.milestones'); },
    get target_cross_sell() { return t('ui.cross_sell'); },
    get holiday_new_year() { return t('ui.holiday_new_year'); },
    get holiday_christmas() { return t('ui.holiday_christmas'); },
    get holiday_victory_day() { return t('ui.holiday_victory_day'); },
  };

  const GAME_TOGGLE_LABELS = { CS2: 'CS2', DOTA2: 'Dota 2' };

  let settings = null;
  let adminChatID = null;
  let adminChatRevision = 0;

  async function loadSettings() {
    const revision = (loadVersions.get('settings') || 0) + 1; loadVersions.set('settings', revision);
    const screen = activeScreen();
    const personal = screen === 'settings';
    const root = document.querySelector(personal ? '#personalSettings' : screen === 'admin' ? '#adminSettingsStatus' : '#chatSettings');
    if (!root) return;
    if (!root.childElementCount && screen !== 'admin') root.append(emptyLine(t('ui.settings_loading')));
    try {
      await settingsWrite.catch(() => {});
      if (revision !== loadVersions.get('settings')) return;
      const view = personal ? 'personal' : 'summary';
      const latest = await fetchJSON('/api/miniapp/v1/me/settings?view=' + view, { signed: true, requestKey: 'settings' });
      if (revision !== loadVersions.get('settings')) return;
      if (personal) {
        settings = { personal: latest }; renderSettings(settings);
      } else {
        const chats = latest.chats || [];
        discardUnavailableDrafts(chats);
        if (screen === 'admin') {
          root.replaceChildren();
          document.querySelector('#adminSettingsOpen').hidden = !chats.length;
        } else renderAdminChatPicker(chats);
      }
    } catch (error) {
      if (revision !== loadVersions.get('settings')) return;
      if (screen === 'admin') document.querySelector('#adminSettingsOpen').hidden = true;
      root.replaceChildren(failedLine(describeFailure(error, t(personal ? 'ui.settings' : 'ui.chat_settings')), loadSettings));
    }
  }

  const languageOptions = { RU: 'ui.russian', EN: 'ui.english_name' };

  function renderSettings(data) {
    const remembered = rememberSettingsUI();
    const personal = document.querySelector('#personalSettings');
    const prefs = data.personal;
    const notifications = preferenceSections(prefs.notify, (entry, on) => patchPersonal({ notify: { kind: entry.kind, on } }), 'personal');
    personal.replaceChildren(
      settingSelect(personal, 'personal-locale', 'ui.language', prefs.locale, languageOptions, (locale) => patchPersonal({ locale })),
      editableSetting(t('ui.leaderboard_name'), prefs.nickname, (nickname) => patchPersonal({ nickname }), 'text', {
        key: 'personal-nickname', hint: t('ui.nickname_hint'), placeholder: t('ui.nickname_default'), maxLength: 40,
      }),
      editableSetting(t('ui.timezone'), prefs.timezone, (timezone) => patchPersonal({ timezone }), 'text', {
        key: 'personal-timezone', hint: t('ui.zone_hint'), deviceZone: true, placeholder: t('ui.zone_default'),
        validate: (value) => validZone(value) ? '' : t('ui.zone_invalid'),
      }),
      ...(notifications.length ? [el('h2', 'settings-heading', t('ui.personal_notify')), ...notifications] : []),
    );
    restoreSettingsUI(remembered);
    updateContextFilters();
  }

  function discardUnavailableDrafts(chats) {
    const allowed = new Set(chats.map((chat) => String(chat.id)));
    for (const key of settingDrafts.keys()) {
      const id = /^chat-(-?\d+)-/.exec(key)?.[1];
      if (id && !allowed.has(id)) settingDrafts.delete(key);
    }
    for (const key of expandedSettings.keys()) {
      const id = key.split(':')[0];
      if (id.startsWith('-') && !allowed.has(id)) expandedSettings.delete(key);
    }
  }

  function renderAdminChatPicker(chats) {
    const picker = document.querySelector('#adminChatPicker');
    const select = document.querySelector('#adminChat');
    const root = document.querySelector('#chatSettings');
    const chat = chats.find((item) => String(item.id) === adminChatID) || (adminChatID === null && chats.length === 1 ? chats[0] : null);
    picker.hidden = !chats.length || (chats.length === 1 && !!chat);
    adminChatID = chat ? String(chat.id) : null;
    const placeholder = el('option', null, t('ui.admin_select_group'));
    placeholder.value = '';
    placeholder.disabled = true;
    select.replaceChildren(placeholder, ...chats.map((item) => {
      const option = el('option', null, item.title || String(item.id));
      option.value = String(item.id);
      return option;
    }));
    select.value = adminChatID || '';
    if (!chat) {
      ++adminChatRevision;
      cancelRequest('admin-chat-settings');
      root.removeAttribute('aria-busy');
      root.replaceChildren(...(chats.length ? [] : [emptyLine(t('ui.admin_empty'))]));
    }
    else if (activeScreen() === 'admin-settings') void loadAdminChatSettings();
  }

  function unavailableGroup(error) {
    return error instanceof ForbiddenError || error instanceof RequestError && error.status === 404;
  }

  function showChatSettingsFailure(root, error) {
    const unavailable = unavailableGroup(error);
    if (unavailable) {
      const id = adminChatID;
      const select = document.querySelector('#adminChat');
      for (const option of [...select.options]) if (option.value === id) option.remove();
      discardUnavailableDrafts([...select.options].map((option) => ({ id: option.value })));
      adminChatID = null;
      select.value = '';
      document.querySelector('#adminChatPicker').hidden = select.options.length <= 1;
    }
    const message = unavailable ? t('ui.permission_changed') : describeFailure(error, t('ui.chat_settings'));
    root.replaceChildren(failedLine(message, unavailable ? loadSettings : loadAdminChatSettings));
  }

  async function loadAdminChatSettings() {
    const chatID = adminChatID;
    if (chatID === null) return;
    const root = document.querySelector('#chatSettings');
    const revision = ++adminChatRevision;
    rememberSettingsUI();
    root.setAttribute('aria-busy', 'true');
    root.replaceChildren(emptyLine(t('ui.loading_menu')));
    try {
      const chat = await fetchJSON(`/api/miniapp/v1/chats/${encodeURIComponent(chatID)}/settings`, {
        signed: true, requestKey: 'admin-chat-settings',
      });
      if (revision !== adminChatRevision) return;
      const remembered = rememberSettingsUI();
      if (String(chat.id) !== chatID) throw new Error('Unexpected group');
      root.replaceChildren(chatSettingsCard(chat));
      restoreSettingsUI(remembered);
    } catch (error) {
      if (revision === adminChatRevision) showChatSettingsFailure(root, error);
    } finally {
      if (revision === adminChatRevision) root.removeAttribute('aria-busy');
    }
  }

  const PREFERENCE_LABELS = {
    polls: 'ui.notify_section_polls',
    ai: 'ui.notify_section_ai',
    matches: 'ui.notify_section_matches',
    tournaments: 'ui.notify_section_tournaments',
    standings: 'ui.notify_section_standings',
    holidays: 'ui.notify_section_holidays',
    appearance: 'ui.notify_section_appearance',
    experimental: 'ui.notify_section_experimental',
    operations: 'ui.notify_section_operations',
    delivery: 'ui.notify_section_delivery',
    membership: 'ui.notify_section_membership',
    releases: 'ui.notify_section_releases',
  };
  const PREFERENCE_HINTS = {
    polls: 'ui.notify_hint_polls',
    ai: 'ui.notify_hint_ai',
    matches: 'ui.notify_hint_matches',
    tournaments: 'ui.notify_hint_tournaments',
    standings: 'ui.notify_hint_standings',
    holidays: 'ui.notify_hint_holidays',
    appearance: 'ui.notify_hint_appearance',
    experimental: 'ui.notify_hint_experimental',
  };

  function groupPreferences(entries, onChange) {
    const groups = new Map();
    for (const entry of entries || []) {
      const category = entry.category || 'matches';
      if (!groups.has(category)) groups.set(category, []);
      groups.get(category).push(switchRow(entry, (on) => onChange(entry, on)));
    }
    return groups;
  }

  function preferenceSections(entries, onChange, prefix) {
    return [...groupPreferences(entries, onChange)].map(([category, controls]) =>
      settingsSection(t(PREFERENCE_LABELS[category] || 'ui.notification_settings'), controls, prefix + ':' + category, false));
  }

  // Keep the native picker and let the visible value wrap on narrow screens.
  function choicePicker(select) {
    const frame = el('div', 'choice-picker');
    const value = el('span', 'choice-value');
    value.setAttribute('aria-hidden', 'true');
    const sync = () => { value.textContent = select.selectedOptions[0]?.textContent || ''; };
    select.addEventListener('change', sync);
    sync();
    frame.append(select, value);
    return frame;
  }

  function pollMediaSetting(chat, patch) {
    const box = el('div', 'poll-media-setting');
    const label = el('label', null, t('ui.poll_card_mode'));
    const select = el('select');
    select.id = 'poll-card-mode-' + chat.id; label.htmlFor = select.id;
    const keys = {NONE:'ui.media_none',PHOTO:'ui.media_photo',ANIMATION:'ui.media_animation'};
    const enabled = chat.notify?.find((entry) => entry.kind === 'poll_media')?.on;
    const motion = chat.notify?.find((entry) => entry.kind === 'widget_motion')?.on;
    const current = chat.poll_media_mode || (enabled === false ? 'NONE' : enabled && motion ? 'ANIMATION' : 'PHOTO');
    for (const mode of ['NONE','PHOTO','ANIMATION']) {
      const option = el('option', null, t(keys[mode])); option.value = mode; option.selected = mode === current; select.append(option);
    }
    const preview = el('div', 'menu-details');
    preview.setAttribute('aria-live', 'polite');
    const playback = el('p', 'field-hint', t(PREFERENCE_HINTS.polls));
    playback.id = select.id + '-playback';
    const apply = el('button', 'wide-link', t('ui.apply_media'));
    const render = () => {
      const animated = select.value === 'ANIMATION';
      playback.hidden = !animated;
      if (animated) select.setAttribute('aria-describedby', playback.id);
      else select.removeAttribute('aria-describedby');
      const withCard = select.value !== 'NONE';
      const hint = el('p', 'field-hint', t(withCard ? 'ui.media_unavailable' : 'ui.media_disabled_hint'));
      preview.replaceChildren(el('strong', null, t('ui.preview_poll')), hint);
      if (chat.preview_match_id && withCard) {
        hint.textContent = t(animated ? 'ui.media_motion_hint' : 'ui.media_preview_hint');
        const params = new URLSearchParams({tz:chat.timezone || 'Europe/Moscow',lang:chat.locale === 'EN' ? 'en' : 'ru'});
        const url = '/api/miniapp/v1/matches/' + encodeURIComponent(chat.preview_match_id) + '/card?' + params + '&motion=';
        const { image, play } = cardPreview('poll-media-preview', t('ui.preview_poll'), url + '0',
          animated ? url + '1' : null, (kind) => {
            hint.textContent = t(kind === 'animation' ? 'ui.media_still_fallback' : 'ui.media_unavailable');
          });
        preview.prepend(image);
        if (play) image.after(play);
      }
      apply.disabled = select.value === current;
    };
    trackChoice(chat, select, 'poll-media');
    select.addEventListener('change', render);
    apply.addEventListener('click', async () => {
      apply.disabled = true; select.disabled = true;
      try { await patch({poll_media_mode: select.value}); announce('ui.saved'); }
      catch (error) { settingsSaveError(box, error); apply.disabled = false; }
      finally { select.disabled = false; }
    });
    render(); box.append(label, choicePicker(select), playback, preview, apply); return box;
  }

  function oddsPolicySetting(chat, patch) {
    const box = el('div', 'poll-media-setting');
    const current = chat.odds_policy || { enabled: false, mode: 'INFO', rankings: 'BOTH', primary: 'STANDARD' };
    const enabled = el('input');
    enabled.type = 'checkbox';
    enabled.checked = current.enabled;
    trackChoice(chat, enabled, 'odds-enabled');
    const enabledLabel = el('label', 'setting-row', t('ui.odds_enabled'));
    enabledLabel.append(enabled);
    const help = el('p', 'field-hint');
    help.setAttribute('aria-live', 'polite');
    function choice(key, labelKey, labels, selected) {
      const select = el('select');
      select.id = key + '-' + chat.id;
      const label = el('label', null, t(labelKey));
      label.htmlFor = select.id;
      for (const [value, text] of Object.entries(labels)) {
        const option = el('option', null, t(text));
        option.value = value;
        option.selected = value === selected;
        select.append(option);
      }
      trackChoice(chat, select, key);
      return [label, select];
    }
    const [modeLabel, mode] = choice('odds-mode', 'ui.odds_publication', {
      INSTANT: 'ui.odds_mode_INSTANT', WAIT: 'ui.odds_mode_WAIT', INFO: 'ui.odds_mode_INFO', LATE: 'ui.odds_mode_LATE', SEPARATE: 'ui.odds_mode_SEPARATE',
    }, current.mode);
    const [rankingLabel, ranking] = choice('odds-ranking', 'ui.odds_rankings', {
      BOTH: 'ui.odds_rank_BOTH', STANDARD: 'ui.odds_rank_STANDARD', ODDS: 'ui.odds_rank_ODDS',
    }, current.rankings === 'BOTH' ? 'BOTH' : current.primary);
    const modeHelp = { INSTANT: 'ui.odds_help_INSTANT', WAIT: 'ui.odds_help_WAIT', INFO: 'ui.odds_help_INFO', LATE: 'ui.odds_help_LATE', SEPARATE: 'ui.odds_help_SEPARATE' };
    const apply = el('button', 'wide-link', t('ui.odds_save'));
    const controls = [enabled, mode, ranking];
    const render = () => {
      help.textContent = t(modeHelp[mode.value]);
      apply.disabled = controls.every((field) => fieldValue(field) === field.dataset.savedValue);
    };
    for (const field of controls) field.addEventListener('change', render);
    apply.addEventListener('click', async () => {
      apply.disabled = true;
      for (const field of controls) field.disabled = true;
      const both = ranking.value === 'BOTH';
      try {
        await patch({ odds_policy: {
          enabled: enabled.checked, mode: mode.value, rankings: both ? 'BOTH' : 'SINGLE',
          primary: both ? current.primary : ranking.value,
        } });
        announce('ui.saved');
      } catch (error) {
        settingsSaveError(box, error);
      } finally {
        for (const field of controls) field.disabled = false;
        render();
      }
    });
    render();
    const presets = el('details');
    presets.append(el('summary', null, t('ui.odds_presets')));
    const example = el('p', 'field-hint');
    example.setAttribute('aria-live', 'polite');
    const confirm = el('button', 'odds-confirm', t('ui.odds_apply'));
    confirm.disabled = true;
    let selected = '';
    const options = [
      ['points', 'ui.odds_preset_points', 'ui.odds_example_points'],
      ['info', 'ui.odds_preset_info', 'ui.odds_example_info'],
      ['dual', 'ui.odds_preset_dual', 'ui.odds_example_dual'],
      ['contest', 'ui.odds_preset_contest', 'ui.odds_example_contest'],
    ].map(([key, title, description]) => {
      const option = el('button', 'odds-option', t(title));
      option.setAttribute('aria-pressed', 'false');
      option.addEventListener('click', () => {
        selected = key;
        options.forEach((item) => item.setAttribute('aria-pressed', String(item === option)));
        example.textContent = t(description) + ' ' + t('ui.odds_effective');
        confirm.disabled = false;
      });
      return option;
    });
    confirm.addEventListener('click', async () => {
      if (!selected || confirm.disabled) return;
      for (const item of [...options, confirm]) item.disabled = true;
      try {
        await patch({ odds_preset: selected });
        announce('ui.saved');
      } catch (error) {
        settingsSaveError(box, error);
      } finally {
        for (const item of [...options, confirm]) item.disabled = false;
      }
    });
    presets.append(...options, example, confirm);
    box.append(presets);
    box.append(enabledLabel, modeLabel, choicePicker(mode), help, rankingLabel, choicePicker(ranking), el('p', 'field-hint', t('ui.odds_future')), apply);
    return box;
  }

  function groupMenuButton(chat, label, callback) {
    const button = el('button', 'wide-link group-action', t(label));
    button.dataset.settingsControl = 'chat-' + chat.id + ':' + callback;
    button.addEventListener('click', () => {
      if (!button.isConnected || adminChatID !== String(chat.id) || activeScreen() !== 'admin-settings') return;
      const menuAction = callback.startsWith('admin:group:') ? { callback } : { chat_id: Number(chat.id), callback };
      showScreen('admin', { deeper: true, menuAction });
    });
    return button;
  }

  function chatSettingsCard(chat) {
    const card = el('article', 'chat-editor');
    card.dataset.owner = 'chat-' + chat.id;
    card.setAttribute('aria-label', chat.title || t('ui.untitled'));
    if (document.querySelector('#adminChatPicker').hidden) card.append(el('h2', 'chat-editor-title', chat.title || t('ui.untitled')));
    const surveys = [];
    if (chat.can_start_setup) {
      const entry = el('section', 'setup-entry');
      entry.append(groupMenuButton(chat, 'ui.admin_setup', 'ask:pick:0'), el('p', 'field-hint', t('ui.admin_setup_hint')));
      surveys.push(entry);
    }
    surveys.push(groupMenuButton(chat, 'ui.admin_single_poll', 'cfg:survey'));
    const patch = (body) => patchChat(chat.id, body);
    const language = settingSelect(card, 'language-' + chat.id, 'ui.language', chat.locale, languageOptions, (locale) => patch({ locale }));
    const stream = settingSelect(card, 'stream-language-' + chat.id, 'ui.stream_language', chat.stream_language || chat.locale, languageOptions,
      (stream_language) => patch({ stream_language }));
    const zone = editableSetting(t('ui.timezone'), chat.timezone, (timezone) => patch({ timezone }), 'text', {
      key: 'chat-' + chat.id + '-timezone', required: true, hint: t('ui.chat_zone_hint'), validate: (value) => validZone(value) ? '' : t('ui.zone_invalid'),
    });
    const topic = editableSetting(t('ui.prediction_topic'), chat.default_topic_id, (value) => patch({ default_topic_id: value === '' ? 0 : Number(value) }), 'number', {
      key: 'chat-' + chat.id + '-topic', hint: t('ui.topic_hint'), validate: (value) => (value === '' || Number.isSafeInteger(Number(value)) && Number(value) >= 0) ? '' : t('ui.topic_invalid'),
    });
    const topTier = settingSelect(card, 'tier-' + chat.id, 'ui.default_tournaments', chat.top_tier_only ? 'top' : 'all',
      { all: 'ui.all', top: 'ui.top_tier_only' }, (value) => patch({ top_tier_only: value === 'top' }));
    const publication = switchRow({ kind: 'publication', on: chat.publish_matches_immediately }, (on) => patch({ publish_matches_immediately: on }), t('ui.publication_immediate'));
    const resultFormat = settingSelect(card, 'result-format-' + chat.id, 'ui.result_format', chat.result_plain_text ? 'text' : 'table',
      { table: 'ui.result_table', text: 'ui.result_text' }, (value) => patch({ result_plain_text: value === 'text' }));
    const matchUpdates = switchRow({ kind: 'match-updates', on: chat.match_updates_immediate !== false }, (on) => patch({match_updates_immediate: on}), t('ui.match_updates'));
    const exactTiebreak = switchRow({ kind: 'exact-tiebreak', on: chat.exact_tiebreak === true }, (on) => patch({ exact_tiebreak: on }), t('ui.exact_tiebreak'));
    const quietSilent = switchRow({ kind: 'quiet-silent', on: chat.quiet_silent === true }, (on) => patch({ quiet_silent: on }), t('ui.quiet_silent'));
    const aiRanked = switchRow({ kind: 'ai-ranked', on: chat.ai_benchmark_ranked === true }, (on) => patch({ai_benchmark_ranked: on}), t('ui.ai_ranked'));
    const scales = {
      current: 'ui.scoring_mode_current', distance: 'ui.scoring_mode_distance', exact: 'ui.scoring_mode_exact', series: 'ui.scoring_mode_series',
    };
    const scoring = settingSelect(card, 'scoring-mode-' + chat.id, 'ui.scoring_mode', chat.points_mode || 'current', scales,
      (value) => patch({ points_mode: value }));
    const scopes = chat.points_scopes || [];
    const gameScales = new Map(scopes.filter(s => !s.event).map(s => [s.game, s.mode]));
    const overrides = scopes.map(({ game, event, name, mode }) => {
      const parent = (event && gameScales.get(game)) || chat.points_mode || 'current';
      const label = event ? gameLabel(game) + ' · ' + name : gameLabel(game);
      return settingSelect(card, 'scale-' + chat.id + '-' + (event || game), 'ui.scoring_mode', mode || 'inherit',
        { inherit: 'ui.scale_inherit', ...scales }, value => patch({ points_scope: { game, event, mode: value } }),
        label, t(scales[parent]));
    });
    const notificationMode = settingSelect(card, 'notification-mode-' + chat.id, 'ui.notification_mode', String(chat.notification_mode ?? 0), {
      0: 'ui.notification_mode_0', 1: 'ui.notification_mode_1', 2: 'ui.notification_mode_2', 3: 'ui.notification_mode_3',
    }, (value) => patch({ notification_mode: Number(value) }));
    const eventTable = settingSelect(card, 'event-table-' + chat.id, 'ui.event_table', String(chat.event_table_mode ?? 0), {
      0: 'ui.event_table_0', 1: 'ui.event_table_1', 2: 'ui.event_table_2', 3: 'ui.event_table_3',
    }, (value) => patch({ event_table_mode: Number(value) }));
    const leaderboard = el('div', 'setting-row setting-select');
    const leaderboardLabel = el('label', null, t('ui.participants_in_match_results'));
    const leaderboardSelect = el('select'); leaderboardSelect.id = 'leaderboard-size-' + chat.id; leaderboardLabel.htmlFor = leaderboardSelect.id;
    for (const size of [5, 10, 15, -1]) {
      const option = el('option', null, size === -1 ? t('ui.all_multiple_messages_in_large_chats') : String(size));
      option.value = String(size); option.selected = size === (chat.result_leaderboard_size || 5); leaderboardSelect.append(option);
    }
    leaderboardSelect.addEventListener('change', async () => {
      leaderboardSelect.disabled = true;
      try { await patch({ result_leaderboard_size: Number(leaderboardSelect.value) }); announce('ui.saved'); }
      catch (error) { leaderboardSelect.value = String(chat.result_leaderboard_size || 5); settingsSaveError(card, error); }
      finally { leaderboardSelect.disabled = false; }
    });
    leaderboard.append(leaderboardLabel, leaderboardSelect);
    const gameControls = [];
    for (const game of chat.games) {
      const label = GAME_TOGGLE_LABELS[game.game] || game.game;
      if (!game.enabled) {
        gameControls.push(switchRow({ kind: game.game, on: false }, () => patch({ game: { game: game.game, enabled: true } }), label));
        continue;
      }
      const review = el('button', 'setting-row');
      review.append(el('strong', null, label), el('span', 'setting-value', t('ui.game_disable_review')));
      review.addEventListener('click', () => {
        if (!review.isConnected || adminChatID !== String(chat.id)) return;
        showScreen('admin', { deeper: true, menuAction: { chat_id: Number(chat.id), callback: 'cfg:games:review:' + game.game } });
      });
      gameControls.push(review, switchRow({ kind: game.game + ':auto', on: game.auto_subscribe },
        (on) => patch({ game: { game: game.game, auto_subscribe: on } }), label + t('ui.auto_subscribe_to_top_tier_tournaments')));
    }
    const grouped = groupPreferences((chat.notify || []).filter((entry) => !['model_odds', 'market_odds', 'market_late', 'poll_media'].includes(entry.kind)), (entry, on) => patch({ notify: { kind: entry.kind, on } }));
    const categorySection = (category, extra = []) => !extra.length && !grouped.get(category)?.length ? null : settingsSection(t(PREFERENCE_LABELS[category] || 'ui.notification_settings'),
      [...(grouped.get(category) || []), ...extra, el('p', 'field-hint', t(PREFERENCE_HINTS[category]))], chat.id + ':' + category, false);
    const presetKeys={minimal:'ui.preset_minimal',basic:'ui.preset_basic',all:'ui.preset_all',custom:'ui.preset_custom'};
    const presets = groupMenuButton(chat, 'ui.notification_presets', 'cfg:presets');
    presets.textContent += ' · ' + t(presetKeys[chat.notify_preset] || presetKeys.custom);
    const yearPreview = el('div');
    yearPreview.append(groupMenuButton(chat, 'ui.year_preview', 'cfg:year:'), el('p', 'field-hint', t('ui.year_hint')));
    const appearance = [language];
    if (hasCS2(chat)) {
      appearance.push(settingSelect(card, 'team-flags-' + chat.id, 'ui.team_flags_cs2', chat.prefer_hltv_flags ? 'hltv' : 'provider',
        { provider: 'ui.provider', hltv: 'ui.hltv_label' }, (value) => patch({ prefer_hltv_flags: value === 'hltv' })),
        el('p', 'field-hint', t('ui.other_games_always_use_the_match_provider')));
    }
    const previewOptions = new Map((chat.notify || []).map((entry) => [entry.kind, entry]));
    const oddsControls = [oddsPolicySetting(chat, patch)];
    for (const kind of ['model_odds', 'market_odds', 'market_late']) {
      const entry = previewOptions.get(kind);
      if (!entry || (kind === 'model_odds' && !(chat.games || []).some((g) => g.enabled && ['CS2', 'DOTA2'].includes(g.game))) || (kind === 'market_late' && !previewOptions.get('market_odds')?.on)) continue;
      oddsControls.push(switchRow(entry, (on) => patch({ notify: { kind, on } })));
    }
    oddsControls.push(el('p', 'field-hint', t('ui.odds_preview_help')));
    const section = (key, title, controls) => settingsSection(t(title), controls, chat.id + ':' + key, false);
    card.append(
      section('games', 'ui.game_settings', [topTier, publication, ...gameControls]),
      section('polls', 'ui.poll_settings', [
        scoring, el('p', 'field-hint', t('ui.scoring_hint')),
        overrides.length && section('scales', 'ui.scale_scopes', [el('p', 'field-hint', t('ui.scale_help')), ...overrides]),
        exactTiebreak, pollMediaSetting(chat, patch),
        ...(grouped.get('polls') || []), el('p', 'field-hint', t('ui.poll_options_hint')),
        categorySection('ai', [aiRanked]), section('odds', 'ui.odds_section', oddsControls),
      ]),
      section('appearance-root', 'ui.appearance_settings', [...appearance, categorySection('appearance'), categorySection('experimental')]),
      section('notify', 'ui.notification_settings', [
        presets, section('time', 'ui.admin_timing', [zone, topic, stream]),
        settingsSection(t('ui.quiet_hours') + ' · ' + quietText(chat), [
          quietSetting(chat, patch), quietSilent, el('p', 'field-hint', t('ui.quiet_scope_hint')),
        ], chat.id + ':notify:quiet', false),
        matchUpdates, categorySection('matches'), categorySection('tournaments'), categorySection('standings', [yearPreview]), categorySection('holidays'),
      ]),
      section('surveys', 'ui.surveys', surveys),
      groupMenuButton(chat, 'ui.admin_members', 'cfg:section:access'),
      section('results', 'ui.result_settings', [
        notificationMode, el('p', 'field-hint', t('ui.notification_mode_help')), resultFormat, leaderboard, eventTable,
        groupMenuButton(chat, 'ui.result_lists', 'cfg:result_lists'),
        groupMenuButton(chat, 'ui.menu_group', 'admin:group:' + Number(chat.id).toString(36)),
      ]),
    );
    return card;
  }

  /** hasCS2 reports whether a chat follows Counter-Strike, which is the
   * only game HLTV has an answer for. */
  function hasCS2(chat) {
    return (chat.games || []).some((g) => g.game === 'CS2' && g.enabled);
  }

  function quietText(chat) {
    const from = quietTime(chat.quiet_from), to = quietTime(chat.quiet_to);
    return from && to && from !== to ? from + '–' + to : t('ui.not_set');
  }

  function settingSelect(card, id, labelKey, current, choices, write, labelText, inherited) {
    const row = el('div', 'setting-row setting-select');
    const label = el('label', null, labelText || t(labelKey));
    const select = el('select');
    select.id = id;
    label.htmlFor = id;
    for (const [value, key] of Object.entries(choices)) {
      const option = el('option', null, value === 'inherit' && inherited ? t(key) + ' · ' + inherited : t(key));
      option.value = value;
      option.selected = value === current;
      select.append(option);
    }
    const picker = choicePicker(select);
    select.addEventListener('change', async () => {
      select.disabled = true;
      try { await write(select.value); current = select.value; announce('ui.saved'); }
      catch (error) {
        select.value = current;
        picker.querySelector('.choice-value').textContent = select.selectedOptions[0]?.textContent || '';
        settingsSaveError(card, error);
      } finally { select.disabled = false; restoreSettingControl(select.dataset.settingsControl); }
    });
    row.append(label, picker);
    return row;
  }

  /** switchRow is a boolean. It flips on screen at once and flips back if
   * the write fails: a control that lies about what was saved is worse
   * than a slow one. */
  function switchRow(entry, write, labelOverride) {
    const row = el('button', 'setting-row setting-toggle' + (entry.on ? ' is-on' : ''));
    row.setAttribute('role', 'switch');
    row.setAttribute('aria-checked', String(Boolean(entry.on)));
    row.append(el('strong', null, labelOverride || NOTIFY_LABELS[entry.kind] || entry.kind));
    const knob = el('i', 'setting-switch'); knob.setAttribute('aria-hidden', 'true'); row.append(knob);
    row.addEventListener('click', async () => {
      if (row.disabled) return;
      row.disabled = true;
      const next = !row.classList.contains('is-on');
      row.classList.toggle('is-on', next);
      row.setAttribute('aria-checked', String(next));
      haptic();
      try {
        await write(next);
        announce('ui.saved');
      } catch (error) {
        row.classList.toggle('is-on', !next);
        row.setAttribute('aria-checked', String(!next));
        settingsSaveError(row.parentElement, error);
      } finally { row.disabled = false; restoreSettingControl(row.dataset.settingsControl); }
    });
    return row;
  }

  function restoreSettingControl(key) {
    if (!key || document.activeElement !== document.body) return;
    const screen = document.querySelector('.screen.is-active');
    if (!['settings', 'admin-settings'].includes(screen?.dataset.screen)) return;
    [...screen.querySelectorAll('[data-settings-control]')].find((control) => control.dataset.settingsControl === key)?.focus({ preventScroll: true });
  }

  function saveFailureText(error) {
    if (error instanceof RequestError && error.status === 400) return t('ui.validation_failed');
    if (error instanceof ForbiddenError || error instanceof UnauthenticatedError) return describeFailure(error, t('ui.settings'));
    return t('ui.couldn_t_save_the_setting_try_again');
  }

  function settingsSaveError(container, error) {
    if (!container?.isConnected) return;
    let notice = container.querySelector('.settings-error');
    if (!notice) { notice = el('p', 'settings-error'); notice.setAttribute('role', 'alert'); container.append(notice); }
    notice.textContent = saveFailureText(error);
    announce('ui.couldn_t_save_the_setting_try_again', true);
  }

  let settingsWrite = Promise.resolve();
  function queueSettingsWrite(write) {
    const next = settingsWrite.catch(() => {}).then(() => {
      if (revoked) throw new UnauthenticatedError();
      return write();
    });
    settingsWrite = next;
    return next;
  }

  function patchPersonal(body) {
    loadVersions.set('settings', (loadVersions.get('settings') || 0) + 1);
    return queueSettingsWrite(async () => {
      const personal = await fetchJSON('/api/miniapp/v1/me/settings?view=personal', { signed: true, method: 'PATCH', body });
      if (revoked) return;
      settings = { personal };
      i18n.setLocale(personal.locale);
      renderSettings(settings);
      if (body.locale) await refresh();
    });
  }

  function patchChat(chatID, body) {
    const epoch = screenEpoch;
    const current = () => epoch === screenEpoch && activeScreen() === 'admin-settings' && String(chatID) === adminChatID && !revoked && !suspended;
    loadVersions.set('settings', (loadVersions.get('settings') || 0) + 1);
    return queueSettingsWrite(async () => {
      if (!current()) return;
      const root = document.querySelector('#chatSettings');
      try {
        const updated = await fetchJSON(`/api/miniapp/v1/chats/${chatID}/settings`, { signed: true, method: 'PATCH', body });
        if (!current()) return;
        ++adminChatRevision;
        cancelRequest('admin-chat-settings');
        root.removeAttribute('aria-busy');
        const remembered = rememberSettingsUI();
        if (String(updated.id) !== String(chatID)) {
          const error = new Error('Unexpected group');
          showChatSettingsFailure(root, error);
          throw error;
        }
        root.replaceChildren(chatSettingsCard(updated));
        restoreSettingsUI(remembered);
      } catch (error) {
        if (unavailableGroup(error) && current()) {
          ++adminChatRevision;
          cancelRequest('admin-chat-settings');
          root.removeAttribute('aria-busy');
          showChatSettingsFailure(root, error);
        }
        throw error;
      }
    });
  }

  // --- navigation -----------------------------------------------------

  const screens = [...document.querySelectorAll('.screen')];
  const navButtons = [...document.querySelectorAll('[data-target]')];
  let unavailableLaunch = false;
  const screenStack = [];
  const screenScroll = new Map();
  const parentTab = { favorites: 'profile', schedule: 'dashboard', playoffs: 'results', comparison: 'results', duels: 'results', history: 'results', achievements: 'profile', settings: 'profile', admin: 'profile', 'admin-settings': 'profile', help: 'profile' };

  function activeScreen() { return screens.find((screen) => screen.classList.contains('is-active'))?.dataset.screen || 'dashboard'; }

  function goBack() {
    if (activeSheet) { closeSheet(); return; }
    if (revoked || suspended || document.querySelector('main').hidden) return;
    const current = activeScreen();
    if (returnInMenu(current)) return;
    if (current === 'menu' && !screenStack.length && document.querySelector('#menuDirectory').hidden) {
      showDirectory();
      return;
    }
    showScreen(screenStack.pop() || parentTab[current] || 'dashboard', { back: true });
  }

  function updateContextFilters() {
    const wrap = document.querySelector('#filterBar');
    const current = activeScreen();
    const chatLabel = current === 'schedule' ? 'ui.personal_subscriptions' : current === 'favorites' ? 'ui.favorites_choose' : 'ui.all_chats';
    setText('#chatRail button[data-chat-id=""] span', t(chatLabel));
    const gameButton = document.querySelector('#gameRailRow');
    const chatButton = document.querySelector('#chatRailRow');
    const year = current === 'achievements' && !document.querySelector('[data-award-panel="year"]').hidden;
    const chatOnly = current === 'favorites' || current === 'duels' || year;
    gameButton.hidden = chatOnly || !document.querySelector('#gameRail button');
    chatButton.hidden = !document.querySelector('#chatRail button');
    for (const [button, rail, label, active] of [
      [gameButton, '#gameRail', 'ui.game', scope.game],
      [chatButton, '#chatRail', 'ui.chat', scope.chat],
    ]) {
      const selection = document.querySelector(rail + ' [aria-pressed="true"] span')?.textContent || '';
      button.querySelector('span').textContent = selection;
      button.setAttribute('aria-label', t(label) + ' · ' + selection);
      button.classList.toggle('is-filtered', Boolean(active));
    }
    const scoped = chatOnly || ['dashboard', 'analytics', 'schedule', 'results', 'playoffs', 'comparison', 'history', 'achievements', 'profile'].includes(current);
    wrap.hidden = document.querySelector('main').hidden || !scoped || (chatButton.hidden && gameButton.hidden);
  }

  function showScreen(name, { deeper = false, back = false, menuAction } = {}) {
    if (!screens.some((screen) => screen.dataset.screen === name)) name = 'dashboard';
    const current = activeScreen();
    const success = document.querySelector('#appStatus:not(.is-error)');
    if (current !== name && success) {
      clearTimeout(statusTimer);
      success.hidden = true;
    }
    screenScroll.set(current, window.scrollY);
    if (deeper && current !== name) screenStack.push(current);
    else if (!deeper && !back) screenStack.length = 0;
    document.documentElement.dataset.screen = name;
    for (const screen of screens) {
      const active = screen.dataset.screen === name;
      screen.classList.toggle('is-active', active);
      screen.classList.remove('is-entering', 'from-back');
      if (!active) continue;
      void screen.offsetWidth;
      screen.classList.add('is-entering');
      if (back) screen.classList.add('from-back');
    }
    const isTab = (screen) => navButtons.some((button) => button.dataset.target === screen);
    const selectedTab = isTab(name) ? name : [...screenStack].reverse().find(isTab) || parentTab[name];
    for (const button of navButtons) {
      const active = button.dataset.target === selectedTab;
      button.classList.toggle('active', active);
      if (active) button.setAttribute('aria-current', 'page'); else button.removeAttribute('aria-current');
    }
    updateContextFilters(); requestAnimationFrame(updateTableHints);
    if (name === 'history') updateHistoryFilter();
    window.scrollTo({ top: deeper ? 0 : screenScroll.get(name) || 0, behavior: 'auto' });
    if (current !== name) {
      const heading = screens.find((screen) => screen.dataset.screen === name)?.querySelector('h1');
      if (heading) { heading.tabIndex = -1; heading.focus({ preventScroll: true }); }
      haptic();
    }
    syncBackButton(name);
    if (current !== name && document.querySelector('#app').dataset.state === 'ready') {
      cancelScreenReads({ keepDashboard: true });
      loadScreenData(name, { revalidateSettings: true, menuAction });
    }
  }

  function syncBackButton(name) {
    const inline = document.querySelector('#appBack');
    const subpage = name === 'menu' && document.querySelector('#menuDirectory')?.hidden;
    if (inline) inline.hidden = document.querySelector('main').hidden ||
      (!subpage && !screenStack.length && !parentTab[name] && name !== 'profile');
    const back = tg?.BackButton; if (!back) return;
    try { if (document.querySelector('main').hidden || (!activeSheet && name === 'dashboard' && !screenStack.length)) back.hide(); else back.show(); }
    catch (_) { /* The in-app button remains available. */ }
  }

  // --- filters and sheet ----------------------------------------------

  document.querySelector('#exportSchedule')?.addEventListener('click', downloadSchedule);

  let activeSheet = null;

  function closeSheet(restoreFocus = true) {
    if (!activeSheet) return;
    const { backdrop, trigger } = activeSheet;
    activeSheet = null;
    backdrop.hidden = true;
    document.querySelector('#app').inert = false;
    document.body.style.overflow = '';
    trigger.setAttribute('aria-expanded', 'false');
    if (restoreFocus) trigger.focus({ preventScroll: true });
    syncBackButton(activeScreen());
  }

  function showSheet(backdrop, trigger, first) {
    if (revoked || suspended || activeSheet) return;
    activeSheet = { backdrop, trigger };
    backdrop.hidden = false;
    document.querySelector('#app').inert = true;
    document.body.style.overflow = 'hidden';
    trigger.setAttribute('aria-expanded', 'true');
    const dialog = backdrop.querySelector('#scopeDialog, #historyFilterDialog');
    dialog.scrollTop = 0;
    (first || dialog).focus({ preventScroll: true });
    if (first) first.scrollIntoView({ block: 'nearest' });
    syncBackButton(activeScreen());
    haptic('impact');
  }

  function showHistoryFilter() {
    const trigger = document.querySelector('#filterButton');
    const select = document.querySelector('#filterResult');
    select.value = historyResult;
    showSheet(document.querySelector('#sheetBackdrop'), trigger, select);
  }

  function updateHistoryFilter() {
    const button = document.querySelector('#filterButton');
    button.classList.toggle('is-filtered', Boolean(historyResult));
    const select = document.querySelector('#filterResult');
    select.value = historyResult;
    const outcome = select.selectedOptions[0]?.textContent;
    button.querySelector('span').textContent = historyResult ? outcome : t('ui.outcome');
    button.setAttribute('aria-label', historyResult ? t('ui.history_res', outcome) : t('ui.outcome'));
  }

  function filterChatNames() {
    const query = document.querySelector('#chatSearch').value.toLocaleLowerCase(i18n.tag).trim();
    const options = [...document.querySelectorAll('#chatRail button')];
    for (const option of options) {
      const label = option.querySelector('span').textContent.toLocaleLowerCase(i18n.tag);
      option.hidden = Boolean(query) && (!option.dataset.chatId || !label.includes(query));
    }
    document.querySelector('#emptySearch').hidden = !query || options.some((option) => !option.hidden);
  }

  function showScope(game) {
    const trigger = document.querySelector(game ? '#gameRailRow' : '#chatRailRow');
    document.querySelector('#scopeTitle').textContent = t(game ? 'ui.scope_game' : 'ui.scope_chat');
    const games = document.querySelector('#gameRail'), chats = document.querySelector('#chatRail');
    games.hidden = !game;
    chats.hidden = game;
    const search = document.querySelector('#chatSearch');
    search.value = '';
    search.hidden = game || chats.childElementCount < 8;
    filterChatNames();
    document.querySelector('#clearScope').hidden = !scopeIsNarrowed();
    const selected = (game ? games : chats).querySelector('[aria-pressed="true"]');
    showSheet(document.querySelector('#scopeBackdrop'), trigger, selected);
  }

  function initSheets() {
    const button = document.querySelector('#filterButton');
    button.setAttribute('aria-controls', 'historyFilterDialog');
    button.setAttribute('aria-haspopup', 'dialog');
    button.setAttribute('aria-expanded', 'false');
    button.addEventListener('click', showHistoryFilter);
    document.querySelector('#applyFilters').addEventListener('click', () => {
      historyResult = document.querySelector('#filterResult').value;
      updateHistoryFilter();
      closeSheet();
      void loadHistory();
    });
    document.querySelector('#gameRailRow').addEventListener('click', () => showScope(true));
    document.querySelector('#chatRailRow').addEventListener('click', () => showScope(false));
    document.querySelector('#chatSearch').addEventListener('input', filterChatNames);
    document.querySelector('#clearScope').addEventListener('click', () => setScope('', null));
    for (const close of document.querySelectorAll('#closeSheet, #closeScope')) close.addEventListener('click', () => closeSheet());
    for (const backdrop of document.querySelectorAll('.sheet-backdrop')) {
      backdrop.addEventListener('click', (event) => { if (event.target === backdrop) closeSheet(); });
    }
    document.addEventListener('keydown', (event) => {
      if (!activeSheet) {
        if (event.key === 'Escape' && !document.querySelector('#appBack').hidden) {
          event.preventDefault();
          goBack();
        }
        return;
      }
      if (event.key === 'Escape') { event.preventDefault(); closeSheet(); return; }
      if (event.key !== 'Tab') return;
      const focusable = [...activeSheet.backdrop.querySelectorAll('button, select, input, a[href]')]
        .filter((control) => !control.disabled && control.getClientRects().length);
      const first = focusable[0], last = focusable[focusable.length - 1];
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus(); }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus(); }
    });
  }

  // --- boot -----------------------------------------------------------

  const systemTheme = window.matchMedia('(prefers-color-scheme: light)');
  const themePicker = document.querySelector('#themePicker');
  const themeStorageKey = 'predictor.theme';
  try {
    themePicker.value = localStorage.getItem(themeStorageKey) || 'auto';
  } catch (_) {
    // The preference remains usable for this session when storage is disabled.
  }
  if (!themePicker.value) themePicker.value = 'auto';

  function syncTheme() {
    const preference = themePicker.value;
    const scheme = preference === 'auto' ? tg?.colorScheme || (systemTheme.matches ? 'light' : 'dark') : preference;
    const root = document.documentElement;
    root.dataset.telegramScheme = scheme;

    const palette = getComputedStyle(root);
    document.querySelector('meta[name="theme-color"]').content = palette.getPropertyValue('--bg').trim();
    for (const [method, token] of [
      ['setHeaderColor', '--bg'],
      ['setBackgroundColor', '--bg'],
      ['setBottomBarColor', '--bg-elev'],
    ]) {
      try {
        tg?.[method]?.(palette.getPropertyValue(token).trim());
      } catch (_) {
        // Telegram clients support these methods independently.
      }
    }
  }

  function init() {
    initTelegram();
    window.addEventListener('resize', updateTableHints);
    if (window.ResizeObserver) {
      const nav = document.querySelector('.bottom-nav');
      new ResizeObserver(() => {
        if (nav.offsetHeight) document.documentElement.style.setProperty('--measured-nav-height', nav.offsetHeight + 'px');
      }).observe(nav, { box: 'border-box' });
    }
    document.querySelector('#appBack').addEventListener('click', goBack);
    document.querySelector('#feedbackOpen').addEventListener('click', () => { showScreen('menu', { deeper: true, menuAction: { callback: 'me:feedback' } }); });
    document.querySelector('#oddsContestsOpen').addEventListener('click', () => openBotMenu({ callback: 'lines:' + (Number(scope.chat) < 0 ? Number(scope.chat).toString(36) : '0') + ':0' }));
    document.querySelector('#botOpen').addEventListener('click', () => openBotMenu({}));
    document.querySelector('#adminChat').addEventListener('change', (event) => {
      adminChatID = event.target.value || null;
      void loadAdminChatSettings();
    });
    for (const tab of competitionChoices) tab.addEventListener('click', () => {
      if (menuBusy.has('duels')) return;
      selectCompetition(tab.dataset.competition);
      document.querySelector('#duelsSurface').replaceChildren();
      void loadMenu({}, 'duels');
    });
    document.querySelector('#favoritesHome').addEventListener('click', () => {
      document.querySelector('#favoriteSearch').reset();
      void loadMenu({}, 'favorites');
    });
    document.querySelector('#favoriteSearch').addEventListener('submit', (event) => {
      event.preventDefault();
      const search = document.querySelector('#favoriteName').value.trim();
      if (!search) return;
      const group = Number(scope.chat) < 0 ? Number(scope.chat).toString(36) : '0';
      void loadMenu({ callback: 'fav:list:m:' + group + ':0', search }, 'favorites');
    });
    document.querySelector('#duelsHome').addEventListener('click', () => { void loadMenu({}, 'duels'); });
    document.querySelector('#adminHome').addEventListener('click', () => loadScreenData('admin'));
    document.querySelector('#menuHome').addEventListener('click', showDirectory);
    themePicker.addEventListener('change', () => {
      try {
        localStorage.setItem(themeStorageKey, themePicker.value);
      } catch (_) {
        // The current selection still applies.
      }
      syncTheme();
    });
    systemTheme.addEventListener?.('change', syncTheme);
    syncTheme();
    try {
      tg?.onEvent?.('themeChanged', syncTheme);
    } catch (_) {
      /* nothing to sync on a plain browser */
    }
    try {
      // One step back, to wherever this screen was opened from.
      tg?.BackButton?.onClick?.(goBack);
    } catch (_) {
      /* older clients have no BackButton */
    }

    for (const button of navButtons) button.addEventListener('click', () => {
      const destination = button.dataset.target;
      if (destination === activeScreen()) {
        if (destination === 'menu' && document.querySelector('#menuDirectory').hidden) showDirectory();
        window.scrollTo({ top: 0 });
        return;
      }
      showScreen(destination, { deeper: destination === 'profile' && parentTab[activeScreen()] !== 'profile' });
    });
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
    for (const button of insightButtons) button.addEventListener('click', () => {
      if (insightSection === button.dataset.insight) return;
      haptic();
      showInsights(button.dataset.insight);
    });
    for (const tab of document.querySelectorAll('[data-award]')) tab.addEventListener('click', () => {
      if (tab.getAttribute('aria-pressed') === 'true') return;
      haptic();
      selectPanel('award', tab.dataset.award);
      updateContextFilters();
    });
    initSheets();

    document.addEventListener('visibilitychange', () => document.hidden ? suspend() : resume());
    window.addEventListener('pagehide', suspend);
    window.addEventListener('pageshow', resume);
    try {
      tg?.onEvent?.('deactivated', suspend);
      tg?.onEvent?.('activated', resume);
    } catch (_) { /* Browser visibility events still work. */ }
    const launch = params.get('screen') || 'dashboard';
    unavailableLaunch = !screens.some((screen) => screen.dataset.screen === launch);
    showScreen(launch);
    void loadDashboard();
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
