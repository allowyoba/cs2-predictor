package matchcard

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
)

func TestRenderProducesBoundedPNGWithUnicodeNames(t *testing.T) {
	data, err := Render("Турнир <test>", strings.Repeat("Очень длинное имя команды ", 100), "NAVI", "BO3")
	if err != nil {
		t.Fatal(err)
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if config.Width != 1000 || config.Height != 500 || len(data) > 1<<20 {
		t.Fatalf("unexpected card: %dx%d, %d bytes", config.Width, config.Height, len(data))
	}
}
