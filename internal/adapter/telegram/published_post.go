package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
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
		err := editPublishedPost(ctx, client, body, *post)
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

func editPublishedPost(ctx context.Context, client *Client, body map[string]any, post common.PublishedPost) error {
	fields := maps.Clone(body)
	for _, key := range []string{"message_thread_id", "reply_parameters", "disable_notification", "protect_content"} {
		delete(fields, key)
	}
	fields["message_id"] = post.MessageID
	intent, _ := ctx.Value(cardIntentKey{}).(*cardIntent)
	widget, _ := ctx.Value(widgetIntentKey{}).(*widgetIntent)
	if strings.HasPrefix(post.Media, "rich_") {
		if ctx.Value(richKey{}) == nil {
			ctx = richContext(ctx, []any{richParagraph(stringValue(fields["text"]))})
		}
		_, err := client.Call(context.WithValue(ctx, widgetIntentKey{}, (*widgetIntent)(nil)), "editMessageText", fields)
		return err
	}
	// Presentation interceptors can turn an edit into a new send.
	ctx = context.WithValue(ctx, cardIntentKey{}, (*cardIntent)(nil))
	ctx = context.WithValue(ctx, widgetIntentKey{}, (*widgetIntent)(nil))
	method := "editMessageText"
	switch post.Media {
	case "photo", "animation":
		if intent == nil {
			method = "editMessageCaption"
			fields["caption"] = fields["text"]
			delete(fields, "text")
			break
		}
		var err error
		method, ctx, err = prepareCardEdit(ctx, intent, fields, post.Media)
		if err != nil {
			return err
		}
	case "widget":
		if err := refreshWidgetData(ctx, client, widget, post); err != nil {
			return err
		}
		method = "editMessageCaption"
		fields["caption"] = truncate(plainCardText(stringValue(fields["text"])), 900)
		delete(fields, "text")
		delete(fields, "parse_mode")
	}
	_, err := client.Call(ctx, method, fields)
	return err
}

func prepareCardEdit(ctx context.Context, intent *cardIntent, fields map[string]any, kind string) (string, context.Context, error) {
	render, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	motion := kind == "animation"
	if intent.manager.Switches != nil {
		prefs, err := intent.manager.Switches.NotifySettings(ctx, common.ScopeChat, intent.source.Value)
		if err != nil {
			return "", ctx, err
		}
		if !common.ChatNotificationEnabled(prefs, common.ChatVisualCards) {
			fields["caption"] = fields["text"]
			delete(fields, "text")
			return "editMessageCaption", ctx, nil
		}
		motion = common.ChatNotificationEnabled(prefs, common.ChatWidgetMotion)
	}
	media, err := matchcard.DefaultRenderer.Render(render, intent.scene, motion)
	if err != nil && motion {
		media, err = matchcard.DefaultRenderer.Render(render, intent.scene, false)
	}
	if err != nil {
		return "", ctx, err
	}
	typ := "photo"
	if media.MIME == "image/gif" {
		typ = "animation"
	}
	fields["card_media"] = inputFile{Name: media.Filename, Data: media.Data}
	source := map[string]any{"type": typ, "media": "attach://card_media"}
	source["caption"] = stringValue(fields["text"])
	source["parse_mode"] = "HTML"
	delete(fields, "text")
	delete(fields, "parse_mode")
	fields["media"] = source
	return "editMessageMedia", ctx, nil
}
