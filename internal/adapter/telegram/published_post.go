package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func postTarget(id int64, topic *int64, key string) common.PublishedPost {
	post := common.PublishedPost{ChatID: id, Key: key}
	if topic != nil {
		post.TopicID = *topic
	}
	return post
}

func (p *postResponse) mediaKind() string {
	switch {
	case p.Widget != nil:
		return "widget"
	case p.Animation != nil:
		return "animation"
	case len(p.Photo) > 0:
		return "photo"
	}
	for _, block := range p.Rich.Blocks {
		if block.Type == "photo" || block.Type == "animation" {
			return "rich_" + block.Type
		}
	}
	return ""
}

type postResponse struct {
	MessageID int64             `json:"message_id"`
	Photo     []json.RawMessage `json:"photo"`
	Animation json.RawMessage   `json:"animation"`
	Widget    json.RawMessage   `json:"widget"`
	Rich      struct {
		Blocks []struct {
			Type string `json:"type"`
		} `json:"blocks"`
	} `json:"rich_message"`
}

func publishPost(ctx context.Context, client *Client, chats chat.Repository, body map[string]any, post *common.PublishedPost) error {
	if post.MessageID > 0 {
		if post.ChatID != chatIDFromPayload(body) || post.TopicID != postTopic(body) {
			return errors.New("post destination mismatch")
		}
		if err := checkChatDestination(ctx, chats, body); err != nil {
			return err
		}
		err := editPublishedPost(ctx, client, body, post)
		var api *APIError
		if !errors.As(err, &api) {
			return err
		}
		if api.IsNotModified() {
			return nil
		}
		// Only an explicit rejection makes a replacement safe.
		if !api.IsEditUnavailable() {
			return retireChatDestination(ctx, chats, body, api)
		}
	}
	raw, err := sendChatMessage(ctx, client, chats, body)
	if err != nil {
		return err
	}
	var sent postResponse
	// A confirmed send with no usable ID must still get a delivery receipt.
	if err := json.Unmarshal(raw, &sent); err != nil {
		sent = postResponse{}
	}
	post.MessageID, post.Media = sent.MessageID, sent.mediaKind()
	post.ChatID = chatIDFromPayload(body)
	post.TopicID = postTopic(body)
	return nil
}

func postTopic(body map[string]any) int64 {
	id, _ := body["message_thread_id"].(int64)
	return id
}

func editPublishedPost(ctx context.Context, client *Client, body map[string]any, post *common.PublishedPost) error {
	fields := maps.Clone(body)
	for _, key := range []string{"message_thread_id", "reply_parameters", "disable_notification", "protect_content"} {
		delete(fields, key)
	}
	fields["message_id"] = post.MessageID
	intent, _ := ctx.Value(cardIntentKey{}).(*cardIntent)
	widget, _ := ctx.Value(widgetIntentKey{}).(*widgetIntent)
	rich := strings.HasPrefix(post.Media, "rich_")
	if rich || (post.Media == "" && intent != nil) {
		if rich && ctx.Value(richKey{}) == nil {
			ctx = richContext(ctx, []any{richParagraph(stringValue(fields["text"]))})
		}
		raw, err := client.Call(context.WithValue(ctx, widgetIntentKey{}, (*widgetIntent)(nil)), "editMessageText", fields)
		var updated postResponse
		if err == nil && json.Unmarshal(raw, &updated) == nil && updated.MessageID == post.MessageID {
			post.Media = updated.mediaKind()
		}
		return err
	}
	// Presentation interceptors can turn an edit into a new send.
	ctx = withoutMediaPresentation(ctx)
	method := "editMessageText"
	switch post.Media {
	case "photo", "animation":
		return editAttachedCard(ctx, client, fields, post, intent)
	case "widget":
		if err := refreshWidgetData(ctx, client, widget, *post); err != nil {
			return err
		}
		method = "editMessageCaption"
		setWidgetCaption(fields, body)
		delete(fields, "text")
	}
	_, err := client.Call(ctx, method, fields)
	return err
}

func editAttachedCard(ctx context.Context, client *Client, fields map[string]any, post *common.PublishedPost, intent *cardIntent) error {
	// Native attachments cannot be removed by editing the caption.
	if cover, ok := ctx.Value(hiddenStandingsKey{}).(matchcard.Scene); ok {
		return replaceCard(ctx, client, fields, post, cover, false)
	}
	enabled := intent != nil
	motion := post.Media == "animation"
	if enabled && intent.manager.Switches != nil {
		prefs, err := intent.manager.Switches.NotifySettings(ctx, common.ScopeChat, intent.source.Value)
		if err != nil {
			return err
		}
		enabled = common.ChatNotificationEnabled(prefs, common.ChatVisualCards)
		motion = common.ChatNotificationEnabled(prefs, common.ChatWidgetMotion)
	}
	if enabled {
		err := replaceCard(ctx, client, fields, post, intent.scene, motion)
		if err == nil || !replacementMediaUnavailable(err) {
			return err
		}
	}
	text := stringValue(fields["text"])
	if intent != nil {
		notice := ternary(intent.scene.English, "The image below is out of date.", "На изображении ниже прежние данные.")
		text = notice + "\n\n" + text
		fields["show_caption_above_media"] = true
	}
	fields["caption"] = attachedCaption(text, fields["parse_mode"])
	delete(fields, "text")
	_, err := client.Call(ctx, "editMessageCaption", fields)
	return err
}

func attachedCaption(text string, mode any) string {
	if mode == "HTML" {
		return boundedHTMLCaption(text)
	}
	return truncate(text, 1024)
}

var errCardRender = errors.New("replacement card render failed")

func replacementMediaUnavailable(err error) bool {
	if errors.Is(err, errCardRender) {
		return true
	}
	var api *APIError
	if !errors.As(err, &api) || api.Method != "editMessageMedia" || !mediaRefused(api) {
		return false
	}
	return !api.isDescriptionContains("not enough rights to send") ||
		api.isDescriptionContains("send photo", "send animation", "send gif", "send media")
}

func replaceCard(ctx context.Context, client *Client, fields map[string]any, post *common.PublishedPost, scene matchcard.Scene, motion bool) error {
	render, cancel := context.WithTimeout(ctx, 8*time.Second)
	media, err := matchcard.DefaultRenderer.Render(render, scene, motion)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if motion {
			return replaceCard(ctx, client, fields, post, scene, false)
		}
		return errCardRender
	}
	typ := "photo"
	if media.MIME == "image/gif" {
		typ = "animation"
	}
	body := maps.Clone(fields)
	body["card_media"] = inputFile{Name: media.Filename, Data: media.Data}
	input := map[string]any{
		"type": typ, "media": "attach://card_media",
		"caption": attachedCaption(stringValue(fields["text"]), fields["parse_mode"]),
	}
	if mode, ok := fields["parse_mode"].(string); ok {
		input["parse_mode"] = mode
	}
	body["media"] = input
	delete(body, "text")
	delete(body, "parse_mode")
	_, err = client.Call(ctx, "editMessageMedia", body)
	if motion && replacementMediaUnavailable(err) {
		return replaceCard(ctx, client, fields, post, scene, false)
	}
	if err == nil {
		post.Media = typ
	}
	return err
}
