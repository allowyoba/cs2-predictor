package matchcard

import (
	"bytes"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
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

func TestCardTextMeasuresTheGlyphsItDraws(t *testing.T) {
	parsed, err := cardFont()
	if err != nil {
		t.Fatal(err)
	}
	face, err := newFace(parsed, 42)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = face.Close() }()
	for _, r := range "漢字玩家東京選手かな한글Абв" {
		_, _, _, drawn, ok := face.Glyph(fixed.P(0, 0), r)
		measured, available := face.GlyphAdvance(r)
		if !ok || !available || measured <= 0 || drawn != measured {
			t.Fatalf("missing or inconsistent glyph %U", r)
		}
	}
	lines := nameLines(face, "Даниил 東京選手", 284)
	if len(lines) != 2 || lines[0] != "Даниил" || lines[1] != "東京選手" {
		t.Fatal("mixed-script name lost during line wrap")
	}
	if got := readableLabel(face, "𝗕𝗼𝘁\u200d\ufe0f\U0010ffff  選手"); got != "Bot 選手" {
		t.Fatal("unsupported glyphs should not leave visible boxes")
	}
	if initials("  ✨ Alpha  Academy ") != "AA" || initials("Beta Challengers") != "BC" || initials("G2") != "G2" || initials("---") != "—" {
		t.Fatal("team marks must agree with the Mini App")
	}
	if initials("✨東京チーム") != "東京" {
		t.Fatal("initials must skip decorative symbols")
	}
}

func TestLongUnspacedNamesUseBothLines(t *testing.T) {
	f, err := cardFont()
	if err != nil {
		t.Fatal(err)
	}
	face, err := newFace(f, 40)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = face.Close() }()
	for _, name := range []string{"東京選手東京選手東京選手", "ИмяБезПробелов2026", "LongPlayerHandle2026"} {
		lines := nameLines(face, name, 362)
		if len(lines) != 2 || strings.Join(lines, "") != name {
			t.Fatalf("premature truncation: %q", lines)
		}
		for _, line := range lines {
			if font.MeasureString(face, line).Ceil() > 362 {
				t.Fatal("name overflow")
			}
		}
	}
	long := nameLines(face, strings.Repeat("中", 30), 362)
	if len(long) != 2 || !strings.HasSuffix(long[1], "…") {
		t.Fatal("missing overflow indicator")
	}
}
