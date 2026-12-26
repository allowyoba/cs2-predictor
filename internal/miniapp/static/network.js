(() => {
  'use strict';

  const tg = window.Telegram?.WebApp;
  const i18n = window.PredictorI18n;

  /**
   * fetchJSON bounds requests and returns failures to the caller. Personal requests
   * carry Telegram's signed launch data; there's no separate stored token.
   */
  const launch = tg?.initData;
  const requestsInFlight = new Map();
  let generation = 0;
  function cancelRequest(requestKey) {
    requestsInFlight.get(requestKey)?.controller.abort();
  }

  function invalidateSession() {
    generation++;
    for (const { controller } of requestsInFlight.values()) controller.abort();
    requestsInFlight.clear();
  }

  function fetchJSON(path, { timeoutMs = 6000, signed = false, method = 'GET', body, requestKey, download = false } = {}) {
    // Only share an unfinished read for the same screen and complete query.
    const query = method === 'GET' && requestKey && !download && signed && launch && tg?.initData === launch ? path : null;
    const ongoing = requestsInFlight.get(requestKey);
    if (query && ongoing?.query === query && !ongoing.controller.signal.aborted) return ongoing.promise;
    const controller = new AbortController();
    const epoch = generation;
    function verify() {
      if (controller.signal.aborted || generation !== epoch) throw new DOMException('Request aborted', 'AbortError');
      if (signed && (!launch || tg?.initData !== launch)) throw new UnauthenticatedError();
    }
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    if (requestKey) cancelRequest(requestKey);
    const promise = read().finally(() => {
      clearTimeout(timer);
      if (requestKey && requestsInFlight.get(requestKey)?.controller === controller) requestsInFlight.delete(requestKey);
    });
    if (requestKey) requestsInFlight.set(requestKey, { controller, query, promise });
    return promise;

    async function read() {
      verify();
      const headers = { Accept: download ? 'text/calendar' : 'application/json' };
      const options = { method, mode: 'same-origin', signal: controller.signal, headers };
      if (signed) {
        headers.Authorization = `tma ${launch}`;
        options.cache = 'no-store';
        options.redirect = 'error';
      }
      if (body !== undefined) {
        headers['Content-Type'] = 'application/json';
        options.body = JSON.stringify(body);
      }
      const response = await fetch(path, options);
      verify();
      if (response.status === 401) throw new UnauthenticatedError();
      if (response.status === 403) {
        const refusal = await response.json().catch(() => ({}));
        verify();
        throw new ForbiddenError(refusal);
      }
      if (!response.ok) throw new RequestError(response.status);
      const data = download ? await response.blob() : await response.json();
      verify();
      if (signed && response.headers.get('Content-Language')) i18n.setLocale(response.headers.get('Content-Language'));
      return data;
    }
  }

  /** The two refusals the API can return, told apart so the screen can. */
  class RequestError extends Error { constructor(status) { super('request failed'); this.status = status; } }
  class UnauthenticatedError extends Error {}
  class ForbiddenError extends Error {
    constructor(body) {
      super('forbidden');
      // An empty status means the player has never requested access.
      this.requiresApproval = typeof body?.status === 'string';
    }
  }

  window.PredictorNetwork = { fetchJSON, cancelRequest, invalidateSession, RequestError, UnauthenticatedError, ForbiddenError };
})();
