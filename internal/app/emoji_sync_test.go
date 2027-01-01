package app

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

type fakeEmojiStore struct {
	needs  []enrichment.TeamEmojiNeed
	saved  []enrichment.TeamEmoji
	latest string
	size   int
}

func (f *fakeEmojiStore) PendingEmoji(context.Context, int) ([]enrichment.TeamEmojiNeed, error) {
	return f.needs, nil
}
func (f *fakeEmojiStore) SaveEmoji(_ context.Context, e enrichment.TeamEmoji) error {
	f.saved = append(f.saved, e)
	return nil
}
func (f *fakeEmojiStore) LatestSet(context.Context) (string, int, error) {
	return f.latest, f.size, nil
}
func (f *fakeEmojiStore) EmojiIDs(context.Context) (map[common.TeamID]string, error) {
	out := map[common.TeamID]string{}
	for _, e := range f.saved {
		if e.CustomEmojiID != "" {
			out[e.TeamID] = e.CustomEmojiID
		}
	}
	return out, nil
}

type fakeEmojiSets struct {
	sets      map[string][]string
	full      map[string]bool
	created   []string
	nextID    int
	createErr error
}

type errSetFull struct{}

func (errSetFull) Error() string { return "set is full" }

func (f *fakeEmojiSets) next() string {
	f.nextID++
	return string(rune('a'+f.nextID)) + "-id"
}
func (f *fakeEmojiSets) CreateSet(_ context.Context, name, _ string, _ []byte, _ string) error {
	if f.createErr != nil {
		return f.createErr
	}
	if f.sets == nil {
		f.sets = map[string][]string{}
	}
	f.created = append(f.created, name)
	f.sets[name] = []string{f.next()}
	return nil
}
func (f *fakeEmojiSets) AddToSet(_ context.Context, name string, _ []byte, _ string) error {
	if f.full[name] {
		return errSetFull{}
	}
	f.sets[name] = append(f.sets[name], f.next())
	return nil
}
func (f *fakeEmojiSets) EmojiIDs(_ context.Context, name string) ([]string, error) {
	return f.sets[name], nil
}
func (f *fakeEmojiSets) SetFull(err error) bool { return errors.As(err, &errSetFull{}) }

func testCrestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		for y := range h {
			img.Set(x, y, color.NRGBA{R: 200, A: 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func newTestEmojiSync(store *fakeEmojiStore, sets *fakeEmojiSets) (*EmojiSync, *map[common.TeamID]string) {
	var published map[common.TeamID]string
	return &EmojiSync{
		Store: store, Sets: sets, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OwnerUserID: 42, BotUsername: "test_bot",
		Publish: func(m map[common.TeamID]string) { published = m },
		Sleep:   func(context.Context, time.Duration) error { return nil },
	}, &published
}

func TestEmojiSyncCreatesFirstSetThenAddsToIt(t *testing.T) {
	a, b := common.NewTeamID(), common.NewTeamID()
	store := &fakeEmojiStore{needs: []enrichment.TeamEmojiNeed{
		{TeamID: a, Source: enrichment.Source("PANDASCORE"), LogoDigest: "d1", Bytes: testCrestPNG(t, 50, 50), Country: "FR"},
		{TeamID: b, Source: enrichment.Source("PANDASCORE"), LogoDigest: "d2", Bytes: testCrestPNG(t, 80, 40)},
	}}
	sets := &fakeEmojiSets{}
	sync, published := newTestEmojiSync(store, sets)

	sync.Dispatch(t.Context(), fakeClusterLock{})

	if len(sets.created) != 1 || sets.created[0] != "crests_001_by_test_bot" {
		t.Fatalf("created = %v", sets.created)
	}
	if len(store.saved) != 2 || store.saved[0].StickerSet != "crests_001_by_test_bot" || store.saved[1].StickerSet != "crests_001_by_test_bot" {
		t.Fatalf("saved = %+v", store.saved)
	}
	if store.saved[0].CustomEmojiID == "" || store.saved[0].CustomEmojiID == store.saved[1].CustomEmojiID {
		t.Fatalf("each team needs its own id: %+v", store.saved)
	}
	if len(*published) != 2 {
		t.Fatalf("published = %v", *published)
	}
}

func TestEmojiSyncOpensNextSetWhenTelegramSaysFull(t *testing.T) {
	store := &fakeEmojiStore{
		latest: "crests_001_by_test_bot", size: 10,
		needs: []enrichment.TeamEmojiNeed{{TeamID: common.NewTeamID(), Source: "PANDASCORE", LogoDigest: "d", Bytes: testCrestPNG(t, 30, 30)}},
	}
	sets := &fakeEmojiSets{sets: map[string][]string{"crests_001_by_test_bot": {"x"}}, full: map[string]bool{"crests_001_by_test_bot": true}}
	sync, _ := newTestEmojiSync(store, sets)

	sync.Dispatch(t.Context(), fakeClusterLock{})

	if len(sets.created) != 1 || sets.created[0] != "crests_002_by_test_bot" {
		t.Fatalf("created = %v", sets.created)
	}
	if len(store.saved) != 1 || store.saved[0].StickerSet != "crests_002_by_test_bot" {
		t.Fatalf("saved = %+v", store.saved)
	}
}

func TestEmojiSyncRemembersACrestItCannotDraw(t *testing.T) {
	team := common.NewTeamID()
	store := &fakeEmojiStore{needs: []enrichment.TeamEmojiNeed{{TeamID: team, Source: "PANDASCORE", LogoDigest: "svg", Bytes: []byte("<svg/>")}}}
	sets := &fakeEmojiSets{}
	sync, published := newTestEmojiSync(store, sets)

	sync.Dispatch(t.Context(), fakeClusterLock{})

	if len(sets.created) != 0 {
		t.Fatalf("nothing should be uploaded: %v", sets.created)
	}
	if len(store.saved) != 1 || store.saved[0].CustomEmojiID != "" || store.saved[0].LogoDigest != "svg" {
		t.Fatalf("saved = %+v", store.saved)
	}
	if *published == nil || len(*published) != 0 {
		t.Fatal("unusable image should leave an empty local cache")
	}
}

func TestEmojiSyncStopsOnTelegramRefusalWithoutSaving(t *testing.T) {
	store := &fakeEmojiStore{needs: []enrichment.TeamEmojiNeed{
		{TeamID: common.NewTeamID(), Source: "PANDASCORE", LogoDigest: "a", Bytes: testCrestPNG(t, 30, 30)},
		{TeamID: common.NewTeamID(), Source: "PANDASCORE", LogoDigest: "b", Bytes: testCrestPNG(t, 30, 30)},
	}}
	sets := &fakeEmojiSets{createErr: errors.New("boom")}
	sync, _ := newTestEmojiSync(store, sets)

	sync.Dispatch(t.Context(), fakeClusterLock{})

	if len(store.saved) != 0 {
		t.Fatalf("a failed upload must leave the team pending: %+v", store.saved)
	}
}

func TestEmojiSyncIsOffWithoutAnOwner(t *testing.T) {
	store := &fakeEmojiStore{needs: []enrichment.TeamEmojiNeed{{TeamID: common.NewTeamID(), Bytes: testCrestPNG(t, 30, 30)}}}
	sync, _ := newTestEmojiSync(store, &fakeEmojiSets{})
	sync.OwnerUserID = 0

	sync.Dispatch(t.Context(), fakeClusterLock{})

	if len(store.saved) != 0 {
		t.Fatal("no owner, no work")
	}
}

func TestRenderCrestEmojiFitsIntoATransparentSquare(t *testing.T) {
	out, err := renderCrestEmoji(testCrestPNG(t, 200, 50))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 100 || b.Dy() != 100 {
		t.Fatalf("size = %v", b)
	}
	if _, _, _, a := img.At(50, 2).RGBA(); a != 0 {
		t.Fatal("padding around a wide crest should be transparent")
	}
	if _, _, _, a := img.At(50, 50).RGBA(); a == 0 {
		t.Fatal("the crest itself should be drawn")
	}
	if _, err := renderCrestEmoji([]byte("not an image")); !errors.Is(err, errCrestNotRenderable) {
		t.Fatalf("err = %v", err)
	}
}

func TestFallbackForUsesTheFlagOrANeutralMark(t *testing.T) {
	if got := fallbackFor("FR"); got != "🇫🇷" {
		t.Fatalf("got %q", got)
	}
	for _, in := range []string{"", "F", "fr", "FRA", "1A"} {
		if got := fallbackFor(in); got != emojiFallback {
			t.Fatalf("fallbackFor(%q) = %q", in, got)
		}
	}
}

func TestNextSetNumber(t *testing.T) {
	for in, want := range map[string]int{"": 1, "crests_001_by_bot": 2, "crests_009_by_bot": 10, "junk": 1} {
		if got := nextSetNumber(in); got != want {
			t.Fatalf("nextSetNumber(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestLocalCrestRefreshTracksOtherInstances(t *testing.T) {
	id := common.NewTeamID()
	store := &fakeEmojiStore{saved: []enrichment.TeamEmoji{{TeamID: id, CustomEmojiID: "other"}}}
	sync, view := newTestEmojiSync(store, &fakeEmojiSets{})
	sync.Dispatch(t.Context(), fakeClusterLock{})
	if (*view)[id] != "other" {
		t.Fatal("idle uploader did not refresh")
	}
	sync.Sets = nil
	store.saved = nil
	sync.Refresh(context.Background())
	if *view == nil || len(*view) > 0 {
		t.Fatal("retired emoji retained by read-only replica")
	}
}

func TestEmojiSyncMissingLockOnlyRefreshes(t *testing.T) {
	id := common.NewTeamID()
	store := &fakeEmojiStore{saved: []enrichment.TeamEmoji{{TeamID: id, CustomEmojiID: "cached"}}}
	sync, view := newTestEmojiSync(store, &fakeEmojiSets{})
	sync.Dispatch(t.Context(), nil)
	if (*view)[id] != "cached" {
		t.Fatal("missing lock prevented local refresh")
	}
}
