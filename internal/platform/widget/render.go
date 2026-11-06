package widget

import (
	"bytes"
	"compress/zlib"
	_ "embed"
	"fmt"
)

//go:embed card.html
var HTML string

func ValidateHTML() error {
	if len(HTML) > 32768 {
		return fmt.Errorf("widget HTML exceeds 32 KiB")
	}
	var b bytes.Buffer
	w, err := zlib.NewWriterLevel(&b, zlib.BestCompression)
	if err != nil {
		return err
	}
	if _, err = w.Write([]byte(HTML)); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	if b.Len() > 3800 {
		return fmt.Errorf("widget compressed payload exceeds safety margin: %d", b.Len())
	}
	return nil
}
