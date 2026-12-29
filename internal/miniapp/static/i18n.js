// Keep interface copy separate from names and other provider or user data.
(() => {
  'use strict';
  const messages = window.PredictorMessages;
  let locale = 'RU';

  function t(key, ...args) {
    let text = messages[locale][key];
    if (typeof text !== 'string') throw new Error(`Missing ${locale} message: ${key}`);
    if (locale === 'EN') {
      text = text.replace(/\{(\d+)\} (predictions|points|tournaments|exact scores|votes)/g,
        (match, index, noun) => Number(args[index]) === 1 ? `{${index}} ${noun.slice(0, -1)}` : match);
    } else {
      const forms = { 'прогнозов': ['прогноз', 'прогноза', 'прогнозов'], 'очков': ['очко', 'очка', 'очков'],
        'турниров': ['турнир', 'турнира', 'турниров'], 'голосов': ['голос', 'голоса', 'голосов'],
        'точных счётов': ['точный счёт', 'точных счёта', 'точных счётов'] };
      text = text.replace(/\{(\d+)\} (прогнозов|очков|точных счётов|турниров|голосов)/g, (match, index, noun) => {
        const category = new Intl.PluralRules('ru').select(Number(args[index]));
        return `{${index}} ${forms[noun][category === 'one' ? 0 : category === 'few' ? 1 : 2]}`;
      });
    }
    return text.replace(/\{(\d+)\}/g, (_, index) => String(args[index] ?? ''));
  }

  function yearEligibility({ eligible, predictions_needed: predictions, tournaments_needed: tournaments }) {
    if (eligible) return t('ui.year_eligible');
    if (predictions === 0) return t('ui.year_tournaments_needed', tournaments);
    if (tournaments === 0) return t('ui.year_predictions_needed', predictions);
    return t('ui.year_remaining', predictions, tournaments);
  }

  function applyStatic() {
    for (const element of document.querySelectorAll('[data-i18n]')) {
      const text = [...element.childNodes].find((node) => node.nodeType === 3 && node.nodeValue.trim());
      if (text) text.nodeValue = text.nodeValue.replace(/\S[\s\S]*\S|\S/, () => t(element.dataset.i18n));
    }
    for (const attribute of ['aria-label', 'title', 'placeholder']) {
      for (const element of document.querySelectorAll(`[data-i18n-${attribute}]`)) {
        element.setAttribute(attribute, t(element.getAttribute(`data-i18n-${attribute}`)));
      }
    }
    document.documentElement.lang = locale.toLowerCase();
  }

  function setLocale(value) {
    const next = String(value || '').toLowerCase().split(/[-_]/)[0] === 'en' ? 'EN' : 'RU';
    if (locale !== next || document.documentElement.lang !== next.toLowerCase()) {
      locale = next;
      applyStatic();
    } else {
      // Apply once on the default-language page too, including translated branding.
      if (!document.documentElement.dataset.localized) applyStatic();
    }
    document.documentElement.dataset.localized = 'true';
  }

  window.PredictorI18n = { t, yearEligibility, setLocale, get locale() { return locale; },
    get tag() { return locale === 'EN' ? 'en-US' : 'ru-RU'; } };
})();
