package telegram

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
)

type inputFile struct {
	Name string
	Data []byte
}

func encodeCallPayload(payload any) (io.Reader, string, error) {
	values, ok := payload.(map[string]any)
	files := false
	if ok {
		for _, v := range values {
			if _, ok := v.(inputFile); ok {
				files = true
			}
		}
	}
	if !files {
		data, err := json.Marshal(payload)
		return bytes.NewReader(data), "application/json", err
	}
	var b bytes.Buffer
	writer := multipart.NewWriter(&b)
	for key, value := range values {
		if file, ok := value.(inputFile); ok {
			part, err := writer.CreateFormFile(key, file.Name)
			if err != nil {
				return nil, "", err
			}
			if _, err = part.Write(file.Data); err != nil {
				return nil, "", err
			}
			continue
		}
		var encoded string
		if str, ok := value.(string); ok {
			encoded = str
		} else {
			data, err := json.Marshal(value)
			if err != nil {
				return nil, "", err
			}
			encoded = string(data)
		}
		if err := writer.WriteField(key, encoded); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("encode upload: %w", err)
	}
	return &b, writer.FormDataContentType(), nil
}
