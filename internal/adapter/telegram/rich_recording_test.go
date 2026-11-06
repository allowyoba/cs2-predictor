package telegram

import (
	"fmt"
	"regexp"
	"strings"
)

// Project either wire format to readable text for content assertions.
var recordedNativeTime = regexp.MustCompile(`<tg-time[^>]*>(.*?)</tg-time>`)

func recordedText(call map[string]any) string {
	if text, ok := call["text"].(string); ok {
		return recordedNativeTime.ReplaceAllString(text, "<code>$1</code>")
	}
	rich, ok := call["rich_message"].(map[string]any)
	if !ok {
		return ""
	}
	return recordedRich(rich["blocks"])
}
func recordedRich(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, x := range v {
			b.WriteString(recordedRich(x))
		}
		return b.String()
	case map[string]any:
		switch v["type"] {
		case "paragraph":
			return recordedRich(v["text"]) + "\n"
		case "details":
			return recordedRich(v["summary"]) + "\n" + recordedRich(v["blocks"])
		case "table":
			var b strings.Builder
			for i, row := range v["cells"].([]any) {
				if i == 0 {
					continue
				}
				cells := row.([]any)
				parts := make([]string, len(cells))
				for j, c := range cells {
					parts[j] = recordedRich(c.(map[string]any)["text"])
				}
				if len(parts) >= 3 {
					fmt.Fprintf(&b, "%s. <b>%s</b> <code>%s</code>", parts[0], parts[1], parts[2])
					if len(parts) > 3 {
						b.WriteString(" " + parts[3])
					}
					b.WriteByte('\n')
				}
			}
			return b.String()
		case "bold":
			return "<b>" + recordedRich(v["text"]) + "</b>"
		case "italic":
			return "<i>" + recordedRich(v["text"]) + "</i>"
		case "code":
			return "<code>" + recordedRich(v["text"]) + "</code>"
		case "custom_emoji":
			return fmt.Sprintf(`<tg-emoji emoji-id="%s">%s</tg-emoji>`, v["custom_emoji_id"], v["alternative_text"])
		}
		return recordedRich(v["text"])
	}
	return ""
}
