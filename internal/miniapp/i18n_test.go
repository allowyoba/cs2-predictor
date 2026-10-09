package miniapp

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func messageCatalog(t *testing.T) map[string]map[string]string {
	t.Helper()
	script := readStatic(t, "static/translations.js")
	_, payload, found := strings.Cut(script, "window.PredictorMessages = ")
	if !found {
		t.Fatal("message catalog is missing")
	}
	var catalog map[string]map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimSpace(payload), ";")), &catalog); err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestEveryMiniAppMessageHasBothLanguages(t *testing.T) {
	catalog := messageCatalog(t)
	if len(catalog) != 2 || len(catalog["RU"]) == 0 || len(catalog["RU"]) != len(catalog["EN"]) {
		t.Fatal("supported locales must have matching catalogs")
	}
	placeholders := regexp.MustCompile(`\{[0-9]+\}`)
	cyrillic := regexp.MustCompile(`\p{Cyrillic}`)
	for key, ru := range catalog["RU"] {
		en, found := catalog["EN"][key]
		if !found || strings.TrimSpace(ru) == "" || strings.TrimSpace(en) == "" {
			t.Errorf("missing translation: %s", key)
		}
		if cyrillic.MatchString(en) {
			t.Errorf("untranslated English message: %s", key)
		}
		a, b := placeholders.FindAllString(ru, -1), placeholders.FindAllString(en, -1)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			t.Errorf("placeholder mismatch: %s", key)
		}
	}
	script := readStatic(t, "static/app.js")
	for _, match := range regexp.MustCompile(`["']((?:ui|support)\.[a-z0-9_.]+)["']`).FindAllStringSubmatch(script, -1) {
		if _, found := catalog["RU"][match[1]]; !found {
			t.Errorf("unknown app message: %s", match[1])
		}
	}
	page := readStatic(t, "static/index.html")
	for _, match := range regexp.MustCompile(`data-i18n(?:-[a-z-]+)?="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if _, found := catalog["RU"][match[1]]; !found {
			t.Errorf("unknown page message: %s", match[1])
		}
	}
}

func TestMiniAppCopyCannotBypassLocalization(t *testing.T) {
	comments := regexp.MustCompile(`(?s)/\*.*?\*/|(?m)^\s*//.*$`)
	cyrillic := regexp.MustCompile(`\p{Cyrillic}`)
	script := comments.ReplaceAllString(readStatic(t, "static/app.js"), "")
	if cyrillic.MatchString(script) {
		t.Error("app.js has copy outside the message catalog")
	}
	if strings.Contains(script, "'ru-RU'") {
		t.Error("date formatting ignores the selected locale")
	}
	page := regexp.MustCompile(`(?s)<!--.*?-->`).ReplaceAllString(readStatic(t, "static/index.html"), "")
	for _, match := range regexp.MustCompile(`(?s)<[a-z][a-z0-9]*\b([^>]*)>([^<>]+)<`).FindAllStringSubmatch(page, -1) {
		if cyrillic.MatchString(match[2]) && !strings.Contains(match[1], `data-i18n="`) {
			t.Errorf("unmarked page text: %s", strings.TrimSpace(match[2]))
		}
	}
	for _, tag := range regexp.MustCompile(`<[^>]+>`).FindAllString(page, -1) {
		for _, attr := range regexp.MustCompile(`\b(aria-label|title|placeholder)="([^"]+)"`).FindAllStringSubmatch(tag, -1) {
			if cyrillic.MatchString(attr[2]) && !strings.Contains(tag, "data-i18n-"+attr[1]+"=") {
				t.Errorf("unmarked accessible text: %s", attr[2])
			}
		}
	}
}

func TestMiniAppLocaleRuntime(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is required for the locale runtime check")
	}
	messages := readStatic(t, "static/translations.js")
	implementation := readStatic(t, "static/i18n.js")
	script := `const assert = require('node:assert/strict'); const vm = require('node:vm');
const context = {window:{}, document:{documentElement:{lang:'ru',dataset:{}},querySelectorAll:()=>[]},Intl};
vm.createContext(context);
vm.runInContext(` + stringJSON(messages) + `,context);vm.runInContext(` + stringJSON(implementation) + `,context);
const i18n=context.window.PredictorI18n;
i18n.setLocale('en-GB');assert.equal(i18n.locale,'EN');assert.equal(i18n.tag,'en-US');
assert.equal(i18n.t('support.note'),"for the bot's VPS and API");
assert.equal(i18n.t('ui.predictions',1),'1 prediction');assert.equal(i18n.t('ui.predictions',21),'21 predictions');
i18n.setLocale('RU');assert.equal(i18n.tag,'ru-RU');assert.equal(i18n.t('support.note'),'боту на vps и api');
assert.equal(i18n.t('ui.predictions',1),'1 прогноз');assert.equal(i18n.t('ui.predictions',2),'2 прогноза');
assert.equal(i18n.t('ui.predictions',11),'11 прогнозов');assert.equal(i18n.t('ui.predictions',21),'21 прогноз');
i18n.setLocale('de');assert.equal(i18n.locale,'RU');`
	if output, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("locale runtime: %v\n%s", err, output)
	}
}

func stringJSON(value string) string { encoded, _ := json.Marshal(value); return string(encoded) }
