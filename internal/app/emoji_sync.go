package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

// EmojiSync turns mirrored team crests into Telegram custom emoji, so a chat
// can show a team's crest where it used to show a country flag.
//
// It works only from crests the LogoMirror already holds, so it never
// fetches anything from a third party. Each pass is small and ordered by
// recency, and a crest it cannot draw is recorded rather than retried.
type EmojiSync struct {
	Store enrichment.TeamEmojiStore
	Sets  enrichment.EmojiSets
	Log   *slog.Logger

	// OwnerUserID owns the sets. Telegram requires a real user, and a
	// Premium one for the emoji to show in this bot's messages.
	OwnerUserID int64
	// BotUsername ends every set name: Telegram only lets a bot create
	// sets named "..._by_<its username>".
	BotUsername string
	// Publish receives the full id table even when another process did the upload.
	Publish func(map[common.TeamID]string)

	// MaxPerRun bounds one pass; zero uses EmojiSyncMaxPerRun.
	MaxPerRun int
	// Pause is the gap between uploads; zero uses EmojiSyncPause.
	Pause time.Duration
	// SetCapacity is how many emoji one set is filled to; zero uses
	// EmojiSyncSetCapacity. Telegram's own refusal still ends a set early.
	SetCapacity int
	// Sleep is overridable in tests.
	Sleep func(ctx context.Context, d time.Duration) error
}

const (
	// EmojiSyncMaxPerRun bounds one pass: uploads are the slow, rate-limited
	// part, and the rest arrives on the next pass.
	EmojiSyncMaxPerRun = 10
	EmojiSyncPause     = 1500 * time.Millisecond
	// EmojiSyncSetCapacity stays under Telegram's cap for an emoji set so a
	// set is closed by us, not by an error halfway through a pass.
	EmojiSyncSetCapacity = 100
	// emojiFallback stands in under a crest for a team with no known country.
	emojiFallback = "🔹"
)

// Dispatch runs one pass under the cluster lock.
func (s *EmojiSync) Dispatch(ctx context.Context, lock common.ClusterLock) {
	if s.Store == nil || s.Sets == nil || s.OwnerUserID == 0 {
		return
	}
	if lock == nil {
		s.Log.Error("crest emoji upload skipped without cluster lock")
		s.Refresh(ctx)
		return
	}
	if _, err := lock.Execute(ctx, "cs2predictor:emoji-sync", s.run); err != nil {
		s.Log.Error("crest emoji pass failed", "reason", common.OperationalFailure(err))
	}
	s.Refresh(ctx)
}

// Refresh is local to each reader. Only Dispatch can call Telegram.
func (s *EmojiSync) Refresh(ctx context.Context) {
	if s.OwnerUserID == 0 || s.Publish == nil || s.Store == nil || ctx.Err() != nil {
		return
	}
	ids, err := s.Store.EmojiIDs(ctx)
	if err != nil {
		s.Log.Warn("crest emoji table not loaded", "reason", common.OperationalFailure(err))
		return
	}
	s.Publish(ids)
}

func (s *EmojiSync) run(ctx context.Context) error {
	needs, err := s.Store.PendingEmoji(ctx, s.maxPerRun())
	if err != nil {
		return err
	}
	if len(needs) == 0 {
		return nil
	}
	set, size, err := s.Store.LatestSet(ctx)
	if err != nil {
		return err
	}

	var made int
	for i, need := range needs {
		if i > 0 {
			if err := s.sleep(ctx, s.pause()); err != nil {
				return err
			}
		}
		png, err := renderCrestEmoji(need.Bytes)
		if err != nil {
			// Unusable picture: remember that, so it isn't picked up again
			// until the crest itself changes.
			if saveErr := s.Store.SaveEmoji(ctx, enrichment.TeamEmoji{
				TeamID: need.TeamID, Source: need.Source, LogoDigest: need.LogoDigest,
			}); saveErr != nil {
				return saveErr
			}
			continue
		}

		id, usedSet, err := s.upload(ctx, set, size, png, fallbackFor(need.Country))
		if err != nil {
			// Stop the pass on the first Telegram refusal: the next one is
			// likely to meet the same wall, and the pass runs again soon.
			s.Log.Warn("crest emoji upload failed", "reason", common.OperationalFailure(err))
			break
		}
		if usedSet != set {
			set, size = usedSet, 0
		}
		size++
		if err := s.Store.SaveEmoji(ctx, enrichment.TeamEmoji{
			TeamID: need.TeamID, Source: need.Source, LogoDigest: need.LogoDigest,
			StickerSet: set, CustomEmojiID: id,
		}); err != nil {
			return err
		}
		made++
	}

	if made > 0 {
		s.Log.Info("crest emoji created", "count", made)
	}
	return nil
}

// upload puts one picture into the current set, opening the next set when
// there is none, it is at capacity, or Telegram says it is full. It returns
// the new emoji's id and the set it landed in.
func (s *EmojiSync) upload(ctx context.Context, set string, size int, png []byte, fallback string) (string, string, error) {
	if set == "" || size >= s.setCapacity() {
		return s.createNext(ctx, set, png, fallback)
	}
	if err := s.Sets.AddToSet(ctx, set, png, fallback); err != nil {
		if s.Sets.SetFull(err) {
			return s.createNext(ctx, set, png, fallback)
		}
		return "", set, err
	}
	return s.lastID(ctx, set)
}

func (s *EmojiSync) createNext(ctx context.Context, current string, png []byte, fallback string) (string, string, error) {
	name := s.setName(nextSetNumber(current))
	title := fmt.Sprintf("Team crests %d", nextSetNumber(current))
	if err := s.Sets.CreateSet(ctx, name, title, png, fallback); err != nil {
		return "", name, err
	}
	return s.lastID(ctx, name)
}

// lastID learns the id of what was just added: Telegram's answer to an
// upload carries none, and the newest emoji is the last in the set.
func (s *EmojiSync) lastID(ctx context.Context, set string) (string, string, error) {
	ids, err := s.Sets.EmojiIDs(ctx, set)
	if err != nil {
		return "", set, err
	}
	if len(ids) == 0 {
		return "", set, fmt.Errorf("sticker set %s is empty after an upload", set)
	}
	return ids[len(ids)-1], set, nil
}

// setName builds "crests_007_by_<bot>". Zero-padded so name order is age
// order, which is how the store finds the newest set.
func (s *EmojiSync) setName(n int) string {
	return fmt.Sprintf("crests_%03d_by_%s", n, s.BotUsername)
}

// nextSetNumber reads the number out of a set name made by setName; zero
// for none, so the first set is 1.
func nextSetNumber(current string) int {
	var n int
	if _, err := fmt.Sscanf(current, "crests_%d_by_", &n); err != nil {
		return 1
	}
	return n + 1
}

// fallbackFor is the emoji shown where the custom one can't be: the flag
// the chat showed before, or a neutral mark for a team with no country.
func fallbackFor(country string) string {
	if len(country) != 2 {
		return emojiFallback
	}
	const regionalIndicatorA = 0x1F1E6
	out := make([]rune, 0, 2)
	for _, c := range country {
		if c < 'A' || c > 'Z' {
			return emojiFallback
		}
		out = append(out, rune(regionalIndicatorA+int(c-'A')))
	}
	return string(out)
}

func (s *EmojiSync) maxPerRun() int {
	if s.MaxPerRun > 0 {
		return s.MaxPerRun
	}
	return EmojiSyncMaxPerRun
}

func (s *EmojiSync) pause() time.Duration {
	if s.Pause > 0 {
		return s.Pause
	}
	return EmojiSyncPause
}

func (s *EmojiSync) setCapacity() int {
	if s.SetCapacity > 0 {
		return s.SetCapacity
	}
	return EmojiSyncSetCapacity
}

func (s *EmojiSync) sleep(ctx context.Context, d time.Duration) error {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
