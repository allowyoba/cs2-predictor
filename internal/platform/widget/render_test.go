package widget

import (
	"strings"
	"testing"
)

func TestWidgetFitsTelegramLimitsAndIsNetworkFree(t *testing.T) {
	if err := ValidateHTML(); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"fetch(", "XMLHttpRequest", "WebSocket", "<iframe", "<input"} {
		if strings.Contains(HTML, forbidden) {
			t.Fatalf("unsupported API/resource %s", forbidden)
		}
	}
	for _, required := range []string{"prefers-reduced-motion", "localStorage", "played"} {
		if !strings.Contains(HTML, required) {
			t.Fatalf("missing motion policy %s", required)
		}
	}
}
