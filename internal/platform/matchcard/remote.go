package matchcard

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

const (
	RenderPath = "/internal/v1/render"
	maxOutput  = 8 << 20
	maxRequest = 12 << 20
)

type renderRequest struct {
	Revision                string
	Scene                   json.RawMessage
	Motion                  bool
	First, Second           []byte
	FirstLight, SecondLight *bool
}

type remoteEncoder struct {
	url, revision string
	client        http.Client
}

func NewRemoteRenderer(url, revision string, config *tls.Config) *Renderer {
	r := NewRenderer()
	r.remote = &remoteEncoder{url: url + RenderPath, revision: revision, client: http.Client{
		Timeout:       6 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: config, MaxConnsPerHost: 2, IdleConnTimeout: time.Minute, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return r
}

var errUnavailable = errors.New("media renderer unavailable")

func (e *remoteEncoder) encode(ctx context.Context, s Scene, motion bool) (Media, error) {
	if (s.FirstLogo.Image != nil && len(s.FirstLogo.source) == 0) || (s.SecondLogo.Image != nil && len(s.SecondLogo.source) == 0) {
		return Media{}, errUnavailable
	}
	scene, err := json.Marshal(s)
	if err != nil || len(scene) > 128<<10 {
		return Media{}, errUnavailable
	}
	b, err := json.Marshal(renderRequest{Revision: e.revision, Scene: scene, Motion: motion, First: s.FirstLogo.source, Second: s.SecondLogo.source, FirstLight: s.FirstLogo.IsLight, SecondLight: s.SecondLogo.IsLight})
	if err != nil || len(b) > maxRequest {
		return Media{}, errUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(b))
	if err != nil {
		return Media{}, errUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.client.Do(req)
	if err != nil {
		return Media{}, errUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	return readMedia(res, motion)
}

func readMedia(res *http.Response, motion bool) (Media, error) {
	mime, filename := "image/png", "card.png"
	if motion {
		mime, filename = "image/gif", "card.gif"
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != mime {
		return Media{}, errUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxOutput+1))
	if err != nil || len(data) > maxOutput || http.DetectContentType(data) != mime {
		return Media{}, errUnavailable
	}
	return Media{data, mime, filename}, nil
}

// RenderHandler is only exposed on the isolated media network.
func RenderHandler(revision string) http.Handler {
	renderer := NewRenderer()
	slots := make(chan struct{}, 2)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s, motion, err := readScene(w, r, revision)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		media, err := renderer.Render(ctx, s, motion)
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Content-Type", media.MIME)
		_, _ = w.Write(media.Data)
	})
}

func readScene(w http.ResponseWriter, r *http.Request, revision string) (Scene, bool, error) {
	var job renderRequest
	var s Scene
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil || json.Unmarshal(body, &job) != nil || job.Revision != revision || len(job.Scene) > 128<<10 || json.Unmarshal(job.Scene, &s) != nil || len(s.Entries) > 256 || len(s.Scores) > 256 {
		return Scene{}, false, errUnavailable
	}
	s.FirstLogo = DecodeLogo(job.First, job.FirstLight)
	s.SecondLogo = DecodeLogo(job.Second, job.SecondLight)
	if len(job.First) > 0 && s.FirstLogo.Image == nil || len(job.Second) > 0 && s.SecondLogo.Image == nil {
		return Scene{}, false, errUnavailable
	}

	return s, job.Motion, nil
}
