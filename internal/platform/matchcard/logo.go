package matchcard

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	_ "golang.org/x/image/webp"
	"image"
	_ "image/jpeg"
)

// DecodeLogo rejects oversized source images before allocating their pixels.
func DecodeLogo(data []byte, isLight *bool) Logo {
	if len(data) > 4<<20 {
		return Logo{}
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > 4_000_000 {
		return Logo{}
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Logo{}
	}
	return Logo{source: data, Image: decoded, IsLight: isLight, Key: fmt.Sprintf("%x", sha256.Sum256(data))}
}
