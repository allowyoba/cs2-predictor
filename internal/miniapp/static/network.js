(() => {
  'use strict';

  const tg = window.Telegram?.WebApp;
  const i18n = window.PredictorI18n;
  const API_BASE = new URLSearchParams(location.search).get('api') || '';

  /**
   * fetchJSON bounds requests and returns failures to the caller. Personal requests
   * carry Telegram's signed launch data; there's no separate stored token.
   */
  const requestsInFlight = new Map();
  function cancelRequest(requestKey) {
    requestsInFlight.get(requestKey)?.abort();
  }

  async function fetchJSON(path, { timeoutMs = 6000, signed = false, method = 'GET', body, requestKey, download = false } = {}) {
    const headers = { Accept: download ? 'text/calendar' : 'application/json' };
    if (signed) {
      const initData = tg?.initData || '';
      if (!initData) throw new UnauthenticatedError();
      headers.Authorization = `tma ${initData}`;
    }
    const controller = new AbortController();
    if (requestKey) {
      cancelRequest(requestKey);
      requestsInFlight.set(requestKey, controller);
    }
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    const options = { method, signal: controller.signal, headers };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(body);
    }
    try {
      const response = await fetch(`${API_BASE}${path}`, options);
      if (controller.signal.aborted) throw new DOMException('Request aborted', 'AbortError');
      if (signed && response.headers.get('Content-Language')) i18n.setLocale(response.headers.get('Content-Language'));
      if (response.status === 401) throw new UnauthenticatedError();
      if (response.status === 403) throw new ForbiddenError(await response.json().catch(() => ({})));
      if (!response.ok) throw new RequestError(response.status);
      return download ? await response.blob() : await response.json();
    } finally {
      clearTimeout(timer);
      if (requestKey && requestsInFlight.get(requestKey) === controller) requestsInFlight.delete(requestKey);
    }
  }

  /** The two refusals the API can return, told apart so the screen can. */
  class RequestError extends Error { constructor(status) { super('request failed'); this.status = status; } }
  class UnauthenticatedError extends Error {}
  class ForbiddenError extends Error {
    constructor(body) {
      super('forbidden');
      this.access = body || {};
    }
  }

  window.PredictorNetwork = { fetchJSON, cancelRequest, RequestError, UnauthenticatedError, ForbiddenError };
})();
